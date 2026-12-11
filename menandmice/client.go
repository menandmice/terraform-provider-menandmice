package menandmice

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-resty/resty/v2"
)

const (
	ResourceNotFound           = 16544
	ObjectNotFoundForReference = 2049
)

type Mmclient struct {
	serverLocation *time.Location
	resty.Client
	// session is a pointer because several client methods use value
	// receivers: every copy of Mmclient must share one token and one lock.
	session *sessionState
}

// sessionState holds the Micetro session. mu guards token. Concurrent 401s
// share one re-login so Terraform's default 10-wide parallelism does not
// send the password once per request.
type sessionState struct {
	mu       sync.Mutex
	token    string
	username string
	password string
}

// Cfg config to construct client
type Cfg struct {
	MMEndpoint string
	MMUsername string
	MMPassword string
	MMAPIKey   string
	MMTimezone string
	TLSVerify  bool
	Timeout    int
	Version    string
	Debug      bool
}

func init() {
	// Remove date and time stamp from log output as the plugin SDK already adds its own
	log.SetFlags(log.Flags() &^ (log.Ldate | log.Ltime))
}

// ClientInit establishes default settings on the REST client.
func ClientInit(c *Cfg) (*Mmclient, error) {
	client := Mmclient{
		// default current timezone
		Client:  *resty.New(),
		session: &sessionState{},
	}
	client.installSessionAuth()
	client.SetDebug(c.Debug)
	if c.MMEndpoint == "" {
		return nil, errors.New("REST API endpoint must be configured")
		// TODO check if it resolaves
	}

	if match, _ := regexp.MatchString("^(http|https)://", c.MMEndpoint); !match {

		return nil, fmt.Errorf("REST API endpoint: %s must start with \"http://\" or \"https://\"", c.MMEndpoint)
	}

	if err := client.setAuthorization(c); err != nil {
		return nil, err
	}
	if c.MMTimezone != "" {

		if location, err := time.LoadLocation(c.MMTimezone); err == nil {
			client.serverLocation = location
		} else {
			return nil, err
		}
	} else {
		client.serverLocation = time.Now().Location()
	}

	if !c.TLSVerify {
		client.SetTLSClientConfig(&tls.Config{InsecureSkipVerify: true})
	} else {
		client.SetTLSClientConfig(&tls.Config{InsecureSkipVerify: false})
	}

	client.SetHeader("Content-Type", "application/json")
	client.SetHeader("User-Agen", "terraform-provider-menandmice "+c.Version)
	client.SetTimeout(time.Duration(c.Timeout) * time.Second)
	client.SetBaseURL(c.MMEndpoint + "/mmws/api")

	// work around for micetro not understanding + in query string
	client.SetPreRequestHook(func(_ *resty.Client, rawreq *http.Request) error {
		rawreq.URL.RawQuery = strings.ReplaceAll(rawreq.URL.RawQuery, "+", "%20")
		return nil
	})

	// API keys are sent as-is. Username and password open one session.
	if strings.TrimSpace(c.MMAPIKey) == "" {
		if err := client.startSession(c.MMUsername, c.MMPassword); err != nil {
			return nil, err
		}
	}

	// Test if we can make a connection

	// TODO use request that need authentication
	if err := client.connect(c.MMEndpoint); err != nil {
		return nil, err
	}

	return &client, nil
}

// setAuthorization selects Bearer API-key auth or session auth.
// With an API key the key is the bearer token. With username and password
// only the credentials are checked here; ClientInit opens the session.
// Surrounding whitespace is removed from the key. The key is not logged.
func (client *Mmclient) setAuthorization(c *Cfg) error {
	apiKey := strings.TrimSpace(c.MMAPIKey)
	if apiKey != "" {
		if c.MMUsername != "" || c.MMPassword != "" {
			return errors.New("api_key cannot be combined with username or password")
		}
		client.SetAuthToken(apiKey)
		return nil
	}
	if c.MMUsername == "" {
		return errors.New("Invalid username")
	}
	if c.MMPassword == "" {
		return errors.New("Invalid password")
	}
	return nil
}

