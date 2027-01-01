package daemon

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // the daemon sets the process-wide GitHub REST transport.
func TestADaemonBootReadsRateFromAnOrdinaryReply(t *testing.T) {
	github := rateStandInFor(t, map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets"}, {id: "79", owner: "globex", repository: "globex/gizmos"}},
		"2": {{id: "87", owner: "acme", repository: "acme/widgets"}},
	})
	cfg, o, runtime := quotaWorkflowFixture(t, github)
	var logs testlog.Buffer
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logs, nil)))
	testwait.Eventually(t, "the daemon to finish its startup installation listing", func() bool {
		return strings.Contains(logs.String(), rateReadingStarts)
	})
	ctx := githubrate.WithCaller(testwait.Context(t), callerOutbox)
	lease, err := runtime.apps.ReadToken(ctx, appauth.Implement, "globex")
	if err != nil || lease.Installation != "79" {
		t.Fatalf("mint on the running daemon = installation %q, %v, want 79", lease.Installation, err)
	}
	for _, line := range rateLines(t, logs.String()) {
		if line.InstallationID == "79" {
			t.Fatalf("quiet installation already had a reading before the first repository call: %+v", line)
		}
	}
	client := githubrest.Client{Token: lease.Token, API: github.url + "/repos/globex/gizmos"}
	if err := client.Get(ctx, "/pulls/1", nil); err != nil {
		t.Fatal(err)
	}
	for _, line := range rateLines(t, logs.String()) {
		if line.InstallationID == "79" && line.AppID == "1" && line.Owner == "globex" && line.Installations == 2 &&
			line.Project == cfg.Project && line.Error == "" && line.CoreOwn[callerOutbox] == 1 && line.CoreUsed != nil && *line.CoreUsed == 790 {
			return
		}
	}
	t.Fatalf("the running daemon wrote no globex reading from its pull request reply:\n%s", logs.String())
}

//nolint:paralleltest // the daemon sets the process-wide GitHub REST transport.
func TestTokenModeWithoutAppOperationsBootsAsBefore(t *testing.T) {
	rig := newTokenModeBoot(t, false, nil)
	if err := rig.boot(t); err != nil {
		t.Fatalf("token-mode boot without App operations: %v", err)
	}
	testwait.Eventually(t, "the reader reports the keyless App it cannot list", func() bool {
		return strings.Contains(rig.logs.String(), rateReadingKeyless)
	})
	if log := rig.logs.String(); strings.Count(log, rateReadingKeyless) != 1 || strings.Contains(log, rateReadingStarts) {
		t.Errorf("the daemon should report the shared keyless App once and skip reading its replies:\n%s", log)
	}
	if line := bootLine(t, rig.logs.String()); line["review_login"] != "example-implement[bot]" {
		t.Errorf("the token's bot login did not reach the boot line: %v", line)
	}
	if lines := rateLines(t, rig.logs.String()); len(lines) != 0 {
		t.Errorf("token-mode rate lines without App operations = %+v, want none", lines)
	}
	if calls := rig.operations(); len(calls) != 0 {
		t.Errorf("App operations without a configured endpoint = %v, want none", calls)
	}
}

//nolint:paralleltest // the daemon sets the process-wide GitHub REST transport.
func TestTokenModeAppOperationRefusalStopsBoot(t *testing.T) {
	for _, op := range []string{"getApp", "listInstallations"} {
		t.Run(op, func(t *testing.T) {
			rig := newTokenModeBoot(t, true, func(w http.ResponseWriter, operation string, _ int, _ int) bool {
				if operation != op {
					return false
				}
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, `{"code":"APP_OPERATION_NOT_PERMITTED","error":"caller cannot make this App operation"}`)
				return true
			})
			if err := rig.boot(t); err == nil || !strings.Contains(err.Error(), "APP_OPERATION_NOT_PERMITTED") {
				t.Fatalf("boot = %v, want the %s refusal", err, op)
			}
			want := []string{"getApp"}
			if op == "listInstallations" {
				want = append(want, "listInstallations:1")
			}
			if calls := rig.operations(); !slices.Equal(calls, want) {
				t.Errorf("App operation calls = %v, want %v with no retry", calls, want)
			}
		})
	}
}

