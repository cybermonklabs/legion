package main

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/privatebucket"
	"github.com/sjawhar/envoy/legiontasks"
)

// A claim's task value names an issue of the claim's project, so the task relay relays it to the
// session holding the claim's role only as that project's other messages reach the session
// (sessionRelays.taskVerdict, the rule privateVerdict gives each frame of a session's consumer).
// The claim is a role of PRIV, a private project, held by a session whose token lists PRIV for a
// person PRIV's value names:
//
//   - a value written while the holder sees PRIV is relayed, at its revision: the positive
//     control, which shows the private rig relays a task value at all;
//   - a value written while the view cannot tell PRIV (failed closed) is held: nothing is relayed
//     while the view stays so, and once it answers again the value is relayed, at its own revision,
//     with no later write of the key;
//   - a value written once PRIV's value no longer names the holder's person is withheld: nothing is
//     relayed, and the withheld line names the claim, the session and PRIV, once for that record,
//     however often a claim change has the relay weigh the key again.
//
// The negative control is taskVerdict made to pass every value: the second row's hold and the
// third row's withholding both fail.
func TestATaskValueOfAPrivateProjectReachesOnlyAHolderThatSeesIt(t *testing.T) {
	t.Parallel()
	const (
		project = "PRIV"
		person  = "member@example.com"
		heir    = "heir@example.com"
		holder  = "ses_task_private_holder"
		claim   = "legion-priv-priv-7-implementer"
	)
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	applied := rig.putValue(t, rig.projectValue(project, nil, []string{person, heir}))
	rig.startView(t)
	rig.awaitApplied(t, applied)
	js, err := jetstream.New(rig.admin)
	if err != nil {
		t.Fatalf("open JetStream as the daemon: %v", err)
	}
	kv := createTaskBucketOn(t, js)
	epoch := taskEpoch(t, js)
	startTestTaskRelay(t, rig.relays, taskTestInterval, taskRelayReadInterval, taskTestOpenWait)
	session := startTaskStandIn(t, rig.adminURL, holder)
	token := rig.token(holder, person, project)
	rig.register(t, token, holder)
	rig.claim(t, token, holder, claim, "")

	seen := putTask(t, kv, claim, 3)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, seen, encodedTask(t, 3))

	release := rig.failClosed(t)
	held := putTask(t, kv, claim, 4)
	session.none(t, time.Second)
	release()
	session.next(t, 10*time.Second).require(t, claim, legiontasks.OpPut, epoch, held, encodedTask(t, 4))

	applied = rig.putValue(t, rig.projectValue(project, nil, []string{heir}))
	rig.awaitApplied(t, applied)
	withheld := putTask(t, kv, claim, 5)
	withheldLines := func() int {
		return logRecords(rig.harness.logs.String(), taskRelayWithheldLine, func(record map[string]any) bool {
			return record["claim"] == claim && record["session_id"] == holder && record["project"] == project &&
				record["revision"] == float64(withheld)
		})
	}
	waitFor(t, "the task relay's line withholding PRIV's value from a holder that no longer sees PRIV", func() bool { return withheldLines() > 0 })
	session.none(t, time.Second)
	// A registration renews the session's claims, a change of the claim that has the relay weigh
	// the key again: it relays nothing, and writes no second line for the same record.
	rig.register(t, token, holder)
	session.none(t, time.Second)
	if lines := withheldLines(); lines != 1 {
		t.Fatalf("the task relay wrote %d lines withholding revision %d of %s; want 1", lines, withheld, claim)
	}
}

// A limited member's session that holds a claim of a role of OTHER, a project the member's
// limitation does not hold it to, is relayed none of the claim's task values
// (sessionRelays.taskVerdict), as the limited-member rule passes none of OTHER's frames
// (limitedFrameVerdict). The session claims the role while limited-members does not name its
// person, and a value written then is relayed, the positive control; once limited-members holds
// the person to PUB, a value written is not relayed, and the withheld line names the claim, the
// session and OTHER. The negative control is taskVerdict's limited-member clause removed: the
// value is relayed, and the row fails.
func TestATaskValueOfAnotherProjectsRoleIsWithheldFromALimitedMember(t *testing.T) {
	t.Parallel()
	const (
		pub    = "PUB"
		other  = "OTHER"
		person = "limited@example.com"
		holder = "ses_task_limited_holder"
		claim  = "legion-other-other-7-implementer"
	)
	rig := newPrivateRig(t, privateRigOptions{grant: listenerPrivateGrant, bucket: true})
	rig.startView(t)
	rig.awaitCurrent(t)
	js, err := jetstream.New(rig.admin)
	if err != nil {
		t.Fatalf("open JetStream as the daemon: %v", err)
	}
	kv := createTaskBucketOn(t, js)
	epoch := taskEpoch(t, js)
	startTestTaskRelay(t, rig.relays, taskTestInterval, taskRelayReadInterval, taskTestOpenWait)
	session := startTaskStandIn(t, rig.adminURL, holder)
	token := rig.token(holder, person, pub, other)
	rig.register(t, token, holder)
	rig.claim(t, token, holder, claim, "")

	seen := putTask(t, kv, claim, 3)
	session.next(t, 5*time.Second).require(t, claim, legiontasks.OpPut, epoch, seen, encodedTask(t, 3))

	rig.awaitApplied(t, rig.putValue(t, privatebucket.NewLimitedMembers(map[string][]string{person: {pub}})))
	withheld := putTask(t, kv, claim, 4)
	withheldLines := func() int {
		return logRecords(rig.harness.logs.String(), taskRelayWithheldLine, func(record map[string]any) bool {
			return record["claim"] == claim && record["session_id"] == holder && record["project"] == other &&
				record["revision"] == float64(withheld)
		})
	}
	// The relay weighs the value once: it writes the withheld line, or, passing the value, relays
	// it to the stand-in.
	waitFor(t, "the task relay to weigh OTHER's value for a limited member held to PUB", func() bool {
		return withheldLines() > 0 || len(session.tasks) > 0
	})
	session.none(t, time.Second)
	if lines := withheldLines(); lines != 1 {
		t.Fatalf("the task relay wrote %d lines withholding revision %d of %s from a limited member held to PUB; want 1", lines, withheld, claim)
	}
}
