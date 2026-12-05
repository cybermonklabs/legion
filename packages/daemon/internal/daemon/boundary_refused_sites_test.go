package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestAReviewPermissionRefusalTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer server.Close()
	pool := reviewPermissionPool(t)
	workflow := reviewPermissionRuntime(pool, server.URL, quietLogger())
	// Use two authors, so both reads reach GitHub despite the permission cache.
	for _, author := range []string{"alice", "bob"} {
		canWrite, err := workflow.reviewerCanWrite(t.Context(), intake.PullRequestReview{Repo: "acme/widgets", Number: 42, Author: author})
		if canWrite || err != nil {
			t.Fatalf("403: reviewerCanWrite = %v, %v; want false, nil", canWrite, err)
		}
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("GitHub read %d times, want two refusals", got)
	}
	queued := noticesOfKind(t, pool, "LEGION-208", record.BoundaryRefusedNotice)
	if len(queued) != 1 {
		t.Fatalf("architect's boundary_refused notices for LEGION-208 = %d, want 1", len(queued))
	}
	checkBoundaryNotice(t, queued[0], "github", string(fault.GitHubReviewPermission), "403")
}

func TestABrokerEnrollmentRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/launcher-credentials/token":
			fmt.Fprintf(w, `{"credential_id":"cred-1","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/v1/enrollments":
			http.Error(w, `{"code":"DENIED","message":"enrollment refused"}`, http.StatusForbidden)
		default:
			t.Errorf("unexpected broker call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pool := isolatedOutboxPool(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusals := newProjectRefusals("LEGION", quietLogger())
	refusals.open(pool)
	client := &cipher.Client{URL: server.URL, TokenFile: tokenFile, HTTP: server.Client(), Log: quietLogger(), TellRefusal: refusals.tell}
	if _, err := client.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	enroller := brokerEnroller{client: client}
	for range 2 {
		_, err := enroller.Enroll(t.Context(), supervise.PodEnrollment{PodUID: "pod-1", Slot: "planner", Thumbprint: "tp", PodToken: "a.b.c"})
		var refusal *cipher.APIError
		if !errors.As(err, &refusal) || !refusal.Permanent() {
			t.Fatalf("Enroll = %v, want a permanent broker refusal", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "broker", fault.BrokerEnroll, "DENIED")
}

func TestAnIssuePodProvisionMintRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	pool := isolatedOutboxPool(t)

	api := newIssueSandboxAPI()
	url := api.serve(t)
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	opts := issueSandboxOptions(t, firstLaunchStore{}, quietLogger())
	opts.Tokens = newImplementTokens(refusingImplementMint(t, pool), nil)
	rt, err := sandbox.New(ctx, sandboxRESTConfig(url), opts)
	if err != nil {
		t.Fatal(err)
	}
	prompt := filepath.Join(t.TempDir(), "role.md")
	if err := os.WriteFile(prompt, []byte("You are the role.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	spec := runtime.SpawnSpec{
		Claim: mustClaimToken(t, issue, claim.RoleImplementer), Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, BootToken: "boot-implementer", Prompt: runtime.PromptParts{RolePromptPaths: []string{prompt}},
		Repository: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main",
	}
	// The controller acknowledges the failed launch's suspension but creates no pod, so the second
	// launch waits out the first one's Sandbox and reaches its own refused mint.
	api.runSuspensionOnly(t)
	for range 2 {
		_, err := rt.Spawn(ctx, spec)
		var refused *appauth.AnswerError
		if !errors.As(err, &refused) || refused.Answer.Status != http.StatusForbidden {
			t.Fatalf("Spawn = %v, want the refused provisioning mint", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

func TestAHostProvisionMintRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	for _, name := range []string{"issue workspace", "review clone"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			git, err := exec.LookPath("git")
			if err != nil {
				t.Fatal(err)
			}
			run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, map[string]string{"git": git})
			r := &outbox{
				log: quietLogger(), stateDir: t.TempDir(),
				tokens:     struct{ appauth.Tokens }{refusingImplementMint(t, pool)},
				supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime()}},
				provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
					return workspace.Provision(ctx, run, request)
				},
				provisionReview: func(ctx context.Context, request workspace.ReviewRequest) error {
					return workspace.ProvisionReviewClone(ctx, run, request)
				},
			}
			repo := ghrepo.MustParse("acme/widgets")
			var provision func() error
			switch name {
			case "issue workspace":
				provision = func() error { return r.ensureWorkspace(ctx, issue, repo, "main") }
			case "review clone":
				located, err := workspace.Location(r.stateDir, repo, issue)
				if err != nil {
					t.Fatal(err)
				}
				// An empty shared clone forces the review to ask GitHub for the head.
				if err := os.MkdirAll(filepath.Dir(located.Clone), 0o700); err != nil {
					t.Fatal(err)
				}
				if _, err := workspace.RunChecked(ctx, run, []string{"git", "init", "--bare", located.Clone}, nil, r.stateDir); err != nil {
					t.Fatal(err)
				}
				provision = func() error { return r.ensureReviewClone(ctx, issue, repo, "main", strings.Repeat("a", 40)) }
			}
			for range 2 {
				if err := provision(); err == nil || !strings.Contains(err.Error(), "mint the implement App") || !strings.Contains(err.Error(), "installation cannot mint a token") {
					t.Fatalf("%s provision = %v, want the refused provisioning mint", name, err)
				}
			}
			checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
		})
	}
}

func TestSandboxCredentialRefreshRefusalsDoNotTellTheController(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, name := range []string{"provisioning token", "bundle mint", "bundle installation listing"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), isolatedOutboxPool(t)
			var apps *appauth.Manager
			if name == "bundle installation listing" {
				apps = appWithControllerRefusals(t, pool, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) {
					http.Error(w, `{"message":"App cannot list installations"}`, http.StatusForbidden)
				}, nil)
			} else {
				apps = refusingImplementMint(t, pool)
			}
			if name == "provisioning token" {
				tokens := newImplementTokens(apps, nil)
				for range 2 {
					_, err := tokens.Token(ctx, repo)
					var refused *appauth.AnswerError
					if !errors.As(err, &refused) || refused.Answer.Status != http.StatusForbidden {
						t.Fatalf("refresh provisioning token = %v, want the refused mint", err)
					}
				}
			} else {
				newBundles := appauth.GitHubBundles(apps, func(r ghrepo.Repository) bool { return r == repo },
					ghrepo.Renames{}, nil, nil, nil, quietLogger())
				for range 2 {
					// Refresh takes a new memo each tick, including after a refusal.
					_, err := newBundles().Bundle(ctx, claim.RoleImplementer, repo)
					var refused *appauth.AnswerError
					if !errors.As(err, &refused) || refused.Answer.Status != http.StatusForbidden {
						t.Fatalf("refresh bundle = %v, want an App refusal", err)
					}
				}
			}
			if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
				t.Fatalf("refresh wrote %d controller notices, want 0", got)
			}
		})
	}
}

// The supervise row's provision of an issue's workspace (outbox.provisionWorkspace) tells nobody of
// a refused mint, however often it meets one: supervise retries this provision, the row running
// again on its backoff, so the refusal is no stop of a launch for the controller to hear of.
func TestASuperviseWorkspaceProvisionRefusalDoesNotTellTheController(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, map[string]string{"git": git})
	r := &outbox{
		log: quietLogger(), stateDir: t.TempDir(),
		tokens:     struct{ appauth.Tokens }{refusingImplementMint(t, pool)},
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime()}},
		provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Provision(ctx, run, request)
		},
	}
	recorded := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main"}
	for range 2 {
		if err := r.provisionWorkspace(ctx, recorded); err == nil || !strings.Contains(err.Error(), "mint the implement App") || !strings.Contains(err.Error(), "installation cannot mint a token") {
			t.Fatalf("supervise provision = %v, want the refused provisioning mint", err)
		}
	}
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("supervise provision wrote %d controller notices, want 0", got)
	}
}

// A GitHub read the daemon reads again later writes no refusal notice, so the notice's key is
// still unspent when a launch stops on the same refusal. The rate reading's read token, the
// default branch read's token and the launch's provisioning token are all the implement App's
// token exchange: a notice either read wrote would leave the launch's stop nothing to write.
func TestARetriedGitHubReadWritesNoNoticeAndTheLaunchStopWritesOne(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	repo := ghrepo.MustParse("acme/widgets")
	// One Manager refuses, for good, the review App's installation list, the implement App's
	// token exchange on acme, and both Apps' installation read on acme/widgets.
	apps := appWithControllerRefusals(t, pool, func(w http.ResponseWriter, _ *http.Request, app string, _ int) {
		if app == "2" {
			http.Error(w, `{"message":"App cannot list installations"}`, http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
	}, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			http.Error(w, `{"message":"installation cannot mint a token"}`, http.StatusForbidden)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/installation":
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
		default:
			return false
		}
		return true
	})
	noNotice := func(reads string) {
		t.Helper()
		if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
			t.Fatalf("%s wrote %d controller notices, want 0", reads, got)
		}
	}

	var logs testlog.Buffer
	reader := newRateReader(apps, githubrate.NewCounter(), config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: "a key"},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: "a key"},
	}, "LEGION", "", slog.New(slog.NewJSONHandler(&logs, nil)))
	for range 2 {
		reader.pass(ctx)
	}
	lines := rateLines(t, logs.String())
	if len(lines) != 4 {
		t.Fatalf("the rate reading's two passes wrote %d lines, want two each: %+v", len(lines), lines)
	}
	for pass := range 2 {
		if listed := lines[2*pass]; listed.AppID != "2" || !strings.Contains(listed.Error, "installation discovery failed (403)") {
			t.Fatalf("pass %d's first line = %+v, want the review App's refused list", pass+1, listed)
		}
		if read := lines[2*pass+1]; read.InstallationID != "77" || !strings.Contains(read.Error, "installation cannot mint a token") {
			t.Fatalf("pass %d's second line = %+v, want installation 77's refused read token", pass+1, read)
		}
	}
	noNotice("the rate reading's refused list and read token")

	workflow := &workflowRuntime{installs: apps, repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
	for range 2 {
		if _, unread := workflow.readInstallations(ctx, repo); !strings.Contains(unread, "the implement App's installation on acme/widgets could not be read") || !strings.Contains(unread, "(403)") {
			t.Fatalf("readInstallations unread = %q, want the refused installation read", unread)
		}
	}
	noNotice("the refused installation reads")

	branches := newDefaultBranches(apps, nil, "", defaultBranchTTL, time.Now)
	for range 2 {
		_, err := branches.Named(ctx, repo)
		var refused *appauth.AnswerError
		if !errors.As(err, &refused) || refused.Answer.Status != http.StatusForbidden {
			t.Fatalf("default branch read = %v, want the refused mint", err)
		}
	}
	noNotice("the default branch read's refused mint")

	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, map[string]string{"git": git})
	launch := &outbox{
		log: quietLogger(), stateDir: t.TempDir(),
		tokens:     struct{ appauth.Tokens }{apps},
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime()}},
		provision: func(ctx context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Provision(ctx, run, request)
		},
	}
	if err := launch.ensureWorkspace(ctx, "LEGION-208", repo, "main"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("issue workspace provision = %v, want the refused provisioning mint", err)
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

func refusingImplementMint(t *testing.T, pool *store.Pool) *appauth.Manager {
	t.Helper()
	return appWithControllerRefusals(t, pool, func(w http.ResponseWriter, _ *http.Request, app string, _ int) {
		if app != "1" {
			t.Errorf("installation lookup used App %q, want the implement App", app)
		}
		fmt.Fprint(w, `[{"id":77,"account":{"login":"acme"}}]`)
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/77/access_tokens" {
			return false
		}
		http.Error(w, `{"message":"installation cannot mint a token"}`, http.StatusForbidden)
		return true
	})
}

func appWithControllerRefusals(t *testing.T, pool *store.Pool, discover func(http.ResponseWriter, *http.Request, string, int), answer func(http.ResponseWriter, *http.Request) bool) *appauth.Manager {
	t.Helper()
	refusals := newProjectRefusals("LEGION", quietLogger())
	refusals.open(pool)
	apps, github, _ := appStandIn(t, discover, answer)
	return appauth.New(apps, appauth.Options{BaseURL: github.URL, HTTPClient: github.Client(), Log: quietLogger(), TellRefusal: refusals.tell})
}

func TestAProjectListingRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_QUERY", Message: "listing refused"}
	workflow := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"},
		dispatchProject: "LEGION", dispatch: &refusedProjectListing{err: refusal}, log: quietLogger()}
	for range 2 {
		if err := workflow.reconcile(t.Context()); !errors.Is(err, refusal) {
			t.Fatalf("reconcile = %v, want the listing's refusal", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "dispatch", fault.DispatchReach, "INVALID_QUERY")
}

type refusedProjectListing struct {
	outboxDispatch
	err error
}

func (d refusedProjectListing) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, d.err
}

func checkControllerBoundaryRefusal(t *testing.T, pool *store.Pool, boundary string, op fault.Op, code string) {
	t.Helper()
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 1 {
		t.Fatalf("controller's notice rows for LEGION = %d, want 1", got)
	}
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")
	runner := &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: record.NewStore(), notices: publisher,
		log: quietLogger(), now: time.Now}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := publisher.topics(); len(got) != 1 || got[0] != controllerRoleTopic {
		t.Fatalf("notice topics = %v, want only the controller", got)
	}
	checkBoundaryNotice(t, publisher.payloads()[0], boundary, string(op), code)
}
