package daemon

// A role the deployment adds is no drift of a live issue pod built before it: the pod keeps
// working until its release. Only a start that needs that role of the pod and waits on it (the
// outbox's roleWaitsForItsPod), as the role of its step or as the slot of the claim its row names,
// opens the pod's update round, at once, over a reason of runtime.DriftRoles, which drains
// (waitingStartDrift). That round's reasons carry no runtime.BreakingDrift, so its read of the
// workspace keeps a pod that holds work origin does not hold (roundKeeps), and the walk opens it
// again only once that keep has ended (podKeepStands).

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// checkerRole is a role the deployment defined after the rig's issue pod was built.
const checkerRole = claim.Role("checker")

// checkerWaits is the last error of a start of the checker that waits for the rig's pod, as the
// outbox's roleWaitsForItsPod writes it.
var checkerWaits = pods.StartWaitsForPodPrefix + "checker of " + podUpdateIssue + ": the pod " + podUpdatePod +
	" was built before the deployment defined checker; its update round or its release replaces it"

// keyedTesterWaits is the last error of a start of the tester's step whose row names the claim of
// a keyed agent that runs in the checker's slot (keyedToken), which the rig's pod lacks, as the
// outbox's roleWaitsForItsPod writes it.
var keyedTesterWaits = pods.StartWaitsForPodPrefix + "tester of " + podUpdateIssue + ": the pod " + podUpdatePod +
	" was built without checker, the slot of the claim's agent; its update round or its release replaces it"

// testerCredentialWaits is the last error of a start of the tester's step whose row names the
// implementer's claim, re-roled onto it, in a pod whose launchers predate the credential wait, as
// the outbox's reroleWaitsForCredential writes it: the pod holds the slot and the role.
var testerCredentialWaits = pods.StartWaitsForPodPrefix + "tester of " + podUpdateIssue + ": the pod " + podUpdatePod +
	" was built before its launchers waited for a new role's credential; its update round or its release replaces it"

