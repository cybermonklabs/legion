package daemon

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// projectHistory is pgplan's history of other issues and trees (pgplan.HistoryFixture), and with
// poisoned its poison (pgplan.PoisonClaims), spelled for cfg's project rather than LEGION: tokens
// legion-<project>-<project>-<n>-<role>, issue and tree keys <PROJECT>-<n> from 1000 up. A test
// config names a project of its own (testConfig), so the history is the daemon's own project's.
func projectHistory(t *testing.T, cfg config.Config, poisoned bool) string {
	t.Helper()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	sql := pgplan.HistoryFixture
	if poisoned {
		sql += ";\n" + pgplan.PoisonClaims
	}
	return strings.NewReplacer("legion-legion-legion-", "legion-"+project+"-"+project+"-",
		"'legion'", "'"+project+"'", "'LEGION-'", "'"+cfg.Project+"-'").Replace(sql)
}

// seedProjectHistory writes projectHistory to cfg's database.
func seedProjectHistory(t *testing.T, cfg config.Config, poisoned bool) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	if _, err := st.Pool().Exec(ctx, projectHistory(t, cfg, poisoned)); err != nil {
		t.Fatalf("seed the project's history: %v", err)
	}
}

// countReads is how many of reads were sent by key's method.
func countReads(reads []claimsRead, key string) int {
	n := 0
	for _, read := range reads {
		if read.is(key) {
			n++
		}
	}
	return n
}

