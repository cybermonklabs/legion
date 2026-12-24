package daemon

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const podUpdateExchangeDrift = runtime.BreakingDrift + "agent-secrets-exchange (unset), now audience=legion-broker-exchange expiry=3600s path=token"

const podRoundRetry = time.Minute

func awaitedLocator(token claim.Token, pod string, generation uint64) runtime.Locator {
	loc := *podUpdateLocator(token, podUpdateIssue, pod)
	sandbox := *loc.Sandbox
	sandbox.Generation = generation
	loc.Sandbox, loc.Incarnation = &sandbox, runtime.SandboxIncarnation(pod, generation)
	return loc
}

func awaitingRound(token claim.Token, pod string, generation uint64) error {
	return fmt.Errorf("launch %s: %w", token, &runtime.AwaitingPodRound{
		Pod:    awaitedLocator(token, pod, generation),
		Reason: "pod legion-legion-484 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it",
	})
}

func (r *podUpdateRig) refuseUntilReplaced(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	refuse := func(method string) func(context.Context) error {
		return func(context.Context) error {
			if len(r.rt.CallsOf("ReplacePod")) > 0 {
				return nil
			}
			launches := r.rt.CallsOf(method)
			spec := launches[len(launches)-1].Spec
			if spec.Claim != token {
				return nil
			}
			return awaitingRound(token, podUpdatePod, spec.Generation)
		}
	}
	r.rt.OnResume, r.rt.OnSpawn = refuse("Resume"), refuse("Spawn")
}

func (r *podUpdateRig) refusedFirstLaunch(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the %s is not supervised", role)
	}
	if _, err := m.ReleaseUncertainLaunch(r.ctx); err != nil {
		r.t.Fatalf("release the %s's unfinished launch: %v", role, err)
	}
	if err := m.Handle(r.ctx, supervise.RequestSpawn{Claim: token}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("the %s's first launch answered %v, want the runtime's wait for its pod's round", role, err)
	}
	if c := r.claimOf(role); c.Session != "" || c.Locator != nil || c.AwaitsPod == nil {
		r.t.Fatalf("the refused %s has session %q and process %+v, waiting on %+v; want no session and no process, waiting on a pod",
			role, c.Session, c.Locator, c.AwaitsPod)
	}
}

func (r *podUpdateRig) diesRefused(role claim.Role) {
	r.t.Helper()
	m, ok := r.sup.Machine(r.tokens[role])
	if !ok {
		r.t.Fatalf("%s is not supervised", role)
	}
	ended := r.claimOf(role).Locator
	if ended == nil {
		r.t.Fatalf("the %s records no process to die", role)
	}
	err := m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *ended, Kind: runtime.Gone, At: r.clock.Now()}})
	if !errors.Is(err, runtime.ErrAwaitingPodRound) {
		r.t.Fatalf("the %s's relaunch answered %v, want the runtime's wait for its pod's round", role, err)
	}
	c := r.claimOf(role)
	if c.State != supervise.StateLaunching || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		r.t.Fatalf("the refused %s is %s at %+v waiting on %+v, want launching with no process and waiting on pod %s",
			role, c.State, c.Locator, c.AwaitsPod, podUpdatePod)
	}
}

func (r *podUpdateRig) retryLaunch() {
	r.t.Helper()
	if fired := r.clock.fire(podRoundRetry); fired == 0 {
		r.t.Fatal("no retry of a refused launch was armed")
	}
}

func TestPodUpdateReplacesThePodItsOnlyClaimsLaunchWaitsOn(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleImplementer); c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("after a refused retry the claim is at %+v waiting on %+v, want no process and the same pod", c.Locator, c.AwaitsPod)
	}
	resumes := rig.rt.CallsOf("Resume")
	refused := resumes[len(resumes)-1].Spec.Generation

	rig.tick()
	opened := rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if opened.UpdateReasons != podUpdateExchangeDrift {
		t.Errorf("the round was opened for %q, want the drift the runtime read through the awaited pod, %q", opened.UpdateReasons, podUpdateExchangeDrift)
	}

	replaced := rig.awaitReplacement(1, "through the claim whose launch waits on it")
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil ||
		!reflect.DeepEqual(*got.Locator, awaitedLocator(token, podUpdatePod, refused)) {
		t.Fatalf("ReplacePod was asked %+v, want the refused claim's own locator in pod %s", got, podUpdatePod)
	}
	for _, ask := range rig.asks() {
		t.Errorf("the round asked %s (%+v), want nothing asked of a claim that records no process", ask.Role, ask)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })

	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	rig.workers[claim.RoleImplementer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleImplementer])
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleImplementer); podOf(c.Locator) != podUpdateReplacementPod || c.AwaitsPod != nil {
		t.Fatalf("the try after the round is at %+v waiting on %+v, want it in the pod %s and waiting on none",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod)
	}
	rig.registerInto(claim.RoleImplementer, podUpdateReplacementPod)
	rig.tick()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Errorf("a sweep over the pod that replaced the round's own opened round %q, want none: that pod has drifted from nothing", c.UpdateRound)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %+v, want one line", lines)
	}
	line := lines[0]
	if reads, launcher := rig.rt.CallsOf("WorkspaceWork"), rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 0 || len(launcher) != 1 {
		t.Errorf("the workspace was read %+v through a role and %+v through the launcher, want one read through the launcher: no role process runs in the pod", reads, launcher)
	}
	if line["workspaceRead"] != "found no work" || line["workspaceReadBy"] != "launcher" {
		t.Errorf("the replacement's line names the read %+v, want the launcher's read, which found no work", line)
	}
	wantField(t, line, "waitingOnThePodNotWaitedFor", claim.RoleImplementer)
	if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
		t.Errorf("the issue was written %q and the architect told %+v, want nothing: the read found nothing that went with the pod", messages, told)
	}
	if notices := rig.notices(); len(notices) > 0 {
		t.Errorf("the controller was told %+v, want nothing: the round ended before its bound", notices)
	}
}

