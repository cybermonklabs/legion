package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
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

func TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaits(checkerRole, checkerWaits, true)
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)

	rig.tick()
	rig.answerAskedRound(claim.RoleImplementer)
	rig.roundEndsKept("over a workspace that holds an unpushed commit", claim.RoleImplementer)
	if reason, pod := rig.keptReason(); reason != pods.DeclineUnpushedWork || pod != podUpdatePod {
		t.Fatalf("the decline row reads %q of pod %q, want unpushed_work of the round's pod %s", reason, pod, podUpdatePod)
	}
	rig.noRoundOver("while the round's keep of the pod stands and the checker's start still waits", claim.RoleImplementer)
	if reads := rig.workspaceReads(); reads != 1 {
		t.Fatalf("the workspace was read %d times while the keep stands, want once, before the round's replacement", reads)
	}

	rig.turn(claim.RoleImplementer, func() { rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean) })
	rig.answerAskedRound(claim.RoleImplementer)
	rig.awaitReplacement(1, "once a turn of the implementer pushed the commit and the round opened again")
}

func TestARoundOpenAtBootThatAStartWaitsOnGoesOn(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.reasons = podUpdateRound, "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	rig := podBuiltBeforeChecker(t, member)
	image := driftOf(runtime.DriftImage)
	rig.driftsBy(image)
	rig.startWaits(checkerRole, checkerWaits, true)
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
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
				t.Errorf("the implementer records round %q for %q, want its reasons written again as %q, with no mark of a drift that breaks",
					c.UpdateRound, c.UpdateReasons, want)
			}
			if asked := rig.byIssueAsks(); tc.byIssue && len(asked) != 0 {
				t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing: the round's member holds an unanswered ask", asked)
			}
		})
	}
}

func TestAStartThatBeganToWaitAfterADeclineOpensTheRoundWhateverItsRowsAge(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	row := rig.startWaits(checkerRole, "the lane could not read the issue", false)
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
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
	for _, writer := range declineWriters {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
			rig.startWaits(checkerRole, checkerWaits, true)
			rig.clock.advance(time.Minute)
			writer.write(rig, rig.clock.Now())
			rig.noRoundOver("while "+writer.name+" read after the start began to wait stands", claim.RoleImplementer)

			next := rig.restart()
			for _, token := range next.tokens {
				next.rt.ScriptPodDrift(token)
				next.rt.ScriptPodRepository(token, podUpdateRepo)
			}
			next.clock.advance(time.Minute)
			next.noRoundOver("after the restart, while "+writer.name+" read after the start began to wait stands", claim.RoleImplementer)
		})
	}
}

