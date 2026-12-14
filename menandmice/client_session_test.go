package menandmice

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func TestClientInitUsesOneSession(t *testing.T) {
	t.Parallel()

	var logins atomic.Int32
	var sawPasswordOnLaterCall atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mmws/api/micetro/sessions":
			assertLoginRequest(t, r)
			logins.Add(1)
			writeSession(w, "sess-1")
		case "/mmws/api":
			if r.Header.Get("Authorization") != "Bearer sess-1" {
				sawPasswordOnLaterCall.Store(true)
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	client, err := ClientInit(&Cfg{
		MMEndpoint: srv.URL,
		MMUsername: "apiuser",
		MMPassword: "secret",
		TLSVerify:  true,
		Timeout:    5,
		Version:    "test",
	})
	if err != nil {
		t.Fatalf("ClientInit() error = %v", err)
	}
	if client == nil {
		t.Fatal("ClientInit() client = nil")
	}
	if logins.Load() != 1 {
		t.Fatalf("session logins = %d, want 1", logins.Load())
	}
	if sawPasswordOnLaterCall.Load() {
		t.Fatal("later request did not use the session bearer token")
	}
}

func TestClientInitRefreshesSessionOnce(t *testing.T) {
	t.Parallel()

	var logins atomic.Int32
	var probes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mmws/api/micetro/sessions":
			n := logins.Add(1)
			writeSession(w, "sess-"+itoa(n))
		case "/mmws/api":
			n := probes.Add(1)
			auth := r.Header.Get("Authorization")
			if n == 1 {
				if auth != "Bearer sess-1" {
					http.Error(w, "unauthorized", http.StatusUnauthorized)
					return
				}
				http.Error(w, "expired", http.StatusUnauthorized)
				return
			}
			if auth != "Bearer sess-2" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	_, err := ClientInit(&Cfg{
		MMEndpoint: srv.URL,
		MMUsername: "apiuser",
		MMPassword: "secret",
		TLSVerify:  true,
		Timeout:    5,
		Version:    "test",
	})
	if err != nil {
		t.Fatalf("ClientInit() error = %v", err)
	}
	if logins.Load() != 2 {
		t.Fatalf("session logins = %d, want 2", logins.Load())
	}
}

func TestConcurrentSessionRefreshSharesOneLogin(t *testing.T) {
	t.Parallel()

	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mmws/api/micetro/sessions":
			logins.Add(1)
			writeSession(w, "sess-shared")
		default:
			if r.Header.Get("Authorization") != "Bearer sess-shared" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"result":{}}`)
		}
	}))
	t.Cleanup(srv.Close)

	client, err := ClientInit(&Cfg{
		MMEndpoint: srv.URL,
		MMUsername: "apiuser",
		MMPassword: "secret",
		TLSVerify:  true,
		Timeout:    5,
		Version:    "test",
	})
	if err != nil {
		t.Fatalf("ClientInit() error = %v", err)
	}
	before := logins.Load()
	client.setToken("expired")

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out struct{}
			if err := client.Get(&out, "dnszones/", map[string]interface{}{"limit": 1}); err != nil {
				t.Errorf("Get() error = %v", err)
			}
		}()
	}
	wg.Wait()
	if got := logins.Load() - before; got != 1 {
		t.Fatalf("refreshes after expiry = %d, want 1", got)
	}
}

func assertLoginRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.Header.Get("Authorization") != "" {
		t.Fatalf("login Authorization = %q, want empty", r.Header.Get("Authorization"))
	}
	var body struct {
		LoginName string `json:"loginName"`
		Password  string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Fatalf("decode login body: %v", err)
	}
	if body.LoginName != "apiuser" || body.Password != "secret" {
		t.Fatal("login body did not contain the configured username and password")
	}
}

func itoa(n int32) string {
	return strconv.FormatInt(int64(n), 10)
}

func writeSession(w http.ResponseWriter, session string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"result": map[string]string{"session": session},
	})
}

// Several client methods have value receivers. A refresh made through one of
// them must reach the shared client, or the next call logs in again.
func TestRefreshThroughValueReceiverIsShared(t *testing.T) {
	t.Parallel()

	var logins atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mmws/api/micetro/sessions":
			n := logins.Add(1)
			writeSession(w, "sess-"+itoa(n))
		default:
			if r.Header.Get("Authorization") != "Bearer sess-2" && r.URL.Path != "/mmws/api" {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"result":{"dnsZones":[],"totalResults":0}}`)
		}
	}))
	t.Cleanup(srv.Close)

	client, err := ClientInit(&Cfg{
		MMEndpoint: srv.URL,
		MMUsername: "apiuser",
		MMPassword: "secret",
		TLSVerify:  true,
		Timeout:    5,
		Version:    "test",
	})
	if err != nil {
		t.Fatalf("ClientInit() error = %v", err)
	}
	for i := 0; i < 3; i++ {
		if _, err := client.FindDNSZones(1, map[string]interface{}{}); err != nil {
			t.Fatalf("FindDNSZones() error = %v", err)
		}
	}
	if got := logins.Load(); got != 2 {
		t.Fatalf("session logins = %d, want 2 (initial + one refresh)", got)
	}
	if got := client.bearer(); got != "sess-2" {
		t.Fatalf("shared client token = %q, want sess-2", got)
	}
}