func TestARoundOpensOverAHeldPodThatOnlyItsOwnWaitingLaunchKeeps(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
	holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
	rig.diesRefused(claim.RoleImplementer)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	replaced := rig.awaitReplacement(1, "through the claim whose launch waits on it, over the pause's hold")
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil || podOf(got.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v, want the waiting claim's own locator in pod %s", got, podUpdatePod)
	}
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("the held pod's disk was read %+v, want one read of every head through the pod's launcher", calls)
	}
	rig.awaitClaim(claim.RoleImplementer, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
		t.Fatalf("the pause's hold of the replaced pod ended %q, want %q", end, store.PausePodHoldDeleted)
	}

	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdateReplacementPod)})
	rig.workers[claim.RoleImplementer] = fake.NewConn()
	rig.conns.Register(token, rig.workers[claim.RoleImplementer])
	rig.retryLaunch()
	if c := rig.claimOf(claim.RoleImplementer); podOf(c.Locator) != podUpdateReplacementPod || c.AwaitsPod != nil {
		t.Fatalf("the try after the round is at %+v waiting on %+v, want it in the pod %s and waiting on none",
			c.Locator, c.AwaitsPod, podUpdateReplacementPod)
	}
}

func TestASessionStoreRoundReplacesAHeldPodAfterItsWorkspaceRead(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	rig.driftsBy(runtime.DriftReason{
		Kind: runtime.DriftSessionStore,
		Text: "the session store cloudsql-iam, now postgres",
	})
	at := podUpdateStart.Add(-time.Hour)
	pause := openLegionPause(t, rig.pool, at)
	holdLegionPod(t, rig.st, pause, podUpdateIssue, at)
	recordPodWake(t, rig.st, store.PodResume{Project: podUpdateProject, Issue: podUpdateIssue,
		Role: string(role), Claim: string(rig.tokens[role]), Kind: pods.WakePause, At: at, Pause: pause})
	endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))

	rig.tick()
	if c := rig.claimOf(role); c.UpdateRound != "" {
		t.Fatalf("round = %q while the old pod's role has not yielded, want no round", c.UpdateRound)
	}
	if len(loggedLines(t, rig.logs.String(), "a project's pause holds this drifted issue's pod")) == 0 {
		t.Fatal("the old launch did not keep the pod's pause hold")
	}

	rig.rt.OnResume = func(context.Context) error {
		launches := rig.rt.CallsOf("Resume")
		spec := launches[len(launches)-1].Spec
		return &runtime.AwaitingPodRound{
			Pod:    awaitedLocator(spec.Claim, podUpdatePod, spec.Generation),
			Reason: "the old pod uses a different session store",
		}
	}
	rig.diesRefused(role)
	rig.tick()
	rig.awaitRound(role, podUpdateRound)
	if calls := rig.rt.CallsOf("ReplacePod"); len(calls) != 0 {
		t.Fatalf("replaced the held pod before the round's bound: %+v", calls)
	}

	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.awaitReplacement(1, "after the owed launch and workspace check")
	if calls := rig.rt.CallsOf("PodWorkspaceWork"); len(calls) != 1 || !calls[0].AllHeads {
		t.Fatalf("the held disk was read %+v, want one read of every head", calls)
	}
	if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != string(store.PausePodHoldDeleted) {
		t.Fatalf("the replaced pod's hold ended %q, want deleted", end)
	}
}

func TestAHeldPodItsWaitingLaunchNeedsIsKeptOnceAndTheArchitectIsTold(t *testing.T) {
	t.Parallel()
	work := roundUnpushed.Commits[0]
	unread := errRoundRead.Error()
	findsWork := func(rig *podUpdateRig) { rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed) }
	fails := func(rig *podUpdateRig) { rig.rt.FailWorkspaceWork(podUpdateIssue, errRoundRead) }
	nowFindsWork := func(rig *podUpdateRig) { rig.rt.FailWorkspaceWork(podUpdateIssue, nil); findsWork(rig) }
	for _, tc := range []struct {
		name        string
		before      func(rig *podUpdateRig)
		read, retry func(rig *podUpdateRig)
		found       string
		retried     []string
	}{
		{name: "the_read_finds_work", read: findsWork, found: work},
		{name: "the_read_fails_and_fails_again", read: fails, found: unread, retry: fails, retried: []string{unread}},
		{name: "the_read_fails_then_finds_work", read: fails, found: unread, retry: nowFindsWork, retried: []string{unread, work}},
		{name: "a_silent_keep_of_the_pod_stands_first", before: func(rig *podUpdateRig) {
			rig.declines(silentKeptDecline(podUpdatePod, rig.clock.Now(), roundUnpushed, nil))
		}, read: findsWork, found: work},
		{name: "the_workspace_kept_notice_of_the_pod_went_first", before: func(rig *podUpdateRig) {
			decline := silentKeptDecline(podUpdatePod, rig.clock.Now(), roundUnpushed, nil)
			told, err := record.NewOutboxRow(podUpdateIssue, record.RoleMessage{Role: string(rig.tokens[claim.RoleImplementer]),
				Body: "the architect's workspace-kept notice of this pod"}, rig.clock.Now())
			if err != nil {
				t.Fatal(err)
			}
			decline.Message = &store.IdleReleaseRow{Kind: string(told.Kind), Payload: told.Payload}
			rig.declines(decline)
		}, read: findsWork, found: work},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
			tc.read(rig)
			rig.drifts(podUpdateExchangeDrift)
			rig.refuseUntilReplaced(claim.RoleImplementer)
			pause := openLegionPause(t, rig.pool, podUpdateStart.Add(-time.Hour))
			holdLegionPod(t, rig.st, pause, podUpdateIssue, podUpdateStart.Add(-time.Hour))
			endLegionPause(t, rig.pool, pause, podUpdateStart.Add(-time.Minute))
			if tc.before != nil {
				tc.before(rig)
			}
			rig.diesRefused(claim.RoleImplementer)
			reads := func() int { return len(rig.rt.CallsOf("PodWorkspaceWork")) }

			rig.tick()
			rig.awaitSwept(claim.RoleImplementer, "the round to read the held pod's disk and keep it",
				func(c supervise.Claim) bool { return reads() == 1 && c.UpdateRound == "" })
			told := func(when string, found ...string) {
				t.Helper()
				notices := rig.notices()
				if len(notices) != len(found) {
					t.Fatalf("%s: the architect was told %d times, want %d: %+v", when, len(notices), len(found), notices)
				}
				for i, notice := range notices {
					if notice.Kind != record.UpdateStalledNotice || notice.Role != claim.RoleArchitect || notice.Update == nil ||
						notice.Update.Pod != podUpdatePod ||
						notice.Update.Round != podUpdateRound || len(notice.Update.Waiting) != 1 ||
						notice.Update.Waiting[0].Role != claim.RoleImplementer ||
						!strings.Contains(notice.Reason, found[i]) {
						t.Fatalf("%s: the architect's notice %d = %+v, want an update-stalled notice of the architect, of pod %s, naming the waiting implementer and %q",
							when, i, notice, podUpdatePod, found[i])
					}
				}
				if got := len(rig.replacements()) + len(rig.rt.CallsOf("ReplaceIssuePod")); got != 0 {
					t.Fatalf("%s: the pod was replaced %d times, want it kept", when, got)
				}
				if end := podHoldEnd(t, rig.pool, podUpdateIssue); end != "" {
					t.Fatalf("%s: the pause's hold of the kept pod ended %q, want it standing", when, end)
				}
			}
			told("after the round's keep", tc.found)

			rig.tick()
			rig.tick()
			if got := reads(); got != 1 {
				t.Fatalf("the disk was read %d times after two more sweeps, want once: the sweep opened a round over the kept pod again", got)
			}
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
				t.Fatalf("a later sweep opened round %q over the kept pod, want none", c.UpdateRound)
			}
			if lines := loggedLines(t, rig.logs.String(), keptForWaitingLaunchLine); len(lines) == 0 || lines[0]["pod"] != podUpdatePod {
				t.Fatalf("the sweep logged the hold-back %+v, want it naming pod %s", lines, podUpdatePod)
			}
			told("after two more sweeps", tc.found)
			if tc.retry == nil {
				return
			}

			tc.retry(rig)
			rig.clock.advance(pods.DeclineUnreadRetry)
			rig.awaitSwept(claim.RoleImplementer, "the retry's round to read the disk again and keep it",
				func(c supervise.Claim) bool { return reads() == 2 && c.UpdateRound == "" })
			told("after the retry's keep", tc.retried...)
			rig.tick()
			if got := reads(); got != 2 {
				t.Fatalf("the disk was read %d times after a sweep past the retry, want twice", got)
			}
			told("after a sweep past the retry", tc.retried...)
		})
	}
}