func TestAStartWaitingOnReviewCommitsOpensItsPodsUpdateRound(t *testing.T) {
	t.Parallel()
	const role = claim.Role("critic")
	for _, tc := range []struct {
		name      string
		made      sandbox.PodContract
		wantRound bool
	}{
		{name: "the same pod lacks review commits", made: belowReviewCommits(podUpdatePod), wantRound: true},
		{name: "the pod prepares review commits", made: sandbox.PodContract{Pod: podUpdatePod, Recorded: strconv.Itoa(api.DaemonAPIReviewRoles()), Present: true}},
		{name: "another live pod lacks review commits", made: belowReviewCommits(podUpdateReplacementPod)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: tc.made}}, readyWorker(claim.RoleImplementer))
			reason, _ := sandboxContracts().ReviewRolesGap(belowReviewCommits(podUpdatePod), role)
			rt := rig.s.runtime
			_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{role: stepplan.TypeReview}, nil)
			token := agentClaimToken(t, podUpdateIssue, "critic-2")
			row := rig.startWaitsOn(role, token, "transient error", false)
			rig.clock.advance(time.Minute)
			declineWriters[0].write(rig, rig.clock.Now())
			rig.clock.advance(time.Minute)
			since := rig.clock.Now()
			rig.startTried(row, reason.Text, true)
			rig.clock.advance(time.Minute)

			waiting, err := rig.s.startsWaitingForPod(rig.ctx)
			if err != nil {
				t.Fatalf("read the persisted review-commits wait: %v", err)
			}
			starts := waiting[podUpdateIssue]
			if len(starts) != 1 || starts[0].Role != role || starts[0].Slot != "critic-2" || !starts[0].Since.Equal(since) {
				t.Fatalf("persisted starts = %+v, want the critic-2 start waiting since %s", starts, since)
			}
			if lack := startPodLack(rt, podUpdateIssue, podUpdatePod, starts[0].Slot, role, podPlanRoles{}); lack.Any() {
				t.Fatalf("the pod lacks %+v, want its role and slot supported", lack)
			}
			wantSince := time.Time{}
			if tc.wantRound {
				wantSince = since
			}
			plans := rig.s.readPodPlanRoles(rig.ctx, podUpdateIssue, starts, nil)
			if got := waitBegan(rt, podUpdateIssue, podUpdatePod, nil, starts, plans, nil); !got.Equal(wantSince) {
				t.Fatalf("waitBegan = %s, want %s from the persisted start's Since", got, wantSince)
			}
			if !tc.wantRound {
				rig.sweepsSettled(3)
				rig.wantNoRound(tc.name)
				return
			}
			rig.tick()
			c := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
			if c.UpdateReasons != reason.Text || podOf(c.Locator) != podUpdatePod {
				t.Fatalf("round %s at %+v records %q, want the round of pod %s for %q",
					c.UpdateRound, c.Locator, c.UpdateReasons, podUpdatePod, reason.Text)
			}
		})
	}
}

func TestASlotWaitOutdatesAStandingDecline(t *testing.T) {
	t.Parallel()
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{lacks: map[claim.Role]string{"implementer-2": podUpdatePod}}}, readyWorker(claim.RoleImplementer))
	declineWriters[0].write(rig, rig.clock.Now())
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
			dated := waitBegan(rt, podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{}, nil)
			named := s.waitingRoles(podUpdateIssue, podUpdatePod, nil, waiting, podPlanRoles{}, nil)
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
	member := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
	member.round, member.reasons = podUpdateRound, "slots architect, now architect"
	second := agentClaimToken(t, podUpdateIssue, "implementer-2")
	slot := runtime.DriftReason{Kind: runtime.DriftRoles, Text: "slots architect, now architect, implementer-2"}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{
		lacks:      map[claim.Role]string{"implementer-2": podUpdatePod},
		slotsDrift: func(string, string) (runtime.DriftReasons, error) { return runtime.DriftReasons{slot}, nil },
	}}, member)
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
		t.Errorf("the runtime was asked to replace the pod by issue %+v, want nothing: the round's member holds an unanswered ask", asked)
	}
}

func TestABootReadingByIssueGivesAReviewRoleItsReviewCommitsReason(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	made := belowReviewCommits(podUpdatePod)
	reason, _ := sandboxContracts().ReviewRolesGap(made, critic)
	member := queuedRole(critic)
	member.round, member.reasons = podUpdateRound, reason.Text
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: made}}, member)
	_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	rig.tick()
	rig.awaitIssueReplacement("the review role's round found open at the boot")
	rig.awaitRound(critic, "")
}

