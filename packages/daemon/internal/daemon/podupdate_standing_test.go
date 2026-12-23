package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// actAnswer is how actReads answers the read of an act.
type actAnswer int

const (
	readUncertain actAnswer = iota + 1
	readFails
	readBusy
	readNotMade
	readMade
)

// actReads answers the read of each act whose target answers names as it says, as the sandbox
// runtime answers a Suspended Sandbox's volume act (uncertain), an API server that refuses the read
// (fails), a turn another holds (busy), a target still in use (not made) and a target gone (made);
// every other read is the fake's. delay runs before each read it answers, so a test can make each
// read take time on the rig's clock, and first runs before the first read it answers, so a test can
// have another act's finish take records while that read is under way.
type actReads struct {
	*fake.Runtime
	answers map[string]actAnswer
	delay   func()
	first   func()
}

func (r *actReads) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	answer, ok := r.answers[act.Target]
	if !ok {
		return r.Runtime.ReadAct(ctx, issue, act, decide)
	}
	if r.first != nil {
		r.first()
		r.first = nil
	}
	if r.delay != nil {
		r.delay()
	}
	switch answer {
	case readUncertain:
		return decide(ctx, runtime.ActUncertain)
	case readFails:
		return errors.New("the API server refused the read of the act")
	case readBusy:
		return runtime.ErrTurnBusy
	case readNotMade:
		return decide(ctx, runtime.ActNotMade)
	}
	return decide(ctx, runtime.ActMade)
}

// The targets the records of the table take: the round's pod, another pod of the issue, and three
// Sandboxes' volumes.
const (
	standingOtherPod = "7c1e9d2a-55b0-4f6e-a0d4-3b8f2c6e9a11"
	standingVolume   = "uid-sandbox-standing"
	standingVolume2  = "uid-sandbox-standing-2"
	standingVolume3  = "uid-sandbox-standing-3"
)

// standingFixture writes one standing record of a replacement of the issue's pod, and answers it.
type standingFixture func(t *testing.T, rig *podUpdateRig) store.PodReplacement

// writeStanding writes r as a record a call or a daemon left standing.
func writeStanding(t *testing.T, rig *podUpdateRig, r store.PodReplacement, err error) store.PodReplacement {
	t.Helper()
	if err == nil {
		err = rig.s.supervisor.store.RecordPodReplacement(rig.ctx, podUpdateProject, r, false)
	}
	if err != nil {
		t.Fatalf("write the standing record: %v", err)
	}
	return r
}

// ownRecord is the record of the open round's replacement of its pod by issue, over a read that
// found a commit no branch holds; via is viaLaunch for a launch's replacement as the round's own,
// which this daemon remembers (replacedAtLaunch).
func ownRecord(by roundReplacer) standingFixture {
	return func(t *testing.T, rig *podUpdateRig) store.PodReplacement {
		read := workspaceRead{round: podUpdateRound, by: by, at: rig.clock.Now(), work: roundUnpushed}
		recorded, err := roundRecordOf(podUpdateIssue, podUpdatePod, read, podUpdateDrift)
		recorded = writeStanding(t, rig, recorded, err)
		if by == viaLaunch {
			read.operation = recorded.Operation
			rig.s.replacedAtLaunch(podUpdateIssue, podUpdateRound, replacedLaunch{read: read, record: recorded})
		}
		return recorded
	}
}

// overRecord is the record of a round of the issue that is over: no claim records it.
func overRecord(t *testing.T, rig *podUpdateRig) store.PodReplacement {
	read := workspaceRead{round: "pod:" + standingOtherPod, by: viaIssue, at: rig.clock.Now(), work: roundUnpushed}
	recorded, err := roundRecordOf(podUpdateIssue, standingOtherPod, read, podUpdateDrift)
	return writeStanding(t, rig, recorded, err)
}

// launchRecord is a launch's own record of no round, of an act on act's target; withPod is a
// delete of the issue's Sandbox and its volume over the live round's pod.
func launchRecord(act runtime.RecordedAct, withPod bool) standingFixture {
	return launchRecordAs(fmt.Sprintf("launch-%s-%t", act.Target, withPod), act, withPod)
}

