package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestPodUpdateEndsARoundOverAPodItsClaimsNoLongerRecord(t *testing.T) {
	t.Parallel()
	const (
		waiting    = "LEGION-485"
		waitingPod = "2e7c9a41-6b0d-4f58-a3c2-91d4e8b07f63"
		held       = "outbox:7"
	)
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod, round: podUpdateRound, reasons: podUpdateDrift, signalled: true, left: podUpdateRound},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod},
		podUpdateRole{role: claim.RoleReviewer, state: supervise.StateReady, session: true, contract: api.DaemonAPIVersion(),
			pod: podUpdateReplacementPod},
	)
	rig.drifts(podUpdateDrift)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	waitingToken := rig.driftingIssue(waiting, waitingPod)

	implementer := rig.tokens[claim.RoleImplementer]
	rig.handle(claim.RoleImplementer, supervise.RequestDeliver{Claim: implementer, ID: held,
		Task: "Carry the implementation on.", Phase: phase.Implementing, Generation: 1})
	rig.settle(claim.RoleImplementer)
	conn := rig.workers[claim.RoleImplementer]
	if sent := promptsOf(conn, held); len(sent) != 0 {
		t.Fatalf("the implementer was sent %+v while it stood in the round it answered, want the task held", sent)
	}

	rig.tick()

	rig.awaitClaim(claim.RoleImplementer, "its round over the pod that went to end at the sweep that read the claims recording another pod",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	stored, err := rig.sup.EveryClaimOfProject(rig.ctx)
	if err != nil {
		t.Fatalf("read the claims the store holds: %v", err)
	}
	for _, c := range stored {
		if c.Issue == podUpdateIssue && c.UpdateRound != "" {
			t.Errorf("the store holds the %s in round %q after the sweep, want no claim of %s in a round",
				c.Role, c.UpdateRound, podUpdateIssue)
		}
	}
	rig.settle(claim.RoleImplementer)
	if sent := promptsOf(conn, held); len(sent) == 0 {
		t.Fatalf("the implementer was sent %+v once its round ended, want the task the round held back", conn.Prompts())
	}
	// The round asked no role to push, so the issue is told that the member, which registered in the
	// pod that went, may have lost what it had not pushed.
	if messages := rig.messages(); len(messages) != 1 || !strings.Contains(messages[0], string(implementer)) {
		t.Errorf("the issue was written %q, want one notice naming the implementer of the round over the pod that went", messages)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %d times for a pod that is already gone", len(calls))
	}

	rig.tick()

	testwait.Eventually(t, waiting+" to hold the round over its own pod", func() bool {
		return rig.machineClaim(waitingToken).UpdateRound == supervise.PodRound(waitingPod)
	})
	rounds := rig.s.podUpdateRoundsView()
	if !slices.Equal(rounds.InRound, []string{waiting}) || !slices.Equal(rounds.WaitingOnMaxOpenRounds, []string{podUpdateIssue}) {
		t.Errorf("the next sweep recorded in a round %v and waiting on the open-round limit %v, want %s in its round and %s waiting for its own over the pod in its place",
			rounds.InRound, rounds.WaitingOnMaxOpenRounds, waiting, podUpdateIssue)
	}
}

// waitsForThePod ends the role's process and refuses its next start with a wait for the round of the pod, until let is called.
func (r *podUpdateRig) waitsForThePod(role claim.Role) (let func()) {
	r.t.Helper()
	token := r.tokens[role]
	var goes atomic.Bool
	r.rt.OnResume = func(context.Context) error {
		resumes := r.rt.CallsOf("Resume")
		if spec := resumes[len(resumes)-1].Spec; spec.Claim == token && !goes.Load() {
			return awaitingRound(token, podUpdatePod, spec.Generation)
		}
		return nil
	}
	r.diesRefused(role)
	return func() { goes.Store(true) }
}

