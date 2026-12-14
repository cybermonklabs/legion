package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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

// A pod enrollment the broker refuses for good stops nothing: supervise's ensureEnrolled waits for
// the shim's next hello and enrolls again, so the refusal writes no notice however often an
// enrollment meets it.
func TestABrokerEnrollmentRefusalTellsNobody(t *testing.T) {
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
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("the refused enrollments wrote %d controller notices, want 0", got)
	}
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
	for _, row := range []struct{ name, mint string }{
		{"issue workspace", "mint the implement App"},
		{"review objects", "mint the read token for"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			r := hostProvisioner(t, refusingImplementMint(t, pool))
			repo := ghrepo.MustParse("acme/widgets")
			var provision func() error
			switch row.name {
			case "issue workspace":
				provision = func() error { return r.ensureWorkspace(ctx, issue, repo, "main") }
			case "review objects":
				git := r.acts.(ownActs).tools["git"]
				located, err := workspace.Location(r.stateDir, repo, issue)
				if err != nil {
					t.Fatal(err)
				}
				// A shared clone that holds neither commit forces the preparation to fetch them from
				// GitHub, which mints the implement App's read token.
				if err := os.MkdirAll(filepath.Dir(located.Clone), 0o700); err != nil {
					t.Fatal(err)
				}
				run := workspace.NewRunner(procgroup.NoReaper, workspace.CommandTimeout, map[string]string{"git": git})
				if _, err := workspace.RunChecked(ctx, run, []string{"git", "init", "--quiet", located.Clone}, nil, r.stateDir); err != nil {
					t.Fatal(err)
				}
				provision = func() error {
					return r.ensureReviewObjects(ctx, issue, repo, git, strings.Repeat("b", 40), strings.Repeat("a", 40))
				}
			}
			for range 2 {
				if err := provision(); err == nil || !strings.Contains(err.Error(), row.mint) || !strings.Contains(err.Error(), "installation cannot mint a token") {
					t.Fatalf("%s provision = %v, want the refused provisioning mint", row.name, err)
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
					ghrepo.Renames{}, nil, nil, appauth.RoleApps{}, quietLogger())
				for range 2 {
					// Refresh takes a new memo each tick, including after a refusal.
					_, err := newBundles().Bundle(ctx, "", claim.RoleImplementer, repo)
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
	r := hostProvisioner(t, refusingImplementMint(t, pool))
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

	launch := hostProvisioner(t, apps)
	if err := launch.ensureWorkspace(ctx, "LEGION-208", repo, "main"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("issue workspace provision = %v, want the refused provisioning mint", err)
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

// A refused mint of the other App's identity stops nothing: the launch goes on with its own App's
// roles alone (roleIdentities), and a working copy's adoption waits for the next hello
// (adoptIdentity), so neither writes a refusal notice. The notice's key is still unspent when a
// launch stops because the mint of its own identity is refused (workerSpawnSpec), which writes the
// one notice: every App's token exchange is one key, so a notice either path wrote would leave the
// launch's stop nothing to write.
func TestARefusedOtherAppIdentityTellsNobodyAndTheLaunchsOwnStopTellsOnce(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	repo := ghrepo.MustParse("acme/widgets")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	workflow := &workflowRuntime{tokens: refusingEveryMint(t, pool), repositories: newRepositories("LEGION", ghrepo.Renames{}), log: quietLogger()}
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, log: quietLogger(),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		identity: workflow.identityAs}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: claim.RoleImplementer}
	noNotice := func(path string) {
		t.Helper()
		if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
			t.Fatalf("%s wrote %d controller notices, want 0", path, got)
		}
	}

	own := appIdentities[appauth.Implement]
	for range 2 {
		identities, err := s.roleIdentities(ctx, c, repo, appauth.Implement, own)
		if err != nil {
			t.Fatalf("roleIdentities with the review App's mint refused = %v, want no error: the launch goes on", err)
		}
		if want := map[claim.Role]runtime.GitIdentity{claim.RoleImplementer: own, claim.RoleMerger: own}; !maps.Equal(identities, want) {
			t.Fatalf("roleIdentities with the review App's mint refused = %v, want the implement App's roles alone, %v", identities, want)
		}
	}
	noNotice("the launch's refused other App identity")

	adopt := adoptIdentity(workflow.identity, func(context.Context, string) (ghrepo.Repository, string, error) {
		return repo, "main", nil
	})
	if _, err := adopt(ctx, claim.RoleReviewer, "S1-2"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("adoptIdentity = %v, want the refused mint", err)
	}
	noNotice("the adoption's refused identity")

	if _, err := s.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") || !strings.Contains(err.Error(), string(token)) {
		t.Fatalf("SpawnSpec = %v, want the launch's own refused mint, naming the claim %s", err, token)
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

// A launch reads its repository's role file before anything else that mints (repositoryRole), and
// with no copy kept from an earlier read it stops on a refused mint there: that stop tells the
// controller once, however often the launch is tried again.
func TestALaunchStoppedAtItsRoleFileReadTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	repo := ghrepo.MustParse("acme/widgets")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	roles := newRepositoryRoles(refusingImplementMint(t, pool), newRepositories("LEGION", ghrepo.Renames{}), "", nil, "LEGION", nil, quietLogger())
	s := specs{stateDir: t.TempDir(), project: "s1", prompts: composer, appOwners: noAppOwners, log: quietLogger(),
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
		roleFile: roles.read}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Issue: "S1-2", Tree: "S1-1", Role: claim.RoleImplementer}
	for range 2 {
		if _, err := s.SpawnSpec(ctx, c); err == nil || !strings.Contains(err.Error(), "repository role file") || !strings.Contains(err.Error(), "installation cannot mint a token") {
			t.Fatalf("SpawnSpec = %v, want the launch stopped at its role file's refused mint", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

// A review's permission read (reviewerCanWrite, through readPermission) and its body read
// (reviewBody) return a refused review App mint to intake, which delivers the review again, so
// neither writes a refusal notice however often it meets the refusal. The notice's key is still
// unspent when a launch stops on the same refusal (ensureWorkspace): every App's token exchange is
// one key, so a notice either read wrote would leave the launch's stop nothing to write.
func TestAReviewReadsRefusedMintWritesNoNoticeAndTheLaunchStopWritesOne(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), reviewPermissionPool(t)
	apps := refusingEveryMint(t, pool)
	workflow := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"}, tokens: apps,
		log: quietLogger(), reviewAppLogin: "legion-reviewer[bot]", repositories: newRepositories("LEGION", ghrepo.Renames{})}
	// Twice each, as intake delivers a review again after its read fails.
	for range 2 {
		var later *intake.RetryLater
		canWrite, err := workflow.reviewerCanWrite(ctx, intake.PullRequestReview{Repo: "acme/widgets", Number: 42, Author: "alice"})
		if canWrite || err == nil || errors.As(err, &later) || !strings.Contains(err.Error(), "installation cannot mint a token") {
			t.Fatalf("reviewerCanWrite = %v, %v; want false and the refused mint, for intake to deliver again", canWrite, err)
		}
		body, err := workflow.reviewBody(ctx, intake.PullRequestReview{Repo: "acme/widgets", Number: 42, ID: 7, Author: "legion-reviewer[bot]", Body: "capped", BodyTruncated: true})
		if body != "" || err == nil || errors.As(err, &later) || !strings.Contains(err.Error(), "installation cannot mint a token") {
			t.Fatalf("reviewBody = %q, %v; want no body and the refused mint, for intake to deliver again", body, err)
		}
	}
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("the review reads' refused mints wrote %d controller notices, want 0", got)
	}

	if err := hostProvisioner(t, apps).ensureWorkspace(ctx, "LEGION-208", ghrepo.MustParse("acme/widgets"), "main"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("issue workspace provision = %v, want the refused provisioning mint", err)
	}
	checkControllerBoundaryRefusal(t, pool, "github", fault.GitHubExchange, "403")
}

// The second read of a head GitHub found conflicting (conflictConfirm) writes no refusal notice at
// any attempt whose read meets a refused mint: each attempt before the last reads again after the
// runtime's wait, and the last hands the head to the merge-state reads, which mint and read it
// again. The notice's key is still unspent when a launch stops on the same refusal
// (ensureWorkspace): every App's token exchange is one key, so a notice the row wrote would leave
// the launch's stop nothing to write.
func TestAConflictSecondReadsRefusedMintWritesNoNoticeAndTheLaunchStopWritesOne(t *testing.T) {
	t.Parallel()
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return conflictingPull })
	first := time.Now().UTC().Truncate(time.Microsecond)
	rig.firstRead(t, first)
	// The runner's reads are rig.w's method values, so they mint on the Manager set here.
	apps := refusingImplementMint(t, rig.pool)
	rig.w.tokens = apps
	at := first.Add(time.Minute)
	for attempt := 1; attempt <= mergeStateLadderReads; attempt++ {
		if ran := runSecondReads(t, rig.runner, at); ran != 1 {
			t.Fatalf("attempt %d ran %d second reads, want one", attempt, ran)
		}
		at = at.Add(time.Minute)
	}
	if _, attempts, queued := secondReadRow(t, rig.pool); queued || rig.reads.Load() != 0 {
		t.Fatalf("after %d attempts the row is queued %t after %d attempts and GitHub read the pull request %d times; want the row finished and no read past the refused mint",
			mergeStateLadderReads, queued, attempts, rig.reads.Load())
	}
	lines := rig.lines(t, secondReadLine)
	if len(lines) != mergeStateLadderReads {
		t.Fatalf("the row logged %d attempts, want %d", len(lines), mergeStateLadderReads)
	}
	for attempt, line := range lines {
		if !strings.Contains(fmt.Sprint(line["error"]), "installation cannot mint a token") {
			t.Fatalf("attempt %d logged %v, want the refused mint", attempt+1, line)
		}
	}
	if released := rig.lines(t, secondReadReleased); len(released) != 1 || released[0]["unread"] != true {
		t.Fatalf("the workflow logged %v, want one release of the first read, unread", released)
	}
	if got := outboxRowsOfKind(t, rig.pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("the second read's refused mints wrote %d controller notices, want 0", got)
	}

	if err := hostProvisioner(t, apps).ensureWorkspace(t.Context(), "LEGION-208", ghrepo.MustParse("acme/widgets"), "main"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("issue workspace provision = %v, want the refused provisioning mint", err)
	}
	checkControllerBoundaryRefusal(t, rig.pool, "github", fault.GitHubExchange, "403")
}

