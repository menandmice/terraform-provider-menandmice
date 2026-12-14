package menandmice

import (
	"errors"
	"fmt"
	"net/http"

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
		// Login sets this header so it does not wait on session.mu, which
		// refreshIfStale holds while the login request is in flight.
		if r.Header.Get("X-Micetro-Session-Login") != "" {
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
	c.session.username = username
	c.session.password = password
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
		SetHeader("X-Micetro-Session-Login", "1").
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
	// Snapshot the token before the call. A 401 for that token must not
	// start another login if a concurrent caller has already replaced it.
	used := c.bearer()
	resp, err := do()
	if err != nil || !unauthorized(resp) || c.session.username == "" {
		return resp, err
	}
	if err = c.refreshIfStale(used); err != nil {
		return resp, err
	}
	return do()
}

// refreshIfStale logs in once when the token is still the one that failed.
// The lock is held for the login so concurrent 401s share that one session.
// The login request does not take session.mu.
func (c *Mmclient) refreshIfStale(stale string) error {
	c.session.mu.Lock()
	defer c.session.mu.Unlock()
	if c.session.token != stale {
		return nil
	}
	token, err := c.postLogin(c.session.username, c.session.password)
	if err != nil {
		return err
	}
	c.session.token = token
	return nil
}

func (c *Mmclient) bearer() string {
	c.session.mu.Lock()
	defer c.session.mu.Unlock()
	return c.session.token
}

func (c *Mmclient) setToken(token string) {
	c.session.mu.Lock()
	c.session.token = token
	c.session.mu.Unlock()
}

func unauthorized(resp *resty.Response) bool {
	return resp != nil && resp.StatusCode() == http.StatusUnauthorized
}
