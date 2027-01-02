package envoyops_test

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoyjsontest"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoysettings"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

type c13Rig struct {
	*envoyopstest.Rig
	dir  string
	port string
}

func newC13Rig(t *testing.T) *c13Rig {
	t.Helper()
	r := &c13Rig{Rig: envoyopstest.New(t), dir: t.TempDir()}
	u, err := url.Parse(r.Listener.URL())
	if err != nil {
		t.Fatal(err)
	}
	r.port = u.Port()
	r.Env["XDG_CONFIG_HOME"] = filepath.Join(r.dir, "xdg")
	return r
}

func (r *c13Rig) noBroker() *c13Rig {
	for _, name := range envoyopstest.BrokerVariables {
		delete(r.Env, name)
	}
	return r
}

func (r *c13Rig) set(pairs ...string) *c13Rig {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i+1] == "<unset>" {
			delete(r.Env, pairs[i])
			continue
		}
		r.Env[pairs[i]] = pairs[i+1]
	}
	return r
}

func (r *c13Rig) file(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(r.dir, "envoy.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Env["ENVOY_CONFIG_FILE"] = path
	return path
}

func (r *c13Rig) local(host string) string { return "http://" + host + ":" + r.port }

func (r *c13Rig) send(t *testing.T) error {
	t.Helper()
	ops, err := envoyops.New(r.Config())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err = ops.Send(ctx, envoyops.SendInput{Session: "ses_c13_target", Message: envoyops.Message{Text: "the c13 words"}})
	return err
}

func (r *c13Rig) list(t *testing.T) error {
	t.Helper()
	ops, err := envoyops.New(r.Config())
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, err = ops.ListSessions(ctx, envoyops.SessionFilter{}, 20)
	return err
}

func (r *c13Rig) check(t *testing.T, path string) envoyops.ConfigCheck {
	t.Helper()
	config := r.Config()
	config.SettingsPath = path
	check, err := envoyops.CheckConfig(config)
	if err != nil {
		t.Fatalf("config check %s: %v", path, err)
	}
	return check
}

func (r *c13Rig) view(t *testing.T, checks envoyops.ConfigChecks) (envoyops.ConfigView, error) {
	t.Helper()
	return envoyops.ViewConfigChecked(t.Context(), r.Config(), checks)
}

func (r *c13Rig) requireRequests(t *testing.T, what string, want int) []listenerclienttest.Request {
	t.Helper()
	got := r.Listener.Requests()
	if len(got) != want {
		t.Fatalf("%s: the listener got %d requests, want %d: %+v", what, len(got), want, got)
	}
	return got
}

func (r *c13Rig) requireAuthorization(t *testing.T, what, want string) {
	t.Helper()
	got := r.requireRequests(t, what, 1)
	if values := got[0].Header.Values("Authorization"); len(values) != 1 || values[0] != want {
		t.Fatalf("%s: the request carried Authorization %q, want exactly %q", what, values, want)
	}
}

func requireRefused(t *testing.T, what string, err error, words ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: no error, want one naming %q", what, words)
	}
	text := strings.ToLower(err.Error() + " " + problemJSON(t, err))
	for _, word := range words {
		if !strings.Contains(text, strings.ToLower(word)) {
			t.Fatalf("%s: the error %q does not name %q", what, err, word)
		}
	}
}

func requireNoSecret(t *testing.T, what string, err error, secret string) {
	t.Helper()
	if err == nil {
		return
	}
	if text := err.Error() + problemJSON(t, err); strings.Contains(text, secret) {
		t.Fatalf("%s: the error or its problem holds the secret %q: %s", what, secret, text)
	}
}

func problemJSON(t *testing.T, err error) string {
	t.Helper()
	body, marshalErr := json.Marshal(envoyops.Problem(err))
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	return string(body)
}

func requireCheck(t *testing.T, what string, check envoyops.ConfigCheck, passed bool, words ...string) {
	t.Helper()
	if check.Passed != passed {
		t.Fatalf("%s: config check passed %t with %q, want %t", what, check.Passed, check.Reasons, passed)
	}
	text := strings.ToLower(strings.Join(check.Reasons, "\n"))
	for _, word := range words {
		if !strings.Contains(text, strings.ToLower(word)) {
			t.Fatalf("%s: config check gave %q, want a reason naming %q", what, check.Reasons, word)
		}
	}
}

