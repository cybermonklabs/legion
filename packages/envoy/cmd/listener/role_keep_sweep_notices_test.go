package main

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTheListenerSweepSkipsTheKeptDaemonLane holds what the sweep takes from its walk
// (walkKeptCopies) to the role copies alone. The stored notices to a project's daemon
// (bus.KeptDaemonSubject) lie under the kept prefix that the walk reads, and the stream holds them
// beside the copies of two roles, on a default lane and on a keep-time lane: before the first copy,
// between the copies, and after the newest one, where a notice is the newest kept message and so the
// end of the walk, as the sweep reads it. One of them is a cutoff (contracts.KeptCutoffSubject) in
// place of a notice. The walk reads past each of them to the next copy, and its result names none:
// each role's lanes hold their copies in stream order, and the count and the newest copy, which the
// sweep's next pass starts after, are the role copies' own.
//
// It fails if the walk takes a stored notice or a cutoff for a role copy, which would give the sweep a
// lane of messages no session reads, or if it stops at one.
func TestTheListenerSweepSkipsTheKeptDaemonLane(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const role, other, project = "sweep-notices-role", "sweep-notices-other", "INFRA"
	ctx := testwait.Context(t)
	type stored struct {
		subject  string
		sequence uint64
	}
	var notices []stored
	store := func(subject string, body []byte) {
		t.Helper()
		ack, err := client.PublishRetained(ctx, subject, body, "sweep-notice-"+strconv.Itoa(len(notices)))
		if err != nil {
			t.Fatalf("store the message on %s: %v", subject, err)
		}
		notices = append(notices, stored{subject, ack.Sequence})
	}
	daemonNotice := func() {
		t.Helper()
		body, err := json.Marshal(listenerwire.RoleLaneException{
			OriginalTopic: contracts.RoleSubject(project, role), EventID: "evt_daemon_notice_" + strconv.Itoa(len(notices)),
			Reason: "expired", PayloadSummary: "design-approved on INFRA-12",
			Payload: `{"kind":"design-approved","version":3}`, DedupeKey: "legion-outbox:" + strconv.Itoa(len(notices)), Source: "agent",
		})
		if err != nil {
			t.Fatalf("encode the daemon notice: %v", err)
		}
		store(bus.KeptDaemonSubject(project, role), body)
	}
	daemonNotice()
	first := notices[0].sequence
	defaultCopy := keepUnendedOn(t, client, keptLane{role: role})
	daemonNotice()
	keepTimeCopy := keepUnendedOn(t, client, keptLane{role: role, keepFor: 30 * time.Minute})
	store(contracts.KeptCutoffSubject(contracts.CutoffSmall, 0), []byte("{}"))
	otherCopy := keepUnendedOn(t, client, keptLane{role: other})
	daemonNotice()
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

	end, _, err := client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	if end.Sequence != through {
		t.Fatalf("the newest kept message is at %d, want the last notice at %d", end.Sequence, through)
	}
	walk, err := walkKeptCopies(ctx, client, first, end)
	if err != nil {
		t.Fatalf("walk the kept copies from %d through %d: %v", first, through, err)
	}
	if walk.end != end {
		t.Errorf("the walk ended at %+v, want the last notice at %+v", walk.end, end)
	}
	lanes := map[string]map[time.Duration][]uint64{}
	for laneRole, byKeep := range walk.lanes {
		lanes[laneRole] = map[time.Duration][]uint64{}
		for keepFor, copies := range byKeep {
			for _, copied := range copies {
				lanes[laneRole][keepFor] = append(lanes[laneRole][keepFor], copied.Sequence)
			}
		}
	}
	want := map[string]map[time.Duration][]uint64{
		role:  {0: {defaultCopy}, 30 * time.Minute: {keepTimeCopy}},
		other: {0: {otherCopy}},
	}
	if walk.copies != 3 || walk.last.Sequence != otherCopy || walk.last.window != roleKeepWindow || !reflect.DeepEqual(lanes, want) {
		t.Errorf("the walk read %d copies, the newest at %d with window %s, on the lanes %v; want the three role copies, the newest at %d with window %s, on the lanes %v, and no notice of %v",
			walk.copies, walk.last.Sequence, walk.last.window, lanes, otherCopy, roleKeepWindow, want, notices)
	}
}