func (r *podUpdateRig) declines(decline store.IdleReleaseDecline) {
	r.t.Helper()
	if _, err := r.st.DeclinePodReplacement(r.ctx, r.s.plan.project, podUpdateIssue, decline); err != nil {
		r.t.Fatalf("record the decline %+v: %v", decline, err)
	}
}

func TestPodUpdateGoesThroughAProcessASecondClaimStartsWhileTheFirstWaits(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued},
	)
	tester := rig.tokens[claim.RoleTester]
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)
	rig.startInPod(claim.RoleTester, podUpdatePod)

	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	waiting := rig.awaitClaim(claim.RoleImplementer, "the round recorded on the claim that waits", func(c supervise.Claim) bool {
		return c.UpdateRound == podUpdateRound
	})
	if waiting.UpdateTaskedAt != nil {
		t.Errorf("the waiting claim records an ask of the round at %s, want none", waiting.UpdateTaskedAt)
	}
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times before the tester answered, want none", n)
	}

	rig.signal(claim.RoleTester, "c0ffee")
	replaced := rig.awaitReplacement(1, "once the tester answered")
	if got := replaced[0].Pod; got.Claim != tester || got.Locator == nil || !reflect.DeepEqual(*got.Locator, *podUpdateLocator(tester, podUpdateIssue, podUpdatePod)) {
		t.Fatalf("ReplacePod was asked %+v, want the tester's process in pod %s", got, podUpdatePod)
	}
	roles := []claim.Role{}
	for _, ask := range rig.asks() {
		roles = append(roles, ask.Role)
	}
	if !slices.Equal(roles, []claim.Role{claim.RoleTester}) {
		t.Errorf("the round asked %v, want the tester alone", roles)
	}
}

func replacedThroughAProcessBesideAWaitingClaim(t *testing.T, work runtime.WorkspaceWork, drift string, waiting claim.Role, notWaited ...podUpdateRole) (*podUpdateRig, map[string]any) {
	t.Helper()
	rig := newPodUpdateRig(t, append([]podUpdateRole{readyWorker(waiting), readyWorker(claim.RoleTester)}, notWaited...)...)
	tester := rig.tokens[claim.RoleTester]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, work)
	rig.drifts(drift)
	rig.refuseUntilReplaced(waiting)
	rig.diesRefused(waiting)

	rig.tick()
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.awaitRound(waiting, podUpdateRound)
	rig.signal(claim.RoleTester, "c0ffee")
	replaced := rig.awaitReplacement(1, "once the tester answered")
	if got := replaced[0].Pod; got.Claim != tester || podOf(got.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v, want the tester's process in pod %s", got, podUpdatePod)
	}
	rig.awaitClaim(claim.RoleTester, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", lines)
	}
	line := lines[0]
	roles := make([]claim.Role, len(notWaited))
	for i, role := range notWaited {
		roles[i] = role.role
	}
	wantField(t, line, "notWaitedFor", roles...)
	wantField(t, line, "waitingOnThePodNotWaitedFor", waiting)
	return rig, line
}

func wantReadThroughTheTester(t *testing.T, rig *podUpdateRig, line map[string]any, found string) {
	t.Helper()
	if reads := rig.rt.CallsOf("WorkspaceWork"); len(reads) != 1 || reads[0].Issue != podUpdateIssue || reads[0].Token != mustClaimToken(t, podUpdateIssue, claim.RoleTester) {
		t.Errorf("the workspace was read %+v, want one read of %s through the tester", reads, podUpdateIssue)
	}
	if line["workspaceRead"] != found || line["workspaceReadBy"] != string(claim.RoleTester) {
		t.Errorf("the replacement's line names the read %+v, want one the tester made that %s", line, found)
	}
}

