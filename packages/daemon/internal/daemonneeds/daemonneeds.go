// Package daemonneeds serves what every Legion daemon needs before it starts, for a test or a script that starts a
// real daemon process and is about something else: a NATS server with Envoy's stream, the Envoy role service, a
// Dispatch that lists no issue, the secrets broker, and a GitHub with the two Apps and one repository.
package daemonneeds

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/notify/rolestandin"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
)

// ServiceTokenFile is the name, in the directory of the files, of the NATS service token of each daemon.
const ServiceTokenFile = "nats-service-token"

const (
	lifetime    = 24 * time.Hour
	natsReady   = 30 * time.Second
	tokenPrefix = "daemonneeds-"
)

// Needs is what Start serves, until Stop.
type Needs struct {
	dir   string
	http  *httptest.Server
	git   *httptest.Server
	proxy *httptest.Server
	nats  string
	stops []func()
}

// Options is what the caller serves itself. The zero value leaves everything to Start.
type Options struct {
	// NATS is the URL of the caller's own server, which holds Envoy's stream.
	NATS string
	// Roles decides about the roles in the role service's place. Without it, nobody holds a role.
	Roles rolestandin.Roles
}

// Start serves the needs of the daemon of each of projects, and keeps its files in dir.
func Start(dir string, with Options, projects ...string) (_ *Needs, err error) {
	n := &Needs{dir: dir, nats: with.NATS}
	defer func() {
		if err != nil {
			n.Stop()
		}
	}()
	for name, content := range map[string]string{
		"dispatch-token": "dispatch", "machine-token": "machine", "implement-app": "implement", "review-app": "review",
		ServiceTokenFile: testnkeys.ServiceToken("system:serviceaccount:legion:daemon", time.Now().Add(lifetime)),
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content+"\n"), 0o600); err != nil {
			return nil, err
		}
	}
	if n.nats == "" {
		if err := n.startNATS(); err != nil {
			return nil, err
		}
	}
	if with.Roles == nil {
		with.Roles = nobody{}
	}
	if err := n.serveRoles(with.Roles, projects); err != nil {
		return nil, err
	}
	if err := n.startGitHub(); err != nil {
		return nil, err
	}
	n.http = httptest.NewServer(routes(projects))
	n.stops = append(n.stops, n.http.Close)
	return n, nil
}

func (n *Needs) serveRoles(roles rolestandin.Roles, projects []string) error {
	conn, err := nats.Connect(n.nats, nats.Name("role-service"), nats.MaxReconnects(-1))
	if err != nil {
		return err
	}
	n.stops = append(n.stops, conn.Close)
	for _, project := range projects {
		if _, err := rolestandin.Serve(conn, project, func() rolestandin.Roles { return roles }); err != nil {
			return err
		}
	}
	return nil
}

// Stop ends every service.
func (n *Needs) Stop() {
	for i := len(n.stops) - 1; i >= 0; i-- {
		n.stops[i]()
	}
	n.stops = nil
}

// Keys are the keys of legion.yaml that lead the daemon of project to the services.
func (n *Needs) Keys(project string) string {
	return fmt.Sprintf(`dispatch_url: %[1]s
dispatch_token_broker: true
dispatch_token_file: %[2]s/dispatch-token
nats_urls: [%[3]s]
scoped_nats_intake: true
nats_daemon_service_token_file: %[2]s/%[4]s
projects:
  %[5]s: {}
git_base_url: %[6]s
git_ca_file: %[7]s
github_apps:
  implement:
    app_id: "1"
    token_command: "cat '%[8]s'"
    app_operations_url: %[1]s
    app_operations_token_file: %[2]s/implement-app
  review:
    app_id: "2"
    token_command: "cat '%[9]s'"
    app_operations_url: %[1]s
    app_operations_token_file: %[2]s/review-app
`, n.http.URL, n.dir, n.nats, ServiceTokenFile, project, n.git.URL, n.authority(), n.release("implement"), n.release("review"))
}

// Environment is the machine identity that the daemon trades at the broker and, since a daemon takes no address for
// GitHub's API but api.github.com, a proxy that leads there to the stand-in, as NAME=VALUE entries.
func (n *Needs) Environment() []string {
	return []string{
		"AGENT_SECRETS_URL=" + n.http.URL,
		"AGENT_SECRETS_MACHINE_IDENTITY=kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE=" + filepath.Join(n.dir, "machine-token"),
		"HTTPS_PROXY=" + n.proxy.URL,
		"NO_PROXY=127.0.0.1",
		"SSL_CERT_FILE=" + n.authority(),
	}
}

func (n *Needs) startNATS() error {
	broker, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: server.RANDOM_PORT, NoLog: true, NoSigs: true,
		JetStream: true, StoreDir: filepath.Join(n.dir, "jetstream")})
	if err != nil {
		return fmt.Errorf("start the NATS server: %w", err)
	}
	broker.Start()
	n.stops = append(n.stops, broker.Shutdown)
	if !broker.ReadyForConnections(natsReady) {
		return errors.New("the NATS server took no connection")
	}
	n.nats = broker.ClientURL()
	conn, err := nats.Connect(n.nats)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), natsReady)
	defer cancel()
	_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS",
		Subjects: []string{"notifications.>", "private.*.notifications.>"}})
	return err
}

type nobody struct{}

func (nobody) Publish(context.Context, string, string, any, string) (notify.Published, error) {
	return notify.Published{}, notify.ErrNoHolder
}

