package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const checkerRole = claim.Role("checker")

var checkerWaits = pods.StartWaitsForPodPrefix + "checker of " + podUpdateIssue + ": the pod " + podUpdatePod +
	" was built before the issue's plan named checker; its update round or its release replaces it"

var implementerWaits = pods.StartWaitsForPodPrefix + "implementer of " + podUpdateIssue

func podBuiltBeforeChecker(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}}}, roles...)
}

func (r *podUpdateRig) startWaits(role claim.Role, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, "", lastError, waits)
}

func (r *podUpdateRig) startWaitsClaim(role claim.Role, named claim.Token, lastError string, waits bool) int64 {
	r.t.Helper()
	return r.startWaitsOn(role, named, lastError, waits)
}

func (r *podUpdateRig) startWaitsOn(role claim.Role, named claim.Token, lastError string, waits bool) int64 {
	r.t.Helper()
	var id int64
	if err := r.pool.QueryRow(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
		values ('supervise', $1, jsonb_strip_nulls(jsonb_build_object('op', 'start', 'tree', $1::text, 'role', $2::text, 'claim', nullif($3::text, ''), 'generation', 1)), 0,
		now() + interval '1 day', '', $4) returning id`, podUpdateIssue, string(role), string(named), r.clock.Now()).Scan(&id); err != nil {
		r.t.Fatalf("queue the start of %s (claim %q): %v", role, named, err)
	}
	r.startTried(id, lastError, waits)
	return id
}

func (r *podUpdateRig) startTried(id int64, lastError string, waits bool) {
	r.t.Helper()
	var awaitsPodAt *time.Time
	if waits {
		at := r.clock.Now()
		awaitsPodAt = &at
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update outbox set lease_token = 'tried', lease_until = now() + interval '1 minute' where id = $1`, id); err != nil {
			return err
		}
		return r.records.RetryOutbox(ctx, tx, id, "tried", time.Now().Add(24*time.Hour), lastError, awaitsPodAt)
	}); err != nil {
		r.t.Fatalf("end a try of the start row %d: %v", id, err)
	}
}

func TestARoleTheIssueRunsNoStartOfOpensNoRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		start func(*podUpdateRig)
	}{
		{name: "no start of the role", lacks: map[claim.Role]string{checkerRole: podUpdatePod}, start: func(*podUpdateRig) {}},
		{name: "a start that waits on something else", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, "Dispatch is down", false) }},
		{name: "a start whose text reads as the wait but whose try recorded none", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, false) }},
		{name: "a start that waits on another pod", lacks: map[claim.Role]string{checkerRole: "another-pod"},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
		{name: "a start of a role the pod holds", lacks: map[claim.Role]string{"critic": podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: tc.lacks}}, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.start(rig)
			rig.sweepsSettled(3)
			rig.wantNoRound("three sweeps over a pod built before the checker, " + tc.name)
		})
	}
}

func TestAStartThatWaitsOnThePodOpensARoundAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		roles []podUpdateRole
		waits func(*podUpdateRig)
		want  string
	}{
		{name: "a start that waits", waits: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits, true) },
			want: "start of checker waits for pod " + podUpdatePod + ", built without checker"},
		{name: "a claim of a role the pod lacks", roles: []podUpdateRole{suspendedChecker()}, waits: func(r *podUpdateRig) {
			r.wantCheckerWaitsUncharged("the operator's resume", r.operatorResumes())
		}, want: checkerRolesDrift},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, append(tc.roles, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))...)
			tc.waits(rig)
			rig.tick()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				c := rig.awaitRound(role, podUpdateRound)
				if c.UpdateReasons != tc.want {
					t.Errorf("the %s's round records reasons %q, want %q", role, c.UpdateReasons, tc.want)
				}
				if strings.Contains(c.UpdateReasons, runtime.BreakingDrift) || runtime.Breaks(c.UpdateReasons) {
					t.Errorf("the %s's round records reasons %q, want no mark of a drift that breaks", role, c.UpdateReasons)
				}
			}
			opened := loggedMessages(t, rig.logs.String(), roundOpensLine)
			if len(opened) != 1 || !strings.Contains(fmt.Sprint(opened[0]["kinds"]), string(runtime.DriftRoles)) {
				t.Errorf("the sweep wrote the lines %v that open a round, want one naming the kind %s", opened, runtime.DriftRoles)
			}
		})
	}
}

func TestARoundForAWaitingStartReplacesThePodAfterTheWorkerAnswers(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaits(checkerRole, checkerWaits, true)

	rig.tick()
	rig.answerAskedRound(claim.RoleImplementer)
	rig.awaitReplacement(1, "once the implementer answered the waiting start's round")
}