func TestPodUpdateReadsTheWorkspaceForAWaitingClaimBesideAProcess(t *testing.T) {
	t.Parallel()
	rig, line := replacedThroughAProcessBesideAWaitingClaim(t,
		runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}, roundBreakingDrift, claim.RoleImplementer)
	wantReadThroughTheTester(t, rig, line, "found work")
	notice := wantToldTaken(t, rig, holdName(t, claim.RoleImplementer)+" (launching)")
	for _, want := range []string{passedOverCommit, "Work that is not on a branch at origin is lost."} {
		if !strings.Contains(notice, want) {
			t.Errorf("the notice does not say %q:\n%s", want, notice)
		}
	}
}

func TestPodUpdateWritesNothingWhereTheReadForAWaitingClaimFindsNoWork(t *testing.T) {
	t.Parallel()
	rig, line := replacedThroughAProcessBesideAWaitingClaim(t, runtime.WorkspaceWork{Head: passedOverHead}, podUpdateExchangeDrift, claim.RoleImplementer)
	wantReadThroughTheTester(t, rig, line, "found no work")
	if messages, told := rig.messages(), rig.architectNotices(record.WorkspaceTakenNotice); len(messages) != 0 || len(told) != 0 {
		t.Errorf("the issue was written %q and the architect told %+v, want nothing: the read found no work", messages, told)
	}
}

func TestPodUpdateNamesEachClaimItDidNotWaitForInTheGroupsOrder(t *testing.T) {
	t.Parallel()
	failed := func(role claim.Role) podUpdateRole {
		return podUpdateRole{role: role, state: supervise.StateFailed, session: true, contract: readyWorker(role).contract}
	}
	rig, line := replacedThroughAProcessBesideAWaitingClaim(t,
		runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1}, roundBreakingDrift,
		claim.RolePlanner, failed(claim.RoleImplementer), failed(claim.RoleReviewer))
	wantReadThroughTheTester(t, rig, line, "found work")
	wantToldTaken(t, rig, holdName(t, claim.RoleImplementer)+" (failed)",
		holdName(t, claim.RolePlanner)+" (launching)", holdName(t, claim.RoleReviewer)+" (failed)")
}

func TestPodUpdateNamesNoWaitingMemberThatAnsweredWhileItsMachineDecides(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	token, tester := rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)

	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "c0ffee")
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateSignalledAt == nil {
		t.Fatalf("the refused implementer is %+v, want its answer to the round standing", c)
	}
	rig.signal(claim.RoleTester, "c0ffee")
	rig.settleAll()
	if n := len(rig.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times before the sweep the test holds the implementer's retry at, want none", n)
	}

	holding, release := rig.holdNextResume(claim.RoleImplementer, podUpdateReplacementPod)
	retried := make(chan int, 1)
	go func() { retried <- rig.clock.fire(podRoundRetry) }()
	select {
	case <-holding:
	case <-time.After(10 * time.Second):
		t.Fatal("the implementer's retry of its launch did not reach Resume")
	}
	m, _ := rig.sup.Machine(token)
	if view := m.View().Claim; m.Deciding() == nil || view.UpdateSignalledAt == nil || view.Locator != nil || podOf(view.AwaitsPod) != podUpdatePod {
		t.Fatalf("the implementer's machine decides %v and publishes %+v, want it deciding with its answer published and its launch waiting on pod %s",
			m.Deciding(), view, podUpdatePod)
	}
	rig.tick()
	release()
	select {
	case fired := <-retried:
		if fired != 1 {
			t.Fatalf("%d retries of a refused launch were armed, want the implementer's one", fired)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the implementer's retry did not end once its Resume was let go")
	}

	replaced := rig.replacements()
	if len(replaced) != 1 || replaced[0].Pod.Claim != tester || podOf(replaced[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v at the sweep, want once, through the tester's process in pod %s", replaced, podUpdatePod)
	}
	rig.awaitClaim(claim.RoleTester, "the round's end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 {
		t.Fatalf("the replacement was logged %+v, want one line", lines)
	}
	wantReadThroughTheTester(t, rig, lines[0], "found work")
	wantField(t, lines[0], "notWaitedFor")
	wantField(t, lines[0], "waitingOnThePodNotWaitedFor")
	wantToldTaken(t, rig)
}

func TestPodUpdateReplacementLineNamesEachClaimTheRoundDidNotWaitFor(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		podUpdateRole{role: claim.RolePlanner, state: supervise.StateFailed, session: true,
			contract: readyWorker(claim.RolePlanner).contract},
	)
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateExchangeDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)
	resumes := rig.rt.CallsOf("Resume")
	refused := resumes[len(resumes)-1].Spec.Generation

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	replaced := rig.awaitReplacement(1, "with no claim to wait for")
	if got := replaced[0].Pod; got.Claim != token || got.Locator == nil ||
		!reflect.DeepEqual(*got.Locator, awaitedLocator(token, podUpdatePod, refused)) {
		t.Fatalf("ReplacePod was asked %+v, want the locator the refusal named, in pod %s",
			got, podUpdatePod)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", lines)
	}
	wantField(t, lines[0], "notWaitedFor", claim.RolePlanner)
	wantField(t, lines[0], "waitingOnThePodNotWaitedFor", claim.RoleImplementer)
}

func TestPodUpdateReadsThroughTheLauncherForAClaimWhoseLaunchWaitsOnThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		readyWorker(claim.RoleImplementer),
		suspendedRole(claim.RolePlanner, supervise.SuspendedByDaemon),
	)
	token := rig.tokens[claim.RoleImplementer]
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: passedOverHead, Commits: []string{passedOverCommit}, Count: 1})
	rig.drifts(roundBreakingDrift)
	rig.refuseUntilReplaced(claim.RoleImplementer)
	rig.diesRefused(claim.RoleImplementer)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RolePlanner, podUpdateRound)
	replaced := rig.awaitReplacement(1, "through the claim whose launch waits on it")
	if got := replaced[0].Pod; got.Claim != token || podOf(got.Locator) != podUpdatePod {
		t.Fatalf("ReplacePod was asked %+v, want the waiting implementer's locator in pod %s", got, podUpdatePod)
	}
	if reads, launcher := rig.rt.CallsOf("WorkspaceWork"), rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 0 || len(launcher) != 1 {
		t.Errorf("the workspace was read %+v through a role and %+v through the launcher, want one read through the launcher: no role process ran in the pod", reads, launcher)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["atTheBound"] != false {
		t.Fatalf("the replacement was logged %+v, want one line that no bound made", lines)
	}
	line := lines[0]
	if line["workspaceRead"] != "found work" || line["workspaceReadBy"] != "launcher" {
		t.Errorf("the replacement's line names the read %+v, want the launcher's read, which found work", line)
	}
	wantField(t, line, "notWaitedFor", claim.RolePlanner)
	wantField(t, line, "waitingOnThePodNotWaitedFor", claim.RoleImplementer)

	wantToldTaken(t, rig, holdName(t, claim.RoleImplementer)+" (launching)", holdName(t, claim.RolePlanner)+" (suspended)")
}

