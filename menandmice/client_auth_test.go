package menandmice

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProviderInternalValidate(t *testing.T) {
	t.Parallel()

	provider := Provider("test")()
	if err := provider.InternalValidate(); err != nil {
		t.Fatalf("InternalValidate() error = %v", err)
	}
}

func TestClientInitAuthorization(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cfg        Cfg
		wantHeader string
		wantLogins int32
		wantErr    string
	}{
		{
			name:       "api key",
			cfg:        Cfg{MMAPIKey: "mak-example"},
			wantHeader: "Bearer mak-example",
		},
		{
			name:       "api key is trimmed",
			cfg:        Cfg{MMAPIKey: "  mak-example  "},
			wantHeader: "Bearer mak-example",
		},
		{
			name:       "username and password use a session",
			cfg:        Cfg{MMUsername: "apiuser", MMPassword: "secret"},
			wantHeader: "Bearer sess-1",
			wantLogins: 1,
		},
		{
			name:    "api key with username",
			cfg:     Cfg{MMAPIKey: "mak-example", MMUsername: "apiuser", MMPassword: "secret"},
			wantErr: "cannot be combined",
		},
		{
			name:    "missing credentials",
			cfg:     Cfg{},
			wantErr: "Invalid username",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var gotHeader string
			var gotPath string
			var logins atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/mmws/api/micetro/sessions" {
					logins.Add(1)
					writeSession(w, "sess-1")
					return
				}
				gotHeader = r.Header.Get("Authorization")
				gotPath = r.URL.Path
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "{}")
			}))
			t.Cleanup(srv.Close)

			cfg := tt.cfg
			cfg.MMEndpoint = srv.URL
			cfg.TLSVerify = true
			cfg.Timeout = 5
			cfg.Version = "test"

			client, err := ClientInit(&cfg)
			if tt.wantErr != "" {
				if err == nil {
					t.Fatalf("ClientInit() error = nil, want %q", tt.wantErr)
				}
				if !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ClientInit() error = %q, want substring %q", err.Error(), tt.wantErr)
				}
				if gotHeader != "" || logins.Load() != 0 {
					t.Fatalf("Authorization header = %q, logins = %d, want no request", gotHeader, logins.Load())
				}
				return
			}
			if err != nil {
				t.Fatalf("ClientInit() error = %v", err)
			}
			if client == nil {
				t.Fatal("ClientInit() client = nil")
			}
			if gotHeader != tt.wantHeader {
				t.Fatalf("Authorization header = %q, want %q", gotHeader, tt.wantHeader)
			}
			if got := logins.Load(); got != tt.wantLogins {
				t.Fatalf("session logins = %d, want %d", got, tt.wantLogins)
			}
			if gotPath != "/mmws/api" {
				t.Fatalf("request path = %q, want /mmws/api", gotPath)
			}
		})
	}
}
