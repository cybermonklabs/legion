package daemon

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The work hold through Dispatch's fill window (dispatch://INFRA-6065 R3): a new version of the
// tree's spec that owes Dispatch's digest reads closed on the record (record.GateOpen, which
// record.TreeGate.Standing reads) while the standing told stays open (record.ToldStanding, which
// record.TreeGate.StandingTold reads) until the digest settles the version.

// digestFill is Dispatch's fill, which writes each digest (artifact.digest).
var digestFill = dispatch.Actor{Kind: "system", ID: "digest-fill"}

// hashGateFact is the fact the daemon decodes (intake.DecodeDispatchEvent) from the hash-gate
// event fixture name (hashGateEvent, over the wire contract of Dispatch's hash gate) as an event
// of the rig's root at seq by actor, its artifact the root's spec and its payload changed by
// change.
func (r *workHoldRig) hashGateFact(name string, seq int64, actor dispatch.Actor, change func(payload map[string]any)) intake.DispatchArtifact {
	r.t.Helper()
	raw := hashGateEvent(r.t, name, r.tree.key, seq, actor, func(payload map[string]any) {
		payload["artifact_id"] = r.tree.document
		change(payload)
	})
	fact, unread, err := intake.DecodeDispatchEvent(r.tree.project, r.tree.key, raw)
	if err != nil || len(unread) != 0 {
		r.t.Fatalf("decode the %s event of %s = %v, unread %v; want it decoded whole", name, r.tree.key, err, unread)
	}
	artifact, ok := fact.(intake.DispatchArtifact)
	if !ok {
		r.t.Fatalf("the %s event of %s decodes to %#v, want an artifact fact", name, r.tree.key, fact)
	}
	return artifact
}

// owedVersion is the root's architect writing version of the root's spec at Dispatch's seq, a
// version that owes its digest (artifact-version.json: digest_owed true), which opens the fill
// window.
func (r *workHoldRig) owedVersion(version int, seq int64) {
	r.t.Helper()
	r.apply(fmt.Sprintf("owed-version-%d", version), r.hashGateFact("artifact-version.json", seq, architectSession, func(payload map[string]any) {
		payload["version"] = map[string]any{"number": version}
	}))
}

// digest is Dispatch's verdict on version of the root's spec at seq (artifact-digest.json), which
// ends the fill window: current says whether the person's approval of the rig's approved version
// stands for it.
func (r *workHoldRig) digest(version int, seq int64, current bool) {
	r.t.Helper()
	r.apply(fmt.Sprintf("digest-%d", version), r.hashGateFact("artifact-digest.json", seq, digestFill, func(payload map[string]any) {
		payload["version"], payload["approval_current"] = version, current
		if current {
			payload["approved_version"] = r.tree.approved
			return
		}
		delete(payload, "approved_version")
		delete(payload, "approved_sha256")
	}))
}

// workHold is the record of the work hold of the rig's tree (record.Store.TreeWorkHold), nil where
// the record holds none.
func (r *workHoldRig) workHold() *record.WorkHold {
	r.t.Helper()
	var hold *record.WorkHold
	r.inTx(func(tx pgx.Tx) error {
		var err error
		hold, err = r.records.TreeWorkHold(r.ctx, tx, r.tree.key)
		return err
	})
	return hold
}

// wantTheFillWindow fails t where the root's gate (the outbox's treeGate) does not stand in the
// fill window: closed on the record (record.TreeGate.Standing) and open as told
// (record.TreeGate.StandingTold).
func (r *workHoldRig) wantTheFillWindow() {
	r.t.Helper()
	gate, err := r.runner.treeGate(r.ctx, r.tree.key)
	if err != nil {
		r.t.Fatalf("read the gate of %s: %v", r.tree.key, err)
	}
	_, closed := gate.Standing()
	_, toldClosed := gate.StandingTold()
	if !closed || toldClosed {
		r.t.Fatalf("the gate of %s = %+v reads closed %t on the record and closed %t as told, want closed on the record and open as told: the fill window",
			r.tree.key, gate.Rows, closed, toldClosed)
	}
}

