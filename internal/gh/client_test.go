package gh

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/DragonSecurity/gomgr/internal/config"
)

// fakePEM is a well-formed PEM block of the given type around bytes that are
// not key material. maybeReadPEM only checks that a block decodes and what type
// it declares, so this exercises the same paths a real key would.
//
// It is built at run time rather than written out as a literal because a
// "-----BEGIN ... PRIVATE KEY-----" block in source is exactly what secret
// scanners exist to find. A fake one still fails them, and a scanner that is
// red on every commit for a known false positive stops being read — which is
// how a real key would get through.
func fakePEM(blockType string) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: []byte("gomgr test fixture, not a key")}))
}

func TestMaybeReadPEM_InlineKey(t *testing.T) {
	inline := fakePEM("RSA PRIVATE KEY")
	b, err := maybeReadPEM(inline)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != inline {
		t.Errorf("got %q, want inline key back", string(b))
	}
}

func TestMaybeReadPEM_InlineGarbage(t *testing.T) {
	_, err := maybeReadPEM("BEGIN but not a real pem")
	if err == nil {
		t.Fatal("expected error for malformed inline key")
	}
	if !strings.Contains(err.Error(), "invalid PEM") {
		t.Errorf("expected 'invalid PEM' in error, got: %v", err)
	}
}

func TestMaybeReadPEM_WrongBlockType(t *testing.T) {
	cert := fakePEM("CERTIFICATE")
	_, err := maybeReadPEM(cert)
	if err == nil {
		t.Fatal("expected error for non-private-key block")
	}
	if !strings.Contains(err.Error(), "expected a private key block") {
		t.Errorf("expected block-type error, got: %v", err)
	}
}

func TestMaybeReadPEM_PKCS8(t *testing.T) {
	pkcs8 := fakePEM("PRIVATE KEY")
	if _, err := maybeReadPEM(pkcs8); err != nil {
		t.Fatalf("unexpected error for PKCS#8 block: %v", err)
	}
}

func TestMaybeReadPEM_FromFile(t *testing.T) {
	key := fakePEM("RSA PRIVATE KEY")
	dir := t.TempDir()
	path := filepath.Join(dir, "key.pem")
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := maybeReadPEM(path)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(b) != key {
		t.Errorf("got %q, want file contents", string(b))
	}
}

func TestMaybeReadPEM_InvalidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.pem")
	if err := os.WriteFile(path, []byte("not a pem"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := maybeReadPEM(path)
	if err == nil {
		t.Fatal("expected error for invalid PEM")
	}
	if !strings.Contains(err.Error(), "invalid PEM") {
		t.Errorf("expected 'invalid PEM' in error, got: %v", err)
	}
}

func TestMaybeReadPEM_MissingFile(t *testing.T) {
	_, err := maybeReadPEM("/nonexistent/path/key.pem")
	if err == nil {
		t.Fatal("expected error for missing file")
	}
}

func newGraphQLClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return &Client{
		httpClient: srv.Client(),
		GraphQLURL: srv.URL,
	}, srv
}

func TestDoGraphQL_Success(t *testing.T) {
	var gotBody map[string]any
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("expected Content-Type=application/json, got %q", ct)
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data":{"viewer":{"login":"octocat"}}}`))
	})

	var out struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	err := c.DoGraphQL(context.Background(), "query { viewer { login } }", map[string]any{"x": 1}, &out)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if out.Viewer.Login != "octocat" {
		t.Errorf("expected login=octocat, got %q", out.Viewer.Login)
	}
	if gotBody["query"] == nil {
		t.Error("expected request body to include query")
	}
	if gotBody["variables"] == nil {
		t.Error("expected request body to include variables")
	}
}

func TestDoGraphQL_OmitsEmptyVariables(t *testing.T) {
	var gotBody map[string]any
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		_, _ = w.Write([]byte(`{"data":{}}`))
	})

	if err := c.DoGraphQL(context.Background(), "query { viewer { login } }", nil, nil); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, present := gotBody["variables"]; present {
		t.Error("expected variables to be omitted when empty")
	}
}

func TestDoGraphQL_HTTPError(t *testing.T) {
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
	})

	err := c.DoGraphQL(context.Background(), "query {}", nil, nil)
	if err == nil {
		t.Fatal("expected error for 401 response")
	}
	if !strings.Contains(err.Error(), "status 401") {
		t.Errorf("expected 'status 401' in error, got %v", err)
	}
	if !strings.Contains(err.Error(), "Bad credentials") {
		t.Errorf("expected upstream message to be surfaced, got %v", err)
	}
}