<<<<<<< ours
// The stranded report reads shown claims once, not the project's retired history.
func TestTheStrandedReportReadsTheProjectsClaimsInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	key := func(n string) string { return cfg.Project + "-" + n }
	implementing, reviewing, tested, planning, retired := key("1"), key("2"), key("3"), key("6"), key("7")
	queuedStart, err := record.NewOutboxRow(tested, record.SuperviseRequest{Op: "start", Tree: tested, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	queuedPlan, err := record.NewOutboxRow(planning, record.SuperviseRequest{Op: "start", Tree: planning, Role: claim.RolePlanner, Generation: 1, Phase: phase.Planning, Task: "Plan it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(implementing, phase.Implementing), runningRoot(reviewing, phase.Reviewing), runningRoot(tested, phase.Testing), runningRoot(planning, phase.Planning), runningRoot(retired, phase.Testing)},
		slots:  []string{implementing, reviewing, tested, planning, retired},
		claims: []supervise.Claim{
			previousClaim(t, cfg, implementing, implementing, claim.RoleArchitect, supervise.StateSuspended),
			previousClaim(t, cfg, implementing, implementing, claim.RolePlanner, supervise.StateSuspended),
			holdingTask(previousClaim(t, cfg, implementing, implementing, claim.RoleImplementer, supervise.StateSuspended), phase.Implementing, "Implement it."),
			holdingTask(previousClaim(t, cfg, reviewing, reviewing, claim.RoleReviewer, supervise.StateFailed), phase.Reviewing, "Review it."),
			operatorHeld(previousClaim(t, cfg, tested, tested, claim.RoleTester, supervise.StateSuspended)),
			previousClaim(t, cfg, planning, planning, claim.RoleArchitect, supervise.StateFailed),
			holdingTask(previousClaim(t, cfg, retired, retired, claim.RoleTester, supervise.StateRetired), phase.Testing, "Test it."),
		},
		rows: []record.OutboxRow{queuedStart, queuedPlan},
	})
	seedProjectHistory(t, cfg, false)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	trace := &claimsTrace{}
	st := tracedStore(t, cfg.PostgresDSN, trace)
	var logs syncBuffer
	reportAt := time.Now().UTC()
	reportStranded(ctx, st, projectRecords{Store: record.NewStore(), project: cfg.Project}, cfg.Project, project,
		cfg.Gates.Steps(), func() time.Time { return reportAt }, slog.New(slog.NewJSONHandler(&logs, nil)))

	lines := loggedLines(t, logs.String(), strandedLine)
	if len(lines) != 1 {
		t.Fatalf("the report logged %d lines %q, want one; log:\n%s", len(lines), strandedLine, logs.String())
	}
	listed := func(attribute string) []string {
		named := []string{}
		values, _ := lines[0][attribute].([]any)
		for _, value := range values {
			named = append(named, value.(string))
		}
		return named
	}
	for attribute, want := range map[string][]string{
		"resume":             {implementing + " architect"},
		"suspendedWorkers":   {implementing + " implementer", tested + " tester"},
		"retry":              {planning + " architect"},
		"needsWorkflowStart": {reviewing + " reviewer", retired + " tester"},
	} {
		if got := listed(attribute); !reflect.DeepEqual(got, want) {
			t.Errorf("the report's %s = %q, want %q, what main names", attribute, got, want)
		}
	}
	reads := claimsReads(t, trace.since(0))
	if shown := countReads(reads, "internal/store Store.ShownClaimsTx 1"); shown != 1 {
		t.Errorf("the report read shown claims in %d statements, want one", shown)
	}
	for _, read := range reads {
		if read.is("internal/store Store.ShownClaimsTx 1") {
			if len(read.Args) < 3 {
				t.Fatalf("shown claims read has arguments %v, want snapshot time", read.Args)
			}
			at, ok := read.Args[2].(time.Time)
			if !ok || !at.Equal(reportAt) {
				t.Errorf("stranded report's shown-claims time = %v, want %s", read.Args[2], reportAt)
			}
		}
	}
	if project := projectReads(reads); len(project) != 0 {
		t.Errorf("the report made whole-project claims reads: %v", project)
	}
}

||||||| base
// The stranded report names the claims main names, read in one statement of every claim of the
// project (store.EveryClaimOfProjectTx), over the claims TestABootNamesTheClaimsNothingWillWake
// records beside the project's history of 10,000 retired claims of other issues and trees. The
// trace checks the known project-wide and page-reading methods; SQL plans have separate tests.
func TestTheStrandedReportReadsTheProjectsClaimsInOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := workflowConfig(t, workflowNATS(t))
	key := func(n string) string { return cfg.Project + "-" + n }
	implementing, reviewing, tested, planning, retired := key("1"), key("2"), key("3"), key("6"), key("7")
	queuedStart, err := record.NewOutboxRow(tested, record.SuperviseRequest{Op: "start", Tree: tested, Role: claim.RoleTester, Generation: 1, Phase: phase.Testing, Task: "Test it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	queuedPlan, err := record.NewOutboxRow(planning, record.SuperviseRequest{Op: "start", Tree: planning, Role: claim.RolePlanner, Generation: 1, Phase: phase.Planning, Task: "Plan it."}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	putPreviousRun(t, cfg, previousRun{
		issues: []record.Issue{runningRoot(implementing, phase.Implementing), runningRoot(reviewing, phase.Reviewing), runningRoot(tested, phase.Testing), runningRoot(planning, phase.Planning), runningRoot(retired, phase.Testing)},
		slots:  []string{implementing, reviewing, tested, planning, retired},
		claims: []supervise.Claim{
			previousClaim(t, cfg, implementing, implementing, claim.RoleArchitect, supervise.StateSuspended),
			previousClaim(t, cfg, implementing, implementing, claim.RolePlanner, supervise.StateSuspended),
			holdingTask(previousClaim(t, cfg, implementing, implementing, claim.RoleImplementer, supervise.StateSuspended), phase.Implementing, "Implement it."),
			holdingTask(previousClaim(t, cfg, reviewing, reviewing, claim.RoleReviewer, supervise.StateFailed), phase.Reviewing, "Review it."),
			operatorHeld(previousClaim(t, cfg, tested, tested, claim.RoleTester, supervise.StateSuspended)),
			previousClaim(t, cfg, planning, planning, claim.RoleArchitect, supervise.StateFailed),
			holdingTask(previousClaim(t, cfg, retired, retired, claim.RoleTester, supervise.StateRetired), phase.Testing, "Test it."),
		},
		rows: []record.OutboxRow{queuedStart, queuedPlan},
	})
	seedProjectHistory(t, cfg, false)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	trace := &claimsTrace{}
	st := tracedStore(t, cfg.PostgresDSN, trace)
	var logs syncBuffer
	reportStranded(ctx, st, projectRecords{Store: record.NewStore(), project: cfg.Project}, cfg.Project, project,
		cfg.Gates.Steps(), time.Now, slog.New(slog.NewJSONHandler(&logs, nil)))

	lines := loggedLines(t, logs.String(), strandedLine)
	if len(lines) != 1 {
		t.Fatalf("the report logged %d lines %q, want one; log:\n%s", len(lines), strandedLine, logs.String())
	}
	listed := func(attribute string) []string {
		named := []string{}
		values, _ := lines[0][attribute].([]any)
		for _, value := range values {
			named = append(named, value.(string))
		}
		return named
	}
	for attribute, want := range map[string][]string{
		"resume":             {implementing + " architect"},
		"suspendedWorkers":   {implementing + " implementer", tested + " tester"},
		"retry":              {planning + " architect"},
		"needsWorkflowStart": {reviewing + " reviewer", retired + " tester"},
	} {
		if got := listed(attribute); !reflect.DeepEqual(got, want) {
			t.Errorf("the report's %s = %q, want %q, what main names", attribute, got, want)
		}
	}
	reads := claimsReads(t, trace.since(0))
	if every := countReads(reads, "internal/store Store.EveryClaimOfProjectTx 1"); every != 1 {
		t.Errorf("the report read every claim of the project in %d statements, want one", every)
	}
	if project := projectReads(reads); len(project) != 1 {
		t.Errorf("the report's reads of every claim of the project, a page of them or the whole database = %v, want the one", project)
	}
}