// The read of a task's pull request that a handoff queues (readHandedOff) writes no refusal notice
// when its mint is refused, however often: the task's next handoff, and the daemon's next start,
// read it again. The notice's key is still unspent when a launch stops on the same refusal
// (ensureWorkspace): every App's token exchange is one key, so a notice the read wrote would leave
// the launch's stop nothing to write.
func TestAHandedOffReadsRefusedMintWritesNoNoticeAndTheLaunchStopWritesOne(t *testing.T) {
	t.Parallel()
	const readFailed = "read the pull request of an issue whose agent handed off"
	rig := newReadRig(t, captureInTesting, func(int32) pullAnswer { return cleanPull })
	apps := refusingImplementMint(t, rig.pool)
	rig.w.tokens = apps
	rig.w.handedOff = newWakeSetBy(compareTaskReads)
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		rig.w.readHandedOff(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	// One handoff at a time: a second handoff queued while the first still waits is one read.
	for handoff := 1; handoff <= 2; handoff++ {
		rig.w.handoffCompleted("CAPTURE-1", "")
		testwait.Eventually(t, fmt.Sprintf("handoff %d's read to fail", handoff), func() bool {
			return len(rig.lines(t, readFailed)) == handoff
		})
	}
	for handoff, line := range rig.lines(t, readFailed) {
		if !strings.Contains(fmt.Sprint(line["error"]), "installation cannot mint a token") {
			t.Fatalf("handoff %d's read logged %v, want the refused mint", handoff+1, line)
		}
	}
	if got := rig.reads.Load(); got != 0 {
		t.Fatalf("GitHub read the pull request %d times, want none past the refused mint", got)
	}
	if got := outboxRowsOfKind(t, rig.pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("the handed-off reads' refused mints wrote %d controller notices, want 0", got)
	}

	if err := hostProvisioner(t, apps).ensureWorkspace(t.Context(), "LEGION-208", ghrepo.MustParse("acme/widgets"), "main"); err == nil || !strings.Contains(err.Error(), "installation cannot mint a token") {
		t.Fatalf("issue workspace provision = %v, want the refused provisioning mint", err)
	}
	checkControllerBoundaryRefusal(t, rig.pool, "github", fault.GitHubExchange, "403")
}

// The per-issue read of a task whose record holds no open pull request (readIssuePullRequest)
// writes no refusal notice when GitHub refuses the list of that task's branch's open pull requests
// for good: both its callers log the failure and go on, and the issue's next read, at the next
// handoff or the next start, lists the branch again. No stop writes this notice's key.
func TestARefusedListOfABranchsOpenPullRequestsWritesNoNotice(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	var listed atomic.Int32
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/widgets/pulls" {
			githubtest.Unexpected(t, w, r)
			return
		}
		listed.Add(1)
		// No rate-limit header: GitHub's refusal for good, not its limit.
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}})
	w := readRuntime(pool, api, quietLogger())
	for range 2 {
		if _, err := w.readIssuePullRequest(t.Context(), "CAPTURE-1", ""); err == nil || !strings.Contains(err.Error(), "list the open pull requests of acme/widgets on legion/CAPTURE-1") {
			t.Fatalf("readIssuePullRequest = %v, want the refused list of the branch's open pull requests", err)
		}
	}
	if got := listed.Load(); got != 2 {
		t.Fatalf("GitHub listed the branch's open pull requests %d times, want two refusals", got)
	}
	if got := len(noticesOfKind(t, pool, "CAPTURE-1", record.BoundaryRefusedNotice)); got != 0 {
		t.Fatalf("two refused lists wrote %d boundary_refused notices, want 0", got)
	}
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