func TestAReviewOnlyClaimWaitOutdatesADeclineWithoutDatingAnOlderUnrelatedWait(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	for _, tc := range []struct {
		name    string
		planned stepplan.Type
		reviews bool
	}{
		{name: "the plan's review role", planned: stepplan.TypeReview, reviews: true},
		{name: "the plan's testing role", planned: stepplan.TypeTesting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			made := belowReviewCommits(podUpdatePod)
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: made}}, readyWorker(claim.RoleImplementer), readyWorker(critic))
			reason, _ := sandboxContracts().ReviewRolesGap(made, critic)
			rt := rig.s.runtime
			planned := map[claim.Role]stepplan.Type{critic: tc.planned}
			_, rig.s.planRole = planRolesFixture(podUpdateIssue, planned, nil)

			rig.drifts(podUpdateExchangeDrift)
			rig.refuseUntilReplaced(claim.RoleImplementer)
			unrelatedSince := rig.clock.Now()
			rig.diesRefused(claim.RoleImplementer)
			rig.driftsBy()
			unrelated := rig.claimOf(claim.RoleImplementer)
			if !unrelated.AwaitsPodSince.Equal(unrelatedSince) {
				t.Fatalf("unrelated wait began at %s, want %s", unrelated.AwaitsPodSince, unrelatedSince)
			}
			if got := waitBegan(rt, podUpdateIssue, podUpdatePod, []supervise.Claim{unrelated}, nil, podPlanRoles{}, nil); !got.IsZero() {
				t.Errorf("unrelated launch wait dates the round at %s, want no date", got)
			}

			rig.clock.advance(time.Minute)
			declinedAt := rig.clock.Now()
			declineWriters[0].write(rig, declinedAt)
			refuse := func(method string) func(context.Context) error {
				return func(context.Context) error {
					calls := rig.rt.CallsOf(method)
					spec := calls[len(calls)-1].Spec
					if spec.Claim != rig.tokens[critic] {
						return nil
					}
					return &runtime.AwaitingPodRound{
						Pod: awaitedLocator(spec.Claim, podUpdatePod, spec.Generation), Reason: reason.Text}
				}
			}
			rig.rt.OnSpawn, rig.rt.OnResume = refuse("Spawn"), refuse("Resume")
			rig.clock.advance(time.Minute)
			reviewSince := rig.clock.Now()
			rig.diesRefused(critic)
			review := rig.claimOf(critic)
			if review.Locator != nil || podOf(review.AwaitsPod) != podUpdatePod || !review.AwaitsPodSince.Equal(reviewSince) {
				t.Fatalf("critic has process %+v and awaits %+v since %s; want pod %s since %s",
					review.Locator, review.AwaitsPod, review.AwaitsPodSince, podUpdatePod, reviewSince)
			}
			if lack := startPodLack(rt, podUpdateIssue, podUpdatePod, review.Slot(), critic, podPlanRoles{}); lack.Any() {
				t.Fatalf("pod lacks %+v, want the critic's role and slot supported", lack)
			}
			waiting, err := rig.s.startsWaitingForPod(rig.ctx)
			if err != nil {
				t.Fatalf("read persisted waiting starts: %v", err)
			}
			if starts := waiting[podUpdateIssue]; len(starts) != 0 {
				t.Fatalf("persisted waiting starts = %+v, want none", starts)
			}
			claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read persisted claims: %v", err)
			}
			_, groups := rig.sup.podUpdateGroups(claims)
			group := groups[podUpdateIssue]
			declined, stands, err := rig.s.podKeepStands(rig.ctx, podUpdateIssue, podUpdatePod, group, time.Time{}, rig.clock.Now())
			if err != nil || !stands || !declined.At.Equal(declinedAt) {
				t.Fatalf("decline = %+v, stands=%t, error=%v; want the standing decline at %s", declined, stands, err, declinedAt)
			}
			plans := rig.s.readPodPlanRoles(rig.ctx, podUpdateIssue, nil, podClaimRoles(group))
			wantSince := time.Time{}
			if tc.reviews {
				wantSince = reviewSince
			}
			if got := waitBegan(rt, podUpdateIssue, podUpdatePod, group, nil, plans, nil); !got.Equal(wantSince) {
				t.Errorf("%s's wait began at %s, want %s", tc.name, got, wantSince)
			}
			rig.sweepsSettled(1)
			if !tc.reviews {
				rig.wantNoRound(tc.name)
				return
			}
			opened := rig.claimOf(critic)
			if opened.UpdateRound != podUpdateRound || opened.UpdateReasons != reason.Text {
				t.Fatalf("critic records round %q for %q, want %q for %q", opened.UpdateRound, opened.UpdateReasons, podUpdateRound, reason.Text)
			}
			rig.wantPodWaitToldNothing("the review-only wait opened its round")
		})
	}
}