type c13Proxy struct {
	url  string
	mu   sync.Mutex
	seen []string
}

func newC13Proxy(t *testing.T) *c13Proxy {
	t.Helper()
	p := &c13Proxy{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.seen = append(p.seen, r.Method+" "+r.RequestURI+" "+r.Header.Get("Authorization"))
		p.mu.Unlock()
		http.Error(w, "the c13 proxy answers nothing", http.StatusBadGateway)
	}))
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

func (p *c13Proxy) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.seen)
}

func (p *c13Proxy) requireNone(t *testing.T, what string) {
	t.Helper()
	if got := p.requests(); len(got) != 0 {
		t.Fatalf("%s: the proxy got %q, want nothing", what, got)
	}
}

func (p *c13Proxy) requireOne(t *testing.T, what, target string) {
	t.Helper()
	if got := p.requests(); len(got) != 1 || !strings.HasPrefix(got[0], "GET "+target) {
		t.Fatalf("%s: the proxy got %q, want one GET %s", what, got, target)
	}
}

const c13OriginFile = `{"envoy":{"enabled":true,"url":"http://localhost:9020","token":"ft"}}`

func (r *c13Rig) originFile(t *testing.T, fileURL string) string {
	t.Helper()
	return r.file(t, `{"envoy":{"enabled":true,"url":"`+fileURL+`","token":"ft"}}`)
}