// refusingEveryMint is a Manager on which both Apps find installation 77 on acme, whose token
// exchange GitHub refuses for good: one notice key (project, github, exchange_app_token, 403)
// for every mint of either App.
func refusingEveryMint(t *testing.T, pool *store.Pool) *appauth.Manager {
	t.Helper()
	return appWithControllerRefusals(t, pool, func(w http.ResponseWriter, _ *http.Request, _ string, _ int) {
		installed(w)
	}, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/77/access_tokens" {
			return false
		}
		http.Error(w, `{"message":"installation cannot mint a token"}`, http.StatusForbidden)
		return true
	})
}

// hostProvisioner is an outbox that provisions an issue's workspace on the daemon's host with git,
// minting on tokens: the provision both a launch's ensureWorkspace and supervise's
// provisionWorkspace run.
func hostProvisioner(t *testing.T, tokens appauth.Tokens) *outbox {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	return &outbox{
		log: quietLogger(), stateDir: t.TempDir(),
		tokens:     struct{ appauth.Tokens }{tokens},
		supervisor: &supervisor{deps: supervise.Deps{Runtime: fake.NewRuntime()}},
		acts:       ownActs{tools: map[string]string{"git": git}},
	}
}

func appWithControllerRefusals(t *testing.T, pool *store.Pool, discover func(http.ResponseWriter, *http.Request, string, int), answer func(http.ResponseWriter, *http.Request) bool) *appauth.Manager {
	t.Helper()
	refusals := newProjectRefusals("LEGION", quietLogger())
	refusals.open(pool)
	apps, github, _ := appStandIn(t, discover, answer)
	return appauth.New(apps, appauth.Options{BaseURL: github.URL, HTTPClient: github.Client(), Log: quietLogger(), TellRefusal: refusals.tell})
}

// The project's listing (listProjectIssues) tells nobody when Dispatch refuses it for good: a
// controller tick's read of what it waits on (readWaited) logs the failure and goes on, and every
// tick lists again, and so do a repository's recovery and the follow of Dispatch's resolution. The
// notice's key (project, dispatch, reach_dispatch, code) is still unspent when the boot's
// reconcile stops on the same refusal, which writes the one notice, however often it stops.
func TestARefusedProjectListingOnATickTellsNobodyAndTheBootsStopTellsOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_QUERY", Message: "listing refused"}
	workflow := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"},
		dispatchProject: "LEGION", dispatch: &refusedProjectListing{err: refusal}, log: quietLogger()}
	// More keys than blockers.ReadFanout, so the tick reads them from the project's listing alone.
	keys := make([]string, blockers.ReadFanout+1)
	for i := range keys {
		keys[i] = fmt.Sprintf("LEGION-%d", i+1)
	}
	for range 2 {
		if observed := workflow.readWaited(t.Context(), keys, nil, nil); len(observed) != 0 {
			t.Fatalf("readWaited over a refused listing = %v, want nothing read", observed)
		}
	}
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 0 {
		t.Fatalf("the ticks' refused listings wrote %d controller notices, want 0", got)
	}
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
