package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEachPassNamesMoreOfALanesOpenStretch keeps four copies on a lane no cursor passed, with a
// scan bound of one. A first pass names the first copy and leaves the rest of the lane open; each
// later pass must name the next copy and start the stretch after it, so no pass reads the same
// part of the stretch again.
func TestEachPassNamesMoreOfALanesOpenStretch(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.keptScanMax = 1
	const role = "sweep-stretch-advances"
	lane := keptLane{role: role}
	copies := make([]uint64, 4)
	for i := range copies {
		copies[i] = keepUnended(t, harness.client, role)
	}
	sweep := newKeptRoleSweep()
	named := func() []uint64 {
		var seqs []uint64
		for _, walked := range sweep.held.lanes[role][0] {
			seqs = append(seqs, walked.seq)
		}
		return seqs
	}
	for pass := 1; pass <= 3; pass++ {
		sweepAgain(t, cfg, sweep)
		open := sweep.held.open[lane]
		t.Logf("after pass %d the sweep names %v and holds the stretch %+v", pass, named(), open)
		if pass == 1 {
			continue
		}
		want := copies[pass-1]
		seqs := named()
		if len(seqs) == 0 || seqs[len(seqs)-1] < want {
			t.Fatalf("after pass %d the sweep names %v of role %s's copies %v, want the copy at %d: each pass names the next part of the open stretch", pass, seqs, role, copies, want)
		}
		if pass < 3 && open.from != want+1 {
			t.Fatalf("after pass %d the open stretch starts at %d, want %d, past the copy that pass named", pass, open.from, want+1)
		}
	}
}

// TestASweepRecordLargerThanTheServersMaxPayloadStillRecordsEveryHeldCopy holds 400 copies on four
// lanes, more than a 16 KiB max_payload holds named one by one. The record must still be written,
// within the server's max_payload, and name or cover each copy.
func TestASweepRecordLargerThanTheServersMaxPayloadStillRecordsEveryHeldCopy(t *testing.T) {
	t.Parallel()
	const maxPayload = 16 << 10
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	cfg := harness.config
	cfg.keptScanMax = 1000
	cfg.keptPassReadsMax = 1000
	held := map[string][]uint64{}
	for i := range 4 {
		role := fmt.Sprintf("sweep-record-size-%d", i)
		for range 100 {
			held[bus.KeptRoleSubject(role)] = append(held[bus.KeptRoleSubject(role)], keepUnended(t, harness.client, role))
		}
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	ctx := testwait.Context(t)
	start, found, err := harness.client.ReadKeptSweepStart(ctx)
	if err != nil || !found {
		t.Fatalf("after the pass the stream holds no sweep record (found %v, %v), want one within max_payload %d", found, err, maxPayload)
	}
	data, err := json.Marshal(start)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) > maxPayload {
		t.Fatalf("the record is %d bytes, past max_payload %d", len(data), maxPayload)
	}
	for subject, seqs := range held {
		var lane *bus.KeptSweepLane
		for i := range start.Held {
			if start.Held[i].Subject == subject {
				lane = &start.Held[i]
			}
		}
		if lane == nil {
			t.Fatalf("the record holds no lane %s, want its %d copies", subject, len(seqs))
		}
		named := map[uint64]bool{}
		for _, copy := range lane.Copies {
			named[copy.Seq] = true
		}
		for _, seq := range seqs {
			if !named[seq] && (lane.Open == 0 || seq < lane.Open || seq > lane.OpenThrough) {
				t.Fatalf("the record's lane %s neither names the copy at %d nor holds it in its open stretch %d-%d", subject, seq, lane.Open, lane.OpenThrough)
			}
		}
	}
}

