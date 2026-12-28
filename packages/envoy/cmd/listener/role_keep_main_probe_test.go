package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const sweepBlockFiller = "notifications.team.sweep-block-filler"

func streamBlocks(t *testing.T, server *testnats.Server) []string {
	t.Helper()
	dir := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list the blocks of %s: %v", bus.Stream, err)
	}
	type block struct {
		index int
		path  string
	}
	var blocks []block
	for _, entry := range entries {
		name, isBlock := strings.CutSuffix(entry.Name(), ".blk")
		index, err := strconv.Atoi(name)
		if !isBlock || err != nil {
			continue
		}
		blocks = append(blocks, block{index, filepath.Join(dir, entry.Name())})
	}
	slices.SortFunc(blocks, func(a, b block) int { return a.index - b.index })
	paths := make([]string, len(blocks))
	for i, b := range blocks {
		paths[i] = b.path
	}
	return paths
}

func closeBlocks(t *testing.T, blocks []string) {
	t.Helper()
	for _, block := range blocks {
		if err := os.Chmod(block, 0); err != nil {
			t.Fatalf("take the permissions off %s: %v", block, err)
		}
		t.Cleanup(func() { _ = os.Chmod(block, 0o640) })
		if f, err := os.Open(block); err == nil {
			f.Close()
			t.Fatalf("%s still opens with no permissions: a process that may read any file cannot make the server's load of it fail", block)
		}
	}
}

func TestTheSweepAndADrainReadNoBlockThePreviousPassWalkedPast(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	server, url := testnats.Start(t)
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClientOn(t, url))
	cfg, client := harness.config, harness.client
	ctx := testwait.Context(t)
	const role = "sweep-block-gap"
	lane := keptLane{role: role}
	handled := keepEnded(t, client, role, 0)

	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(ctx)); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	walked := max(0, counterValue(t, metricsBody(t, harness), sweepWalkedSeries))

	blocks := streamBlocks(t, server)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the copy's block, two filler blocks and the block a write goes to", len(blocks))
	}
	server.Stop(t)
	closeBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})
	waiting := keepUnended(t, client, role)

	t.Run("control: a read of the lane from the copy its cursor passed walks the closed blocks", func(t *testing.T) {
		stored, err := client.NextStoredMessage(ctx, lane.subject(), handled+1)
		if err == nil && stored.Sequence == waiting {
			t.Fatalf("the read from %d found the copy at %d past %d closed blocks: the blocks are not the ones the walk loads", handled+1, waiting, len(blocks)-2)
		}
		if last, err := client.LastStoredMessage(ctx, lane.subject()); err != nil || last.Sequence != waiting {
			t.Fatalf("the lane's last copy is %d (%v), want %d", last.Sequence, err, waiting)
		}
	})

	sweepAgain(t, cfg, sweep)
	if got := counterValue(t, metricsBody(t, harness), sweepWalkedSeries); got != walked+1 {
		t.Errorf("%s is %d after the pass that followed the closed blocks, want %d: the pass reads the one copy stored since the last pass, from where that pass read through", sweepWalkedSeries, got, walked+1)
	}
	head, err := readKeptLaneHead(ctx, client, lane)
	if err != nil {
		t.Fatalf("read role %s's lane head: %v", role, err)
	}
	result, err := walkKeptRole(ctx, cfg, lane, "", session.SessionEntry{}, head, time.Now, func(func()) {})
	if err != nil || result.end != roleKeepCopyWaits || result.waiting != waiting {
		t.Fatalf("the drain of role %s ended %v waiting at %d (%v), want it waiting at %d, the copy stored past the closed blocks", role, result.end, result.waiting, err, waiting)
	}
}

func TestAFirstPassWithNoRecordEndsAStuckCopyAndReadsNoBlockBetweenItAndTheStreamsEnd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	server, url := testnats.Start(t)
	rig := newHourRigOn(t, url)
	client := rig.client()
	const (
		role   = "sweep-no-record-stuck"
		sender = "ses_sweep_no_record_sender"
	)
	before := keepEnded(t, client, "sweep-no-record-ended-before", 0)
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(rig.ctx)); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	stuckNotice := rig.keep(role, outboxCopy(role, "", "Dispatch's copy no drain ended before any pass recorded its state"))
	stuckLetter := rig.keep(role, listenerCopy(role, sender, "a session's copy no drain ended before any pass recorded its state"))
	keepEnded(t, client, "sweep-no-record-ended-after", 0)

	blocks := streamBlocks(t, server)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the ended lane's block, two filler blocks and the block the stuck copies went to", len(blocks))
	}
	server.Stop(t)
	closeBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})

	t.Run("control: the stuck copies read at their sequences, and a read of the kept prefix from past the first block's kept messages does not reach them", func(t *testing.T) {
		ctx := testwait.Context(t)
		for _, held := range []laneCopy{stuckNotice, stuckLetter} {
			if stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), held.sequence); err != nil || stored.Sequence != held.sequence {
				t.Fatalf("read the stuck copy at %d: %+v, %v; want it, from the last block, which is not closed", held.sequence, stored, err)
			}
		}
		if stored, err := client.NextStoredMessage(ctx, bus.KeptTopicPrefix+">", before+1); err == nil {
			t.Fatalf("the read of %s> from %d answered %d, want it to fail on a closed block or answer no message there", bus.KeptTopicPrefix, before+1, stored.Sequence)
		}
	})

	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, rig.listeners[0].cfg, rig.listeners[0].sweep)
	rig.waitDeadLetter(stuckLetter)
	rig.waitPassed(role, stuckLetter.sequence)
	if notices := rig.expiryNotices(role); !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuckNotice.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for Dispatch's stuck copy at %d", role, notices, stuckNotice.sequence)
	}
	if lines := linesIn(rig.listeners[0].harness.logs.String(), "listener kept role sweep could not read the kept copies", nil); len(lines) != 0 {
		t.Fatalf("the first pass logged %v, want every read it made to answer", lines)
	}
}