// wantNoOneStopped fails t where the work hold stopped anything of the rig's tree: a work hold
// recorded that stands, a stop of the hold queued, or a claim stored stopped by the hold.
func (r *workHoldRig) wantNoOneStopped(when string) {
	r.t.Helper()
	if hold := r.workHold(); hold != nil && hold.Standing() {
		r.t.Fatalf("%s the record holds the work hold %+v standing, want none", when, hold)
	}
	for _, stop := range startRequestsOf(r.t, r.pool, r.tree.key, "suspend") {
		if stop.SuspendedBy == supervise.SuspendedByHold {
			r.t.Fatalf("%s the outbox holds the hold's stop %+v of the %s, want none", when, stop, stop.Role)
		}
	}
	var stopped int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from claims where suspended_by = $1`, string(supervise.SuspendedByHold)).Scan(&stopped); err != nil {
		r.t.Fatalf("count the claims the hold stopped: %v", err)
	}
	if stopped != 0 {
		r.t.Fatalf("%s %d claims stand stopped by the hold, want none", when, stopped)
	}
}

// wantNoCloseTold fails t where any role of the rig's tree was sent the close of version: no
// message published or kept for a role's next holder says it, and no close message waits in the
// outbox.
func (r *workHoldRig) wantNoCloseTold(version int, when string) {
	r.t.Helper()
	closed := r.closedSentence(version)
	_, delivered := r.publisher.snapshot()
	for _, publish := range append(delivered, r.publisher.keptCopies()...) {
		if strings.HasPrefix(publish.message, closed) {
			r.t.Fatalf("%s %s was sent the close %q, want no role told it", when, publish.topic, publish.message)
		}
	}
	var waiting int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where kind = $1 and coalesce((payload->>'close')::boolean, false)`,
		string(record.OutboxKindRoleMessage)).Scan(&waiting); err != nil {
		r.t.Fatalf("count the close messages the outbox holds: %v", err)
	}
	if waiting != 0 {
		r.t.Fatalf("%s the outbox holds %d close messages, want none", when, waiting)
	}
}

// wantTheImplementersWait fails t where the start fence of the root's implementer (the outbox's
// startWaitsForTheHold) does not answer want, a wait that is routine (routineWait) exactly where
// routine says.
func (r *workHoldRig) wantTheImplementersWait(routine bool, want, when string) {
	r.t.Helper()
	err := r.runner.startWaitsForTheHold(r.ctx, r.issue(), claim.RoleImplementer, false)
	if !errors.Is(err, wait.ErrWaiting) || routineWait(err) != routine || err.Error() != want {
		r.t.Fatalf("%s the fence of the implementer's start = %v (routine %t), want a wait %q that is routine %t",
			when, err, routineWait(err), want, routine)
	}
}

// wantTheDigestWaitWarns fails t where the implementer's start, waiting in the fill window, waits
// on anything but the plain wait that names the digest still owed: no hold is recorded and no
// opening will end that wait, so it is no routine wait, and the outbox logs each run of its row as
// a warning once the row has waited waitWarnAttempts times, as on the first phase's wait at
// designGateHoldsStart, so a digest that never comes is seen. The row has waited through the
// tester's move back (testerMovesBack drains the outbox), and waits once more in each pass of the
// drain here.
func (r *workHoldRig) wantTheDigestWaitWarns() {
	r.t.Helper()
	want := fmt.Sprintf("the implementer of %s waits for Dispatch's digest of version 4 of the spec document (%s) of %s: "+
		"the design gate reads closed until the digest shows the approval standing for that version", r.tree.key, r.tree.document, r.tree.key)
	r.wantTheImplementersWait(false, want, "in the fill window")
	logs := &syncBuffer{}
	r.runner.log = jsonLogger(logs)
	r.drain()
	r.runner.log = quietLogger()
	if !slices.ContainsFunc(loggedMessages(r.t, logs.String(), "outbox row waits"), func(line map[string]any) bool {
		text, _ := line["error"].(string)
		return line["level"] == "WARN" && strings.Contains(text, want)
	}) {
		r.t.Fatalf("the outbox logged no warning of the implementer's start waiting in the fill window, want its wait %q at WARN:\n%s", want, logs.String())
	}
}

