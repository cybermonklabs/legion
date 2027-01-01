package main

import (
	"encoding/json"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// TestTheListenerSweepSkipsTheKeptDaemonLane holds what the sweep takes from its walk
// (walkKeptCopies) to the role copies alone. The stored notices to a project's daemon
// (bus.KeptDaemonSubject) lie under the kept prefix that the walk reads, and the stream holds them
// beside the copies of two roles, on a default lane and on a keep-time lane: before the first copy,
// between the copies, and after the newest one, where a notice is the newest kept message and so the
// end of the walk, as the sweep reads it. The walk reads past each notice to the next copy,
// and its result names no notice: each role's lanes hold their copies in stream order, and the count
// and the newest copy, which the sweep's next pass starts after, are the role copies' own.
//
// It fails if the walk takes a stored notice for a role copy, which would give the sweep a lane of
// messages no session reads, or if it stops at one.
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
		subject := bus.KeptDaemonSubject(project, role)
		ack, err := client.PublishRetained(ctx, subject, body, "sweep-notice-"+strconv.Itoa(len(notices)))
		if err != nil {
			t.Fatalf("store the daemon notice on %s: %v", subject, err)
		}
		notices = append(notices, stored{subject, ack.Sequence})
	}
	daemonNotice()
	first := notices[0].sequence
	defaultCopy := keepUnendedOn(t, client, keptLane{role: role})
	daemonNotice()
	keepTimeCopy := keepUnendedOn(t, client, keptLane{role: role, keepFor: 30 * time.Minute})
	daemonNotice()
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

	cfg := listenerDeliveryHandlerConfig{client: client, logger: logging.New("test"), roleKeepDrains: newRoleKeepGuards()}
	walk := beginKeptWalk(t, cfg)
	if walk.end.Sequence != through {
		t.Fatalf("the newest kept message is at %d, want the last notice at %d", walk.end.Sequence, through)
	}
	fresh, _, err := walkKeptStretch(ctx, cfg, walk, first, 1)
	if err != nil {
		t.Fatalf("walk the kept copies from %d through %d: %v", first, through, err)
	}
	if walk.through != through {
		t.Errorf("the walk ended at %d, want the last notice at %d", walk.through, through)
	}
	if fresh.read.seq != walk.end.Sequence || !fresh.read.stored.Equal(walk.end.Stored) {
		t.Errorf("the sweep's walk ended at %+v, want the last notice at %+v", fresh.read.position(), walk.end)
	}
	want := map[string]map[time.Duration][]uint64{
		role:  {0: {defaultCopy}, 30 * time.Minute: {keepTimeCopy}},
		other: {0: {otherCopy}},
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
	if walk.copies != 3 || walk.last.Sequence != otherCopy || walk.last.window != roleKeepWindow || !reflect.DeepEqual(lanes, want) {
		t.Errorf("the walk read %d copies, the newest at %d with window %s, on the lanes %v; want the three role copies, the newest at %d with window %s, on the lanes %v, and no notice of %v",
			walk.copies, walk.last.Sequence, walk.last.window, lanes, otherCopy, roleKeepWindow, want, notices)
	}
	indexed := map[string]map[time.Duration][]uint64{}
	for laneRole, byKeep := range fresh.lanes {
		indexed[laneRole] = map[time.Duration][]uint64{}
		for keepFor, copies := range byKeep {
			for _, copied := range copies {
				indexed[laneRole][keepFor] = append(indexed[laneRole][keepFor], copied.seq)
			}
		}
	}
	if fresh.copies != 3 || fresh.last.seq != otherCopy || fresh.last.window != roleKeepWindow || !reflect.DeepEqual(indexed, want) {
		t.Errorf("the sweep took %d copies from the walk, the newest at %d with window %s, on the lanes %v; want the three role copies, the newest at %d with window %s, on the lanes %v, and no notice of %v",
			fresh.copies, fresh.last.seq, fresh.last.window, indexed, otherCopy, roleKeepWindow, want, notices)
	}
}