func liveReviewHoldRig(t *testing.T) (*podUpdateRig, supervise.Claim, runtime.DriftReason) {
	t.Helper()
	const critic = claim.Role("critic")
	made := belowReviewCommits(podUpdatePod)
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{pod: podFacts{made: made}}, readyWorker(claim.RoleImplementer), readyWorker(critic))
	reason, _ := sandboxContracts().ReviewRolesGap(made, critic)
	_, rig.s.planRole = planRolesFixture(podUpdateIssue, map[claim.Role]stepplan.Type{critic: stepplan.TypeReview}, nil)
	rig.s.reviewRolePods = newSupervision(rig.s.cfg, quietLogger(), rig.s.plan, rig.s.runtime, rig.sup, nil, nil).reviewRolePods
	rig.s.holdReviewDeliveries(rig.sup)
	live := rig.claimOf(critic)
	if live.Locator == nil || podOf(live.Locator) != podUpdatePod {
		t.Fatalf("the critic runs at %+v, want a process in %s", live.Locator, podUpdatePod)
	}
	return rig, live, reason
}

func heldDelivery(t *testing.T, rig *podUpdateRig, critic supervise.Claim, source, what string) {
	t.Helper()
	if err := rig.sup.deps.DeliveryWaits(critic, true, source); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("%s to the critic in a pod below the capability = %v, want it held", what, err)
	}
}

func TestAHeldDeliveryToALiveReviewRoleOutdatesAnOlderDecline(t *testing.T) {
	t.Parallel()
	rig, critic, reason := liveReviewHoldRig(t)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.sweepsSettled(1)
	rig.wantNoRound("the decline stands and no delivery waits on the pod")
	rig.wantPodWaitToldNothing("the decline stands and no delivery waits on the pod")

	rig.clock.advance(time.Minute)
	heldAt := rig.clock.Now()
	heldDelivery(t, rig, critic, outboxHoldSource(1), "a delivery")
	claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read persisted claims: %v", err)
	}
	_, groups := rig.sup.podUpdateGroups(claims)
	group := groups[podUpdateIssue]
	plans := rig.s.readPodPlanRoles(rig.ctx, podUpdateIssue, nil, podClaimRoles(group))
	holds := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod)
	if got := waitBegan(rig.s.runtime, podUpdateIssue, podUpdatePod, group, nil, plans, holds); !got.Equal(heldAt) {
		t.Errorf("the held delivery's wait began at %s, want %s", got, heldAt)
	}
	want := []podWaiter{{role: critic.Role, slot: critic.Slot(), reviewCommits: true, held: true}}
	if waiters := rig.s.waitingRoles(podUpdateIssue, podUpdatePod, group, nil, plans, holds); !slices.Equal(waiters, want) {
		t.Errorf("the waits named = %+v, want %+v", waiters, want)
	}
	rig.sweepsSettled(1)
	if opened := rig.claimOf(critic.Role); opened.UpdateRound != podUpdateRound || opened.UpdateReasons != reason.Text {
		t.Fatalf("the critic records round %q for %q, want %q for %q", opened.UpdateRound, opened.UpdateReasons, podUpdateRound, reason.Text)
	}
	rig.wantPodWaitToldNothing("the held delivery opened its round")
}

