package main

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolenotice"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheListenerSweepSkipsTheKeptDaemonLane holds the sweep's walk of the kept copies
// (walkKeptCopies) to the role copies alone. The stored notices to a project's daemon
// (bus.KeptDaemonSubject) and to a session (bus.KeptSessionSubject) lie under the kept prefix the
// copies lie under, and the stream holds them beside the copies of two roles, on a default lane and
// on a keep-time lane: before the first copy, between the copies, and after the newest one. Each
// notice is stored as its producer stores it, under its complete notice id: the daemon's the shared
// exception body, the session's the production builder's dead letter. The walk's own result names
// the role copies and nothing else: how far it read (keptCopyWalk.readThrough), which is the newest
// role copy and no notice, though a notice of each family is stored after that copy; how many
// copies it read and the newest of them; and each role's lanes with their copies in stream order.
//
// It fails if the walk's scan is widened past the two families of role copies: a walk of the whole
// kept prefix in place of bus.KeptRoleSubject(">") reads every message under it, and so reads
// through the last notice stored, whatever keptLaneOf then drops; it also counts the keep-time copy
// a second time when that copy's own family is read.
func TestTheListenerSweepSkipsTheKeptDaemonLane(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const role, other, project, sender = "sweep-notices-role", "sweep-notices-other", "INFRA", "ses_sweep_notices_sender"
	ctx := testwait.Context(t)
	type stored struct {
		subject  string
		sequence uint64
	}
	var notices []stored
	noticeID := func() string {
		return "role-expired:01a26a0e-7c41-7d2f-9b8e-00000000490" + strconv.Itoa(len(notices)) + ":5be8f2017c9d34a" + strconv.Itoa(len(notices))
	}
	// daemonNotice stores a notice to the project's daemon about a message for role.
	daemonNotice := func() {
		t.Helper()
		body, err := json.Marshal(bus.KeptDaemonNotice{
			OriginalTopic: contracts.RoleSubject(project, role), EventID: "evt_daemon_notice_" + strconv.Itoa(len(notices)),
			Reason: bus.KeptExpiryFinalReasonExpired, ReadState: new(bus.KeptExpiryReadStateUnknown), PayloadSummary: "design-approved on INFRA-12",
			Payload: `{"kind":"design-approved","version":3}`, DedupeKey: "legion-outbox:" + strconv.Itoa(len(notices)), Source: "agent",
		})
		if err != nil {
			t.Fatalf("encode the daemon notice: %v", err)
		}
		subject := bus.KeptDaemonSubject(project, role)
		ack, err := client.PublishRetained(ctx, subject, body, noticeID())
		if err != nil {
			t.Fatalf("store the daemon notice on %s: %v", subject, err)
		}
		notices = append(notices, stored{subject, ack.Sequence})
	}
	// sessionNotice stores a dead letter to the sender as a kept session notice.
	sessionNotice := func() {
		t.Helper()
		id := noticeID()
		now := time.Now()
		letter := rolenotice.ServiceDeadLetter(rolenotice.Notice{
			Role: role, Copy: contracts.Envelope{EventID: "evt_session_notice_" + strconv.Itoa(len(notices)), Source: "agent", SourceSession: sender, PayloadSummary: "a message to the role"},
			Key: "session-notice-" + strconv.Itoa(len(notices)), KeptAt: now.Add(-time.Hour), DroppedAt: now, Drop: rolenotice.Drop{Reason: rolenotice.Lost},
		}, id)
		subject, err := bus.KeptSessionSubject(project, sender)
		if err != nil {
			t.Fatalf("the kept session subject of %s: %v", sender, err)
		}
		ack, err := client.PublishStoredAck(ctx, subject, letter, id)
		if err != nil {
			t.Fatalf("store the session notice on %s: %v", subject, err)
		}
		notices = append(notices, stored{subject, ack.Sequence})
	}

	daemonNotice()
	first := notices[0].sequence
	defaultCopy := keepUnendedOn(t, client, keptLane{role: role})
	sessionNotice()
	keepTimeCopy := keepUnendedOn(t, client, keptLane{role: role, keepFor: 30 * time.Minute})
	daemonNotice()
	otherCopy := keepUnendedOn(t, client, keptLane{role: other})
	daemonNotice()
	sessionNotice()
	through := notices[len(notices)-1].sequence
	for _, notice := range notices {
		held, err := client.NextStoredMessage(ctx, notice.subject, notice.sequence)
		if err != nil || held.Sequence != notice.sequence {
			t.Fatalf("the stream holds %d on %s (%v), want the notice stored at %d: the walk would have no notice to pass over", held.Sequence, notice.subject, err, notice.sequence)
		}
	}
	if !(first < defaultCopy && defaultCopy < keepTimeCopy && keepTimeCopy < otherCopy && otherCopy < through) {
		t.Fatalf("the stream holds the notices from %d to %d and the copies at %d, %d and %d, want the copies between the first notice and the last",
			first, through, defaultCopy, keepTimeCopy, otherCopy)
	}

	walk, err := walkKeptCopies(ctx, client, first, through)
	if err != nil {
		t.Fatalf("walk the kept copies from %d through %d: %v", first, through, err)
	}
	lanes := map[string]map[time.Duration][]uint64{}
	for laneRole, byKeep := range walk.lanes {
		lanes[laneRole] = map[time.Duration][]uint64{}
		for keepFor, copies := range byKeep {
			for _, copied := range copies {
				lanes[laneRole][keepFor] = append(lanes[laneRole][keepFor], copied.seq)
			}
		}
	}
	want := map[string]map[time.Duration][]uint64{
		role:  {0: {defaultCopy}, 30 * time.Minute: {keepTimeCopy}},
		other: {0: {otherCopy}},
	}
	for _, notice := range notices {
		if walk.readThrough == notice.sequence {
			t.Errorf("the walk read through %d, the notice on %s: it read past the role copies into the stored notices", walk.readThrough, notice.subject)
		}
	}
	if walk.readThrough != otherCopy {
		t.Errorf("the walk read through %d, want %d, the newest role copy", walk.readThrough, otherCopy)
	}
	if walk.copies != 3 || walk.last.seq != otherCopy || walk.last.window != roleKeepWindow || !reflect.DeepEqual(lanes, want) {
		t.Errorf("the walk read %d copies, the newest at %d with window %s, on the lanes %v; want the three role copies, the newest at %d with window %s, on the lanes %v, and no notice of %v",
			walk.copies, walk.last.seq, walk.last.window, lanes, otherCopy, roleKeepWindow, want, notices)
	}
}
