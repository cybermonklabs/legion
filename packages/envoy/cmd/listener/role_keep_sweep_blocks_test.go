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
	"github.com/sjawhar/envoy/internal/bus/bustest"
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

// TestTheSweepAndADrainReadNoBlockThePreviousPassWalkedPast keeps an ended copy on a lane, 27 MB of
// filler after it and another lane's ended copy after the filler, so the newest kept message, which
// each pass reads through, lies in the last block. It closes the filler's blocks and restarts the
// server, then runs two passes, which list the lanes and record their state under the stream's
// leader after the restart, and keeps a copy on the first lane. The next pass reads that copy alone,
// from where the last pass read through, and a drain finds it waiting without a read across the
// closed blocks, which lie before the record's Through.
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
	keepEnded(t, client, role+"-past-the-filler", 0)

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
	// A restart may start a new term of the stream's leader, and a pass drops a state that rests on
	// another term's reads, so the passes run after it.
	sweep := newKeptRoleSweep()
	sweepAgain(t, cfg, sweep)
	sweepAgain(t, cfg, sweep)
	walked := max(0, counterValue(t, metricsBody(t, harness), sweepWalkedSeries))
	waiting := keepUnended(t, client, role)

	t.Run("control: a read of the lane from the copy its cursor passed walks the closed blocks", func(t *testing.T) {
		stored, err := bustest.NextStored(ctx, client, lane.subject(), handled+1)
		if err == nil && stored.Sequence == waiting {
			t.Fatalf("the read from %d found the copy at %d past %d closed blocks: the blocks are not the ones the walk loads", handled+1, waiting, len(blocks)-2)
		}
		if last, err := client.LastStoredMessage(ctx, lane.subject()); err != nil || last.Sequence != waiting {
			t.Fatalf("the lane's last copy is %d (%v), want %d", last.Sequence, err, waiting)
		}
	})

	sweepAgain(t, cfg, sweep)
	if got := counterValue(t, metricsBody(t, harness), sweepWalkedSeries); got != walked+1 {
		t.Fatalf("%s is %d after the pass that followed the closed blocks, want %d: the pass reads the one copy stored since the last pass, from where that pass read through", sweepWalkedSeries, got, walked+1)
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