func TestSettingsAndTheListenerURLFollowCases13C(t *testing.T) {
	for _, row := range []struct {
		id  string
		run func(t *testing.T)
	}{
		{"C113 the proxy comes from the given environment, not the process", func(t *testing.T) {
			p := newC13Proxy(t)
			t.Setenv("http_proxy", p.url)
			t.Setenv("HTTP_PROXY", p.url)
			r := newC13Rig(t).noBroker().set("ENVOY_URL", "http://listener.invalid:1")
			_ = r.list(t)
			p.requireNone(t, "session list")
		}},
		{"C1 a relative ENVOY_CONFIG_FILE", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_CONFIG_FILE", "rel/envoy.json")
			requireRefused(t, "session list", r.list(t), "ENVOY_CONFIG_FILE", "absolute")
			r.requireRequests(t, "session list", 0)
		}},
		{"C2 an empty ENVOY_CONFIG_FILE is no value", func(t *testing.T) {
			r := newC13Rig(t)
			xdg := filepath.Join(r.Env["XDG_CONFIG_HOME"], "legion", "envoy.json")
			writeC13(t, xdg, `{"envoy":{"enabled":true}}`)
			r.set("ENVOY_CONFIG_FILE", "")
			requireViewPath(t, r, xdg)
		}},
		{"C3 OMP_PROFILE default does not choose PI_CODING_AGENT_DIR", func(t *testing.T) {
			r := newC13Rig(t)
			xdg := filepath.Join(r.Env["XDG_CONFIG_HOME"], "legion", "envoy.json")
			writeC13(t, xdg, `{"envoy":{"enabled":true}}`)
			pi := filepath.Join(r.dir, "p")
			writeC13(t, filepath.Join(pi, "envoy.json"), `{"envoy":{"enabled":true}}`)
			r.set("OMP_PROFILE", "default", "PI_CODING_AGENT_DIR", pi)
			requireViewPath(t, r, xdg)
		}},
		{"C4 a relative PI_CODING_AGENT_DIR", func(t *testing.T) {
			r := newC13Rig(t).set("OMP_PROFILE", "work", "PI_CODING_AGENT_DIR", "rel")
			requireRefused(t, "session list", r.list(t), "PI_CODING_AGENT_DIR", "absolute")
			r.requireRequests(t, "session list", 0)
		}},
		{"C5 only CLAUDE_CODE_CHILD_SESSION 1 chooses CLAUDE_CONFIG_DIR", func(t *testing.T) {
			r := newC13Rig(t)
			xdg := filepath.Join(r.Env["XDG_CONFIG_HOME"], "legion", "envoy.json")
			writeC13(t, xdg, `{"envoy":{"enabled":true}}`)
			claude := filepath.Join(r.dir, "c")
			writeC13(t, filepath.Join(claude, "envoy.json"), `{"envoy":{"enabled":true}}`)
			r.set("CLAUDE_CODE_CHILD_SESSION", "true", "CLAUDE_CONFIG_DIR", claude)
			requireViewPath(t, r, xdg)
		}},
		{"C6 a relative XDG_CONFIG_HOME", func(t *testing.T) {
			r := newC13Rig(t).set("XDG_CONFIG_HOME", "rel")
			requireRefused(t, "session list", r.list(t), "XDG_CONFIG_HOME", "absolute")
			r.requireRequests(t, "session list", 0)
		}},
		{"C8 no file and no variable is Envoy off", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", "<unset>")
			requireRefused(t, "session send", r.send(t), "off")
			r.requireRequests(t, "session send", 0)
			if got := r.Broker.Sessions(); len(got) != 0 {
				t.Fatalf("session send traded for %q, want no trade", got)
			}
		}},
		{"C9 no file and ENVOY_URL", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer tok")
		}},
		{"C10 ENVOY_NATS_URL of commas and spaces names no server", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", " , ,")
			requireRefused(t, "session send", r.send(t), "off")
			r.requireRequests(t, "session send", 0)
		}},
		{"C11 ENVOY_NATS_URL turns Envoy on at the default listener", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", "nats://x:4222")
			requireViewURL(t, r, envoysettings.DefaultURL)
		}},
		{"C12 config check of a missing file passes", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, filepath.Join(r.dir, "missing.json")), true)
		}},
		{"C13 config check of a directory", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.dir), false, "could not be read")
		}},
		{"C14 config check of a file it may not read", func(t *testing.T) {
			r := newC13Rig(t)
			path := r.file(t, `{"envoy":{"enabled":true}}`)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			if f, err := os.Open(path); err == nil {
				_ = f.Close()
				t.Skip("UNKNOWN: this process reads a mode 000 file (it runs as root), so the row cannot be built here")
			}
			requireCheck(t, "config check", r.check(t, path), false, "could not be read")
		}},
		{"C15 a dangling link is a missing file", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", "<unset>")
			link := filepath.Join(r.dir, "dangling.json")
			if err := os.Symlink(filepath.Join(r.dir, "nowhere.json"), link); err != nil {
				t.Fatal(err)
			}
			requireCheck(t, "config check", r.check(t, link), true)
			r.set("ENVOY_CONFIG_FILE", link)
			requireRefused(t, "session send", r.send(t), "off")
			r.requireRequests(t, "session send", 0)
		}},
		{"C18 a file of 0 bytes", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.file(t, "")), false, "invalid JSON")
		}},
		{"C19 two JSON values", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			path := r.file(t, `{"envoy":{"enabled":true}} {"envoy":{"enabled":false}}`)
			requireCheck(t, "config check", r.check(t, path), false, "invalid JSON")
			requireRefused(t, "session send", r.send(t), "invalid JSON")
			r.requireRequests(t, "session send", 0)
		}},
		{"C20 T27 E5 a reader ignores an unknown member", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "t")
			r.file(t, `{"envoy":{"enabled":true,"url":"`+r.Listener.URL()+`","zzz":1}}`)
			r.set("ENVOY_URL", "<unset>")
			if err := r.send(t); err != nil && strings.Contains(err.Error(), "zzz") {
				t.Fatalf("session send refused the unknown member: %v", err)
			}
			r.requireAuthorization(t, "session send", "Bearer t")
		}},
		{"C21 T27 config check names the unknown member", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.file(t, `{"envoy":{"enabled":true,"zzz":1}}`)), false, "envoy.zzz")
		}},
		{"C22 nativeNatsUrls is a member of the writer's declaration", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "t")
			path := r.file(t, `{"envoy":{"enabled":true,"nativeNatsUrls":["wss://n"]}}`)
			requireCheck(t, "config check", r.check(t, path), true)
			_ = r.send(t)
			r.requireAuthorization(t, "session send", "Bearer t")
		}},
		{"C23 an unknown top-level member", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "t")
			path := r.file(t, `{"askgate":{"enabled":true},"envoy":{"enabled":true}}`)
			requireCheck(t, "config check", r.check(t, path), true)
			_ = r.send(t)
			r.requireAuthorization(t, "session send", "Bearer t")
		}},
		{"C24 a top-level natsUrls", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.file(t, `{"natsUrls":["nats://x"]}`)), false, "natsUrls", "envoy.natsUrls")
		}},
		{"C25 envoy.enabled that is not a boolean", func(t *testing.T) {
			r := newC13Rig(t)
			path := r.file(t, `{"envoy":{"enabled":"true"}}`)
			requireCheck(t, "config check", r.check(t, path), false, "envoy.enabled", "boolean")
			requireRefused(t, "session send", r.send(t), "envoy.enabled")
			r.requireRequests(t, "session send", 0)
		}},
		{"C26 envoy null", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.file(t, `{"envoy":null}`)), false, "envoy", "object")
		}},
		{"C27 envoy.url that is not http", func(t *testing.T) {
			r := newC13Rig(t)
			requireCheck(t, "config check", r.check(t, r.file(t, `{"envoy":{"url":"ftp://h"}}`)), false, "envoy.url", "http")
		}},
		{"C28 no version member is checked", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "t")
			path := r.file(t, `{"version":99,"envoy":{"enabled":true}}`)
			requireCheck(t, "config check", r.check(t, path), true)
			_ = r.send(t)
			r.requireAuthorization(t, "session send", "Bearer t")
		}},
		{"C29 envoy.enabled false beats every variable", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_NATS_URL", "nats://x", "ENVOY_TOKEN", "tok", "ENVOY_TOKEN_FILE", filepath.Join(t.TempDir(), "absent"))
			r.file(t, `{"envoy":{"enabled":false}}`)
			requireRefused(t, "session send", r.send(t), "off")
			r.requireRequests(t, "session send", 0)
			if got := r.Broker.Sessions(); len(got) != 0 {
				t.Fatalf("session send traded for %q, want no trade", got)
			}
		}},
		{"C30 config view bearer with Envoy off", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			r.file(t, `{"envoy":{"enabled":false}}`)
			view, err := r.view(t, envoyops.ConfigChecks{Bearer: true})
			if err == nil && view.Bearer != "none" {
				t.Fatalf("config view --fields bearer with Envoy off gave %+v, want an error or none", view)
			}
		}},
		{"C31 C32 config view path and config check with Envoy off", func(t *testing.T) {
			r := newC13Rig(t)
			path := r.file(t, `{"envoy":{"enabled":false}}`)
			requireViewPath(t, r, path)
			requireCheck(t, "config check", r.check(t, path), true)
		}},
		{"C34 envoy.url with no enabled and no variable is off", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", "<unset>")
			r.file(t, `{"envoy":{"url":"http://h:1"}}`)
			requireRefused(t, "session send", r.send(t), "off")
			r.requireRequests(t, "session send", 0)
		}},
		{"C35 envoy.url and envoy.token count only when the file turns Envoy on", func(t *testing.T) {
			r := newC13Rig(t).noBroker().set("ENVOY_URL", "<unset>", "ENVOY_NATS_URL", "nats://x")
			r.file(t, `{"envoy":{"url":"http://h:1","token":"ft"}}`)
			view := requireViewURL(t, r, envoysettings.DefaultURL)
			if view.Bearer != "none" {
				t.Fatalf("config view gave bearer %q, want none: the file token does not count", view.Bearer)
			}
		}},
		{"C36 an enabled file with no url", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>")
			r.file(t, `{"envoy":{"enabled":true}}`)
			requireViewURL(t, r, envoysettings.DefaultURL)
		}},
		{"C56 another origin stops before any request", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "http://127.0.0.1:9020")
			marker := filepath.Join(r.dir, "MARKER")
			r.file(t, `{"envoy":{"enabled":true,"url":"http://localhost:9020","token":"!touch `+marker+`; printf ft"}}`)
			requireRefused(t, "session send", r.send(t), "http://127.0.0.1:9020", "http://localhost:9020")
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the envoy.token command ran, want it not run at another origin")
			}
		}},
		{"C57 U1 LOCALHOST is the origin of localhost", func(t *testing.T) {
			r := newC13Rig(t)
			r.originFile(t, r.local("localhost"))
			r.set("ENVOY_URL", r.local("LOCALHOST"))
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer ft")
		}},
		{"C58 HTTP is the scheme http", func(t *testing.T) {
			r := newC13Rig(t)
			r.originFile(t, r.local("localhost"))
			r.set("ENVOY_URL", "HTTP://localhost:"+r.port)
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer ft")
		}},
		{"C59 the default port is the same origin", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "http://localhost:80")
			r.originFile(t, "http://localhost")
			if err := envoyops.CheckBearer(t.Context(), r.Config()); err != nil {
				t.Fatalf("the bearer check at http://localhost:80 for the file's http://localhost: %v, want the file bearer", err)
			}
		}},
		{"C60 https is another origin", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "https://localhost:9020")
			r.file(t, c13OriginFile)
			requireRefused(t, "session send", r.send(t), "https://localhost:9020", "http://localhost:9020")
			r.requireRequests(t, "session send", 0)
		}},
		{"C61 E6 user information is not part of an origin, and a bearer wins over Basic", func(t *testing.T) {
			r := newC13Rig(t)
			r.originFile(t, r.local("localhost"))
			r.set("ENVOY_URL", "http://user:MARKERPW@localhost:"+r.port)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"code":"boom","error":"boom"}`})
			err := r.list(t)
			r.requireAuthorization(t, "session list", "Bearer ft")
			requireNoSecret(t, "session list", err, "MARKERPW")
		}},
		{"C62 another origin with ENVOY_TOKEN", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			r.file(t, c13OriginFile)
			r.set("ENVOY_URL", r.Listener.URL())
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer tok")
		}},
		{"C63 another origin with ENVOY_TOKEN_FILE", func(t *testing.T) {
			r := newC13Rig(t)
			token := filepath.Join(r.dir, "token")
			writeC13(t, token, "filetok\n")
			r.file(t, c13OriginFile)
			r.set("ENVOY_URL", r.Listener.URL(), "ENVOY_TOKEN_FILE", token)
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer filetok")
		}},
		{"C64 another origin with no file token trades once", func(t *testing.T) {
			r := newC13Rig(t)
			r.file(t, `{"envoy":{"enabled":true,"url":"http://localhost:9020"}}`)
			r.set("ENVOY_URL", r.Listener.URL())
			_ = r.list(t)
			requireTraded(t, r)
		}},
		{"C65 a file token with no enabled key is not sent", func(t *testing.T) {
			r := newC13Rig(t)
			r.file(t, `{"envoy":{"url":"http://localhost:9020","token":"ft"}}`)
			r.set("ENVOY_URL", r.Listener.URL())
			_ = r.list(t)
			requireTraded(t, r)
		}},
		{"C66 ENVOY_URL that is not http", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "ftp://h")
			requireRefused(t, "session send", r.send(t), "ENVOY_URL", "http")
			r.requireRequests(t, "session send", 0)
		}},
		{"C67 the path is kept and trailing slashes go", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			r.set("ENVOY_URL", r.Listener.URL()+"/prefix///")
			_ = r.list(t)
			got := r.requireRequests(t, "session list", 1)
			if got[0].Path != "/prefix/v1/sessions" {
				t.Fatalf("session list asked for %s, want /prefix/v1/sessions", got[0].Path)
			}
		}},
		{"C68 E6 another origin with user information names both origins and no password", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "http://u:MARKERPW@other:1")
			r.file(t, c13OriginFile)
			err := r.send(t)
			requireRefused(t, "session send", err, "http://other:1", "http://localhost:9020")
			requireNoSecret(t, "session send", err, "MARKERPW")
		}},
		{"E6 a refused connection to a URL with a password names no password", func(t *testing.T) {
			r := newC13Rig(t).noBroker().set("ENVOY_URL", "http://u:MARKERPW@127.0.0.1:1")
			err := r.list(t)
			if err == nil {
				t.Fatal("session list at a closed port gave no error")
			}
			requireNoSecret(t, "session list", err, "MARKERPW")
		}},
		{"C96 config view bearer", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			r.file(t, `{"envoy":{"enabled":true}}`)
			view, err := r.view(t, envoyops.ConfigChecks{Bearer: true})
			if err != nil || view.Bearer != "bearer" {
				t.Fatalf("config view --fields bearer gave %+v, %v; want bearer", view, err)
			}
			requireNoViewSecret(t, view, "tok")
		}},
		{"C97 config view with no bearer", func(t *testing.T) {
			r := newC13Rig(t).noBroker()
			r.file(t, `{"envoy":{"enabled":true}}`)
			view, err := r.view(t, envoyops.ConfigChecks{Bearer: true})
			if err != nil || view.Bearer != "none" {
				t.Fatalf("config view --fields bearer gave %+v, %v; want none", view, err)
			}
		}},
		{"C102 C103 C104 config check runs no command and reads no variable", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN_FILE", "/nonexistent", "ENVOY_URL", "ftp://x")
			marker := filepath.Join(r.dir, "MARKER")
			path := r.file(t, `{"envoy":{"enabled":true,"token":"!touch `+marker+`"}}`)
			requireCheck(t, "config check", r.check(t, path), true)
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("config check ran the envoy.token command")
			}
		}},
		{"C105 config view shows no credential", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok")
			r.file(t, `{"envoy":{"enabled":true,"token":"filetoken","natsSeed":"theseed"}}`)
			view, err := r.view(t, envoyops.ConfigChecks{})
			if err != nil {
				t.Fatal(err)
			}
			for _, secret := range []string{"tok", "filetoken", "theseed"} {
				requireNoViewSecret(t, view, secret)
			}
		}},
		{"C106 U2 config view prints the URL with the password redacted", func(t *testing.T) {
			r := newC13Rig(t).set("ENVOY_URL", "<unset>")
			r.file(t, `{"envoy":{"enabled":true,"url":"http://u:MARKERPW@h:1"}}`)
			view, err := r.view(t, envoyops.ConfigChecks{})
			if err != nil {
				t.Fatal(err)
			}
			requireNoViewSecret(t, view, "MARKERPW")
			if view.URL == nil || *view.URL != "http://u:xxxxx@h:1" {
				t.Fatalf("config view printed url %v, want http://u:xxxxx@h:1", view.URL)
			}
		}},
		{"C107 amended: lowercase http_proxy leaves a loopback listener direct", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok", "http_proxy", p.url)
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer tok")
			p.requireNone(t, "session list")
		}},
		{"C108 uppercase HTTP_PROXY is not read for http", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok", "HTTP_PROXY", p.url)
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer tok")
			p.requireNone(t, "session list")
		}},
		{"C109 U1 LOCALHOST never reaches a proxy", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).set("ENVOY_TOKEN", "tok", "HTTP_PROXY", p.url, "http_proxy", p.url, "ALL_PROXY", p.url)
			r.set("ENVOY_URL", r.local("LOCALHOST"))
			_ = r.list(t)
			r.requireAuthorization(t, "session list", "Bearer tok")
			p.requireNone(t, "session list")
		}},
		{"C110 NO_PROXY matches in any letter case", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).noBroker().set("http_proxy", p.url, "NO_PROXY", "LISTENER.INVALID")
			r.set("ENVOY_URL", "http://listener.invalid:1")
			_ = r.list(t)
			p.requireNone(t, "session list")
		}},
		{"C111 HTTPS_PROXY does not carry http", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).noBroker().set("HTTPS_PROXY", p.url, "https_proxy", p.url, "HTTP_PROXY", p.url)
			r.set("ENVOY_URL", "http://listener.invalid:1")
			_ = r.list(t)
			p.requireNone(t, "session list")
		}},
		{"C112 ALL_PROXY carries a host that is not loopback", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).noBroker().set("ALL_PROXY", p.url)
			r.set("ENVOY_URL", "http://listener.invalid:1")
			_ = r.list(t)
			p.requireOne(t, "session list", "http://listener.invalid:1/v1/sessions")
		}},
		{"C112 lowercase http_proxy carries a host that is not loopback", func(t *testing.T) {
			p := newC13Proxy(t)
			r := newC13Rig(t).noBroker().set("http_proxy", p.url)
			r.set("ENVOY_URL", "http://listener.invalid:1")
			_ = r.list(t)
			p.requireOne(t, "session list", "http://listener.invalid:1/v1/sessions")
		}},
		{"C114 E6 user information with no bearer is Basic, and no error holds the password", func(t *testing.T) {
			r := newC13Rig(t).noBroker()
			r.set("ENVOY_URL", "http://u:MARKERPW@127.0.0.1:"+r.port)
			r.Listener.Script(http.MethodGet, "/v1/sessions", listenerclienttest.Answer{Status: http.StatusInternalServerError, Body: `{"code":"boom","error":"boom"}`})
			err := r.list(t)
			r.requireAuthorization(t, "session list", "Basic dTpNQVJLRVJQVw==")
			requireNoSecret(t, "session list", err, "MARKERPW")
		}},
		{"C115 https to a listener the caller trusts", func(t *testing.T) {
			var seen []string
			var mu sync.Mutex
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				seen = append(seen, r.Header.Get("Authorization"))
				mu.Unlock()
				_, _ = w.Write([]byte(`[]`))
			}))
			t.Cleanup(server.Close)
			r := newC13Rig(t).set("ENVOY_URL", server.URL, "ENVOY_TOKEN", "tok")
			config := r.Config()
			config.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs}, DialContext: (&net.Dialer{}).DialContext}
			ops, err := envoyops.New(config)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = ops.ListSessions(t.Context(), envoyops.SessionFilter{}, 20)
			mu.Lock()
			defer mu.Unlock()
			if len(seen) != 1 || seen[0] != "Bearer tok" {
				t.Fatalf("the TLS listener saw Authorization %q, want one Bearer tok", seen)
			}
		}},
		{"E5 the reader and config check over the envoy.json fixture set", func(t *testing.T) {
			for _, c := range envoyjsontest.Cases(t) {
				r := newC13Rig(t)
				path := r.file(t, string(c.File))
				var refusing []string
				for _, issue := range c.Issues {
					if !strings.HasSuffix(issue, ": Unrecognized key") {
						refusing = append(refusing, issue)
					}
				}
				s, err := envoysettings.Load(r.Lookup, path)
				var refused *envoysettings.FileError
				switch {
				case len(refusing) > 0 && !errors.As(err, &refused):
					t.Errorf("%s: the reader gave %v, want it to refuse %q", c.Name, err, refusing)
				case len(refusing) == 0 && err != nil:
					t.Errorf("%s: the reader refused the file: %v, want it read, ignoring %q", c.Name, err, c.Issues)
				case len(refusing) == 0 && !slices.Equal(s.NatsURLs, c.NatsURLs) && !(len(s.NatsURLs) == 0 && len(c.NatsURLs) == 0):
					t.Errorf("%s: the reader read natsUrls %q, want %q", c.Name, s.NatsURLs, c.NatsURLs)
				}
				if refused != nil {
					var problems []string
					for _, p := range refused.Problems {
						problems = append(problems, p.String())
					}
					if !slices.Equal(slices.Sorted(slices.Values(problems)), slices.Sorted(slices.Values(c.Issues))) {
						t.Errorf("%s: the reader refused with %q, want %q", c.Name, problems, c.Issues)
					}
				}
				check := r.check(t, path)
				want := []string{}
				for _, issue := range c.Issues {
					want = append(want, strings.TrimPrefix(issue, ": "))
				}
				got, want := slices.Sorted(slices.Values(check.Reasons)), slices.Sorted(slices.Values(want))
				if check.Passed != (len(c.Issues) == 0) || len(c.Issues) > 0 && !slices.Equal(got, want) {
					t.Errorf("%s: config check passed %t with %q, want %q", c.Name, check.Passed, check.Reasons, c.Issues)
				}
			}
		}},
	} {
		t.Run(row.id, row.run)
	}
}

func writeC13(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireViewPath(t *testing.T, r *c13Rig, want string) {
	t.Helper()
	view, err := r.view(t, envoyops.ConfigChecks{})
	if err != nil || view.Path != want {
		t.Fatalf("config view gave path %q, %v; want %q", view.Path, err, want)
	}
}

func requireViewURL(t *testing.T, r *c13Rig, want string) envoyops.ConfigView {
	t.Helper()
	view, err := r.view(t, envoyops.ConfigChecks{})
	if err != nil || view.URL == nil || *view.URL != want {
		t.Fatalf("config view gave url %v, %v; want %q", view.URL, err, want)
	}
	return view
}

func requireNoViewSecret(t *testing.T, view envoyops.ConfigView, secret string) {
	t.Helper()
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), secret) {
		t.Fatalf("config view holds %q: %s", secret, body)
	}
}

func requireTraded(t *testing.T, r *c13Rig) {
	t.Helper()
	if got := r.Broker.Sessions(); len(got) != 1 {
		t.Fatalf("the caller traded %d times (%q), want one trade", len(got), got)
	}
	for _, request := range r.Listener.Requests() {
		if request.Header.Get("Authorization") == "Bearer ft" {
			t.Fatal("the file token went to another origin")
		}
	}
}