// TestTheEndOfARoundWhosePodWasReplacedFromOutsideNamesTheMemberThatWaitsForIt has one member of the round wait for the pod
// that went, while the other is back in the new pod. Both ran in the pod that went and can have lost work there.
func TestTheEndOfARoundWhosePodWasReplacedFromOutsideNamesTheMemberThatWaitsForIt(t *testing.T) {
	t.Parallel()
	const waiting, back = claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(waiting), readyWorker(back))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(waiting, podUpdateRound)
	rig.awaitRound(back, podUpdateRound)
	let := rig.waitsForThePod(waiting)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdateReplacementPod)
	rig.displacedInto(back, podUpdateReplacementPod)
	rig.drifts()
	if w, b := rig.claimOf(waiting).UpdateRound, rig.claimOf(back).UpdateRound; w != podUpdateRound || b != podUpdateRound {
		t.Fatalf("premise: the waiting member is in round %q and the one in the new pod in %q, want both in %s", w, b, podUpdateRound)
	}
	rig.intoPod(waiting, podUpdateReplacementPod)
	let()

	for _, role := range []claim.Role{waiting, back} {
		rig.awaitSwept(role, "its round over the pod that went to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.awaitClaim(waiting, "its start in the new pod", func(c supervise.Claim) bool { return podOf(c.Locator) == podUpdateReplacementPod })
	rig.settleAll()
	messages := rig.messages()
	if len(messages) != 1 || !strings.Contains(messages[0], string(rig.tokens[waiting])) || !strings.Contains(messages[0], string(rig.tokens[back])) {
		t.Fatalf("the issue was written %q, want one message that names both members of the round, %s and %s", messages, rig.tokens[waiting], rig.tokens[back])
	}
}

// TestALaunchThatReplacedThePodOfAWaitingMembersRoundFinishesItsRecord has the launch of a worker outside the round replace
// the pod that the round's only member waits for. The record of that replacement is finished with the round.
func TestALaunchThatReplacedThePodOfAWaitingMembersRoundFinishesItsRecord(t *testing.T) {
	t.Parallel()
	const waiting, launching = claim.RoleImplementer, claim.RoleTester
	member := readyWorker(waiting)
	member.round, member.reasons, member.signalled = podUpdateRound, podUpdateDrift, true
	rig := newPodUpdateRig(t, member, queuedRole(launching))
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	let := rig.waitsForThePod(waiting)
	rig.intoRoundPod(launching)
	rig.handle(launching, rig.lookStart(launching))
	pod := podOf(rig.claimOf(launching).Locator)
	if records, round := rig.replacementRecords(), rig.claimOf(launching).UpdateRound; pod == "" || pod == podUpdatePod || records != 1 || round != "" {
		t.Fatalf("premise: the launch came up in pod %q in round %q and left %d records of a replacement, want a new pod, no round and one record", pod, round, records)
	}
	rig.registerInto(launching, pod)
	rig.intoPod(waiting, pod)
	let()

	rig.awaitSwept(waiting, "its round over the replaced pod to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.tick()
	rig.tick()
	rig.settleAll()
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("%d records of the launch's replacement stand after its round ended, want none", records)
	}
	wantRoundPodEnd(t, rig, "atLaunch")
}

// TestAWorkerOutsideARoundThatCannotEndStartsInTheNewPod has the message about the pod that went refused, so the round over
// it stays open for its member. A worker outside the round that waits for the same pod starts in the new one all the same.
func TestAWorkerOutsideARoundThatCannotEndStartsInTheNewPod(t *testing.T) {
	t.Parallel()
	const waiting, outside, running = claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer
	member := readyWorker(waiting)
	member.round, member.reasons, member.signalled = podUpdateRound, podUpdateDrift, true
	rig := newPodUpdateRig(t, member, readyWorker(outside), podUpdateRole{role: running, state: supervise.StateReady, session: true,
		contract: api.DaemonAPIVersion(), pod: podUpdateReplacementPod})
	var starts atomic.Bool
	rig.rt.OnResume = func(context.Context) error {
		resumes := rig.rt.CallsOf("Resume")
		if spec := resumes[len(resumes)-1].Spec; !starts.Load() {
			return awaitingRound(spec.Claim, podUpdatePod, spec.Generation)
		}
		return nil
	}
	rig.diesRefused(waiting)
	rig.diesRefused(outside)
	rig.drifts()
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdateReplacementPod)
	rig.intoPod(outside, podUpdateReplacementPod)
	starts.Store(true)
	writes, refusals := rig.s.plan.enqueue, 0
	rig.s.plan.enqueue = func(context.Context, string, ...record.OutboxPayload) (bool, error) {
		refusals++
		return false, errors.New("the store refuses the message")
	}

	rig.tick()

	rig.awaitClaim(outside, "its start in the new pod", func(c supervise.Claim) bool { return podOf(c.Locator) == podUpdateReplacementPod })
	if c := rig.claimOf(waiting); refusals != 1 || c.UpdateRound != podUpdateRound || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("after %d refused messages the member is in round %q and waits on %q; want one refusal, and the member in round %s and on the pod that went",
			refusals, c.UpdateRound, podOf(c.AwaitsPod), podUpdateRound)
	}
	rig.s.plan.enqueue = writes
	rig.intoPod(waiting, podUpdateReplacementPod)
	rig.awaitSwept(waiting, "its round over the pod that went to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.awaitClaim(waiting, "its start in the new pod", func(c supervise.Claim) bool { return podOf(c.Locator) == podUpdateReplacementPod })
	if messages := rig.messages(); len(messages) != 1 || !strings.Contains(messages[0], string(rig.tokens[waiting])) {
		t.Fatalf("the issue was written %q, want one message that names the member %s", messages, rig.tokens[waiting])
	}
}