// launchRecordAs is launchRecord under operation, so two launches can record one act.
func launchRecordAs(operation string, act runtime.RecordedAct, withPod bool) standingFixture {
	return func(t *testing.T, rig *podUpdateRig) store.PodReplacement {
		taken := runtime.TakenPod{Operation: operation, Claim: rig.tokens[claim.RoleImplementer],
			Issue: podUpdateIssue, Why: "the launch replaces what the issue's Sandbox holds", Act: act, Work: roundUnpushed}
		if withPod {
			taken.PodUID, taken.WithPod = podUpdatePod, true
		}
		recorded, err := launchRecordOf(taken)
		return writeStanding(t, rig, recorded, err)
	}
}

// takenByLaunch records a launch's act on act's target and finishes its record as that launch's
// own finish does (store.Store.FinishPodReplacement), taking every record of what the act takes,
// and posts no round's end: another act's finish that has not posted its end yet.
func takenByLaunch(t *testing.T, rig *podUpdateRig, act runtime.RecordedAct) {
	t.Helper()
	recorded := launchRecordAs("launch-taking-"+act.Target, act, false)(t, rig)
	if _, err := rig.s.supervisor.store.FinishPodReplacement(rig.ctx, podUpdateProject, podUpdateIssue, recorded.Operation, nil, nil, nil); err != nil {
		t.Fatalf("finish the taking launch's record: %v", err)
	}
}

// unreadableRecord is a record whose encoding this daemon cannot read.
func unreadableRecord(t *testing.T, rig *podUpdateRig) store.PodReplacement {
	return writeStanding(t, rig, store.PodReplacement{Operation: "unreadable", Issue: podUpdateIssue, PodUID: standingOtherPod,
		Act: runtime.PodAct(standingOtherPod), Record: []byte(`[]`)}, nil)
}

// walkVerdict is what a walk takes from the issue's standing records (standingReplacements).
type walkVerdict int

const (
	// walkFree: the walk decides the issue, and hands nothing on.
	walkFree walkVerdict = iota
	// walkHeld: the walk decides nothing of the issue, and hands its records to a finish.
	walkHeld
	// walkDecidesFirst: the walk decides the issue, then hands its records to a finish.
	walkDecidesFirst
)

func (v walkVerdict) String() string {
	return [...]string{"free", "held", "decides first"}[v]
}

// standingWant is what the three modes of the one loop decide of a row: the walk's hand-on, the
// finish's answer (holds, where the walk hands records on), and the walk that finish asks for
// where nothing holds (marked).
type standingWant struct {
	walk         walkVerdict
	holds        bool
	markedHeld   bool
	roundEnded   bool
	recordsAfter int
}

// standingRow is one case of the loop: the records that stand, written oldest first, how the
// runtime answers each act's read, and what the loop decides, for that order and for the reverse
// one (reversed, where it differs). afterFinish is written after the finish and before the walk it
// asks for, as a launch can record its act between the two. taken, where it names a target, is a
// launch's act whose finish takes records while the finish's first read is under way
// (takenByLaunch).
type standingRow struct {
	name        string
	noRound     bool
	records     []standingFixture
	afterFinish []standingFixture
	taken       runtime.RecordedAct
	answers     map[string]actAnswer
	refuse      bool
	want        standingWant
	reversed    *standingWant
}