//nolint:paralleltest // the daemon sets the process-wide GitHub REST transport.
func TestTokenModeTransientAppOperationRetriesAtBoot(t *testing.T) {
	rig := newTokenModeBoot(t, true, func(w http.ResponseWriter, op string, page, attempt int) bool {
		switch {
		case op == "getApp" && attempt == 1:
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"code":"UPSTREAM_UNAVAILABLE","error":"GitHub did not answer"}`)
		case op == "listInstallations" && page == 2 && attempt == 1:
			w.Header().Set("Cipher-Upstream", "github")
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			return false
		}
		return true
	})
	if err := rig.boot(t); err != nil {
		t.Fatalf("token-mode boot after transient App operation errors: %v", err)
	}
	want := []string{"getApp", "getApp", "listInstallations:1", "listInstallations:2", "listInstallations:1", "listInstallations:2", "listInstallations:1", "listInstallations:2"}
	testwait.Eventually(t, "the daemon to finish listing its Cipher App for reply readings", func() bool {
		return strings.Contains(rig.logs.String(), rateReadingStarts)
	})
	if calls := rig.operations(); !slices.Equal(calls, want) {
		t.Fatalf("App operation calls = %v, want %v", calls, want)
	}
	ctx := githubrate.WithCaller(testwait.Context(t), callerOutbox)
	lease, err := rig.runtime.apps.ReadToken(ctx, appauth.Implement, "globex")
	if err != nil || lease.Installation != "79" {
		t.Fatalf("mint with token_command = installation %q, %v, want 79", lease.Installation, err)
	}
	client := githubrest.Client{Token: lease.Token, API: rig.githubURL + "/repos/globex/widgets"}
	if err := client.Get(ctx, "/pulls/1", nil); err != nil {
		t.Fatal(err)
	}
	for _, line := range rateLines(t, rig.logs.String()) {
		if line.AppID == "5341240" && line.Owner == "globex" && line.InstallationID == "79" && line.Installations == 2 &&
			line.Error == "" && line.CoreUsed != nil && *line.CoreUsed == 790 && line.CoreOwn[callerOutbox] == 1 {
			return
		}
	}
	t.Fatalf("the daemon wrote no Cipher installation reading from its pull request reply:\n%s", rig.logs.String())
}

//nolint:paralleltest // the daemon sets the process-wide GitHub REST transport.
func TestTokenModeFailedInstallationListWritesARateError(t *testing.T) {
	rig := newTokenModeBoot(t, true, func(w http.ResponseWriter, op string, page, attempt int) bool {
		if op != "listInstallations" || page != 2 || attempt == 1 {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"code":"GITHUB_ANSWER_INCOMPLETE","error":"GitHub did not answer the whole page"}`)
		return true
	})
	if err := rig.boot(t); err != nil {
		t.Fatalf("token-mode boot before its rate reading's installation list fails: %v", err)
	}
	testwait.Eventually(t, "a rate line for the refused second page", func() bool {
		logged := rig.logs.String()
		return len(rateLines(t, logged)) != 0 || strings.Contains(logged, rateReadingKeyless)
	})
	lines := rateLines(t, rig.logs.String())
	if len(lines) != 1 || lines[0].AppID != "5341240" ||
		!strings.Contains(lines[0].Error, "GITHUB_ANSWER_INCOMPLETE") ||
		lines[0].InstallationID != "" || lines[0].CoreUsed != nil || lines[0].GraphQLUsed != nil {
		t.Errorf("rate lines = %+v, want one error and no partial reading", lines)
	}
}

type tokenModeBoot struct {
	cfg       config.Config
	githubURL string
	logs      testlog.Buffer
	runtime   built
	mu        sync.Mutex
	calls     []string
}

func (r *tokenModeBoot) boot(t *testing.T) error {
	t.Helper()
	return bootsOrExitsOn(t, r.cfg, nil, r.githubURL, 60*time.Second,
		slog.New(slog.NewJSONHandler(&r.logs, nil)), quickAppMints(), func(o *overrides) {
			o.runtime = fakeRuntime(fake.NewRuntime(), &r.runtime).runtime
		})
}

func (r *tokenModeBoot) operations() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls)
}

