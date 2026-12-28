package dispatchtool

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDelegatedToolKeepsCredentialInProcessAndReturnsRefusal(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	var requests, redirects atomic.Int64
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirects.Add(1) }))
	defer other.Close()
	dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "DPoP fake-delegation-token" || r.Header.Get("Forwarded") != "" ||
			r.Header.Get("X-Forwarded-Host") != "" || r.Header.Get("X-Original-URL") != "" ||
			r.Header.Get("DPoP") != "" || r.Host == "foreign.invalid" {
			t.Error("upstream received the wrong credential or client destination headers")
		}
		switch r.URL.Path {
		case "/api/v1/redirect":
			http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
		case "/api/v1/agents/ses_other/messages":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "delegation does not serve send-to-agent")
		default:
			w.WriteHeader(http.StatusCreated)
		}
	}))
	defer dispatch.Close()
	f := newFixture(t, "exec '"+strings.ReplaceAll(executable, "'", "'\\''")+"' -test.run='^TestDelegatedDispatchHTTPFixture$' -- delegated-dispatch-fixture")
	f.host.URL = dispatch.URL
	transport := func(got string) http.RoundTripper {
		if got != session {
			t.Errorf("tool session = %q, want %q", got, session)
		}
		return roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r.Header.Set("Authorization", "DPoP fake-delegation-token")
			return http.DefaultTransport.RoundTrip(r)
		})
	}
	// On main the transport setting is absent and this same command reaches the upstream
	// directly. It cannot pass the authorization, redirect or write-count checks.
	if field := reflect.ValueOf(&f.host).Elem().FieldByName("Transport"); field.IsValid() {
		field.Set(reflect.ValueOf(transport))
		f.host.TokenFile = ""
	}
	if err := f.answer.Close(); err != nil {
		t.Fatal(err)
	}
	f.answer, err = Open(f.host, session, question, Place{})
	if err != nil {
		t.Fatal(err)
	}
	if forbidden := f.run(1, "", "send-to-agent", "--session", "ses_other", "--body", "answer"); forbidden.Ran || requests.Load() != 0 {
		t.Fatal("an unauthorized send reached the delegated process or the upstream")
	}
	got := f.run(2, "", "comment", "--issue", "EXAMPLE-1", "--body", "answer")
	if !got.Ran || got.Exit != 22 || !strings.Contains(got.Output, "unauthorized=401") ||
		!strings.Contains(got.Output, "status=502") || !strings.Contains(got.Output, "status=201") ||
		!strings.Contains(got.Output, "delegation does not serve send-to-agent\nstatus=403") {
		t.Errorf("tool did not report the authorized response and refused send (ran=%t, exit=%d)", got.Ran, got.Exit)
	}
	if requests.Load() != 3 || redirects.Load() != 0 {
		t.Errorf("upstream requests = %d, redirects followed = %d; want 3 and 0", requests.Load(), redirects.Load())
	}
	if !strings.Contains(got.Output, "dashboard="+dispatch.URL+"/issues/EXAMPLE-1\n") {
		t.Error("tool did not print the upstream dashboard link with no public URL configured")
	}
	var localURL, capability string
	for _, item := range strings.Split(f.file("environ"), "\x00") {
		switch name, value, _ := strings.Cut(item, "="); name {
		case "DISPATCH_URL":
			localURL = value
		case "DISPATCH_TOKEN":
			capability = value
		case "DISPATCH_TOKEN_FILE", "DISPATCH_BROKER_DPOP_KEY_FILE", "DISPATCH_BROKER_TOKEN_FILE":
			t.Error("tool was given a token or key file")
		}
	}
	if capability == "" {
		t.Error("tool received no local capability")
	} else {
		row, _ := f.calls.row(2)
		for _, captured := range []string{got.Output, f.logs.String(), fmt.Sprint(row.Args), *row.Result} {
			if strings.Contains(captured, capability) || strings.Contains(captured, "fake-delegation-token") {
				t.Error("tool output, logs or record exposes a credential")
			}
		}
	}
	client := http.Client{Timeout: time.Second}
	if response, err := client.Get(localURL + "/api/v1/agents/ses_other/messages"); err == nil {
		response.Body.Close()
		t.Error("the tool's proxy is still listening after the call ended")
	}
}

func TestDelegatedToolUsesConfiguredPublicDashboard(t *testing.T) {
	f := newFixture(t, `printf 'dashboard=%s/issues/EXAMPLE-1\n' "${DISPATCH_PUBLIC_URL:-$DISPATCH_URL}"`)
	if err := f.answer.Close(); err != nil {
		t.Fatal(err)
	}
	host := reflect.ValueOf(&f.host).Elem()
	if field := host.FieldByName("Transport"); field.IsValid() {
		field.Set(reflect.ValueOf(func(string) http.RoundTripper { return http.DefaultTransport }))
		f.host.TokenFile = ""
	}
	const public = "https://dispatch.public.example"
	if field := host.FieldByName("PublicURL"); field.IsValid() {
		field.SetString(public)
	}
	a, err := Open(f.host, session, question, Place{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	f.answer = a
	got := f.run(1, "", "read", "--ref", "EXAMPLE-1")
	if !got.Ran || got.Exit != 0 || !strings.Contains(got.Output, "dashboard="+public+"/issues/EXAMPLE-1\n") {
		t.Fatalf("tool output = %q; want the configured dashboard link", got.Output)
	}
}

// The stand-in CLI is a child process, so it can only read the environment that the real tool
// would receive. It follows redirects so the parent test detects any redirect it was allowed.
func TestDelegatedDispatchHTTPFixture(t *testing.T) {
	if os.Args[len(os.Args)-1] != "delegated-dispatch-fixture" {
		return
	}
	client := http.Client{Timeout: 2 * time.Second}
	base := os.Getenv("DISPATCH_PUBLIC_URL")
	if base == "" {
		base = os.Getenv("DISPATCH_URL")
	}
	fmt.Printf("dashboard=%s/issues/EXAMPLE-1\n", base)
	capability := os.Getenv("DISPATCH_TOKEN")
	const send = "/api/v1/agents/ses_other/messages"
	for i, path := range []string{send, "/api/v1/redirect", "/api/v1/comments", send} {
		req, err := http.NewRequest(http.MethodPost, os.Getenv("DISPATCH_URL")+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "foreign.invalid"
		req.Header.Set("Forwarded", "host=foreign")
		req.Header.Set("X-Forwarded-Host", "foreign")
		req.Header.Set("X-Original-URL", "/foreign")
		req.Header.Set("DPoP", "foreign-proof")
		// The first request has no authorization, even though this process has the capability.
		if i != 0 {
			req.Header.Set("Authorization", "Bearer "+capability)
		}
		response, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			fmt.Printf("unauthorized=%d\n", response.StatusCode)
		} else {
			fmt.Printf("%s\nstatus=%d\n", body, response.StatusCode)
		}
	}
	fmt.Print(capability)
	os.Exit(22)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