// TestTheStandingRecordsLoop drives the one loop over an issue's standing records through the
// walk's read (standingReplacements, which leaves unread and hands on), the walk and the finish it
// starts (walkAndStart, runPodOperation, which reads each act), and the walk that finish asks for,
// and holds each row to what the sweep decided when it finished the records itself before its
// issues: a record holds its issue's round while it stands only where it is the record of that
// open round and not the walk's.
func TestTheStandingRecordsLoop(t *testing.T) {
	t.Parallel()
	byIssue, viaLaunchRecord := ownRecord(viaIssue), ownRecord(viaLaunch)
	podLaunch, volumeLaunch, volumeLaunch2 := launchRecord(runtime.PodAct(podUpdatePod), false), launchRecord(runtime.VolumeAct(standingVolume), false),
		launchRecord(runtime.VolumeAct(standingVolume2), false)
	podLaunch2 := launchRecordAs("launch-of-the-pod-2", runtime.PodAct(podUpdatePod), false)
	withPodLaunch, withPodLaunch2 := launchRecord(runtime.VolumeAct(standingVolume), true), launchRecord(runtime.VolumeAct(standingVolume2), true)
	held := standingWant{walk: walkHeld, holds: true, recordsAfter: 1}
	freed := standingWant{walk: walkDecidesFirst, recordsAfter: 1}
	rows := []standingRow{
		{name: "the open round's own record read uncertain", records: []standingFixture{byIssue}, answers: map[string]actAnswer{podUpdatePod: readUncertain}, want: held},
		{name: "the open round's own record whose read fails", records: []standingFixture{byIssue}, answers: map[string]actAnswer{podUpdatePod: readFails}, want: held},
		{name: "the open round's own record whose turn another holds", records: []standingFixture{byIssue}, answers: map[string]actAnswer{podUpdatePod: readBusy}, want: held},
		{name: "the open round's own record beside a standing launch record of its pod", records: []standingFixture{byIssue, podLaunch},
			answers: map[string]actAnswer{podUpdatePod: readUncertain}, want: standingWant{walk: walkHeld, holds: true, recordsAfter: 2}},
		{name: "the open round's own record whose act was made, its finish refused by the store", records: []standingFixture{byIssue},
			answers: map[string]actAnswer{podUpdatePod: readMade}, refuse: true, want: held},
		{name: "the open round's own record whose act was not made", records: []standingFixture{byIssue},
			answers: map[string]actAnswer{podUpdatePod: readNotMade}, want: standingWant{walk: walkHeld}},
		{name: "the open round's own record whose act was made", records: []standingFixture{byIssue},
			answers: map[string]actAnswer{podUpdatePod: readMade}, want: standingWant{walk: walkHeld, roundEnded: true}},
		{name: "a remembered launch's replacement as the round's own", records: []standingFixture{viaLaunchRecord}, want: standingWant{recordsAfter: 1}},
		{name: "a remembered launch's replacement beside a launch record read uncertain", records: []standingFixture{viaLaunchRecord, volumeLaunch},
			answers: map[string]actAnswer{standingVolume: readUncertain}, want: standingWant{walk: walkDecidesFirst, recordsAfter: 2}},
		{name: "a remembered launch's replacement beside a launch record whose read fails", records: []standingFixture{viaLaunchRecord, volumeLaunch},
			answers: map[string]actAnswer{standingVolume: readFails}, want: standingWant{walk: walkDecidesFirst, recordsAfter: 2}},
		{name: "a remembered launch's replacement beside a launch record whose turn another holds", records: []standingFixture{viaLaunchRecord, volumeLaunch},
			answers: map[string]actAnswer{standingVolume: readBusy}, want: standingWant{walk: walkDecidesFirst, recordsAfter: 2}},
		{name: "a launch record of no round read uncertain, before any round", noRound: true, records: []standingFixture{volumeLaunch},
			answers: map[string]actAnswer{standingVolume: readUncertain}, want: standingWant{walk: walkHeld, recordsAfter: 1}},
		{name: "a launch record of no round whose read fails, beside an open round", records: []standingFixture{volumeLaunch},
			answers: map[string]actAnswer{standingVolume: readFails}, want: freed},
		{name: "the record of a round that is over", records: []standingFixture{overRecord}, answers: map[string]actAnswer{standingOtherPod: readUncertain}, want: freed},
		{name: "a record this daemon cannot read", records: []standingFixture{unreadableRecord}, want: standingWant{recordsAfter: 1}},
		{name: "a later record of a target the walk owns", records: []standingFixture{podLaunch, viaLaunchRecord}, answers: map[string]actAnswer{podUpdatePod: readUncertain},
			want: standingWant{recordsAfter: 2}, reversed: &standingWant{walk: walkHeld, holds: true, recordsAfter: 2}},
		{name: "a later record of a target the walk owns beside a standing record of another target", records: []standingFixture{podLaunch, viaLaunchRecord, volumeLaunch},
			answers: map[string]actAnswer{podUpdatePod: readUncertain, standingVolume: readUncertain}, want: standingWant{walk: walkDecidesFirst, recordsAfter: 3},
			reversed: &standingWant{walk: walkHeld, holds: true, recordsAfter: 3}},
		{name: "a launch's delete over the round's pod read uncertain beside the remembered launch's replacement of that pod", records: []standingFixture{withPodLaunch, viaLaunchRecord},
			answers: map[string]actAnswer{standingVolume: readUncertain}, want: standingWant{walk: walkHeld, holds: true, recordsAfter: 2}},
		{name: "two launch records of other targets: the finish reads one", records: []standingFixture{volumeLaunch, volumeLaunch2},
			answers: map[string]actAnswer{standingVolume: readNotMade, standingVolume2: readNotMade}, want: standingWant{walk: walkDecidesFirst, recordsAfter: 1}},
		{name: "a launch's delete over the round's pod read uncertain, then the remembered launch's replacement of that pod", records: []standingFixture{withPodLaunch},
			afterFinish: []standingFixture{viaLaunchRecord}, answers: map[string]actAnswer{standingVolume: readUncertain},
			want: standingWant{walk: walkHeld, markedHeld: true, recordsAfter: 2}},
		{name: "two launch records of the round's pod's own act, the first read not made: the second stands unread", records: []standingFixture{podLaunch, podLaunch2},
			answers: map[string]actAnswer{podUpdatePod: readNotMade}, want: standingWant{walk: walkHeld, recordsAfter: 1}},
		{name: "two launches' deletes over the round's pod of two volumes, the first read not made and the second made", records: []standingFixture{withPodLaunch, withPodLaunch2},
			answers: map[string]actAnswer{standingVolume: readNotMade, standingVolume2: readMade}, want: standingWant{walk: walkHeld}},
		{name: "the open round's own record that another act's finish takes while it is read", records: []standingFixture{byIssue}, taken: runtime.PodAct(podUpdatePod),
			answers: map[string]actAnswer{podUpdatePod: readMade}, want: standingWant{walk: walkHeld, holds: true}},
		{name: "a launch's delete over the pod that another act's finish takes while it is read, beside a launch record of its volume", noRound: true,
			records: []standingFixture{withPodLaunch, volumeLaunch}, taken: runtime.PodAct(podUpdatePod), answers: map[string]actAnswer{standingVolume: readMade},
			want: standingWant{walk: walkHeld, recordsAfter: 1}},
	}
	for _, row := range rows {
		orders := [][]standingFixture{row.records}
		if len(row.records) > 1 {
			reversed := slices.Clone(row.records)
			slices.Reverse(reversed)
			orders = append(orders, reversed)
		}
		for i, records := range orders {
			want, order := row.want, "oldest first"
			if i == 1 {
				order = "newest first"
				if row.reversed != nil {
					want = *row.reversed
				}
			}
			t.Run(row.name+", written "+order, func(t *testing.T) {
				t.Parallel()
				rig := standingRig(t, row.noRound)
				if row.refuse {
					rig.refuseWorkspaceTaken()
				}
				for _, stand := range records {
					stand(t, rig)
				}
				reads := &actReads{Runtime: rig.rt, answers: row.answers}
				if row.taken.Target != "" {
					reads.first = func() { takenByLaunch(t, rig, row.taken) }
				}
				rig.s.runtime = reads
				rig.loopDecides(t, want, !row.noRound, func() {
					for _, stand := range row.afterFinish {
						stand(t, rig)
					}
				})
			})
		}
	}
}

