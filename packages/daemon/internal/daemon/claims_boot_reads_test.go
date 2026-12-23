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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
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

// The minute sweep's reconciliation reads the live claims alone (store.LiveClaims) and the
// supervisor's machines: over a booted daemon whose project's history of 10,000 over claims of
// other issues and trees, poisoned, is written after the boot, the sweep keeps the resources of a
// queued and a failed claim and drops an over one's (a claim stopped, whose issue is then done), as
// TestRunKnowsEverySuspendedClaimToTheOrphanSweep holds, so no read of the sweep returned a
// poisoned row; and a live claim with a recorded locator, written straight to the store with no
// machine in the supervisor (the window Create leaves between its store write and supervisor.add),
// reaches ReconcileOrphans with that locator. The queued claim is one whose session the daemon
// ended before this boot, restored from the store.
func TestTheOrphanSweepReadsOnlyLiveClaimsAmongTenThousandRetired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	cfg.LaunchFailureLimit = 1
	project, _ := claim.ProjectToken(cfg.Project)
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	suspended, _ := claim.NewToken(project, "LEGION-2", claim.RoleImplementer)
	stored := earlierBootClaim(project, suspended, "LEGION-2", "ses_suspended", supervise.StateQueued, 2)
	stored.Locator = nil
	if _, err := st.PutClaim(ctx, stored); err != nil {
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
	for token, want := range map[claim.Token]supervise.ClaimState{suspended: supervise.StateQueued, failed: supervise.StateFailed, retired: supervise.StateQueued} {
		if c := d.claim(token); !claimHeldIn(c, want, nil) {
			t.Fatalf("%s is %s, want %s", token, c.State, want)
		}
	}
	// The stopped reviewer's issue is done: the claim is over, and no live read names it.
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-3', 'LEGION-1', 'LEGION', 'a closed child', 'done', 1, 'done', 'C', 1)`); err != nil {
		t.Fatalf("close the stopped reviewer's issue: %v", err)
	}
	seedProjectHistory(t, cfg, true)

	// A live claim the store holds and no machine does: its row is written straight to the store.
	unadded, _ := claim.NewToken(project, "LEGION-6", claim.RoleImplementer)
	locator, err := rt.Spawn(ctx, runtime.SpawnSpec{Claim: unadded, Role: claim.RoleImplementer})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: unadded, Project: project, Tree: "LEGION-1", Issue: "LEGION-6",
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateIdle, Locator: &locator,
		Session: "ses-unadded", SessionFile: "/tmp/unadded.jsonl"}); err != nil {
		t.Fatalf("write the claim no machine holds: %v", err)
	}
	sweeps := len(rt.CallsOf("ReconcileOrphans"))
	testwait.Eventually(t, "a sweep over the poisoned history that knows the queued, the failed and the unadded claims and not the over one", func() bool {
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

// A stopped claim whose issue is then done is over: a restart builds no machine of it and reads the
// live claims in one statement (store.LiveClaims), and the operator's repeated stop and retry after
// the restart load the claim from the store on demand (supervisor.MachineOf). The repeated stop
// answers, and the retry resumes the claim's recorded session.
func TestARetiredClaimIsRetriedAfterARestart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	root := d.spawn(architect())
	reviewer := architect()
	reviewer.Issue, reviewer.Role = "LEGION-3", claim.RoleReviewer
	over := d.spawn(reviewer)
	readyClaim(t, d, rt, root)
	readyClaim(t, d, rt, over)
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(over)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop = %d; body %s", status, body)
	}
	stopped := d.claim(over)
	if !claimHeldIn(stopped, supervise.StateQueued, nil) || stopped.Session == "" {
		t.Fatalf("the stopped reviewer is %s on session %q, want it queued with its session recorded", stopped.State, stopped.Session)
	}
	d.stop()
	// The stopped reviewer's issue is done while no daemon runs: the store marks the claim over.
	st := openTestStore(t, cfg)
	putIssueRow(t, st.Pool(), cfg.Project, "LEGION-1", "LEGION-3", record.DoneStatus)
	if c, found, err := st.ClaimOfProject(ctx, claimProjectOf(t, cfg), over); err != nil || !found || !supervise.ClaimOver(&c) {
		t.Fatalf("UNKNOWN: the stopped reviewer reads state %s, over %t (found %t, %v) once its issue is done, want it queued and over",
			c.State, c.Over, found, err)
	}
	rebindHeldPorts(t, &cfg)
	seedProjectHistory(t, cfg, false)

	trace := &claimsTrace{}
	o := fakeRuntime(rt, &built{})
	o.storeTracer = trace
	type bootResult struct {
		supervisor *supervisor
		reads      []tracedStatement
	}
	booted := make(chan bootResult, 1)
	o.bootSupervisor = func(s *supervisor) {
		booted <- bootResult{s, trace.since(0)}
	}
	restarted := startDaemon(t, cfg, o)
	boot := <-booted
	if _, ok := boot.supervisor.Machine(over); ok {
		t.Fatalf("boot restored over claim %s", over)
	}
	if live := countReads(claimsReads(t, boot.reads), "internal/store Store.LiveClaimsTx 1"); live != 1 {
		t.Errorf("boot read live claims in %d statements, want one", live)
	}
	if status, body := restarted.request(http.MethodPost, "/legion/v1/operator/claims/"+string(over)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("the repeated stop of the stopped reviewer after the restart = %d; body %s", status, body)
	}
	if status, body := restarted.request(http.MethodPost, "/legion/v1/operator/claims/"+string(over)+"/retry", nil, true); status/100 != 2 {
		t.Fatalf("the retry of the over reviewer after the restart = %d; body %s", status, body)
	}
	retried := restarted.claim(over)
	if claimHeldIn(retried, supervise.StateQueued, nil) || retried.Session != stopped.Session {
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
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Role: claim.RoleController,
		Generation: 1, State: supervise.StateQueued,
		Session: "ses_controller", SessionFile: "/tmp/controller.jsonl"}); err != nil {
		t.Fatalf("store the controller's claim: %v", err)
	}
	seedProjectHistory(t, cfg, true)
	trace := &claimsTrace{}
	held, err := launchedController(ctx, tracedStore(t, cfg.PostgresDSN, trace), project)
	if err != nil {
		t.Fatalf("the watch's read of its controller = %v, want the claim", err)
	}
	if held.Token != token || held.State != supervise.StateQueued {
		t.Errorf("the watch read %s in %s, want %s suspended", held.Token, held.State, token)
	}
	reads := claimsReads(t, trace.since(0))
	if len(reads) != 1 || !reads[0].ofKind("token") || !reads[0].argNames(string(token)) {
		t.Errorf("the watch's claims reads = %v, want one read of the controller's token", reads)
	}
}