// keyedToken is the claim token of the rig's issue whose agent is named agent.
func keyedToken(t *testing.T, agent claim.Role) claim.Token {
	t.Helper()
	token, err := claim.NewToken(podUpdateProject, podUpdateIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// podBuiltBeforeChecker is the pod-update rig over roles whose issue pod, podUpdatePod, the runtime
// says was built without the checker (runtime.IssuePodRoles).
func podBuiltBeforeChecker(t *testing.T, roles ...podUpdateRole) *podUpdateRig {
	t.Helper()
	return newPodUpdateRigWith(t, podUpdateRigOptions{podLacks: map[claim.Role]string{checkerRole: podUpdatePod}}, roles...)
}

// startWaits queues a start of role on the rig's issue whose last try left lastError, as the
// outbox leaves a start on its backoff, due a day from now so no lane runs it meanwhile. Its row
// names no claim. Its created_at is the store's now(), Postgres's clock, which is not the rig's: the
// walk dates the wait by its own clock at the first sweep that reads the start waiting
// (dateStartWaits), and reads that date against the moment of a decline of the pod (waitBegan,
// podKeepStands).
func (r *podUpdateRig) startWaits(role claim.Role, lastError string) {
	r.t.Helper()
	r.startWaitsAs(role, "", lastError)
}

// startWaitsAs is startWaits of a row that names the claim token, "" for none; its created_at is
// the store's now(), as startWaits' is.
func (r *podUpdateRig) startWaitsAs(role claim.Role, token claim.Token, lastError string) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, jsonb_build_object('op', 'start', 'tree', $1::text, 'role', $2::text, 'generation', 1)
			|| case when $4::text = '' then '{}'::jsonb else jsonb_build_object('claim', $4::text) end, 1,
		now() + interval '1 day', $3)`, podUpdateIssue, string(role), lastError, string(token)); err != nil {
		r.t.Fatalf("queue the start of %s that waits: %v", role, err)
	}
}

// A pod built before the deployment defined the checker opens no round while the issue runs no
// start of the checker that waits on it: with no start of it, with a start that waits on something
// else, with a start whose pod the runtime says is another than the one the claims record, with a
// start of a role the pod was built with, and with a start whose row names a claim whose slot the
// pod holds, re-roled onto a role the pod holds, that waited for the credential wait of the slot's
// launcher where the runtime now says that launcher waits. Each such pod keeps working until its
// release. A launcher that still makes no credential wait opens the round for that last start
// (TestAReroleThatWaitsForTheCredentialOpensTheRoundThatLetsItRun).
func TestARoleTheIssueRunsNoStartOfOpensNoRound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lacks map[claim.Role]string
		start func(*podUpdateRig)
	}{
		{name: "no start of the role", lacks: map[claim.Role]string{checkerRole: podUpdatePod}, start: func(*podUpdateRig) {}},
		{name: "a start that waits on something else", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, "Dispatch is down") }},
		{name: "a start that waits on another pod", lacks: map[claim.Role]string{checkerRole: "another-pod"},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits) }},
		{name: "a start of a role the pod holds", lacks: map[claim.Role]string{"critic": podUpdatePod},
			start: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits) }},
		{name: "a re-role whose slot and role the pod holds", lacks: map[claim.Role]string{checkerRole: podUpdatePod},
			start: func(r *podUpdateRig) {
				r.startWaitsAs(claim.RoleTester, keyedToken(r.t, claim.RoleImplementer), testerCredentialWaits)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{podLacks: tc.lacks}, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.start(rig)
			rig.sweepsSettled(3)
			rig.wantNoRound("three sweeps over a pod built before the checker, " + tc.name)
		})
	}
}

// A start of the checker that waits on the pod opens the pod's update round at the first sweep,
// over a reason of runtime.DriftRoles that names the role and the pod, and so does a start of the
// tester whose row names the claim of a keyed agent that runs in the checker's slot, whose reason
// names that slot, and a claim whose pod the runtime reads as built without its slot. None of the
// reasons carries runtime.BreakingDrift: every role the pod was built with keeps working in it, so
// the round's read keeps a pod that holds work (roundKeeps). The line that opens the round names
// the kind.
func TestAStartThatWaitsOnThePodOpensARoundAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		drift func(*podUpdateRig)
		want  string
	}{
		{name: "a start that waits", drift: func(r *podUpdateRig) { r.startWaits(checkerRole, checkerWaits) },
			want: "start of checker waits for pod " + podUpdatePod + ", built without checker"},
		{name: "a keyed agent's start whose slot the pod lacks", drift: func(r *podUpdateRig) {
			r.startWaitsAs(claim.RoleTester, keyedToken(r.t, checkerRole), keyedTesterWaits)
		}, want: "start of tester waits for pod " + podUpdatePod + ", built without checker, the slot of the claim's agent"},
		{name: "a claim of a role the pod lacks", drift: func(r *podUpdateRig) {
			r.driftsBy(runtime.DriftReason{Kind: runtime.DriftRoles, Text: "roles implementer, tester, without checker"})
		}, want: "roles implementer, tester, without checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			tc.drift(rig)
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

// The round a waiting start opens over a pod whose workspace holds a commit that origin does not
// hold keeps the pod: the round ends with no replacement and records its keep. The sweeps after it
// open no round over the kept pod, though the start still waits, until a claim of the issue runs a
// turn after the keep's read (pods.IdleDecline.Stands). The round then opens again, and with the
// commit pushed in that turn, its read is clean and the round replaces the pod.
func TestARoundForAWaitingStartKeepsAPodThatHoldsWorkUntilAClaimTurns(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	rig.startWaits(checkerRole, checkerWaits)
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

// A round found open at the boot over drift that only drains goes on where a start waits on its
// pod: the start needs the pod replaced, so the round is not ended as one over drift that drains,
// and its reasons are written again from the first reading, the waiting start's among them, with no
// mark of a drift that breaks. The control is TestARoundOpenAtBootOverDrainingDriftEnds, which
// ends the same round with no start waiting.
func TestARoundOpenAtBootThatAStartWaitsOnGoesOn(t *testing.T) {
	t.Parallel()
	member := readyWorker(claim.RoleImplementer)
	member.round, member.reasons = podUpdateRound, "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	rig := podBuiltBeforeChecker(t, member)
	image := driftOf(runtime.DriftImage)
	rig.driftsBy(image)
	rig.startWaits(checkerRole, checkerWaits)
	rig.sweepsSettled(2)

	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(checkerRole, podUpdatePod, string(checkerRole))}}.String()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound || c.UpdateReasons != want {
		t.Errorf("the implementer records round %q for %q, want the open round %q kept, its reasons written again as %q",
			c.UpdateRound, c.UpdateReasons, podUpdateRound, want)
	}
	if ended := loggedMessages(t, rig.logs.String(), roundEndsOverDrainingDriftLine); len(ended) > 0 {
		t.Errorf("the sweep ended the round as one over drift that drains: %v", ended)
	}
}

// The two other places a round found open at the boot is first read, by the issue where no claim
// records a pod (podlessBootReading) and at a launch into the round's pod before the first sweep
// (bootReadingAtLaunch), keep the round going where a start waits on the pod, as the place by claim
// does (TestARoundOpenAtBootThatAStartWaitsOnGoesOn): the round's drift only drains, but the start
// needs the pod replaced, so neither place ends the round as one over drift that drains nor keeps
// the pod for that drift, and each writes the round's reasons again, the waiting start's among
// them, with no mark of a drift that breaks. The control is each place read on Breaks rather than
// OpensRound, which ends the round by the issue and keeps the pod at the launch.
func TestARoundOpenAtBootThatAStartWaitsOnGoesOnByIssueAndAtALaunch(t *testing.T) {
	t.Parallel()
	const olderReasons = "image ghcr.io/cybermonklabs/legion-worker@sha256:old, now ghcr.io/cybermonklabs/legion-worker@sha256:new"
	image := driftOf(runtime.DriftImage)
	want := runtime.DriftReasons{image, {Kind: runtime.DriftRoles, Text: waitingStartReason(checkerRole, podUpdatePod, string(checkerRole))}}.String()
	for _, tc := range []struct {
		name   string
		member podUpdateRole
		read   func(*podUpdateRig)
	}{
		{name: "by the issue", member: suspendedRole(claim.RoleImplementer, supervise.SuspendedByDaemon),
			read: func(r *podUpdateRig) { r.tick() }},
		{name: "at a launch", member: releasedUnasked(claim.RoleImplementer), read: func(r *podUpdateRig) {
			if _, err := r.s.roundPodEndsAtLaunch(r.ctx, r.tokens[claim.RoleImplementer], podUpdatePod); err != nil {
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
			rig.startWaits(checkerRole, checkerWaits)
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
			if c := rig.claimOf(claim.RoleImplementer); c.UpdateReasons != want || runtime.Breaks(c.UpdateReasons) {
				t.Errorf("the implementer records round %q for %q, want its reasons written again as %q, with no mark of a drift that breaks",
					c.UpdateRound, c.UpdateReasons, want)
			}
		})
	}
}

// A start's wait is dated by the walk at the first sweep that reads it waiting, by the walk's own
// clock, and not by its row: a start of the checker whose row was queued before a decline of the
// pod was read, but which began to wait only after that read — its row took the place of another
// role's, which keeps that row's created_at (record's EnqueueStart), or its last try failed for
// another cause — opens the round over that decline, since no wait on the pod came before the
// read. The control is the walk as it stood, which dated the wait by the row's created_at, before
// the decline's read, and held the round back.
func TestAStartThatBeganToWaitAfterADeclineOpensTheRoundWhateverItsRowsAge(t *testing.T) {
	t.Parallel()
	rig := podBuiltBeforeChecker(t, readyWorker(claim.RoleImplementer))
	var row int64
	if err := rig.pool.QueryRow(rig.ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at)
		values ('supervise', $1, jsonb_build_object('op', 'start', 'tree', $1::text, 'role', $2::text, 'generation', 1), 1,
		now() + interval '1 day', 'the lane could not read the issue', $3) returning id`,
		podUpdateIssue, string(checkerRole), rig.clock.Now()).Scan(&row); err != nil {
		t.Fatalf("queue the start of the checker: %v", err)
	}
	rig.clock.advance(time.Minute)
	declineWriters[0].write(rig, rig.clock.Now())
	rig.tick()
	rig.noRoundOver("while no start waits on the pod", claim.RoleImplementer)

	rig.clock.advance(time.Minute)
	if _, err := rig.pool.Exec(rig.ctx, `update outbox set last_error = $2 where id = $1`, row, checkerWaits); err != nil {
		t.Fatalf("record the start's wait for the pod: %v", err)
	}
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.wantPodWaitToldNothing("the round opened")
}
