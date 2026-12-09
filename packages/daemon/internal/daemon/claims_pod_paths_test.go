package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// otherPodIssue is an issue of the project beside a path's own: its live claim's locator is one
// scanClaim refuses, and a pause holds its pod, so a path that read the project's live claims, or
// probed this issue's hold, reads it.
const otherPodIssue = "LEGION-701"

// seedOtherIssue writes, beside the fixture's history, poisoned, a live claim of otherPodIssue
// whose locator scanClaim refuses, and a hold of its pod by a pause of the project that has ended.
func seedOtherIssue(t *testing.T, pool *store.Pool) {
	t.Helper()
	ctx := context.Background()
	seedHistory(t, pool, true)
	if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak) values
		('legion-legion-legion-701-implementer', 'legion', $1, $1, 'implementer', 1, 'ses-701', '', 'idle',
		'{"runtime":"tmux","claim":"poisoned","incarnation":"1:2"}', 0, 0, 0, 0)`, otherPodIssue); err != nil {
		t.Fatalf("write the live claim of %s: %v", otherPodIssue, err)
	}
	now := time.Now().UTC()
	pause := openLegionPause(t, pool, now.Add(-time.Hour))
	if _, err := pool.Exec(ctx, `insert into project_pause_pod_holds (pause_id, project, issue, held_at) values ($1, 'LEGION', $2, $3)`,
		pause, otherPodIssue, now.Add(-time.Hour)); err != nil {
		t.Fatalf("hold the pod of %s: %v", otherPodIssue, err)
	}
	endLegionPause(t, pool, pause, now.Add(-30*time.Minute))
}

// requireOneIssueReads fails t unless every claims read of reads is a read of one issue's claims,
// or of the holds of a set of issues, that names target and never otherPodIssue: no read of the
// project's live claims, of every claim of the project or of a page of them. A read of the holds
// of every issue (store.PausePodHoldsSince with no issue set) is allowed where sweep is true, the
// sweep's own pass.
func requireOneIssueReads(t *testing.T, path, target string, reads []claimsRead, sweep bool) {
	t.Helper()
	if len(reads) == 0 {
		t.Errorf("%s read no claim of %s: this proves nothing", path, target)
	}
	for _, read := range reads {
		args := read.stringArgs()
		switch {
		case len(projectReads([]claimsRead{read})) > 0, read.ofKind("live"):
			t.Errorf("%s read %v, a read of the project's claims", path, read)
		case slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(arg, otherPodIssue) || strings.Contains(arg, "-701-") }):
			t.Errorf("%s read %v, which names %s", path, read, otherPodIssue)
		case read.is("internal/store Store.PausePodHoldsSince 1") && !slices.Contains(args, target) && !sweep:
			t.Errorf("%s probed the holds %v, not the holds of %s alone", path, read, target)
		case !read.is("internal/store Store.PausePodHoldsSince 1") && !slices.Contains(args, target) &&
			!slices.ContainsFunc(args, func(arg string) bool { return strings.Contains(arg, strings.ToLower(target)+"-") }):
			t.Errorf("%s read %v, which names neither %s nor a claim of it", path, read, target)
		}
	}
}

// The pod update the controller asks for counts open rounds across the project, so it reads the
// project's live claims (store.LiveClaims) and refuses under pod_update_max_open_rounds as
// TestPodUpdateTheControllerAsksForIsHeldByTheProjectsLimits holds; on the fixture's history,
// poisoned, and with a pause hold of another issue's pod, its read of the pause holds names the
// requested issue alone (store.PausePodHoldsSince), and no read names the other issue.
func TestARequestedPodUpdateCountsOpenRoundsOverLiveClaims(t *testing.T) {
	t.Parallel()
	drifted, asked := "LEGION-501", "LEGION-502"
	rig := newLimitRig(t, drifted, asked)
	rig.drifts(asked)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	rig.tick()
	rig.awaitRounds("the sweep opened the drifted issue's round", drifted)
	seedHistory(t, rig.pool, true)
	now := time.Now().UTC()
	pause := openLegionPause(t, rig.pool, now.Add(-time.Hour))
	if _, err := rig.pool.Exec(rig.ctx, `insert into project_pause_pod_holds (pause_id, project, issue, held_at) values ($1, 'LEGION', $2, $3)`,
		pause, drifted, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	endLegionPause(t, rig.pool, pause, now.Add(-30*time.Minute))
	trace := &claimsTrace{}
	rig.sup.store = tracedStore(t, rig.pool.Config().ConnString(), trace)

	if refusal := route.refused(asked, http.StatusConflict, "POD_UPDATE_LIMITED"); !strings.Contains(refusal, "pod_update_max_open_rounds (1)") {
		t.Errorf("the refusal under the cap on open rounds says %q, want it to name pod_update_max_open_rounds (1)", refusal)
	}
	reads := claimsReads(t, trace.since(0))
	if live := countReads(reads, "internal/store Store.LiveClaimsTx 1"); live != 1 {
		t.Errorf("the request read the project's live claims %d times, want once", live)
	}
	if every := projectReads(reads); len(every) != 0 {
		t.Errorf("the request read every claim of the project: %v", every)
	}
	holds := 0
	for _, read := range reads {
		if !read.is("internal/store Store.PausePodHoldsSince 1") {
			continue
		}
		holds++
		if args := read.stringArgs(); !slices.Contains(args, asked) || slices.Contains(args, drifted) {
			t.Errorf("the request read the pause holds %v, want the holds of %s alone", read, asked)
		}
	}
	if holds == 0 {
		t.Errorf("the request read no pause hold: this proves nothing")
	}
}

// Each path of one issue's pod reads that issue's claims and that issue's pause holds alone: the
// sweep's replacement of a pod whose round every worker answered, which reads the issue's claims
// again before it replaces the pod (TestPodUpdateReadsTheClaimsAgainBeforeItReplacesThePod), the
// keep of a pod whose round found unpushed work (TestAKeptPodsMomentFallsBeforeATurnThatStartedAsItsRoundRead),
// and the notice of a start that waits behind a standing decline with no claim in the pod
// (TestAStartThatWaitsBehindAStandingDeclineIsToldOnce). On the fixture's history, poisoned, beside
// another issue's live claim whose locator scanClaim refuses and a pause hold of that issue's pod,
// over a store that traces each statement, every claims read names the path's issue and none the
// other issue; the sweep's own pass alone reads the holds of every issue. Each sweep's list of
// claims is read outside the trace, so nothing the trace holds is left out before it is held. The
// control: a keep that reads every claim of the project (store.EveryClaimOfProject in
// keepPodForRound) fails the kept pod's case.
func TestPodPathsReadOnlyTheirIssuesClaims(t *testing.T) {
	t.Parallel()
	t.Run("the sweep's replacement", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
		rig.awaitRound(claim.RoleTester, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.signal(claim.RoleTester, "e4f5a6b")
		snapshot, err := rig.sup.EveryClaimOfProject(rig.ctx)
		if err != nil {
			t.Fatal(err)
		}
		seedOtherIssue(t, rig.pool)
		trace := &claimsTrace{}
		rig.sup.store = tracedStore(t, rig.pool.Config().ConnString(), trace)
		rig.s.reconcilePodUpdates(rig.ctx, snapshot)
		if calls := rig.replacements(); len(calls) != 1 {
			t.Errorf("ReplacePod called %d times, want the one replacement every answer allows", len(calls))
		}
		requireOneIssueReads(t, "the sweep's replacement", podUpdateIssue, claimsReads(t, trace.since(0)), true)
	})
	t.Run("the kept pod", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
		rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
		// Each sweep below is the rig's own (podUpdateRig.tick) over a list of every claim of the
		// project, which stands in for the daemon's sweep list (sweepClaims) and which a poisoned
		// row would fail: the history here is not poisoned. The sweep reads that list through the
		// rig's own store, which traces nothing, as the sweep's replacement reads its snapshot
		// before its trace begins, so the trace holds the reads of the sweep's path and no read of
		// the list it is handed.
		seedHistory(t, rig.pool, false)
		rig.answerControllersRound(keptRoles...)
		trace := &claimsTrace{}
		rig.sup.store = tracedStore(t, rig.pool.Config().ConnString(), trace)
		sweep := func() {
			claims, err := rig.st.EveryClaimOfProject(rig.ctx, rig.sup.project)
			if err != nil {
				t.Fatalf("read the claims for the sweep: %v", err)
			}
			rig.s.reconcilePodUpdates(rig.ctx, claims)
		}
		// As roundEndsKept holds the round: sweep until neither role records it, the first poll
		// sweeping nothing so a decision the last sweep posted lands (podUpdateRig.awaitSwept), and
		// the pod replaced neither through a process nor by issue.
		for _, role := range keptRoles {
			landing := true
			testwait.Eventually(t, fmt.Sprintf("%s: the round to end over a workspace that holds an unpushed commit", role), func() bool {
				if rig.claimOf(role).UpdateRound == "" {
					return true
				}
				if landing {
					landing = false
					return false
				}
				sweep()
				return rig.claimOf(role).UpdateRound == ""
			})
		}
		if calls := rig.replacements(); len(calls) != 0 {
			t.Fatalf("the pod was replaced through a process %+v, want no replacement", calls)
		}
		if asked := rig.byIssueAsks(); len(asked) != 0 {
			t.Fatalf("the pod was replaced by issue %+v, want no replacement", asked)
		}
		requireOneIssueReads(t, "the kept pod", podUpdateIssue, claimsReads(t, trace.since(0)), true)
	})
	t.Run("the podless wait notice", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		runner, sup, _, issue := podWaitRunner(t, map[claim.Role]string{"checker": "pod-1"})
		runner.idleReleases = true
		implementer, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		queued := time.Now().UTC().Add(-time.Hour)
		work := runtime.WorkspaceWork{Head: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128", Commits: []string{"4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"}, Count: 1}
		if err := sup.store.PutClaim(ctx, supervise.Claim{Token: implementer, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByOperator}); err != nil {
			t.Fatal(err)
		}
		if _, err := sup.store.DeclinePodReplacement(ctx, "legion", issue.Key, declineOf(claim.RoleImplementer, "pod-1", queued.Add(-time.Minute), work, nil)); err != nil {
			t.Fatal(err)
		}
		seedOtherIssue(t, runner.pool)
		trace := &claimsTrace{}
		sup.store = tracedStore(t, runner.pool.Config().ConnString(), trace)
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: "checker", Task: "Check it.", Generation: issue.Generation}, queued)
		row.ID, row.CreatedAt = 95, queued
		if err := runner.execute(ctx, row); err == nil || !strings.HasPrefix(err.Error(), startWaitToldPrefix) {
			t.Errorf("the start = %v, want a wait that begins %q", err, startWaitToldPrefix)
		}
		if notices := outboxPodWaitHeld(t, runner, issue.Key); len(notices) != 1 {
			t.Errorf("the start queued %d pod-wait-held notices, want one", len(notices))
		}
		requireOneIssueReads(t, "the podless wait notice", issue.Key, claimsReads(t, trace.since(0)), false)
	})
}

// idleCandidateReads are the candidate lists of the idle tick's three rules, each read once a
// tick: the pods of children that left the workflow under a running tree (store.LeftPods), the
// pods of issues in the workflow no claim owns (store.UnownedPods) and the pods with a live claim
// (store.IdlePods).
var idleCandidateReads = []string{"internal/store Store.LeftPods 1", "internal/store Store.UnownedPods 1", "internal/store Store.IdlePods 1"}

// The idle tick's three rules — the close of a left pod (closeLeftPods), the release of a pod no
// claim owns (releaseUnownedPods) and the idle release (releaseIdlePods) — each read their
// candidate list and then the claims of the pod they decide alone. Over a store that traces each
// statement, on the fixture's history of other issues and trees, poisoned, one tick (idlePasses)
// runs over each kind of quiet pod whose Sandbox the runtime holds: a live implementer's, which
// the idle release releases; one whose one claim failed, which the release of a pod no claim owns
// releases; and a parked child's, whose close queues its workspace check. Each tick queues what
// main queues, reads each candidate list once, and reads no other claims than the pod's issue's
// (requireOneIssueReads): no read of every claim of the project, of its live claims or of a page of
// its claims. store.IdlePods reads the live claims, and the idle release may read them for its
// candidate list alone. The controls: a read of every claim of the project
// (store.EveryClaimOfProject), of its live claims (store.LiveClaims) or of a page of its claims
// (store.ClaimsPage) where each rule reads the pod the runtime holds (runningPod) fails each case.
func TestTheIdleTickReadsOnlyItsCandidatesAndEachPodsOwnClaims(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		rig    func(t *testing.T) *idleRig
		queued []string
	}{
		{name: "the idle release of a live implementer's pod", rig: newIdleRig,
			queued: []string{"issue_bundle", "supervise:release", "issue_release"}},
		{name: "the release of a pod no claim owns whose Sandbox stands", rig: func(t *testing.T) *idleRig {
			rig := newIdleRig(t)
			rig.stoppedImplementer(t, false)
			return rig
		}, queued: []string{"issue_bundle", "issue_release"}},
		{name: "the close of a parked child's pod", rig: func(t *testing.T) *idleRig { return newLeftPodRig(t, true) },
			queued: []string{"issue_bundle"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := tc.rig(t)
			seedHistory(t, rig.pool, true)
			trace := &claimsTrace{}
			rig.w.idleStore = tracedStore(t, rig.pool.Config().ConnString(), trace)

			if queued := rig.queuedBy(t, func() { idlePasses(rig) }); !slices.Equal(queued, tc.queued) {
				t.Errorf("the tick queued %v, want %v", queued, tc.queued)
			}

			listed := map[string]int{}
			var own []claimsRead
			for _, read := range claimsReads(t, trace.since(0)) {
				if i := slices.IndexFunc(idleCandidateReads, read.is); i >= 0 {
					listed[idleCandidateReads[i]]++
					continue
				}
				own = append(own, read)
			}
			for _, key := range idleCandidateReads {
				if listed[key] != 1 {
					t.Errorf("the tick read its candidate list %s %d times, want once", key, listed[key])
				}
			}
			requireOneIssueReads(t, tc.name, rig.issue.Key, own, false)
		})
	}
}