func newTokenModeBoot(t *testing.T, appOps bool, fail func(http.ResponseWriter, string, int, int) bool) *tokenModeBoot {
	t.Helper()
	rig := &tokenModeBoot{cfg: workflowConfig(t, workflowNATS(t))}
	const account = "fake-daemon-service-account-token"
	const slug = "example-implement"
	start := time.Now()
	rates := &rateGitHub{start: start, graphQLReset: start.Add(time.Hour)}
	rig.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v1/github/app-operations":
			if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+account {
				t.Errorf("App operation did not present the daemon's account token on POST")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			var body struct {
				Operation string `json:"operation"`
				Page      int    `json:"page"`
				PerPage   int    `json:"per_page"`
			}
			decoder := json.NewDecoder(req.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&body); err != nil {
				t.Errorf("invalid App operation payload: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			call := body.Operation
			if body.Page != 0 {
				call += fmt.Sprintf(":%d", body.Page)
			}
			rig.mu.Lock()
			rig.calls = append(rig.calls, call)
			attempt := 0
			for _, seen := range rig.calls {
				if seen == call {
					attempt++
				}
			}
			rig.mu.Unlock()
			if fail != nil && fail(w, body.Operation, body.Page, attempt) {
				return
			}
			w.Header().Set("Cipher-Upstream", "github")
			switch {
			case call == "getApp" && body.PerPage == 0:
				fmt.Fprint(w, `{"id":5341240,"slug":"`+slug+`","owner":{"login":"acme"}}`)
			case call == "listInstallations:1" && body.PerPage == 100:
				w.Header().Set("Link", `<https://api.github.com/app/installations?page=2&per_page=100>; rel="next alternate"`)
				fmt.Fprint(w, `[{"id":77,"app_id":5341240,"app_slug":"`+slug+`","account":{"login":"acme"},"permissions":{"metadata":"read"}}]`)
			case call == "listInstallations:2" && body.PerPage == 100:
				fmt.Fprint(w, `[{"id":79,"app_id":5341240,"app_slug":"`+slug+`","account":{"login":"globex"},"permissions":{"metadata":"read"}}]`)
			default:
				githubtest.Unexpected(t, w, req)
			}
		case "/apps/" + slug:
			fmt.Fprint(w, `{"id":5341240,"slug":"`+slug+`"}`)
		default:
			var installation rateInstallation
			switch req.Header.Get("Authorization") {
			case "token ghs_fake_acme", "Bearer ghs_fake_acme":
				installation = rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"}
			case "token ghs_fake_globex", "Bearer ghs_fake_globex":
				installation = rateInstallation{id: "79", owner: "globex", repository: "globex/widgets"}
			default:
				githubtest.Unexpected(t, w, req)
				return
			}
			if req.URL.Path == "/graphql" {
				fmt.Fprint(w, `{"data":{"viewer":{"login":"example-implement[bot]"}}}`)
				return
			}
			rates.answer(t, w, req, installation, start.Add(time.Hour))
		}
	}})
	expires := start.Add(time.Hour).UTC().Format(time.RFC3339)
	command := fmt.Sprintf(`case "$%s" in
		globex) printf '%%s' '{"installations":{"globex":{"installation_id":79,"token":"ghs_fake_globex","expires_at":%q}}}' ;;
		*) printf '%%s' '{"installations":{"acme":{"installation_id":77,"token":"ghs_fake_acme","expires_at":%q}}}' ;;
	esac`, appauth.TokenCommandOwner, expires, expires)
	app := config.GitHubApp{AppID: "5341240", TokenCommand: command}
	if appOps {
		tokenFile := filepath.Join(t.TempDir(), "account-token")
		if err := os.WriteFile(tokenFile, []byte(account+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		app.AppOperationsURL, app.AppOperationsTokenFile = rig.githubURL, tokenFile
	}
	rig.cfg.GitHubApps = config.GitHubApps{Implement: app, Review: app, OneAppForBothRoles: true}
	return rig
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport).
func TestARefusedWorkflowBootReleasesItsRateTransport(t *testing.T) {
	counter := githubrate.NewCounter()
	githubrest.SetTransport(counter.Transport("", nil))
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	if githubrest.HTTPClient() == http.DefaultClient {
		t.Fatal("the control did not install a nondefault transport")
	}
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: "not a private key"},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: "not a private key"},
	}
	if err := bootsOrExitsOn(t, cfg, nil, "http://github.invalid", 60*time.Second, quietLogger(), quickAppMints()); err == nil {
		t.Fatal("the invalid App key did not refuse workflow boot")
	}
	if githubrest.HTTPClient() != http.DefaultClient {
		t.Error("the refused workflow left its counting transport installed")
	}
}

//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport).
func TestWorkflowStopReleasesOnlyItsOwnedRateTransport(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	for _, owns := range []bool{false, true} {
		githubrest.SetTransport(githubrate.NewCounter().Transport("", nil))
		workflow := &workflowRuntime{ownsTransport: owns}
		if owns {
			workflow.receipts = githubrate.NewReceiptStream(githubrate.ProcessIdentity{
				Program: "daemon", Process: "fixture", Revision: "fixture-revision",
			}, quietLogger(), time.Now)
		}
		workflow.stop()
		if reset := githubrest.HTTPClient() == http.DefaultClient; reset != owns {
			t.Errorf("stop with owned counter %t reset the transport: %t", owns, reset)
		}
	}
}