// TestAStateTooLargeEvenAsRangesWritesARecordThatRelistsItsUnseenLanes keeps one copy on each of
// 200 lanes and one more lane whose copy the first pass names, with a read budget of four, so the
// pass leaves 200 lanes unseen. Under a 16 KiB max_payload the unseen lanes do not fit even as
// ranges: the pass must write a record that names the named copy, holds no unseen lane, and says
// to list the lanes again. A listener that starts then, with a read budget too small to read any
// lane's head, must hold the named copy by its sequence, from the record, and every other lane as
// unseen. The control row, under the default max_payload, records every unseen lane.
func TestAStateTooLargeEvenAsRangesWritesARecordThatRelistsItsUnseenLanes(t *testing.T) {
	t.Parallel()
	const unseen = 200
	for _, row := range []struct {
		name       string
		maxPayload int
	}{
		{name: "control: the default max_payload holds every unseen lane"},
		{name: "a 16 KiB max_payload", maxPayload: 16 << 10},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			if row.maxPayload != 0 {
				_, url = testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", row.maxPayload), []string{"-js"}, true)
			}
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
			cfg := harness.config
			cfg.keptPassReadsMax = 4
			ctx := testwait.Context(t)
			const namedRole = "sweep-relist-a"
			named := keepUnended(t, harness.client, namedRole)
			for i := range unseen {
				keepUnended(t, harness.client, fmt.Sprintf("sweep-relist-b-%03d", i))
			}
			sweepAgain(t, cfg, newKeptRoleSweep())

			start, found, err := harness.client.ReadKeptSweepStart(ctx)
			if err != nil || !found {
				t.Fatalf("after the first pass the stream holds no sweep record this build reads (found %v, %v)", found, err)
			}
			unseenHeld, namedHeld := 0, false
			for _, lane := range start.Held {
				if lane.Unseen {
					unseenHeld++
				}
				if lane.Subject == bus.KeptRoleSubject(namedRole) {
					namedHeld = slices.ContainsFunc(lane.Copies, func(c bus.KeptSweepCopy) bool { return c.Seq == named }) ||
						(lane.Open != 0 && lane.Open <= named && named <= lane.OpenThrough)
				}
			}
			t.Logf("the record holds %d lanes, %d of them unseen, relist %v", len(start.Held), unseenHeld, start.Relist)
			if !namedHeld {
				t.Fatalf("the record does not hold role %s's copy at %d", namedRole, named)
			}
			if row.maxPayload == 0 {
				if start.Relist || unseenHeld != unseen {
					t.Fatalf("under the default max_payload the record relists %v and holds %d unseen lanes, want no relist and all %d", start.Relist, unseenHeld, unseen)
				}
			} else {
				data, err := json.Marshal(start)
				if err != nil {
					t.Fatal(err)
				}
				if !start.Relist || unseenHeld != 0 || len(data) > row.maxPayload {
					t.Fatalf("the record relists %v, holds %d unseen lanes and is %d bytes, want a relist, no unseen lane and at most %d bytes", start.Relist, unseenHeld, len(data), row.maxPayload)
				}
			}

			restarted := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
			next := restarted.config
			next.keptPassReadsMax = 1
			sweep := newKeptRoleSweep()
			sweepAgain(t, next, sweep)
			if !slices.ContainsFunc(sweep.held.lanes[namedRole][0], func(c walkedKeptCopy) bool { return c.seq == named }) {
				t.Fatalf("the restarted listener's sweep holds %v of role %s's lane, want its copy at %d by sequence, from the record", sweep.held.lanes[namedRole][0], namedRole, named)
			}
			others := 0
			for lane, open := range sweep.held.open {
				if lane.role != namedRole && open.unseen {
					others++
				}
			}
			if others != unseen {
				t.Fatalf("the restarted listener's sweep holds %d lanes as unseen, want all %d lanes no read has read", others, unseen)
			}
		})
	}
}

// TestTheRecordIsWrittenWhenItsHeldStateChangesOrFiveMinutesPass runs passes over a lane whose held
// copy does not change, with the sweep's clock held. The first completed pass must write the
// record, a second pass at the same time must not, a pass after a copy kept on another lane must,
// and a pass five minutes later with nothing changed must write it again, so a listener that
// starts walks at most about five minutes of kept messages again. The control is a pass whose
// context ended before it began: it completes nothing and writes no record.
func TestTheRecordIsWrittenWhenItsHeldStateChangesOrFiveMinutesPass(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	ctx := testwait.Context(t)
	keepUnended(t, harness.client, "sweep-record-cadence")
	recorded := func() uint64 {
		t.Helper()
		seq, err := harness.client.LastStoredSequence(ctx, bus.KeptSweepSubject)
		if err != nil {
			t.Fatal(err)
		}
		return seq
	}
	at := time.Now()
	sweep := newKeptRoleSweep()
	sweep.now = func() time.Time { return at }
	ended, cancel := context.WithCancel(ctx)
	cancel()
	sweepPassEnded(ended, cfg, sweep)
	if got := recorded(); got != 0 {
		t.Fatalf("control: a pass whose context had ended wrote the record at %d, want none", got)
	}
	sweepAgain(t, cfg, sweep)
	first := recorded()
	if first == 0 {
		t.Fatal("the first completed pass wrote no record")
	}
	sweepAgain(t, cfg, sweep)
	if again := recorded(); again != first {
		t.Fatalf("a second pass at the same time, whose held state did not change, wrote the record at %d after %d, want no write", again, first)
	}
	keepUnended(t, harness.client, "sweep-record-cadence-other")
	sweepAgain(t, cfg, sweep)
	changed := recorded()
	if changed <= first {
		t.Fatalf("the pass after a copy kept on another lane left the record at %d, want a new write past %d", changed, first)
	}
	at = at.Add(5 * time.Minute)
	sweepAgain(t, cfg, sweep)
	if again := recorded(); again <= changed {
		t.Errorf("a pass five minutes after the last write, whose held state did not change, left the record at %d, want a new write past %d", again, changed)
	}
}