=======
>>>>>>> theirs
// The minute sweep's reconciliation reads the live claims alone (store.LiveClaims) and the
// supervisor's machines: over a booted daemon whose project's history of 10,000 retired claims of
// other issues and trees, poisoned, is written after the boot, the sweep keeps the resources of a
// suspended and a failed claim and drops a retired one's, as TestRunKnowsEverySuspendedClaimToTheOrphanSweep
// holds, so no read of the sweep returned a poisoned row; and a live claim with a recorded locator,
// written straight to the store with no machine in the supervisor (the window Create leaves
// between its store write and supervisor.add), reaches ReconcileOrphans with that locator. The
// suspended claim is one the daemon suspended before this boot, restored from the store.
func TestTheOrphanSweepReadsOnlyLiveClaimsAmongTenThousandRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	cfg.LaunchFailureLimit = 1
	project, _ := claim.ProjectToken(cfg.Project)
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	suspended, _ := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	stored := earlierBootClaim(project, suspended, "LEGION-2", "ses_suspended", supervise.StateSuspended, 2)
	stored.Locator, stored.SuspendedBy = nil, supervise.SuspendedByDaemon
	if err := st.PutClaim(ctx, stored); err != nil {
		t.Fatalf("store the suspended claim: %v", err)
	}
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 20 * time.Millisecond
	d := startDaemon(t, cfg, o)
	root := d.spawn(architect())
	rt.ScriptSpawn(fake.SpawnResult{Err: errors.New("tmux refused")})
	planner := architect()
	planner.Issue, planner.Role = "LEGION-4", claim.RolePlanner
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims", planner, true); status != http.StatusInternalServerError {
		t.Fatalf("spawn of the claim meant to fail = %d; body %s", status, body)
	}
	failed, _ := claim.NewToken(project, "LEGION-4", claim.RolePlanner)
	reviewer := architect()
	reviewer.Issue, reviewer.Role = "LEGION-3", claim.RoleReviewer
	retired := d.spawn(reviewer)
	readyClaim(t, d, rt, root)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(retired)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop = %d; body %s", status, body)
	}
	for token, want := range map[claim.Token]supervise.ClaimState{suspended: supervise.StateSuspended, failed: supervise.StateFailed, retired: supervise.StateRetired} {
		if c := d.claim(token); c.State != string(want) {
			t.Fatalf("%s is %s, want %s", token, c.State, want)
		}
	}
	seedProjectHistory(t, cfg, true)

	// A live claim the store holds and no machine does: its row is written straight to the store.
	unadded, _ := claim.NewToken(project, "LEGION-6", claim.RoleImplementer)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: unadded, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(ctx, supervise.Claim{Token: unadded, Project: project, Tree: "LEGION-1", Issue: "LEGION-6",
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle, Locator: &locator,
		Session: "ses-unadded", SessionFile: "/tmp/unadded.jsonl"}); err != nil {
		t.Fatalf("write the claim no machine holds: %v", err)
	}
	sweeps := len(rt.CallsOf("ReconcileOrphans"))
	testwait.Eventually(t, "a sweep over the poisoned history that knows the suspended, the failed and the unadded claims and not the retired one", func() bool {
		for _, call := range rt.CallsOf("ReconcileOrphans")[sweeps:] {
			known := map[claim.Token]*runtime.Locator{}
			for _, k := range call.Known {
				known[k.Claim] = k.Locator
			}
			_, suspendedKnown := known[suspended]
			_, failedKnown := known[failed]
			_, retiredKnown := known[retired]
			unaddedLocator, unaddedKnown := known[unadded]
			if suspendedKnown && failedKnown && !retiredKnown && unaddedKnown && unaddedLocator != nil &&
				reflect.DeepEqual(*unaddedLocator, locator) {
				return true
			}
		}
		return false
	})
}