// standingRig is a rig whose one issue records an update round over podUpdatePod, before its bound,
// unless noRound.
func standingRig(t *testing.T, noRound bool) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	if !noRound {
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	}
	return rig
}

// loopDecides holds the three modes of the loop over the rig's standing records to want; open is
// whether the rig's issue records a round, and afterFinish writes what the row writes between the
// finish and the walk it asks for. The walk's read of the records (standingReplacements) changes
// nothing; the walk and the finish it starts then run as the scheduler runs them (walkAndStart).
func (r *podUpdateRig) loopDecides(t *testing.T, want standingWant, open bool, afterFinish func()) {
	t.Helper()
	standing, err := r.s.standingReplacements(r.ctx, r.snapshot())
	if err != nil {
		t.Fatalf("read the standing records: %v", err)
	}
	_, handed := standing.finishing[podUpdateIssue]
	got := walkFree
	switch {
	case standing.held[podUpdateIssue] && handed:
		got = walkHeld
	case handed:
		got = walkDecidesFirst
	case standing.held[podUpdateIssue]:
		t.Fatalf("the walk held the issue and handed nothing on")
	}
	if got != want.walk {
		t.Fatalf("the walk %s the issue, want %s", got, want.walk)
	}
	if handed {
		rewalk := make(chan struct{}, 1)
		r.s.walkAndStart(r.ctx, r.snapshot(), rewalk, func(op func()) { op() }, true)
		select {
		case <-rewalk:
			if want.holds {
				t.Fatal("the finish asked for a walk at once, want a record it left standing to hold the round")
			}
		default:
			if !want.holds {
				t.Fatal("the finish asked for no walk, want no record it left standing to hold the round")
			}
		}
		if !want.holds {
			afterFinish()
			marked, err := r.s.standingReplacements(r.ctx, r.snapshot())
			if err != nil {
				t.Fatalf("read the standing records: %v", err)
			}
			if marked.held[podUpdateIssue] != want.markedHeld || len(marked.finishing) != 0 {
				t.Fatalf("the walk the finish asked for held the issue %t and handed on %+v, want held %t and nothing handed on",
					marked.held[podUpdateIssue], marked.finishing, want.markedHeld)
			}
		}
	}
	r.settleAll()
	if ended := r.claimOf(claim.RoleImplementer).UpdateRound == ""; open && ended != want.roundEnded {
		t.Fatalf("the round ended %t, want %t", ended, want.roundEnded)
	}
	if records := r.replacementRecords(); records != want.recordsAfter {
		t.Fatalf("%d records stand after the loop, want %d", records, want.recordsAfter)
	}
}

