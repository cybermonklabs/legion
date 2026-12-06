package daemon

//ci:reads packages/contracts/fixtures/dispatch-privacy/*.json TestTheDaemonStartsWorkOnlyOnAnAdmittedRepository serves answers captured from Dispatch's real router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The repositories and ids decision 25's captured privacy answers name (private.json,
// closing-with-joins.json): one admitted repository, a name admitted twice after a reuse, and two
// repositories only an open join names.
const (
	admittedFixture   = "example/privacy-fixture"
	admittedFixtureID = 2375513209798212
	reusedFixture     = "example/reused-fixture"
	pendingFixture    = "example/pending-fixture"
	readyFixture      = "example/ready-fixture"
)

// admissionFakes are the services a start's reads reach: a fake Dispatch of project PRIV, whose
// privacy answer is one captured file of packages/contracts/fixtures/dispatch-privacy and whose
// every issue row resolves to the repository a test names, and a fake GitHub on the daemon's
// internal/githubtest, which answers a repository's read with the id a test names. The record's
// repository is the test's too. Every read goes through the daemon's own reads
// (admissionReads): its Dispatch client, the implement App's token and its GitHub client.
type admissionFakes struct {
	t      *testing.T
	github string

	mu          sync.Mutex
	answer      privacyCapturedAnswer
	resolved    string
	issueDown   bool
	issueReads  int
	record      string
	ids         map[string]int64
	githubDown  bool
	githubReads []string
}

func newAdmissionFakes(t *testing.T, fixture string) *admissionFakes {
	t.Helper()
	f := &admissionFakes{t: t, answer: privacyFixture(t, fixture), ids: map[string]int64{}}
	f.github = githubtest.Server(t, githubtest.Spec{Token: "outbox-token", Handle: f.serveGitHub})
	return f
}