<<<<<<< ours
// A restart restores every project claim once; the stranded report reads shown claims once in its
// own repeatable-read transaction. Retrying the retired claim resumes its recorded session.
||||||| base
// A retired claim is retried after a restart through the machine the boot's one read of every
// claim of the project restored: over the project's history of 10,000 retired claims of other
// issues and trees, more than ten pages' worth, the restarted daemon's store, traced until the
// boot's stranded report has finished (overrides.strandedReported), sends the statement of every
// claim of the project (store.EveryClaimOfProjectTx's) once outside the report's transaction, the
// supervisor's restore (store.EveryClaimOfProject, which sends it in a read-only transaction of
// its own), and once inside it, the report's own (as
// TestTheStrandedReportReadsTheProjectsClaimsInOneStatement holds), and no page of them
// (store.ClaimsPage). The two are one statement, so the trace tells them apart by the transaction
// each was sent in (tracedStatement.Begin): the report's is repeatable read and read only, the
// restore's read only (store.ReadOnly). The report runs beside the API, so the trace is read once
// it has finished, not once /healthz answers. The operator's retry of the retired claim answers
// 200 and resumes the session the claim recorded, not a fresh one.
=======
// A retired claim is retried after a restart through the machine the boot's one read of every
// claim of the project restored: over the project's history of 10,000 retired claims of other
// issues and trees, more than ten pages' worth, the restarted daemon's store, traced from its
// boot, sends the statement of every claim of the project (store.EveryClaimOfProjectTx's) once,
// the supervisor's restore (store.EveryClaimOfProject), and no page of them (store.ClaimsPage).
// The restore runs before the API serves, so the trace is read once /healthz answers. The
// operator's retry of the retired claim answers 200 and resumes the session the claim recorded,
// not a fresh one.
>>>>>>> theirs
func TestARetiredClaimIsRetriedAfterARestart(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	root := d.spawn(architect())
	reviewer := architect()
	reviewer.Issue, reviewer.Role = "LEGION-3", claim.RoleReviewer
	retired := d.spawn(reviewer)
	readyClaim(t, d, rt, root)
	readyClaim(t, d, rt, retired)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(retired)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop = %d; body %s", status, body)
	}
	stopped := d.claim(retired)
	if stopped.State != string(supervise.StateRetired) || stopped.Session == "" {
		t.Fatalf("the stopped reviewer is %s on session %q, want it retired with its session recorded", stopped.State, stopped.Session)
	}
	d.stop()
	rebindHeldPorts(t, &cfg)
	seedProjectHistory(t, cfg, false)

	trace := &claimsTrace{}
	o := fakeRuntime(rt, &built{})
	o.storeTracer = trace
	restarted := startDaemon(t, cfg, o)
	reads := claimsReads(t, trace.since(0))