// A launch's delete of the issue's Sandbox over the pod of a round past its bound, whose act was
// made, is finished before the round is decided: the round ends as the launch's act, with the
// launch's one workspace-taken notice and no word on the issue, and no replacement of the round's
// pod is decided.
func TestADueRoundsPodTakenByALaunchEndsAsTheLaunchsAct(t *testing.T) {
	t.Parallel()
	rig := standingRig(t, false)
	ownRecord(viaIssue)(t, rig)
	launchRecord(runtime.VolumeAct(standingVolume), true)(t, rig)
	rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{standingVolume: readMade}}
	rig.clockAt(podUpdateBound.Add(time.Minute))
	rig.tick()
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("the implementer still records round %q, want it ended as the launch's act", c.UpdateRound)
	}
	if told := rig.architectNotices(record.WorkspaceTakenNotice); len(told) != 1 {
		t.Fatalf("the architect was told %+v, want the launch's one workspace-taken notice", told)
	}
	if messages := rig.messages(); len(messages) != 0 {
		t.Fatalf("the issue was written %q, want nothing: the launch's notice is the one word of the act", messages)
	}
	if calls := rig.rt.CallsOf("ReplacePod"); len(calls) != 0 {
		t.Fatalf("the round's pod was replaced %+v, want no replacement: the launch's act took it", calls)
	}
}

// Records of other targets, of no round, whose reads each take a minute, delay the decision of a
// round past its bound by one read at most: the walk five seconds before the bound decides the
// round, not due yet, and hands the records on; their finish reads one of them across the bound and
// leaves the others for a later walk; and the walk it asks for decides the round within two minutes
// of its bound (dispatch://INFRA-8862 R2).
func TestADueRoundIsDecidedBesideSlowReadsOfOtherTargets(t *testing.T) {
	t.Parallel()
	rig := standingRig(t, false)
	for _, volume := range []string{standingVolume, standingVolume2, standingVolume3} {
		launchRecord(runtime.VolumeAct(volume), false)(t, rig)
	}
	reads := 0
	rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{standingVolume: readUncertain, standingVolume2: readUncertain, standingVolume3: readUncertain},
		delay: func() {
			reads++
			rig.clock.advance(time.Minute)
		}}
	rig.clockAt(podUpdateBound.Add(-5 * time.Second))
	rig.tick()
	if reads != 1 {
		t.Fatalf("the finish read %d acts before the round's decision, want one", reads)
	}
	decided := loggedLines(t, rig.logs.String(), "supervise: pod update replacement decided")
	if len(decided) == 0 {
		t.Fatal("no replacement of the round's pod was decided")
	}
	decidedAt, _ := decided[0]["decidedAt"].(string)
	at, err := time.Parse(time.RFC3339Nano, decidedAt)
	if err != nil || at.After(podUpdateBound.Add(2*time.Minute)) {
		t.Fatalf("the round was decided at %q, want within two minutes of its bound %v", decidedAt, podUpdateBound)
	}
}