func TestARoundOverAGonePodIsDecidedOnce(t *testing.T) {
	t.Parallel()
	const (
		waiting    = "LEGION-485"
		waitingPod = "2e7c9a41-6b0d-4f58-a3c2-91d4e8b07f63"
	)
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig, ends := newPodUpdateRigCountingEnds(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.s.cfg.PodUpdateMaxOpenRounds = new(1)
	waitingToken := rig.driftingIssue(waiting, waitingPod)

	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	var release func()
	rig.s.runtime = &podReplacedThen{Runtime: rig.rt, then: func() {
		rig.podGone()
		release = rig.holdRelaunch(claim.RoleTester, true, podUpdateReplacementPod)
	}}
	rig.awaitReplacement(1, "once every worker of the round answered")
	if release == nil {
		t.Fatal("the replacement was made without the relaunch it holds")
	}
	rig.awaitClaim(claim.RoleImplementer, "the end to reach the implementer",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })

	for sweep := 1; sweep <= 5; sweep++ {
		rig.tick()
		if sweep == 1 {
			testwait.Eventually(t, waiting+" to open its round in the slot at the sweep after the replacement", func() bool {
				return rig.machineClaim(waitingToken).UpdateRound == supervise.PodRound(waitingPod)
			})
		}
		if rounds := rig.s.podUpdateRoundsView(); slices.Contains(rounds.InRound, podUpdateIssue) {
			t.Errorf("sweep %d after the replacement recorded %s in a round (%v), want it in none: the sweep ended its round",
				sweep, podUpdateIssue, rounds.InRound)
		}
	}
	if round := rig.storedRound(claim.RoleTester); round != podUpdateRound {
		t.Fatalf("the tester's claim records round %q after the five sweeps, want %s: its machine is relaunching and has not taken the end",
			round, podUpdateRound)
	}
	if n := rig.endsLogged(podUpdateRound); n != 1 {
		t.Errorf("the sweep logged the end of the round %d times, want once", n)
	}
	if lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine); len(lines) != 1 {
		t.Errorf("the sweep logged the replacement %d times, want once: %+v", len(lines), lines)
	}
	if calls := rig.replacements(); len(calls) != 1 {
		t.Errorf("ReplacePod called %d times, want once", len(calls))
	}

	release()
	for _, role := range roles {
		rig.awaitPosted(role)
		if c := rig.claimOf(role); c.UpdateRound != "" {
			t.Errorf("the %s is in round %q once its machine took what was posted to it, want none", role, c.UpdateRound)
		}
		if n := ends.of(rig.tokens[role]); n != 1 {
			t.Errorf("the %s's machine took %d ends of the round, want one", role, n)
		}
	}
}