func TestARoundOpenAtBootThatAStartWaitsOnGoesOn(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.reasons = podUpdateRound, "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	rig := podBuiltBeforeChecker(t, member)
	image := driftOf(runtime.DriftImage)
	rig.driftsBy(image)
	rig.startWaits(checkerRole, checkerWaits, true)
	// A running subagent holds the pod, so the round stays open through the sweeps.
	rig.reportsBackgroundWork(claim.RoleImplementer, "subagent")
	rig.sweepsSettled(2)

	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(claim.Agent(checkerRole), checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
		t.Errorf("the implementer records round %q for %q, want the open round %q kept, its reasons written again as %q, with no mark of a drift that breaks",
			c.UpdateRound, c.UpdateReasons, podUpdateRound, want)
	}
	if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) > 0 {
		t.Errorf("the sweep ended the round as one over drift that drains: %v", ended)
	}
}

func TestARoundOpenAtBootThatAStartWaitsOnGoesOnByIssueAndAtALaunch(t *testing.T) {
	t.Parallel()
	const olderReasons = "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	image := driftOf(runtime.DriftImage)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(claim.Agent(checkerRole), checkerRole, checkerRole, runtime.PodLack{Role: true}, podUpdatePod)}}.String()
	for _, tc := range []struct {
		name    string
		member  podUpdateRole
		byIssue bool
		read    func(*podUpdateRig)
	}{
		{name: "by the issue", member: podlessMember(claim.RoleImplementer, supervise.StateLaunching, false), byIssue: true,
			read: func(r *podUpdateRig) { r.tick() }},
		{name: "at a launch", member: releasedUnasked(claim.RoleImplementer), read: func(r *podUpdateRig) {
			if _, err := r.s.roundPodEndsAtLaunch(r.ctx, r.tokens[claim.RoleImplementer], podUpdatePod, roundTestRepository); err != nil {
				r.t.Fatalf("the launch's reading of the round: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			member := tc.member
			member.round, member.reasons = podUpdateRound, olderReasons
			rig := podBuiltBeforeChecker(t, member)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.rt.ScriptIssuePodDrift(podUpdateIssue, image)
			rig.startWaits(checkerRole, checkerWaits, true)
			tc.read(rig)
			rig.awaitPosted(claim.RoleImplementer)

			if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) > 0 {
				t.Errorf("the reading ended the round as one over drift that drains: %v", ended)
			}
			for _, kept := range rig.launchKeptBecause(claim.RoleImplementer) {
				if strings.Contains(kept, "keep working under") {
					t.Errorf("the launch kept the pod %q, want no keep for drift that drains: a start waits on the pod", kept)
				}
			}
			if tc.byIssue {
				wantReplacedByIssueUnder(t, rig, want)
				return
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
				t.Errorf("the implementer records round %q for %q, want its reasons written again as %q, with no mark of a drift that breaks",
					c.UpdateRound, c.UpdateReasons, want)
			}
		})
	}
}

// wantReplacedByIssueUnder waits for the replacement by issue of a round whose pod no claim records, and checks that
// the replacement's line names the reasons want. In these tests nothing holds that pod: a due pod update asks no
// role, and no claim records a process in the pod or a launch that waits on it. A sweep skips the replacement only
// while a member's machine is in a decision, as it may be while it takes the reasons that the same sweep wrote again.
// So the round ends with the replacement, and the reasons are read from the replacement's line, not from the claim.
func wantReplacedByIssueUnder(t *testing.T, rig *podUpdateRig, want string) {
	t.Helper()
	rig.awaitIssueReplacement("under the round's reasons written again")
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["byIssue"] != true || lines[0]["reasons"] != want {
		t.Errorf("the replacement was logged as %+v, want one replacement by issue under the reasons %q", lines, want)
	}
}

func TestAStartOpensARoundOnlyAfterItBeginsWaitingOnThePod(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	row := rig.startWaits(checkerRole, "the lane could not read the issue", false)
	rig.clock.advance(time.Minute)
	rig.tick()
	rig.noRoundOver("while no start waits on the pod", claim.RoleImplementer)

	rig.clock.advance(time.Minute)
	rig.startTried(row, checkerWaits, true)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.wantPodWaitToldNothing("the round opened")
}

func TestAStartsWaitKeepsItsDateAcrossARestart(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaits(checkerRole, checkerWaits, true)
	starts, err := rig.s.startsWaitingForPod(rig.ctx)
	if err != nil || len(starts[podUpdateIssue]) != 1 {
		t.Fatalf("before restart, waiting starts = %+v, %v, want one", starts, err)
	}
	rig.clock.advance(time.Minute)
	next := rig.restart()
	got, err := next.s.startsWaitingForPod(next.ctx)
	if err != nil || !slices.Equal(got[podUpdateIssue], starts[podUpdateIssue]) {
		t.Fatalf("after restart, waiting starts = %+v, %v, want %+v", got, err, starts)
	}
}

func TestAWaitingStartForAnAdditionalSlotOpensItsRound(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{"implementer-2": podUpdatePod}}}, readyWorker(claim.RoleImplementer))
	rig.clock.advance(time.Minute)
	rig.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
}