const toldTakenRoles = "These roles had not answered the round, and no process of these roles ran in the pod: "

func wantToldTaken(t *testing.T, rig *podUpdateRig, named ...string) string {
	t.Helper()
	if messages := rig.messages(); len(messages) != 0 {
		t.Errorf("the issue was written %q, want nothing: the architect is told what a replacement took", messages)
	}
	told := rig.architectNotices(record.WorkspaceTakenNotice)
	if len(told) != 1 {
		t.Fatalf("the architect was told %d workspace-taken notices, want one: %+v", len(told), told)
	}
	notice := told[0].Reason
	switch {
	case len(named) == 0 && strings.Contains(notice, toldTakenRoles):
		t.Errorf("the notice names roles, want none:\n%s", notice)
	case len(named) > 0 && !strings.Contains(notice, toldTakenRoles+strings.Join(named, ", ")+"."):
		t.Errorf("the notice does not say %q:\n%s", toldTakenRoles+strings.Join(named, ", ")+".", notice)
	}
	return notice
}

func TestTheWorkspaceTakenNoticeNamesItsRolesUnderOneSentence(t *testing.T) {
	t.Parallel()
	planner := supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, claim.RolePlanner), Issue: podUpdateIssue, Role: claim.RolePlanner,
		State: supervise.StateSuspended, Session: "ses_planner", UpdateRound: podUpdateRound}
	for name, tc := range map[string]struct {
		work   runtime.WorkspaceWork
		failed error
	}{
		"a read that failed":     {failed: errors.New("jj answered 1")},
		"a read that found work": {work: runtime.WorkspaceWork{Head: "abc123", Commits: []string{"def456"}, Count: 1}},
	} {
		t.Run(name, func(t *testing.T) {
			notice := workspaceTakenMessage(podUpdateIssue, podUpdateRound, podUpdatePod, roundBreakingDrift, []supervise.Claim{planner},
				recordedRead{work: tc.work, err: tc.failed}, false, repositoryMove{})
			if want := toldTakenRoles + "planner " + string(planner.Token) + " (suspended)."; !strings.Contains(notice, want) {
				t.Errorf("the notice reads:\n%s\nwant it to say %q", notice, want)
			}
		})
	}
}

const waitingGeneration = 2

func waitingOn(t *testing.T, role claim.Role, pod, round string, session bool) supervise.Claim {
	t.Helper()
	token := mustClaimToken(t, podUpdateIssue, role)
	awaited := awaitedLocator(token, pod, waitingGeneration)
	c := supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, State: supervise.StateLaunching, AwaitsPod: &awaited, UpdateRound: round}
	if session {
		c.Session = "ses_" + string(role)
	}
	return c
}

func runningIn(t *testing.T, role claim.Role, pod, round string) supervise.Claim {
	t.Helper()
	token := mustClaimToken(t, podUpdateIssue, role)
	return supervise.Claim{Token: token, Issue: podUpdateIssue, Role: role, State: supervise.StateReady,
		Session: "ses_" + string(role), Locator: podUpdateLocator(token, podUpdateIssue, pod), UpdateRound: round}
}

func registeredIn(c supervise.Claim, set supervise.RegisteredPods) supervise.Claim {
	c.RegisteredPods = set
	return c
}

func TestTheRoundReadsThePodAClaimsLaunchWaitsOn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		group []supervise.Claim
		pod   string
		split bool
	}{
		"the only claim waits on the pod": {
			group: []supervise.Claim{waitingOn(t, claim.RoleImplementer, podUpdatePod, "", true)}, pod: podUpdatePod},
		"a claim waits on the pod another runs in": {
			group: []supervise.Claim{waitingOn(t, claim.RoleImplementer, podUpdatePod, "", true), runningIn(t, claim.RoleTester, podUpdatePod, "")}, pod: podUpdatePod},
		"a claim waits on another pod than a process runs in": {
			group: []supervise.Claim{waitingOn(t, claim.RoleImplementer, podUpdateReplacementPod, "", true), runningIn(t, claim.RoleTester, podUpdatePod, "")}, split: true},
		"no claim records a process or a pod": {
			group: []supervise.Claim{{Token: mustClaimToken(t, podUpdateIssue, claim.RoleTester), Issue: podUpdateIssue, Role: claim.RoleTester,
				State: supervise.StateSuspended, Session: "ses_tester"}}},
	} {
		t.Run(name, func(t *testing.T) {
			if pod, split := groupPod(tc.group); pod != tc.pod || split != tc.split {
				t.Fatalf("groupPod = %q, split %t; want %q, split %t", pod, split, tc.pod, tc.split)
			}
		})
	}

	t.Run("the drift is read through the awaited pod", func(t *testing.T) {
		waiting := waitingOn(t, claim.RoleImplementer, podUpdatePod, "", true)
		rt := fake.NewRuntime()
		rt.ScriptPodDrift(waiting.Token, runtime.DriftReason{Kind: runtime.DriftExchangeIdentity, Text: strings.TrimPrefix(podUpdateExchangeDrift, runtime.BreakingDrift)})
		s := &supervision{runtime: rt, log: quietLogger()}
		drift := s.groupDrift(context.Background(), podUpdateIssue, []supervise.Claim{waiting}, podUpdatePod, nil)
		if drift.reading != podRead || drift.reasons.String() != podUpdateExchangeDrift {
			t.Fatalf("groupDrift = %q, reading %d; want %q, podRead", drift.reasons, drift.reading, podUpdateExchangeDrift)
		}
		asked := rt.CallsOf("PodDrift")
		if len(asked) != 1 || asked[0].Pod.Claim != waiting.Token || !reflect.DeepEqual(asked[0].Pod.Locator, waiting.AwaitsPod) {
			t.Fatalf("PodDrift was asked %+v, want the waiting claim's awaited pod %+v once", asked, waiting.AwaitsPod)
		}
		rt.ScriptPodGone(waiting.Token, true)
		if drift := s.groupDrift(context.Background(), podUpdateIssue, []supervise.Claim{waiting}, podUpdatePod, nil); drift.reading != podGone {
			t.Fatalf("groupDrift of an awaited pod that is gone reads %d, want podGone", drift.reading)
		}
	})
}

