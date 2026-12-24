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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A daemon that mints through its own token manager, as every production daemon does, reads that
// manager's GitHub at the same root as its workflow's reads, and logs a rate reading of each
// installation of each App once its workflow runs: here the implement App lists acme and globex,
// and the review App acme. The reading's own calls go through the process's REST client and count
// as rate_reading. Each App's first mint reads its bot user with the token it minted, a call the
// token manager makes with its own client, and that call counts too, under the caller kind of the
// mint that made it: the reading's own mint, or another loop's when that loop minted first.
// The daemon holds one record on acme; no project record names globex. prepareAtStart may read
// acme's default branch in the same window under its own caller kind. The reading's own count is
// at least its listing and workflows read, and on acme at most the bot-user read beside them,
// whichever loop minted first.
//
//nolint:paralleltest // it sets the REST client transport of the whole process (githubrest.SetTransport, in the boot's countingTokens). The boot puts the process's REST client on its counter's transport; the next test of the binary starts from the default.
func TestADaemonBootLogsARateReadingOfEachInstallationWithItsOwnCalls(t *testing.T) {
	t.Cleanup(func() { githubrest.SetTransport(nil) })
	// Each core counter resets an hour ahead: a boot on a loaded machine that outlasted a nearer
	// reset would find the counts of its own calls gone with it, as GitHub's counter is.
	github := rateStandInFor(t, map[string][]rateInstallation{
		"1": {{id: "77", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}, {id: "79", owner: "globex", repository: "globex/gizmos", coreAhead: time.Hour}},
		"2": {{id: "87", owner: "acme", repository: "acme/widgets", coreAhead: time.Hour}},
	})
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.GitHubApps = config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: github.key},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: github.key},
	}
	// Only acme has a live record. Globex must still be read on the first pass.
	held := func(n, repo string) record.Issue {
		issue := runningRoot(cfg.Project+"-"+n, phase.Held)
		issue.Repo, issue.GitHubRepo = repo, repo
		issue.Hold = &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}
		return issue
	}
	putPreviousRun(t, cfg, previousRun{issues: []record.Issue{held("1", "acme/widgets")}})
	var logs testlog.Buffer
	if err := bootsOrExitsOn(t, cfg, nil, github.url, 60*time.Second, slog.New(slog.NewJSONHandler(&logs, nil)), quickAppMints()); err != nil {
		t.Fatalf("boot = %v, want the daemon serving with a token manager of its own", err)
	}

	var lines []rateLine
	testwait.Eventually(t, "a rate reading line for each of the three installations", func() bool {
		lines = rateLines(t, logs.String())
		return len(lines) >= 3
	})
	want := map[string]struct {
		app, owner    string
		installations int
	}{"77": {"1", "acme", 2}, "79": {"1", "globex", 2}, "87": {"2", "acme", 1}}
	for _, line := range lines[:3] {
		installation, listed := want[line.InstallationID]
		if !listed || line.AppID != installation.app || line.Owner != installation.owner || line.Installations != installation.installations ||
			line.Project != cfg.Project || line.Error != "" {
			t.Errorf("the first pass wrote %+v, want one line for each of installations 77 and 79 of App 1 and 87 of App 2, read, of project %s", line, cfg.Project)
			continue
		}
		delete(want, line.InstallationID)
		maxReading := map[string]int{"77": 3, "79": 2, "87": 3}[line.InstallationID]
		if reading := line.CoreOwn["rate_reading"]; reading < 2 || reading > maxReading {
			t.Errorf("installation %s's core_own = %v, want rate_reading between 2 and %d: the reading's listing and workflows read, and on acme its App's bot-user read when the reading minted first", line.InstallationID, line.CoreOwn, maxReading)
		}
	}
	if len(want) != 0 {
		t.Errorf("the first pass wrote no line for installations %v:\n%s", want, logs.String())
	}
}