func (nobody) RoleHolder(context.Context, string) (notify.Holder, error) { return notify.Holder{}, nil }

func routes(projects []string) http.Handler {
	mux := http.NewServeMux()
	serveBroker(mux)
	serveDispatch(mux, projects)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		slog.Warn("no route of the stand-in", "method", r.Method, "path", r.URL.Path)
		answer(w, http.StatusNotFound, map[string]string{"code": "NO_ROUTE", "error": "no route for " + r.Method + " " + r.URL.Path})
	})
	return mux
}

func serveBroker(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, map[string]any{
			"access_token": tokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(r.PostFormValue("session"))),
			"token_type":   "DPoP", "expires_in": int(lifetime.Seconds()),
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	})
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions", func(w http.ResponseWriter, r *http.Request) {
		var pane map[string]any
		if err := json.NewDecoder(r.Body).Decode(&pane); err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		pane["machine"], pane["expires_at"] = "account:daemonneeds", time.Now().Add(lifetime).UTC()
		answer(w, http.StatusOK, pane)
	})
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions/release", func(w http.ResponseWriter, r *http.Request) {
		var pane struct {
			Session string `json:"session"`
		}
		if err := json.NewDecoder(r.Body).Decode(&pane); err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		answer(w, http.StatusOK, map[string]any{"session": pane.Session, "released": 1})
	})
	mux.HandleFunc("POST /v1/github/app-operations", func(w http.ResponseWriter, r *http.Request) {
		role := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		var asked struct {
			Operation string `json:"operation"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil || appIDs[role] == 0 {
			answer(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": "no such App or body"})
			return
		}
		owner, _, _ := strings.Cut(Repository, "/")
		installation := map[string]any{"id": appIDs[role], "app_id": appIDs[role], "app_slug": slugOf(role), "account": map[string]string{"login": owner}}
		w.Header().Set("Cipher-Upstream", "github")
		switch asked.Operation {
		case "getApp":
			answer(w, http.StatusOK, map[string]any{"id": appIDs[role], "slug": slugOf(role)})
		case "getInstallation", "getRepositoryInstallation":
			answer(w, http.StatusOK, installation)
		case "listInstallations":
			answer(w, http.StatusOK, []any{installation})
		default:
			answer(w, http.StatusOK, []any{})
		}
	})
}

func serveDispatch(mux *http.ServeMux, projects []string) {
	body := func(value any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK, value) }
	}
	done := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	mux.HandleFunc("GET /healthz", body(map[string]bool{"ok": true}))
	mux.HandleFunc("GET /api/v2/me", func(w http.ResponseWriter, r *http.Request) {
		_, token, _ := strings.Cut(r.Header.Get("Authorization"), " "+tokenPrefix)
		session, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil || len(session) == 0 {
			answer(w, http.StatusUnauthorized, map[string]string{"code": "UNAUTHENTICATED", "error": "no token of this broker"})
			return
		}
		caller := map[string]any{"kind": "agent", "person": "operator@example.test", "session": string(session), "service": nil, "scopes": []string{}, "project": nil}
		if project, ok := strings.CutPrefix(string(session), dispatch.DaemonSessionPrefix); ok {
			caller["project"] = project
		}
		answer(w, http.StatusOK, caller)
	})
	mux.HandleFunc("GET /api/v2/projects", func(w http.ResponseWriter, r *http.Request) {
		keys := make([]map[string]string, 0, len(projects))
		for _, project := range projects {
			keys = append(keys, map[string]string{"key": project})
		}
		answer(w, http.StatusOK, dispatchtest.Page(r.URL.Query(), keys))
	})
	mux.HandleFunc("GET /api/v2/projects/{project}/legion/daemon", body(nil))
	mux.HandleFunc("GET /api/v2/projects/{project}/outside-task-grants", body(map[string]any{"grants": []any{}}))
	mux.HandleFunc("PATCH /api/v2/projects/{project}", done)
	mux.HandleFunc("GET /api/internal/repositories/"+Repository, body(map[string]bool{"installed": true}))
	mux.HandleFunc("PUT /api/internal/projects/{project}/controller", func(w http.ResponseWriter, r *http.Request) {
		var published map[string]any
		if err := json.NewDecoder(r.Body).Decode(&published); err != nil {
			answer(w, http.StatusBadRequest, map[string]string{"code": "INVALID_REQUEST", "error": err.Error()})
			return
		}
		published["written_at"] = time.Now().UTC()
		answer(w, http.StatusOK, published)
	})
	mux.HandleFunc("GET /api/v2/issues", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, dispatchtest.Page(r.URL.Query(), []any{}))
	})
	mux.HandleFunc("GET /api/v2/issues/{issue}", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, map[string]any{"key": r.PathValue("issue"), "resolved_repo": Repository, "external_links": []any{}})
	})
	mux.HandleFunc("GET /api/v2/issues/{issue}/events", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, dispatchtest.Page(r.URL.Query(), []any{}))
	})
	mux.HandleFunc("GET /api/v2/issues/{issue}/workflow", func(w http.ResponseWriter, r *http.Request) {
		answer(w, http.StatusOK, map[string]any{"issue": r.PathValue("issue"), "open": false})
	})
	mux.HandleFunc("PATCH /api/v2/issues/{issue}", done)
	mux.HandleFunc("PUT /api/v2/issues/{issue}/role-holder-session-set", done)
}

func answer(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