func TestTheRoundWaitsOnNoAnswerOfAClaimWhoseLaunchWaitsOnItsPod(t *testing.T) {
	t.Parallel()
	round := podUpdateRound
	clock := roundClock{now: podUpdateStart, grace: podUpdateGrace}
	inPod := supervise.RegisteredPods{Pods: []string{podUpdatePod}}
	elsewhere := supervise.RegisteredPods{Pods: []string{podUpdateReplacementPod}}
	unknown := supervise.RegisteredPods{Unknown: true}
	answeredIt := registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true), inPod)
	signalled := podUpdateStart
	answeredIt.UpdateSignalledAt = &signalled
	released := func(set supervise.RegisteredPods) supervise.Claim {
		return registeredIn(supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, claim.RoleImplementer), Issue: podUpdateIssue,
			Role: claim.RoleImplementer, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
			Session: "ses_implementer", UpdateRound: round}, set)
	}
	queued := func(set supervise.RegisteredPods) supervise.Claim {
		return registeredIn(supervise.Claim{Token: mustClaimToken(t, podUpdateIssue, claim.RoleImplementer), Issue: podUpdateIssue,
			Role: claim.RoleImplementer, State: supervise.StateQueued, UpdateRound: round}, set)
	}
	for name, tc := range map[string]struct {
		claim                                                  supervise.Claim
		earlierWork                                            bool
		posted, waiting, lost, unwaited, waitingLost, notAsked bool
	}{
		"it waits on the round's pod, with a session registered there": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true), inPod),
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on the round's pod, with a session registered there, and answered the round": {
			claim: answeredIt, posted: true},
		"it waits on the round's pod, with a session registered there, and records no round": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, "", true), inPod),
			posted: true, unwaited: true},
		"it waits on the round's pod, with a session registered in another pod only": {
			claim: registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true), elsewhere), posted: true},
		"it waits on the round's pod, with a session registered in another pod only, and the pod is on a previously mounted kept volume": {
			claim: registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true), elsewhere), earlierWork: true,
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on the round's pod, with a session, and its set unknown": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true), unknown),
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on the round's pod, with no session, registered nowhere": {
			claim: waitingOn(t, claim.RoleImplementer, podUpdatePod, round, false), posted: true},
		"it waits on the round's pod, with no session, registered nowhere, and the pod is on a previously mounted kept volume": {
			claim: waitingOn(t, claim.RoleImplementer, podUpdatePod, round, false), earlierWork: true, posted: true},
		"it waits on the round's pod, with no session, registered there before": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, false), inPod),
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on the round's pod, with no session, registered in another pod only, and the pod is on a previously mounted kept volume": {
			claim: registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, false), elsewhere), earlierWork: true,
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on the round's pod, with no session, and its set unknown": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdatePod, round, false), unknown),
			posted: true, lost: true, unwaited: true, waitingLost: true, notAsked: true},
		"it waits on another pod, with a session registered in the round's pod": {
			claim:  registeredIn(waitingOn(t, claim.RoleImplementer, podUpdateReplacementPod, round, true), inPod),
			posted: true, waiting: true, lost: true},
		"it waits on another pod, with no session, registered nowhere": {
			claim: waitingOn(t, claim.RoleImplementer, podUpdateReplacementPod, round, false)},
		"it waits on another pod, with no session, and its set unknown": {
			claim: registeredIn(waitingOn(t, claim.RoleImplementer, podUpdateReplacementPod, round, false), unknown), lost: true},
		"it is suspended and waits on no pod, registered in the round's pod": {
			claim: released(inPod), posted: true, lost: true, notAsked: true},
		"it is suspended and waits on no pod, registered in another pod only": {
			claim: released(elsewhere), posted: true},
		"it is suspended and waits on no pod, registered in another pod only, and the pod took the release's work": {
			claim: released(elsewhere), earlierWork: true, posted: true, lost: true, notAsked: true},
		"it runs in the round's pod, registered there": {
			claim:  registeredIn(runningIn(t, claim.RoleImplementer, podUpdatePod, round), inPod),
			posted: true, waiting: true, lost: true},
		"it has no session, no process and waits on no pod, registered nowhere": {
			claim: queued(supervise.RegisteredPods{})},
		"it has no session, no process and waits on no pod, registered nowhere, and the pod is on a previously mounted kept volume": {
			claim: queued(supervise.RegisteredPods{}), earlierWork: true},
		"it has no session, no process and waits on no pod, and its set unknown": {
			claim: queued(unknown), lost: true},
	} {
		t.Run(name, func(t *testing.T) {
			group := []supervise.Claim{tc.claim}
			for _, check := range []struct {
				reader string
				got    []supervise.Claim
				want   bool
			}{
				{"postedClaims", postedClaims(group, round), tc.posted},
				{"waitingClaims", waitingClaims(group, round, clock), tc.waiting},
				{"lostClaims", lostClaims(group, round, tc.earlierWork), tc.lost},
				{"unwaitedOnThePod", unwaitedOnThePod(group, round, tc.earlierWork), tc.unwaited},
				{"lostWaitingClaims", lostWaitingClaims(group, round, tc.earlierWork), tc.waitingLost},
				{"notAskedToPush", notAskedToPush(group, round, clock, tc.earlierWork), tc.notAsked},
			} {
				if named := len(check.got) == 1; named != check.want {
					t.Errorf("%s names %v, want the claim named: %t", check.reader, namesOf(check.got), check.want)
				}
			}
		})
	}
}