type DeleteRequest struct {
	SaveComment  string `json:"saveComment"`
	ForceRemoval bool   `json:"forceRemoval"`
	ObjType      string `json:"objType,omitempty"`
}

func deleteRequest(objType string) DeleteRequest {
	return DeleteRequest{
		ForceRemoval: true,
		SaveComment:  "deleted by terraform",
		ObjType:      objType,
	}
}

type RefResponse struct {
	Result struct {
		Ref string `json:"ref"`
	} `json:"result"`
}
type ErrorResponse struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type RequestError struct {
	Method     string
	URL        string
	HTTPCode   int
	StatusCode int
	ErrMessage string
}

func (r *RequestError) Error() string {

	var operation string
	switch r.Method {
	case "GET":
		operation = "reading"

	case "PUT":
		operation = "updating"

	case "POST":
		operation = "creating"

	case "DELETE":
		operation = "deleting"
	default:
		operation = "accesing"
	}

	url, err := url.Parse(r.URL)
	if err != nil {
		log.Fatal(err)
	}
	resource := url.RequestURI()

	return fmt.Sprintf("Failed with %v %v\n\tHTTP code:%v: %v", operation, resource, r.HTTPCode, r.ErrMessage)
}

func ResponseError(response *resty.Response, errorResponse ErrorResponse) error {

	if !response.IsSuccess() {
		return &RequestError{

			Method:     response.Request.Method,
			URL:        response.Request.URL,
			HTTPCode:   response.StatusCode(),
			StatusCode: errorResponse.Error.Code,
			ErrMessage: errorResponse.Error.Message,
		}
	}
	return nil
}
func map2filter(filter map[string]interface{}) string {
	if filter == nil {
		return ""
	}
	var condition string
	conditions := make([]string, 0, len(filter))
	for key, val := range filter {
		condition = fmt.Sprintf("%s=%v", key, val)
		conditions = append(conditions, condition)
	}
	return strings.Join(conditions, "&")
}

// TODO add context
func (c *Mmclient) Get(result interface{}, path string, query map[string]interface{}) error {
	var errorResponse ErrorResponse
	r, err := c.execute(func() (*resty.Response, error) {
		errorResponse = ErrorResponse{}
		request := c.R().
			SetError(&errorResponse).
			SetResult(&result)
		for key, val := range query {
			request = request.SetQueryParam(key, fmt.Sprintf("%v", val))
		}
		return request.Get(path)
	})
	if err != nil {
		return err
	}
	return ResponseError(r, errorResponse)
}

// TODO add context
func (c *Mmclient) Post(data interface{}, result interface{}, path string) error {
	var errorResponse ErrorResponse
	r, err := c.execute(func() (*resty.Response, error) {
		errorResponse = ErrorResponse{}
		return c.R().
			SetBody(data).
			SetError(&errorResponse).
			SetResult(&result).
			Post(path)
	})
	if err != nil {
		return err
	}
	return ResponseError(r, errorResponse)
}

// TODO add context
func (c *Mmclient) Delete(data interface{}, path string) error {
	var errorResponse ErrorResponse
	r, err := c.execute(func() (*resty.Response, error) {
		errorResponse = ErrorResponse{}
		return c.R().
			SetBody(data).
			SetError(&errorResponse).
			Delete(path)
	})
	if err != nil {
		return err
	}
	return ResponseError(r, errorResponse)
}

// TODO add context
func (c *Mmclient) Put(data interface{}, path string) error {
	var errorResponse ErrorResponse
	response, err := c.execute(func() (*resty.Response, error) {
		errorResponse = ErrorResponse{}
		return c.R().
			SetBody(data).
			SetError(&errorResponse).
			Put(path)
	})
	if err != nil {
		return err
	}
	return ResponseError(response, errorResponse)
}