func TestAReviewHoldEndsWithItsDeliveryAndANewHoldDatesItsOwnWait(t *testing.T) {
	t.Parallel()
	rig, critic, reason := liveReviewHoldRig(t)
	heldDelivery(t, rig, critic, outboxHoldSource(1), "the first delivery")
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.sweepsSettled(1)
	rig.wantNoRound("a decline read after the first hold began")
	told := rig.wantPodWaitToldOnce("a decline read after the first hold began", critic.Role)
	lead := podWaitLead(podUpdateIssue, podUpdatePod, []podWaiter{{role: critic.Role, slot: critic.Slot(), reviewCommits: true, held: true}})
	if !strings.HasPrefix(told, lead) || strings.Contains(told, "cannot start") {
		t.Errorf("the notice reads %q, want it to open with %q and to say nothing cannot start", told, lead)
	}

	(&outbox{supervisor: rig.sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).releaseReviewHold(podUpdateIssue, critic.Token, 1)
	if holds := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod); holds != nil {
		t.Errorf("the holds after the held delivery ended undelivered = %+v, want none", holds)
	}
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.clock.advance(time.Minute)
	heldDelivery(t, rig, critic, outboxHoldSource(2), "the second delivery")
	rig.sweepsSettled(1)
	if opened := rig.claimOf(critic.Role); opened.UpdateRound != podUpdateRound || opened.UpdateReasons != reason.Text {
		t.Fatalf("the critic records round %q for %q, want %q for %q: a decline read between the two holds held the second one's round back",
			opened.UpdateRound, opened.UpdateReasons, podUpdateRound, reason.Text)
	}
}

func TestEachReviewHoldEndsWithItsOwnDelivery(t *testing.T) {
	t.Parallel()
	rig, critic, reason := liveReviewHoldRig(t)
	task := "outbox:41"
	row := int64(42)
	taskAt := rig.clock.Now()
	heldDelivery(t, rig, critic, task, "the machine's pending task")
	rig.clock.advance(time.Minute)
	heldDelivery(t, rig, critic, outboxHoldSource(row), "a held row")
	if got := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod)[critic.Token]; !got.Equal(taskAt) {
		t.Fatalf("with both held, the claim's wait began at %s, want the task's %s", got, taskAt)
	}

	rig.sup.deps.DeliveryHoldEnds(critic, task)
	rowAt := taskAt.Add(time.Minute)
	if got := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod)[critic.Token]; !got.Equal(rowAt) {
		t.Fatalf("after the machine retired its task, the wait began at %s, want the row's %s", got, rowAt)
	}
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.sweepsSettled(1)
	rig.wantNoRound("a decline read after the row's hold began")

	(&outbox{supervisor: rig.sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}).releaseReviewHold(podUpdateIssue, critic.Token, row)
	if holds := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod); holds != nil {
		t.Fatalf("after the row ended undelivered the holds are %+v, want none", holds)
	}
	rig.clock.advance(time.Minute)
	heldDelivery(t, rig, critic, task, "the machine's next task")
	rig.sweepsSettled(1)
	if opened := rig.claimOf(critic.Role); opened.UpdateRound != podUpdateRound || opened.UpdateReasons != reason.Text {
		t.Fatalf("the critic records round %q for %q, want %q for %q: the retired task's moment dated the next hold",
			opened.UpdateRound, opened.UpdateReasons, podUpdateRound, reason.Text)
	}

	rig.s.reviewRolePods.keepOnly(map[string][]supervise.Claim{podUpdateIssue: {{Token: critic.Token, State: supervise.StateQueued}}})
	if holds := rig.s.reviewRolePods.held(podUpdateIssue, podUpdatePod); holds != nil {
		t.Fatalf("after the claim's session ended the holds are %+v, want none", holds)
	}
}

func TestAPodWaitNoticeNamesTheAgentWhereOneRoleWaitsBothWays(t *testing.T) {
	t.Parallel()
	const critic = claim.Role("critic")
	waiters := []podWaiter{
		{role: critic, slot: "critic-2", lack: runtime.PodLack{Role: true}},
		{role: critic, slot: "critic", reviewCommits: true, held: true},
	}
	lead := podWaitLead(podUpdateIssue, podUpdatePod, waiters)
	for _, want := range []string{
		"critic of the agent critic-2 of " + podUpdateIssue + " cannot start.",
		"critic of the agent critic of " + podUpdateIssue + " runs in the pod " + podUpdatePod,
	} {
		if !strings.Contains(lead, want) {
			t.Errorf("the notice opens %q, want it to name %q", lead, want)
		}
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
