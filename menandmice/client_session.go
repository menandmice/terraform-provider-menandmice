package menandmice

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-resty/resty/v2"
)

type sessionLoginResponse struct {
	Result struct {
		Session string `json:"session"`
	} `json:"result"`
	Session string `json:"session"`
}

// installSessionAuth attaches the current session to each request.
// The login call itself is left unauthenticated so an expired bearer token
// cannot block the next login.
func (c *Mmclient) installSessionAuth() {
	c.OnBeforeRequest(func(_ *resty.Client, r *resty.Request) error {
		if strings.Contains(r.URL, "micetro/sessions") {
			return nil
		}
		token := c.bearer()
		if token != "" {
			r.SetAuthToken(token)
		}
		return nil
	})
}

// startSession stores the account and opens one Micetro session.
// The password is kept only so a later 401 can open a replacement session.
// It is not written to logs.
func (c *Mmclient) startSession(username, password string) error {
	c.username = username
	c.password = password
	token, err := c.postLogin(username, password)
	if err != nil {
		return err
	}
	c.setToken(token)
	return nil
}

func (c *Mmclient) postLogin(username, password string) (string, error) {
	var loggedIn sessionLoginResponse
	var errorResponse ErrorResponse
	resp, err := c.R().
		SetBody(map[string]string{
			"loginName": username,
			"password":  password,
		}).
		SetResult(&loggedIn).
		SetError(&errorResponse).
		Post("micetro/sessions")
	if err != nil {
		return "", err
	}
	if err := ResponseError(resp, errorResponse); err != nil {
		return "", fmt.Errorf("micetro session login: %w", err)
	}
	token := loggedIn.Result.Session
	if token == "" {
		token = loggedIn.Session
	}
	if token == "" {
		return "", errors.New("micetro session login returned no session")
	}
	return token, nil
}

func (c *Mmclient) connect(endpoint string) error {
	resp, err := c.execute(func() (*resty.Response, error) {
		return c.R().Get("")
	})
	if err != nil {
		return fmt.Errorf("Could not connect with endpoint: %s\n\t%s", endpoint, err)
	}
	if unauthorized(resp) {
		return fmt.Errorf("Could not connect with endpoint: %s\n\tunauthorized", endpoint)
	}
	return nil
}

// execute runs a request. On 401 it refreshes the session once and retries.
func (c *Mmclient) execute(do func() (*resty.Response, error)) (*resty.Response, error) {
	resp, err := do()
	if err != nil || !unauthorized(resp) || c.username == "" {
		return resp, err
	}
	if err = c.refreshIfStale(c.bearer()); err != nil {
		return resp, err
	}
	return do()
}

// refreshIfStale logs in once when the token is still the one that failed.
// Other goroutines wait and then reuse that new session.
func (c *Mmclient) refreshIfStale(stale string) error {
	c.sessionMu.Lock()
	for c.refreshing {
		c.sessionCond.Wait()
	}
	if c.sessionToken != stale {
		c.sessionMu.Unlock()
		return nil
	}
	c.refreshing = true
	username, password := c.username, c.password
	c.sessionMu.Unlock()

	token, err := c.postLogin(username, password)

	c.sessionMu.Lock()
	if err == nil {
		c.sessionToken = token
	}
	c.refreshing = false
	c.sessionCond.Broadcast()
	c.sessionMu.Unlock()
	return err
}

func (c *Mmclient) bearer() string {
	c.sessionMu.Lock()
	defer c.sessionMu.Unlock()
	return c.sessionToken
}

func (c *Mmclient) setToken(token string) {
	c.sessionMu.Lock()
	c.sessionToken = token
	c.sessionMu.Unlock()
}

func unauthorized(resp *resty.Response) bool {
	return resp != nil && resp.StatusCode() == http.StatusUnauthorized
}