func TestAnUnansweredRoundOverAGonePodIsDecidedOnce(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleTester, "a1b2c3d")
	rig.settleAll()

	release := rig.holdRelaunch(claim.RoleImplementer, false, podUpdateReplacementPod)
	rig.podGone()
	for range 5 {
		rig.tick()
	}

	if round := rig.storedRound(claim.RoleImplementer); round != podUpdateRound {
		t.Fatalf("the implementer's claim records round %q after the five sweeps, want %s: its machine is relaunching and has not taken the end",
			round, podUpdateRound)
	}
	rig.wantRoundGone(podNotThereOverLine, podUpdateRound, podUpdatePod, claim.RoleImplementer)

	release()
	rig.awaitPosted(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("the implementer is in round %q once its machine took what was posted to it, want none", c.UpdateRound)
	}
}

// wantRoundGone checks the end of a round whose pod went. The round asks no role to push, so each
// worker of the round in the pod is told lost, whatever it answered; with none, nothing is written.
func (r *podUpdateRig) wantRoundGone(line, round, pod string, _ ...claim.Role) map[string]any {
	r.t.Helper()
	ended := r.wantGoneRoundLog(line, round, pod)
	if len(lineNames(ended, "inPod")) > 0 {
		ended, _ = r.wantReportedPodDeparture(line, round, pod)
		return ended
	}
	if messages := r.messages(); len(messages) != 0 {
		r.t.Fatalf("the issue received an unexpected message after pod disappearance: %q", messages)
	}
	return ended
}

func (r *podUpdateRig) wantGoneRoundLog(line, round, pod string) map[string]any {
	r.t.Helper()
	ended := loggedLines(r.t, r.logs.String(), line)
	if len(ended) != 1 || ended[0]["round"] != round || ended[0]["pod"] != pod {
		r.t.Fatalf("round ends = %+v, want one for %s of pod %s", ended, round, pod)
	}
	return ended[0]
}

func TestARoundOverAGonePodIsEndedAgainAfterARestart(t *testing.T) {
	t.Parallel()
	const overAPodInItsPlace = podWentOverLine
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	rig, ends := newPodUpdateRigCountingEnds(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
		rig.signal(role, "a1b2c3d")
	}
	rig.settleAll()

	release := rig.holdRelaunch(claim.RoleTester, false, podUpdateReplacementPod)
	rig.podGone()
	rig.tick()
	rig.awaitClaim(claim.RoleImplementer, "the end to reach the implementer",
		func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.tick()
	if n := rig.endsLogged(podUpdateRound); n != 1 {
		t.Fatalf("the first daemon logged the end of the round %d times, want once", n)
	}

	rig.sup.halt()
	release()
	rig.displacedInto(claim.RoleImplementer, podUpdateReplacementPod)
	if n := ends.of(rig.tokens[claim.RoleTester]); n != 0 {
		t.Fatalf("the tester's machine took %d ends before the restart, want none", n)
	}

	next := rig.restart()
	next.s.log = rig.log
	if round := next.storedRound(claim.RoleTester); round != podUpdateRound {
		t.Fatalf("the tester's claim records round %q at the boot, want %s: the store keeps the round the end never reached", round, podUpdateRound)
	}

	next.tick()
	next.awaitPosted(claim.RoleTester)
	if c := next.claimOf(claim.RoleTester); c.UpdateRound != "" {
		t.Fatalf("the tester is in round %q after the new daemon's first sweep, want none: that daemon ends the round once more", c.UpdateRound)
	}
	for range 3 {
		next.tick()
	}
	next.awaitPosted(claim.RoleTester)

	if n := ends.of(rig.tokens[claim.RoleTester]); n != 1 {
		t.Errorf("the tester's machine took %d ends of the round, want the one the new daemon made", n)
	}
	if lines := loggedLines(t, rig.logs.String(), overAPodInItsPlace); len(lines) != 1 {
		t.Errorf("the new daemon logged the end of the round over the pod in its place %d times, want once: %+v", len(lines), lines)
	}
	if n := next.endsLogged(podUpdateRound); n != 2 {
		t.Errorf("the two daemons logged the end of the round %d times, want once each", n)
	}
}

func (r *podUpdateRig) driftingIssue(key, pod string) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, key, claim.RoleImplementer)
	seedWorkflowTree(r.t, r.pool.Config().ConnString(), podUpdateProject, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "The issue a limit holds back", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
	}, supervise.Claim{
		Token: token, Project: podUpdateProject, Tree: key, Issue: key, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateReady, PluginContract: api.DaemonAPIVersion(),
		Session: "ses_" + key, SessionFile: "/sessions/" + key + ".jsonl",
		Locator: podUpdateLocator(token, key, pod),
	})
	stored, err := r.sup.IssueClaims(r.ctx, key)
	if err != nil {
		r.t.Fatalf("read the claims of %s: %v", key, err)
	}
	seeded := slices.DeleteFunc(stored, func(c supervise.Claim) bool { return c.Token != token })
	if len(seeded) != 1 {
		r.t.Fatalf("the store holds %d claims of %s's implementer, want the one seeded", len(seeded), key)
	}
	if _, err := r.sup.restore(r.ctx, seeded); err != nil {
		r.t.Fatalf("restore the claim of %s: %v", key, err)
	}
	r.conns.Register(token, fake.NewConn())
	r.rt.ScriptPodDrift(token, breaking(podUpdateDrift)...)
	// The issue's implementer reports a running subagent, so a round over its pod stays open: the
	// round asks no role anything, and only such a hold keeps it.
	if known, err := r.st.PutClaimActivity(r.ctx, token, 1, claim.SessionActivity{
		At: r.clock.Now().UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}},
	}); err != nil || !known {
		r.t.Fatalf("report the running subagent of %s's implementer: known %v, %v", key, known, err)
	}
	r.podAwaited = true
	return token
}