func TestTheRoundReplacesThePodThroughAClaimWhoseLaunchWaitsOnIt(t *testing.T) {
	t.Parallel()
	round := podUpdateRound
	waiting := waitingOn(t, claim.RoleImplementer, podUpdatePod, round, true)
	elsewhere := waitingOn(t, claim.RoleImplementer, podUpdateReplacementPod, round, true)
	running := runningIn(t, claim.RoleTester, podUpdatePod, round)
	movedOn := runningIn(t, claim.RoleTester, podUpdateReplacementPod, round)
	for name, tc := range map[string]struct {
		group []supervise.Claim
		want  *supervise.Claim
		at    runtime.Locator
	}{
		"only a claim that waits on the pod": {group: []supervise.Claim{waiting}, want: &waiting,
			at: awaitedLocator(waiting.Token, podUpdatePod, waitingGeneration)},
		"a process in the pod, after a claim that waits": {group: []supervise.Claim{waiting, running}, want: &running,
			at: *podUpdateLocator(running.Token, podUpdateIssue, podUpdatePod)},
		"a claim that waits on another pod": {group: []supervise.Claim{elsewhere}},
		"a process in another pod, and a claim that waits": {group: []supervise.Claim{movedOn, waiting}, want: &waiting,
			at: awaitedLocator(waiting.Token, podUpdatePod, waitingGeneration)},
	} {
		t.Run(name, func(t *testing.T) {
			through, found := podProcess(tc.group, round)
			if tc.want == nil {
				if found {
					t.Fatalf("podProcess = %+v, want no way to the round's pod", through)
				}
				return
			}
			if !found || !reflect.DeepEqual(through, *tc.want) {
				t.Fatalf("podProcess = %+v (found %t), want %+v", through, found, *tc.want)
			}
			got := podKnown(through)
			if got.Claim != tc.want.Token || got.Locator == nil || !reflect.DeepEqual(*got.Locator, tc.at) {
				t.Fatalf("podKnown = %+v, want %s through %+v", got, tc.want.Token, tc.at)
			}
			if err := got.Validate(); err != nil {
				t.Fatalf("podKnown answered a process no runtime takes: %v", err)
			}
		})
	}
}

func TestPodUpdateNamesNothingForAClaimWithNoSessionWhoseOwnRetryReplacesThePod(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued})
	token := rig.tokens[claim.RoleImplementer]
	rig.drifts(podUpdateExchangeDrift)
	var letThrough atomic.Bool
	rig.rt.OnSpawn = func(context.Context) error {
		if letThrough.Load() || len(rig.rt.CallsOf("ReplacePod")) > 0 {
			return nil
		}
		spawns := rig.rt.CallsOf("Spawn")
		spec := spawns[len(spawns)-1].Spec
		if spec.Claim != token {
			return nil
		}
		return fmt.Errorf("launch %s: %w", token, &runtime.AwaitingPodRound{
			Pod:    awaitedLocator(token, podUpdatePod, spec.Generation),
			Reason: "pod legion-legion-484 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it",
		})
	}
	m, ok := rig.sup.Machine(token)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	if _, err := m.ReleaseUncertainLaunch(rig.ctx); err != nil {
		t.Fatalf("release the implementer's unfinished launch: %v", err)
	}
	if err := m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the implementer's first launch answered %v, want the runtime's wait for its pod's round", err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.Session != "" || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("the refused implementer has session %q and process %+v, waiting on %+v; want no session and no process, waiting on pod %s",
			c.Session, c.Locator, c.AwaitsPod, podUpdatePod)
	}

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the sweep that opened the round replaced the pod through the implementer %+v, want no replacement before the next sweep: the retry is to come first", calls)
	}

	conn := fake.NewConn()
	rig.conns.Register(token, conn)
	rig.workers[claim.RoleImplementer] = conn
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(token, podUpdateIssue, podUpdatePod)})
	letThrough.Store(true)
	rig.retryLaunch()
	if atLaunch := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(atLaunch) != 1 {
		t.Fatalf("the retry replaced the round's pod %d times %+v, want once", len(atLaunch), atLaunch)
	}
	c := rig.awaitClaim(claim.RoleImplementer, "its retry to record a process", func(c supervise.Claim) bool { return c.Locator != nil })
	if pod := podOf(c.Locator); pod == "" || pod == podUpdatePod {
		t.Fatalf("the implementer came up in pod %q, want a pod other than the round's %s", pod, podUpdatePod)
	}

	rig.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.tick()
	rig.tick()
	rig.settleAll()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %+v, want the retry's replacement alone", calls)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["atLaunch"] != true {
		t.Fatalf("the replacement was logged %+v, want one line of a replacement at a launch", lines)
	}
	wantField(t, lines[0], "unansweredMembers")
	if messages := rig.messages(); len(messages) != 0 {
		t.Errorf("the issue was written %q, want nothing: the implementer never had a worker in the round's pod", messages)
	}
}