// ServeHTTP is the fake Dispatch, which takes the daemon's own bearer alone.
func (f *admissionFakes) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if req.Header.Get("Authorization") != "Bearer own-daemon" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/PRIV/privacy":
		f.answer.serve(w)
	case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/api/v2/issues/") && req.URL.Query().Get("exclude") == "artifacts":
		f.issueReads++
		if f.issueDown {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "DATABASE_UNAVAILABLE", "error": "database unavailable"})
			return
		}
		row := map[string]any{"key": strings.TrimPrefix(req.URL.Path, "/api/v2/issues/"), "project": "PRIV", "title": "admission work",
			"status": "in_progress", "labels": []string{}, "last_seq": 1, "resolved_repo": nil}
		if f.resolved != "" {
			row["resolved_repo"] = f.resolved
		}
		_ = json.NewEncoder(w).Encode(row)
	default:
		f.t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *admissionFakes) serveGitHub(w http.ResponseWriter, req *http.Request) {
	f.mu.Lock()
	f.githubReads = append(f.githubReads, req.URL.Path)
	name := strings.TrimPrefix(req.URL.Path, "/repos/")
	id, known := f.ids[strings.ToLower(name)]
	down := f.githubDown
	f.mu.Unlock()
	switch {
	case req.Method != http.MethodGet || !known:
		githubtest.Unexpected(f.t, w, req)
	case down:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"message":"Service Unavailable"}`))
	default:
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": name, "name": name[strings.Index(name, "/")+1:]})
	}
}

// works makes Dispatch resolve every issue to resolved, the record hold recorded and GitHub answer
// id for resolved (none where id is 0).
func (f *admissionFakes) works(resolved, recorded string, id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resolved, f.record = resolved, recorded
	if id != 0 {
		f.ids[strings.ToLower(resolved)] = id
	}
}

func (f *admissionFakes) set(change func(*admissionFakes)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

// reads is how many issue rows Dispatch served and which repositories GitHub was asked for.
func (f *admissionFakes) reads() (int, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.issueReads, slices.Clone(f.githubReads)
}

func (f *admissionFakes) repositoryReads(client *dispatch.HTTPClient) privacy.RepositoryReads {
	return admissionReads(client, outboxTokens{}, f.github, nil, func(context.Context, string) (ghrepo.Repository, string, error) {
		f.mu.Lock()
		recorded := f.record
		f.mu.Unlock()
		repo, err := ghrepo.Parse("the record's repository", recorded)
		return repo, "main", err
	}, quietLogger())
}

// newAdmissionGate is the daemon's gate of project PRIV over f alone, read once, which places
// private work: the gate the supervisor's launch and task holds and the outbox ask.
func newAdmissionGate(t *testing.T, f *admissionFakes) *privacy.Gate {
	t.Helper()
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, dispatch.BearerTransport("own-daemon", server.Client().Transport))
	gate := privacy.New("PRIV", client, privacy.Options{})
	gate.SetPrivatePlacement(true)
	if read := gate.Refresh(t.Context()); read.Err != nil {
		t.Fatal(read.Err)
	}
	gate.SetRepositoryReads(f.repositoryReads(client))
	return gate
}

// newAdmissionRig is the placement rig, its real Sandbox runtimes, router and launchers, over the
// gate of project PRIV that reads f.
func newAdmissionRig(t *testing.T, f *admissionFakes) *transitionRig {
	t.Helper()
	r := newPlacementRig(t, "PRIV", f)
	r.gate.SetRepositoryReads(f.repositoryReads(r.client))
	return r
}

// spec is the rig's spec of role at generation working the record's repository, as every launch's
// spec does (launchSpecs): the pod is built from it, and its credential directory is its owner's.
func (f *admissionFakes) spec(r *transitionRig, role claim.Role, generation uint64) runtime.SpawnSpec {
	spec := r.spec(role, generation)
	if role != claim.RoleController {
		f.mu.Lock()
		spec.Repository = ghrepo.MustParse(f.record)
		f.mu.Unlock()
	}
	return spec
}

// launch starts role at generation through the router and fails t unless it runs.
func (f *admissionFakes) launch(r *transitionRig, role claim.Role, generation uint64) runtime.Locator {
	r.t.Helper()
	loc, err := r.router.Spawn(r.ctx, f.spec(r, role, generation))
	if err != nil {
		r.t.Fatalf("launch %s: %v\nprivate launcher: %s", role, err, r.privatePods.log())
	}
	return loc
}

// launchClaim is the claim the supervisor holds for spec, as its launch gate reads it.
func launchClaim(spec runtime.SpawnSpec) supervise.Claim {
	return supervise.Claim{Token: spec.Claim, Project: spec.Project, Tree: spec.Tree, Issue: spec.Issue, Role: spec.Role, State: supervise.StateLaunching}
}

// privateClaim is spec's claim with a process in the private placement, as a delivery reads it.
func privateClaim(spec runtime.SpawnSpec) supervise.Claim {
	c := launchClaim(spec)
	c.State = supervise.StateReady
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Sandbox: &runtime.SandboxLocator{Namespace: transitionPrivateNamespace}}
	return c
}

// admissionHeldStart fails t unless err is the hold reason names, and the API server made nothing.
func admissionHeldStart(t *testing.T, r *transitionRig, what string, err error, reason privacy.Reason) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), string(reason)) {
		t.Fatalf("%s = %v, want the hold %s", what, err, reason)
	}
	r.api.mu.Lock()
	defer r.api.mu.Unlock()
	if len(r.api.created) != 0 {
		t.Fatalf("%s created %v, want nothing", what, r.api.created)
	}
}

// TestTheDaemonStartsWorkOnlyOnAnAdmittedRepository holds R3 at each act that starts work for an
// issue's claim while its project is closing or private (decision 26): the supervisor's launch gate
// and the router's create of a pod (Spawn), the launcher start of a role in a pod that already
// runs, the outbox's publish to the issue's role topic and the delivery of a pending task. Dispatch
// serves a6's private.json, a17's closing-with-joins.json and issue rows, and GitHub the id of each
// repository's name, both through the daemon's own reads. Each start reads the issue, the admitted
// set and GitHub's id afresh, and holds while any of them cannot be read, the issue resolves to a
// repository no admitted entry names, the record names another repository, or GitHub's id for the
// name is another than every admitted entry's.
func TestTheDaemonStartsWorkOnlyOnAnAdmittedRepository(t *testing.T) {
	t.Parallel()
	t.Run("admittedRepositoryRuns", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != "" {
			t.Fatalf("the supervisor's launch gate held an admitted repository's start: %q", held)
		}
		if loc := f.launch(r, claim.RoleReviewer, 1); loc.Sandbox.Namespace != transitionPrivateNamespace {
			t.Fatalf("an admitted repository's start ran in %s, want the private placement", loc.Sandbox.Namespace)
		}
		r.sessionPointer(claim.RoleReviewer, 1)
		// The gate, the router's create and the launcher's start each read afresh.
		if issues, github := f.reads(); issues != 3 || len(github) != 3 {
			t.Fatalf("an admitted start read %d issue rows and GitHub %v, want each of its three starts to read both", issues, github)
		}
	})
	t.Run("unadmittedRepositoryHeld", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		// An open join's repository is no admitted entry, pending or ready.
		f.works(pendingFixture, pendingFixture, 0)
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryNotAdmitted) {
			t.Fatalf("the supervisor's launch gate = %q, want %s", held, privacy.RepositoryNotAdmitted)
		}
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create of a pod for an unadmitted repository", err, privacy.RepositoryNotAdmitted)
		issues, github := f.reads()
		if len(github) != 0 {
			t.Fatalf("GitHub was asked %v for a repository no admitted entry names", github)
		}
		// The controller's claim names no issue: the repository rule reads nothing for it.
		controller := launchClaim(r.spec(claim.RoleController, 1))
		if held := privacyLaunchHold(r.gate)(r.ctx, controller); held != "" {
			t.Fatalf("the controller's launch was held: %q", held)
		}
		if after, _ := f.reads(); after != issues {
			t.Fatalf("the controller's launch read %d issue rows", after-issues)
		}
		// During the closing a17's answer lists both joins, and neither is an admission.
		joins := newAdmissionFakes(t, "closing-with-joins")
		gate := newAdmissionGate(t, joins)
		for _, repository := range []string{pendingFixture, readyFixture} {
			joins.works(repository, repository, 0)
			if held := gate.AdmitsRepository(t.Context(), spec.Issue); held != privacy.RepositoryNotAdmitted {
				t.Fatalf("the closing's join of %s = %q, want %s", repository, held, privacy.RepositoryNotAdmitted)
			}
		}
	})
	t.Run("staleRecordReadFreshBeforeAStart", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != "" {
			t.Fatalf("the admitted start was held: %q", held)
		}
		// Dispatch now resolves the issue to a repository its project has not admitted, while the
		// record still names the admitted one: the start reads Dispatch, not the record.
		f.set(func(f *admissionFakes) { f.resolved = pendingFixture })
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryNotAdmitted) {
			t.Fatalf("the supervisor's launch gate after Dispatch moved the issue = %q, want %s", held, privacy.RepositoryNotAdmitted)
		}
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create after Dispatch moved the issue", err, privacy.RepositoryNotAdmitted)
		if issues, _ := f.reads(); issues != 3 {
			t.Fatalf("three starts read %d issue rows, want one each", issues)
		}
	})
	t.Run("unreadableAdmittedSetHolds", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		// The gate's own read stays fresh; the start's own read of the admitted set fails.
		if read := r.gate.Refresh(r.ctx); read.Err != nil {
			t.Fatal(read.Err)
		}
		f.set(func(f *admissionFakes) { f.answer = privacyFixture(t, "unavailable") })
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create while the admitted set cannot be read", err, privacy.RepositoryUnread)
		if held := privacyTaskHold(r.gate, r.cfg)(r.ctx, privateClaim(spec)); held != string(privacy.RepositoryUnread) {
			t.Fatalf("the task hold while the admitted set cannot be read = %q, want %s", held, privacy.RepositoryUnread)
		}
		// The admitted set reads again, and the issue's own read fails.
		f.set(func(f *admissionFakes) { f.answer, f.issueDown = privacyFixture(t, "private"), true })
		if read := r.gate.Refresh(r.ctx); read.Err != nil {
			t.Fatal(read.Err)
		}
		_, err = r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create while the issue cannot be read", err, privacy.RepositoryUnread)
	})
	t.Run("launcherHoldsToo", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		r := newAdmissionRig(t, f)
		reviewer := f.launch(r, claim.RoleReviewer, 1)
		r.sessionPointer(claim.RoleReviewer, 1)
		// Dispatch moves the issue off the admitted repository the pod works. A start of another
		// role in the pod that already runs makes no pod, so the router's create is not on its
		// way: the launcher start holds it and sends no LauncherStart, so its child never runs.
		f.set(func(f *admissionFakes) { f.resolved = pendingFixture })
		held := f.spec(r, claim.RoleTester, 1)
		_, err := r.private.Spawn(r.ctx, held)
		if err == nil || !strings.Contains(err.Error(), string(privacy.RepositoryNotAdmitted)) {
			t.Fatalf("a start into the running pod = %v, want the launcher's hold %s", err, privacy.RepositoryNotAdmitted)
		}
		if _, err := os.Stat(held.Env["PLACEMENT_TEST_ENV_FILE"]); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the held start's child ran: %v", err)
		}
		// Once Dispatch resolves the issue to its admitted repository again, the next start goes.
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		loc, err := r.private.Spawn(r.ctx, f.spec(r, claim.RoleTester, 2))
		if err != nil {
			t.Fatalf("the start once admitted: %v\nprivate launcher: %s", err, r.privatePods.log())
		}
		if loc.Sandbox.PodUID != reviewer.Sandbox.PodUID {
			t.Fatalf("the admitted start ran in pod %s, want the running pod %s", loc.Sandbox.PodUID, reviewer.Sandbox.PodUID)
		}
		r.sessionPointer(claim.RoleTester, 2)
	})
	t.Run("reusedNameOfAnAdmittedRepositoryHeld", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			id   int64
		}{
			// The admitted name now names another repository on GitHub.
			{admittedFixture, 7_000_001},
			// A name admitted at two ids after a reuse, and GitHub answering a third.
			{reusedFixture, 810203},
		} {
			f := newAdmissionFakes(t, "private")
			f.works(tc.name, tc.name, tc.id)
			r := newAdmissionRig(t, f)
			spec := f.spec(r, claim.RoleReviewer, 1)
			if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryNotAdmitted) {
				t.Fatalf("the supervisor's launch gate for %s at GitHub's id %d = %q, want %s", tc.name, tc.id, held, privacy.RepositoryNotAdmitted)
			}
			_, err := r.router.Spawn(r.ctx, spec)
			admissionHeldStart(t, r, "the create of "+tc.name+" at another id", err, privacy.RepositoryNotAdmitted)
		}
		// During the closing a17's answer admits the reused name at both its ids, each of which
		// admits a start, and no third.
		joins := newAdmissionFakes(t, "closing-with-joins")
		gate := newAdmissionGate(t, joins)
		for _, tc := range []struct {
			id   int64
			want privacy.Reason
		}{{810201, ""}, {810202, ""}, {810203, privacy.RepositoryNotAdmitted}} {
			joins.works(reusedFixture, reusedFixture, tc.id)
			if held := gate.AdmitsRepository(t.Context(), podUpdateIssue); held != tc.want {
				t.Fatalf("the closing's reused name at GitHub's id %d = %q, want %q", tc.id, held, tc.want)
			}
		}
	})
	t.Run("unansweredIdReadHolds", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		f.set(func(f *admissionFakes) { f.githubDown = true })
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryUnread) {
			t.Fatalf("the supervisor's launch gate while GitHub answers 503 = %q, want %s", held, privacy.RepositoryUnread)
		}
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create while GitHub answers 503", err, privacy.RepositoryUnread)
	})
	t.Run("taskHeldUntilAdmitted", testTaskHeldUntilAdmitted)
	t.Run("unreadableIssueHolds", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		f.works(admittedFixture, admittedFixture, admittedFixtureID)
		f.set(func(f *admissionFakes) { f.issueDown = true })
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryUnread) {
			t.Fatalf("the supervisor's launch gate while the issue cannot be read = %q, want %s", held, privacy.RepositoryUnread)
		}
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create while the issue cannot be read", err, privacy.RepositoryUnread)
		if _, github := f.reads(); len(github) != 0 {
			t.Fatalf("GitHub was asked %v for an issue whose repository was not read", github)
		}
	})
	t.Run("recordNamesAnotherRepositoryHolds", func(t *testing.T) {
		t.Parallel()
		f := newAdmissionFakes(t, "private")
		// Dispatch resolves the issue to its admitted repository, and the record, which the start
		// would work, names another: the start holds until intake corrects the record.
		f.works(admittedFixture, "example/elsewhere", admittedFixtureID)
		r := newAdmissionRig(t, f)
		spec := f.spec(r, claim.RoleReviewer, 1)
		if held := privacyLaunchHold(r.gate)(r.ctx, launchClaim(spec)); held != string(privacy.RepositoryNotAdmitted) {
			t.Fatalf("the supervisor's launch gate while the record names another repository = %q, want %s", held, privacy.RepositoryNotAdmitted)
		}
		_, err := r.router.Spawn(r.ctx, spec)
		admissionHeldStart(t, r, "the create while the record names another repository", err, privacy.RepositoryNotAdmitted)
	})
}

// testTaskHeldUntilAdmitted holds the two acts that hand a running claim new work. Its pending
// task is not sent while the issue's repository is not admitted: the supervisor's delivery
// (sendPending) asks the daemon's task hold, the task stays pending and unconfirmed, and the
// PrivacyRead after the fake admits the repository sends it. And the outbox row of a message to the
// issue's role is not published: its attempt is a routine wait, the row stays in the store, and
// its next attempt once the repository is admitted publishes it and finishes the row.
func testTaskHeldUntilAdmitted(t *testing.T) {
	t.Parallel()
	f := newAdmissionFakes(t, "private")
	f.works(admittedFixture, admittedFixture, admittedFixtureID)
	r := newAdmissionRig(t, f)
	loc := f.launch(r, claim.RoleImplementer, 1)
	role := readyWorker(claim.RoleImplementer)
	role.locator, role.pod = &loc, loc.Sandbox.PodUID
	machines := newPodUpdateRigWith(t, podUpdateRigOptions{runtime: r.router, taskHold: privacyTaskHold(r.gate, r.cfg)}, role)
	r.store.mu.Lock()
	r.store.readClaims = machines.st.Claims
	r.store.mu.Unlock()
	token, conn := machines.tokens[claim.RoleImplementer], machines.workers[claim.RoleImplementer]
	r.conns.Register(loc.Claim, conn)

	// Dispatch moves the issue off the admitted repository its pod works.
	f.set(func(f *admissionFakes) { f.resolved = pendingFixture })
	const delivery = "outbox:81021"
	machines.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: token, ID: delivery, Task: "Carry the implementation on.", Phase: phase.Implementing, Generation: 1})
	machines.settle(claim.RoleImplementer)
	if sent := promptsOf(conn, delivery); len(sent) != 0 {
		t.Fatalf("the pending task was sent %+v while the issue's repository is not admitted", sent)
	}
	if pending := machines.claimOf(claim.RoleImplementer).Pending; pending == nil || pending.ID != delivery || !pending.ConfirmedAt.IsZero() {
		t.Fatalf("the held task is %+v, want it pending and unconfirmed", pending)
	}

	pool, records := isolatedOutboxPool(t), record.NewStore()
	issue := "LEGION-81021"
	member := mustClaimToken(t, issue, claim.RoleImplementer)
	_, publisher, runner := heldTopicsRig(t, heldTopicsOptions{launched: true}, []supervise.Claim{
		{Token: member, Tree: issue, Issue: issue, Role: claim.RoleImplementer, Session: "ses_81021", State: supervise.StateReady},
	})
	clock := time.Now().UTC()
	runner.pool, runner.records, runner.now = pool, records, func() time.Time { return clock }
	runner.admitted = r.gate.AdmitsClaim
	row := mustOutboxRow(t, issue, record.RoleMessage{Role: string(member), Body: "the plan's next task"}, clock)
	if err := runner.execute(t.Context(), row); !errors.Is(err, wait.ErrWaiting) || !routineWait(err) {
		t.Fatalf("the role message to an unadmitted repository's claim = %v, want a routine wait", err)
	}
	enqueueOutbox(t, pool, records, row)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 1 {
		t.Fatalf("held row count = %d, want the row kept for its next attempt", got)
	}
	if got := publisher.topics(); len(got) != 0 {
		t.Fatalf("published to %v while the issue's repository is not admitted", got)
	}

	// The fake admits the repository: the task goes at the next read, and the row's next attempt
	// publishes it.
	f.works(admittedFixture, admittedFixture, admittedFixtureID)
	machines.handle(claim.RoleImplementer, supervise.PrivacyRead{Claim: token})
	machines.settle(claim.RoleImplementer)
	if sent := promptsOf(conn, delivery); len(sent) != 1 {
		t.Fatalf("the task once admitted was sent %d times, want once: %+v", len(sent), conn.Prompts())
	}
	clock = clock.Add(record.RetryBackoffMost + time.Second)
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("delivered row count = %d, want the row finished", got)
	}
	if got, want := publisher.topics(), []string{notify.RoleTopicPrefix + string(member)}; !slices.Equal(got, want) {
		t.Fatalf("published to %v once admitted, want %v", got, want)
	}
}