func (r *podUpdateRig) machineClaim(token claim.Token) supervise.Claim {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("%s is not supervised", token)
	}
	return m.Claim()
}

type podUpdateEnds struct {
	mu    sync.Mutex
	taken map[claim.Token]int
}

func (e *podUpdateEnds) count(token claim.Token, ev supervise.Event) {
	if _, ended := ev.(supervise.PodUpdateEnded); !ended {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.taken[token]++
}

func (e *podUpdateEnds) of(token claim.Token) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.taken[token]
}

func newPodUpdateRigCountingEnds(t *testing.T, roles ...podUpdateRole) (*podUpdateRig, *podUpdateEnds) {
	t.Helper()
	ends := &podUpdateEnds{taken: map[claim.Token]int{}}
	return newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: ends.count}, roles...), ends
}

var podUpdateEndLines = []string{
	podUpdateReplacedLine,
	podWentOverLine,
	podNotThereOverLine,
}

func (r *podUpdateRig) endsLogged(round string) int {
	r.t.Helper()
	ended := 0
	for _, line := range podUpdateEndLines {
		for _, logged := range loggedLines(r.t, r.logs.String(), line) {
			if logged["issue"] == podUpdateIssue && logged["round"] == round {
				ended++
			}
		}
	}
	return ended
}

func (r *podUpdateRig) storedRound(role claim.Role) string {
	r.t.Helper()
	for _, c := range r.snapshot() {
		if c.Token == r.tokens[role] {
			return c.UpdateRound
		}
	}
	r.t.Fatalf("the store holds no claim of the %s", role)
	return ""
}

func (r *podUpdateRig) holdRelaunch(role claim.Role, displaced bool, pod string) (release func()) {
	r.t.Helper()
	token := r.tokens[role]
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to end", role)
	}
	holding, let := r.holdNextResume(role, pod)
	r.sup.post(token, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: r.clock.Now(), Detail: "the process ended with its pod", Displaced: displaced,
	}})
	testwait.Receive(r.t, "the "+string(role)+"'s relaunch to reach Resume", holding)
	return func() {
		r.t.Helper()
		let()
		r.registerInto(role, pod)
	}
}

func (r *podUpdateRig) awaitPosted(role claim.Role) {
	r.t.Helper()
	r.awaitPostedOf(r.tokens[role], "the "+string(role)+"'s machine")
}

func (r *podUpdateRig) awaitPostedOf(token claim.Token, who string) {
	r.t.Helper()
	done := make(chan struct{})
	r.sup.drained(token, done)
	testwait.Receive(r.t, who+" to decide what was posted to it", done)
}

type podReplacedThen struct {
	*fake.Runtime
	then func()
	once sync.Once
}

func (r *podReplacedThen) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if err := r.Runtime.ReplacePod(ctx, k, due); err != nil {
		return err
	}
	r.once.Do(r.then)
	return nil
}