func TestTokenModeWithoutAppOperationsBootsAsBefore(t *testing.T) {
	// Not parallel: the daemon sets the process-wide GitHub REST transport.
	rig := newTokenModeBoot(t, false, nil)
	if err := rig.boot(t); err != nil {
		t.Fatalf("token-mode boot without App operations: %v", err)
	}
	testwait.Eventually(t, "the reader reports the keyless App it cannot list", func() bool {
		return strings.Contains(rig.logs.String(), rateReadingKeyless)
	})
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

func TestTokenModeAppOperationRefusalStopsBoot(t *testing.T) {
	// Not parallel: the daemon sets the process-wide GitHub REST transport.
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

func TestTokenModeTransientAppOperationRetriesAtBoot(t *testing.T) {
	// Not parallel: the daemon sets the process-wide GitHub REST transport.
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
	want := []string{"getApp", "getApp", "listInstallations:1", "listInstallations:2", "listInstallations:1", "listInstallations:2"}
	if calls := rig.operations(); !slices.Equal(calls[:min(len(calls), len(want))], want) {
		t.Fatalf("App operation calls = %v, want boot calls %v before the rate pass", calls, want)
	}
	testwait.Eventually(t, "a rate line for each of the two installations", func() bool {
		return len(rateLines(t, rig.logs.String())) >= 2
	})
	lines := rateLines(t, rig.logs.String())
	for i, owner := range []string{"acme", "globex"} {
		line := lines[i]
		if line.AppID != "5341240" || line.Owner != owner || line.Installations != 2 ||
			line.Error != "" || line.CoreUsed == nil || line.GraphQLUsed == nil {
			t.Errorf("rate line %d = %+v, want both counters for %s", i, line, owner)
		}
	}
}

func TestTokenModeFailedInstallationListWritesARateError(t *testing.T) {
	// Not parallel: the daemon sets the process-wide GitHub REST transport.
	rig := newTokenModeBoot(t, true, func(w http.ResponseWriter, op string, page, attempt int) bool {
		if op != "listInstallations" || page != 2 || attempt == 1 {
			return false
		}
		w.WriteHeader(http.StatusBadGateway)
		fmt.Fprint(w, `{"code":"GITHUB_ANSWER_INCOMPLETE","error":"GitHub did not answer the whole page"}`)
		return true
	})
	if err := rig.boot(t); err != nil {
		t.Fatalf("token-mode boot before the rate pass fails: %v", err)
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
	mu        sync.Mutex
	calls     []string
}

func (r *tokenModeBoot) boot(t *testing.T) error {
	t.Helper()
	return bootsOrExitsOn(t, r.cfg, nil, r.githubURL, 60*time.Second,
		slog.New(slog.NewJSONHandler(&r.logs, nil)), quickAppMints())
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
	rates := &rateGitHub{start: start, graphQLReset: start.Add(time.Hour), calls: map[string]int{}}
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
			switch req.Header.Get("Authorization") {
			case "token ghs_fake_acme", "Bearer ghs_fake_acme":
				rates.answer(t, w, req, rateInstallation{id: "77", owner: "acme", repository: "acme/widgets"})
			case "token ghs_fake_globex", "Bearer ghs_fake_globex":
				rates.answer(t, w, req, rateInstallation{id: "79", owner: "globex", repository: "globex/widgets"})
			default:
				githubtest.Unexpected(t, w, req)
			}
		}
	}})
	expires := start.Add(time.Hour).UTC().Format(time.RFC3339)
	// The all-owner release omits globex; discovery must come from Cipher, not this release.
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

// A workflow that fails after taking the process's transport releases it, so a later boot or
// another test never inherits the failed workflow's counter. The initial nondefault transport is
// the control: a refusal before workflow construction cannot satisfy this check accidentally.
//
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

// A normal workflow stop releases only the transport it owns. A supplied token source owns no
// counter, so stopping that workflow cannot reset a transport installed by another caller.
//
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