// TestAWalkThatFailsPartWayKeepsWhatItRead loses a walk's read past its first copy with its
// connection, in a pass of a sweep that completed a pass of its own and in the first pass of a
// sweep that adopted the record another pass wrote: the next pass must read on from that copy, not
// from where the failed walk began.
func TestAWalkThatFailsPartWayKeepsWhatItRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		adopted bool
	}{
		{name: "after a pass of its own"},
		{name: "after an adopted record", adopted: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, sweep, first, second := walkLostWithItsConnection(t, "sweep-pass-walk-progress", row.adopted)
			if sweep.through != first {
				t.Errorf("after the walk that read the copy at %d and lost its next read, the sweep has read through %d, want %d: the next pass reads on from there", first, sweep.through, first)
			}
			walked := counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
			sweepAgain(t, harness.config, sweep)
			if got := counterValue(t, metricsBody(t, harness), sweepWalkedSeries) - walked; got != 1 {
				t.Errorf("the pass after the failed walk read %d copies, want 1, the copy at %d: it reads on from %d", got, second, first+1)
			}
		})
	}
}

// TestADrainsFindingSurvivesAWalkThatMovedPastThePublishedState: a drain finds the next copy in a
// lane's open stretch after a pass published it; the next pass's walk then fails part way, so the
// sweep has read past the published state. The pass after that must still take the drain's
// finding and read on past it, not read the drain's copy again.
func TestADrainsFindingSurvivesAWalkThatMovedPastThePublishedState(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	cfg := harness.config
	cfg.keptScanMax = 1
	ctx := testwait.Context(t)
	const role = "sweep-found-after-failed-walk"
	lane := keptLane{role: role}
	copies := make([]uint64, 4)
	for i := range copies {
		copies[i] = keepUnended(t, harness.client, role)
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	open, ok := sweep.held.open[lane]
	if !ok || open.from != copies[0]+1 {
		t.Fatalf("after the first pass the stretch is %+v (open %v), want it to start at %d", open, ok, copies[0]+1)
	}

	stored, err := harness.client.StoredMessageAtInTurn(ctx, copies[1])
	if err != nil {
		t.Fatal(err)
	}
	cfg.keptIndex.noteFound(lane, open.from, stored, cfg.keptIndex.view(lane).gen)

	other := keepUnended(t, harness.client, role+"-other")
	keepUnended(t, harness.client, role+"-other")
	read, err := harness.client.StoredMessageAtInTurn(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	sweep.through, sweep.throughAt = read.Sequence, read.Time

	sweepAgain(t, cfg, sweep)
	var named []uint64
	for _, walked := range sweep.held.lanes[role][0] {
		named = append(named, walked.seq)
	}
	if len(named) == 0 || named[len(named)-1] < copies[2] {
		t.Fatalf("after the pass the sweep names %v of %v, want the copy at %d: the drain had found the copy at %d, so the pass reads on past it", named, copies, copies[2], copies[1])
	}
}

// TestAPassTakesWhatADrainFoundInALaneJustBeforeItReadsThatLane holds a pass's read of lane A at a
// proxy (its first request, for lane A's newest copy), and while it waits a drain finds the next
// copy in lane B's open stretch. The pass reads lane B after lane A, so the server must receive
// its first read of lane B from past the drain's copy, not from the stretch's start. A read of a
// lane by NextKeptMessage starts at the read of the kept prefix that follows the filtered stream
// info of the lane it sends (keptLaneSearched). The control row, with no drain, shows the server
// receives the read from before that copy.
func TestAPassTakesWhatADrainFoundInALaneJustBeforeItReadsThatLane(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		drain bool
	}{
		{name: "control: no drain, the pass reads lane B from before its second copy"},
		{name: "a drain finds lane B's second copy while the pass reads lane A", drain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			proxy := testnats.StartProxy(t, url)
			harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, proxy.URL()))
			cfg := harness.config
			cfg.keptScanMax = 1
			ctx := testwait.Context(t)
			const roleA, roleB = "sweep-found-mid-pass-a", "sweep-found-mid-pass-b"
			laneA, laneB := keptLane{role: roleA}, keptLane{role: roleB}
			copiesA := []uint64{keepUnended(t, harness.client, roleA), keepUnended(t, harness.client, roleA)}
			copiesB := make([]uint64, 3)
			for i := range copiesB {
				copiesB[i] = keepUnended(t, harness.client, roleB)
			}
			sweep := newKeptRoleSweep()
			sweepAgain(t, cfg, sweep)
			for lane, first := range map[keptLane]uint64{laneA: copiesA[0], laneB: copiesB[0]} {
				if open, ok := sweep.held.open[lane]; !ok || open.from != first+1 {
					t.Fatalf("after the first pass role %s's stretch is %+v (open %v), want it to start at %d", lane.role, open, ok, first+1)
				}
			}
			found, err := harness.client.StoredMessageAtInTurn(ctx, copiesB[1])
			if err != nil {
				t.Fatal(err)
			}

			conn := testnats.Connect(t, url)
			t.Cleanup(conn.Close)
			var mu sync.Mutex
			var startsB []uint64
			searchingB := false
			if _, err := conn.Subscribe("$JS.API.STREAM.>", func(msg *natsgo.Msg) {
				var read struct {
					Seq        uint64 `json:"seq"`
					NextBySubj string `json:"next_by_subj"`
				}
				lane, searched := keptLaneSearched(msg.Data)
				mu.Lock()
				defer mu.Unlock()
				switch {
				case msg.Subject == "$JS.API.STREAM.INFO."+bus.Stream && searched:
					searchingB = lane == bus.KeptRoleSubject(roleB)
				case msg.Subject == "$JS.API.STREAM.MSG.GET."+bus.Stream && searchingB && json.Unmarshal(msg.Data, &read) == nil && read.NextBySubj == bus.KeptTopicPrefix+">":
					startsB = append(startsB, read.Seq)
					searchingB = false
				}
			}); err != nil {
				t.Fatal(err)
			}
			if err := conn.Flush(); err != nil {
				t.Fatal(err)
			}

			subjectA, err := json.Marshal(bus.KeptRoleSubject(roleA))
			if err != nil {
				t.Fatal(err)
			}
			readA := proxy.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, `"last_by_subj":`+string(subjectA))
			t.Cleanup(readA.Release)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				sweepPassEnded(ctx, cfg, sweep)
			}()
			testwait.Receive(t, "the second pass's read of role "+roleA+"'s lane", readA.Held())
			if row.drain {
				cfg.keptIndex.noteFound(laneB, copiesB[0]+1, found, cfg.keptIndex.view(laneB).gen)
			}
			readA.Release()
			testwait.Receive(t, "the second pass to end", ended)

			mu.Lock()
			got := slices.Clone(startsB)
			mu.Unlock()
			t.Logf("role %s's copies are %v; the server received the second pass's reads of its lane from %v", roleB, copiesB, got)
			if len(got) == 0 {
				t.Fatalf("the server received no read of role %s's lane in the second pass, want one for its open stretch", roleB)
			}
			readAgain := got[0] <= copiesB[1]
			if !row.drain {
				if !readAgain {
					t.Fatalf("with no drain the pass's first read of role %s's lane started at %d, want at or before the copy at %d", roleB, got[0], copiesB[1])
				}
				return
			}
			if readAgain {
				t.Errorf("the pass's first read of role %s's lane started at %d, want past %d: a drain had already read the stretch up to the copy at %d", roleB, got[0], copiesB[1], copiesB[1])
			}
		})
	}
}