func TestSlotAndRoleWaitsAreDatedAndNamed(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 5, 3, 0, 0, 0, time.UTC)
	implementer := claim.Agent(claim.RoleImplementer)
	for _, tc := range []struct {
		name  string
		pod   podFacts
		start record.WaitingStart
		want  runtime.PodLack
	}{
		{name: "a role the pod lacks", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
			start: record.WaitingStart{Role: checkerRole, Slot: claim.Agent(checkerRole)},
			want:  runtime.PodLack{Role: true}},
		{name: "a slot the pod lacks", pod: podFacts{lacks: map[claim.Role]string{"implementer-2": podUpdatePod}},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: "implementer-2"},
			want:  runtime.PodLack{Slot: true}},
		{name: "a role and a slot the pod holds", pod: podFacts{lacks: map[claim.Role]string{checkerRole: podUpdatePod}},
			start: record.WaitingStart{Role: claim.RoleImplementer, Slot: implementer}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := tc.pod.over(fake.NewRuntime())
			s := &supervision{runtime: rt, log: quietLogger()}
			start := tc.start
			start.Since = since
			waiting := []record.WaitingStart{start}
			dated := waitBegan(rt, podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{})
			named := s.waitingRoles(podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{})
			if !tc.want.Any() {
				if !dated.IsZero() || len(named) != 0 {
					t.Errorf("waitBegan = %s and waitingRoles = %+v, want neither to read a wait: the pod lacks nothing of %+v", dated, named, start)
				}
				return
			}
			if !dated.Equal(since) {
				t.Errorf("waitBegan = %s, want the start's own %s: the pod lacks %+v of it", dated, since, tc.want)
			}
			want := []podWaiter{{role: start.Role, slot: start.Slot, lack: tc.want}}
			if !slices.Equal(named, want) {
				t.Errorf("waitingRoles = %+v, want %+v: the wait waitBegan dates, with what the pod lacks of it", named, want)
			}
		})
	}
}

func TestABootReadingByIssueReadsThePlansSlotDriftAndAPersistedSlotWait(t *testing.T) {
	t.Parallel()
	member := releasedUnasked(claim.RoleImplementer)
	member.round, member.reasons = podUpdateRound, "slots architect, now architect"
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	slot := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{
		paused: func() (int64, bool) { return 1, true },
		pod: podFacts{
			lacks:      map[claim.Role]string{"implementer-2": podUpdatePod},
			slotsDrift: func(string, string) (runtime.DriftReasons, error) { return runtime.DriftReasons{slot}, nil },
		},
	}, member)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.startWaitsClaim(claim.RoleImplementer, second, implementerWaits, true)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	rig.tick()
	rig.awaitPosted(claim.RoleImplementer)
	c := rig.claimOf(claim.RoleImplementer)
	waitReason := waitingStartReason("implementer-2", claim.RoleImplementer, claim.RoleImplementer, runtime.PodLack{Slot: true}, podUpdatePod)
	for _, want := range []string{slot.Text, waitReason} {
		if !strings.Contains(c.UpdateReasons, want) {
			t.Errorf("the boot reading records reasons %q, want it to name %q", c.UpdateReasons, want)
		}
	}
	if c.UpdateRound != podUpdateRound || runtime.Breaks(c.UpdateReasons) {
		t.Errorf("the round after the boot reading = %q reasons %q, want it kept open %q over drift that only drains", c.UpdateRound, c.UpdateReasons, podUpdateRound)
	}
	if asked := rig.byIssueAsks(); len(asked) != 0 {
		t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing while the project is paused", asked)
	}
}

const launchKeptLine = "supervise: a launch goes into the pod of an update round that keeps its pod"

func (r *podUpdateRig) launchKeptBecause(role claim.Role) []string {
	r.t.Helper()
	var reasons []string
	for _, line := range loggedLines(r.t, r.logs.String(), launchKeptLine) {
		if line["claim"] == string(r.tokens[role]) {
			reasons = append(reasons, fmt.Sprint(line["reason"]))
		}
	}
	return reasons
}