// The fill window under `gates.hold: work` (dispatch://INFRA-4528's R2 over
// dispatch://INFRA-6065's R3). The root stands in testing, its tester at work and its architect
// live. Version 4 of the spec arrives owing its digest, and in that window the tester moves the
// root back to implementing, which queues the implementer's start of its phase. The work hold's
// start fence reads the standing on the record (the outbox's startWaitsForTheHold), so the start
// waits and the runtime launches nothing for it. The close and its stops read the standing told,
// so the window stops no one: no hold is recorded, no stop is queued, no claim stands stopped by
// the hold, and no role is sent the close. Then the digest settles the version:
//   - approved: the gate reads open on the record and as told, and the start runs within the
//     outbox's retry backoff, launching the implementer once; still nothing is stopped and no
//     role is sent the close;
//   - refused: the digest reports the approval not current, so the standing told closes, and the
//     hold closes as on any version: its record stands, the architect and the tester are told the
//     close, the tester is stopped, and the start still waits.
//
// The negative control is the start fence reading the standing told (record.TreeGate.StandingTold
// in startWaitsForTheHold): the held start then runs in the window, and each case fails at the
// check that it waits (wantTheImplementerWaits). The wait in the window is a plain one that names
// the digest still owed and warns once its row has waited long, and the wait once the refused
// digest closed the hold is the hold's routine one; the control of that is the fence answering
// the hold's routine wait in the window too, which fails at wantTheDigestWaitWarns.
func TestWorkHoldHoldsAStartThroughTheFillWindowAndStopsNoOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		current bool
	}{
		{name: "approved digest", current: true},
		{name: "refused digest", current: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := testerAtWork(t)

			r.owedVersion(4, 10)
			r.wantTheFillWindow()
			r.testerMovesBack()
			r.wantTheImplementerWaits(phase.Implementing, "the tester's move back in the fill window")
			r.wantNoOneStopped("in the fill window")
			r.wantNoCloseTold(4, "in the fill window")
			r.wantTheDigestWaitWarns()

			r.digest(4, 11, tc.current)
			if tc.current {
				r.clock.advance(65 * time.Second)
				r.runOnce()
				r.wantTheImplementerStarted("the empty list is not covered")
				r.wantNoOneStopped("once the digest approved version 4")
				r.wantNoCloseTold(4, "once the digest approved version 4")
				return
			}
			r.drain()
			if hold := r.workHold(); hold == nil || !hold.Standing() || hold.Version != 4 {
				t.Fatalf("the record holds the work hold %+v once the digest refused version 4, want it standing at version 4", hold)
			}
			if got, want := r.published(claim.RoleArchitect), r.closedSentence(4)+" "+holdSentence+" "+architectCloseEnding; len(got) == 0 || got[len(got)-1] != want {
				t.Fatalf("the architect was told %q once the digest refused version 4, want the close for an architect last, %q", got, want)
			}
			if got := r.published(claim.RoleTester); len(got) == 0 || got[len(got)-1] != r.workerClose(4) {
				t.Fatalf("the tester was told %q once the digest refused version 4, want the close last, %q", got, r.workerClose(4))
			}
			r.wantHeld(claim.RoleTester, 1, "once the digest refused version 4")
			r.wantTheImplementerWaits(phase.Implementing, "the refused digest")
			r.wantTheImplementersWait(true, fmt.Sprintf("the implementer of %s waits for the work hold of its tree to end: "+
				"version 4 of the spec document (%s) of %s closed the design gate", r.tree.key, r.tree.document, r.tree.key),
				"once the digest refused version 4")
		})
	}
}