func TestPodUpdateNamesNothingForAnotherClaimWithNoSessionWhoseRetryFollowsTheReplacement(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued},
		podUpdateRole{role: claim.RoleTester, state: supervise.StateQueued},
	)
	implementer, tester := rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]
	rig.drifts(podUpdateExchangeDrift)
	var letImplementer, letTester atomic.Bool
	rig.rt.OnSpawn = func(context.Context) error {
		spawns := rig.rt.CallsOf("Spawn")
		spec := spawns[len(spawns)-1].Spec
		switch {
		case spec.Claim == implementer && letImplementer.Load(), spec.Claim == tester && letTester.Load():
			return nil
		case spec.Claim != implementer && spec.Claim != tester:
			return nil
		}
		return fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
			Pod:    awaitedLocator(spec.Claim, podUpdatePod, spec.Generation),
			Reason: "pod legion-legion-484 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it",
		})
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		token := rig.tokens[role]
		m, ok := rig.sup.Machine(token)
		if !ok {
			t.Fatalf("the %s is not supervised", role)
		}
		if _, err := m.ReleaseUncertainLaunch(rig.ctx); err != nil {
			t.Fatalf("release the %s's unfinished launch: %v", role, err)
		}
		if err := m.Handle(rig.ctx, supervise.RequestSpawn{Claim: token}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("the %s's first launch answered %v, want the runtime's wait for its pod's round", role, err)
		}
		if c := rig.claimOf(role); c.Session != "" || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
			t.Fatalf("the refused %s has session %q and process %+v, waiting on %+v; want no session and no process, waiting on pod %s",
				role, c.Session, c.Locator, c.AwaitsPod, podUpdatePod)
		}
	}

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("the sweep that opened the round replaced the pod %+v, want no replacement before the next sweep: the retries are to come first", calls)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		conn := fake.NewConn()
		rig.conns.Register(rig.tokens[role], conn)
		rig.workers[role] = conn
	}

	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(implementer, podUpdateIssue, podUpdatePod)})
	letImplementer.Store(true)
	rig.retryLaunch()
	if atLaunch := rig.rt.CallsOf("ReplaceRoundPodAtLaunch"); len(atLaunch) != 1 || atLaunch[0].Spec.Claim != implementer {
		t.Fatalf("the round's pod was replaced at a launch %+v, want once, by the implementer's retry", atLaunch)
	}
	rig.awaitClaim(claim.RoleImplementer, "its retry to record a process", func(c supervise.Claim) bool { return c.Locator != nil })

	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(tester, podUpdateIssue, podUpdatePod)})
	letTester.Store(true)
	rig.retryLaunch()
	c := rig.awaitClaim(claim.RoleTester, "its retry to record a process", func(c supervise.Claim) bool { return c.Locator != nil })
	if pod := podOf(c.Locator); pod == "" || pod == podUpdatePod {
		t.Fatalf("the tester came up in pod %q, want the pod that replaced the round's %s", pod, podUpdatePod)
	}

	rig.awaitSwept(claim.RoleImplementer, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.awaitSwept(claim.RoleTester, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.tick()
	rig.tick()
	rig.settleAll()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %+v, want the implementer's replacement at its launch alone", calls)
	}
	lines := loggedLines(t, rig.logs.String(), podUpdateReplacedLine)
	if len(lines) != 1 || lines[0]["atLaunch"] != true {
		t.Fatalf("the replacement was logged %+v, want one line of a replacement at a launch", lines)
	}
	wantField(t, lines[0], "unansweredMembers")
	if messages := rig.messages(); len(messages) != 0 {
		t.Errorf("the issue was written %q, want nothing: neither claim ever had a worker in the round's pod", messages)
	}
}

func TestPodUpdateNamesNoClaimRefusedForThePodWithNoSessionWhenThePodDies(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t,
		podUpdateRole{role: claim.RoleImplementer, state: supervise.StateQueued},
		readyWorker(claim.RoleTester),
	)
	implementer, tester := rig.tokens[claim.RoleImplementer], rig.tokens[claim.RoleTester]
	rig.drifts(podUpdateExchangeDrift)
	var letImplementer atomic.Bool
	rig.rt.OnSpawn = func(context.Context) error {
		spawns := rig.rt.CallsOf("Spawn")
		spec := spawns[len(spawns)-1].Spec
		if spec.Claim != implementer || letImplementer.Load() {
			return nil
		}
		return fmt.Errorf("launch %s: %w", spec.Claim, &runtime.AwaitingPodRound{
			Pod:    awaitedLocator(spec.Claim, podUpdatePod, spec.Generation),
			Reason: "pod legion-legion-484 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it",
		})
	}
	m, ok := rig.sup.Machine(implementer)
	if !ok {
		t.Fatal("the implementer is not supervised")
	}
	if _, err := m.ReleaseUncertainLaunch(rig.ctx); err != nil {
		t.Fatalf("release the implementer's unfinished launch: %v", err)
	}
	if err := m.Handle(rig.ctx, supervise.RequestSpawn{Claim: implementer}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the implementer's first launch answered %v, want the runtime's wait for its pod's round", err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.Session != "" || c.Locator != nil || podOf(c.AwaitsPod) != podUpdatePod {
		t.Fatalf("the refused implementer has session %q and process %+v, waiting on %+v; want no session and no process, waiting on pod %s",
			c.Session, c.Locator, c.AwaitsPod, podUpdatePod)
	}
	rig.tick()
	rig.awaitAsked(claim.RoleTester, podUpdateRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	ended := rig.claimOf(claim.RoleTester).Locator
	if ended == nil {
		t.Fatal("the tester records no process to end with its pod")
	}
	testerConn := fake.NewConn()
	rig.conns.Register(tester, testerConn)
	rig.workers[claim.RoleTester] = testerConn
	rig.rt.ScriptResume(fake.SpawnResult{Locator: *podUpdateLocator(tester, podUpdateIssue, podUpdateReplacementPod)})
	rig.handle(claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: rig.clock.Now(), Displaced: true,
	}})
	rig.awaitClaim(claim.RoleTester, "its relaunch into the new pod", func(c supervise.Claim) bool { return podOf(c.Locator) == podUpdateReplacementPod })

	implementerConn := fake.NewConn()
	rig.conns.Register(implementer, implementerConn)
	rig.workers[claim.RoleImplementer] = implementerConn
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(implementer, podUpdateIssue, podUpdateReplacementPod)})
	letImplementer.Store(true)
	rig.retryLaunch()
	if c := rig.awaitClaim(claim.RoleImplementer, "its retry to record a process", func(c supervise.Claim) bool { return c.Locator != nil }); podOf(c.Locator) != podUpdateReplacementPod {
		t.Fatalf("the implementer came up in pod %q, want the pod that replaced the round's, %s", podOf(c.Locator), podUpdateReplacementPod)
	}
	rig.rt.ScriptPodDrift(implementer)
	rig.rt.ScriptPodDrift(tester)

	rig.tick()
	rig.tick()
	rig.settleAll()
	if calls := rig.replacements(); len(calls) != 0 {
		t.Errorf("ReplacePod called %+v, want no replacement: the round's pod went on its own", calls)
	}
	messages := rig.messages()
	if len(messages) != 1 || !strings.Contains(messages[0], "The pod that ran this issue's roles is gone") ||
		!strings.Contains(messages[0], holdName(t, claim.RoleTester)+" (") {
		t.Fatalf("the issue was written %q, want one message that its pod went, naming the tester, whose worker ran in the round's pod", messages)
	}
	if strings.Contains(messages[0], string(claim.RoleImplementer)) {
		t.Errorf("the message names the implementer, which was refused for the round's pod with no session and never had a worker there:\n%s", messages[0])
	}
}