func TestDoGraphQL_GraphQLErrors(t *testing.T) {
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errors":[{"message":"field missing"},{"message":"another issue"}]}`))
	})

	err := c.DoGraphQL(context.Background(), "query {}", nil, nil)
	if err == nil {
		t.Fatal("expected error for graphql errors")
	}
	if !strings.Contains(err.Error(), "field missing") || !strings.Contains(err.Error(), "another issue") {
		t.Errorf("expected both error messages to be joined, got %v", err)
	}
}

func TestDoGraphQL_MalformedJSON(t *testing.T) {
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"data": not-json`))
	})

	err := c.DoGraphQL(context.Background(), "query {}", nil, nil)
	if err == nil {
		t.Fatal("expected error for malformed JSON")
	}
	if !strings.Contains(err.Error(), "decode graphql response") {
		t.Errorf("expected decode error, got %v", err)
	}
}

func TestDoGraphQL_NilResultSkipsDataUnmarshal(t *testing.T) {
	c, _ := newGraphQLClient(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"anything":123}}`))
	})

	if err := c.DoGraphQL(context.Background(), "query {}", nil, nil); err != nil {
		t.Errorf("expected nil error when result is nil, got %v", err)
	}
}

func TestDoGraphQL_EmptyQueryRejected(t *testing.T) {
	c := &Client{httpClient: &http.Client{}}
	if err := c.DoGraphQL(context.Background(), "   ", nil, nil); err == nil {
		t.Fatal("expected error for empty query")
	}
}

func TestDoGraphQL_NilClientRejected(t *testing.T) {
	var c *Client
	if err := c.DoGraphQL(context.Background(), "query {}", nil, nil); err == nil {
		t.Fatal("expected error for nil client")
	}
}

func TestDoGraphQL_NilHTTPClientRejected(t *testing.T) {
	c := &Client{}
	if err := c.DoGraphQL(context.Background(), "query {}", nil, nil); err == nil {
		t.Fatal("expected error for nil httpClient")
	}
}

func TestFirstNonEmpty(t *testing.T) {
	tests := []struct {
		a, b, want string
	}{
		{"hello", "world", "hello"},
		{"", "world", "world"},
		{"", "", ""},
		{"a", "", "a"},
	}
	for _, tt := range tests {
		got := firstNonEmpty(tt.a, tt.b)
		if got != tt.want {
			t.Errorf("firstNonEmpty(%q, %q) = %q, want %q", tt.a, tt.b, got, tt.want)
		}
	}
}

func TestMissingAuthErrorNamesTheMissingHalf(t *testing.T) {
	tests := []struct {
		name  string
		appID int64
		key   string
		want  []string
	}{
		{
			name: "neither",
			want: []string{"GITHUB_TOKEN", "--app-id", "--private-key"},
		},
		{
			name: "key without an ID",
			key:  "/path/to/key.pem",
			want: []string{"private key was supplied but no App ID", "--app-id", "not a secret"},
		},
		{
			name:  "ID without a key",
			appID: 1719369,
			want:  []string{"1719369", "no private key", "--private-key"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := missingAuthError(tt.appID, tt.key)
			if err == nil {
				t.Fatal("expected an error")
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q should mention %q", err, want)
				}
			}
		})
	}
}

func TestNewClientFromEnvRejectsMalformedAppID(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_APP_ID", "not-a-number")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "")

	_, _, err := NewClientFromEnv(context.Background(), config.AppConfig{Org: "myorg"})
	if err == nil || !strings.Contains(err.Error(), "GITHUB_APP_ID is not a number") {
		t.Fatalf("err = %v, want a complaint about the malformed env var", err)
	}
}

func TestNewClientFromEnvConfigAppIDBeatsMalformedEnv(t *testing.T) {
	// The env var is only consulted when nothing else supplied an ID, so a
	// stale one in the shell must not break a run that passed --app-id.
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GITHUB_APP_ID", "not-a-number")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "")

	_, _, err := NewClientFromEnv(context.Background(), config.AppConfig{Org: "myorg", AppID: 42})
	if err == nil || !strings.Contains(err.Error(), "no private key") {
		t.Fatalf("err = %v, want it to get past the env var and complain about the key", err)
	}
}