<<<<<<< ours
	// The stranded report's transaction is repeatable read and read only (reportStranded), and
	// pgx begins it with this statement (pgx.TxOptions).
	const reportBegin = "begin isolation level repeatable read read only"
	restore, report := 0, 0
	for _, read := range reads {
		switch {
		case read.is("internal/store Store.EveryClaimOfProjectTx 1") && read.Begin != reportBegin:
			restore++
		case read.is("internal/store Store.EveryClaimOfProjectTx 1"):
			t.Error("the stranded report read every project claim")
		case read.is("internal/store Store.ShownClaimsTx 1") && read.Begin == reportBegin:
			report++
		}
	}
	if restore != 1 {
		t.Errorf("the boot read every claim of the project in %d statements outside the stranded report's transaction, want one, the supervisor's restore", restore)
	}
	if report != 1 {
		t.Errorf("the stranded report read shown claims in %d statements, want one", report)
||||||| base
	// The stranded report's transaction is repeatable read and read only (reportStranded), and
	// pgx begins it with this statement (pgx.TxOptions).
	const reportBegin = "begin isolation level repeatable read read only"
	restore, report := 0, 0
	for _, read := range reads {
		switch {
		case !read.is("internal/store Store.EveryClaimOfProjectTx 1"):
		case read.Begin == reportBegin:
			report++
		default:
			restore++
		}
	}
	if restore != 1 {
		t.Errorf("the boot read every claim of the project in %d statements outside the stranded report's transaction, want one, the supervisor's restore", restore)
	}
	if report != 1 {
		t.Errorf("the stranded report read every claim of the project in %d statements, want one", report)
=======
	if every := countReads(reads, "internal/store Store.EveryClaimOfProjectTx 1"); every != 1 {
		t.Errorf("the boot read every claim of the project in %d statements, want one, the supervisor's restore", every)
>>>>>>> theirs
	}
	if pages := countReads(reads, "internal/store Store.ClaimsPage 1"); pages != 0 {
		t.Errorf("the boot read %d pages of the project's claims, want none", pages)
	}
	if status, body := restarted.request(http.MethodPost, "/legion/v1/operator/claims/"+string(retired)+"/retry", nil, true); status/100 != 2 {
		t.Fatalf("the retry of the retired reviewer after the restart = %d; body %s", status, body)
	}
	retried := restarted.claim(retired)
	if retried.State == string(supervise.StateRetired) || retried.Session != stopped.Session {
		t.Errorf("the retried reviewer is %s on session %q, want it brought back on its recorded session %q", retried.State, retried.Session, stopped.Session)
	}
}

// The controller watch reads the daemon's own controller's claim by its token alone
// (launchedController, store.ReadClaim): over the project's history of 10,000 retired claims of
// other issues and trees, poisoned, and the controller's claim stored suspended with no process,
// it answers that claim with no error, through one claims read sent by store.ReadClaim
// whose argument is the controller's token.
func TestTheControllerWatchReadsItsOwnClaimAmongTenThousandRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Role: claim.RoleController,
		Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByDaemon,
		Session: "ses_controller", SessionFile: "/tmp/controller.jsonl"}); err != nil {
		t.Fatalf("store the controller's claim: %v", err)
	}
	seedProjectHistory(t, cfg, true)
	trace := &claimsTrace{}
	held, err := launchedController(ctx, tracedStore(t, cfg.PostgresDSN, trace), project)
	if err != nil {
		t.Fatalf("the watch's read of its controller = %v, want the claim", err)
	}
	if held.Token != token || held.State != supervise.StateSuspended {
		t.Errorf("the watch read %s in %s, want %s suspended", held.Token, held.State, token)
	}
	reads := claimsReads(t, trace.since(0))
	if len(reads) != 1 || !reads[0].ofKind("token") || !reads[0].argNames(string(token)) {
		t.Errorf("the watch's claims reads = %v, want one read of the controller's token", reads)
	}
}
