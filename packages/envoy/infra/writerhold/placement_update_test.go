package writerhold

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// signalWriter is a command's stdout that closes seen once a line holds mark. With released set,
// the write that first carries mark returns only once released is closed, so the command's next
// step waits for what the test does on the mark.
type signalWriter struct {
	mu       sync.Mutex
	buf      bytes.Buffer
	mark     string
	seen     chan struct{}
	released <-chan struct{}
	once     sync.Once
}

func (w *signalWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	n, err := w.buf.Write(p)
	first := false
	if strings.Contains(w.buf.String(), w.mark) {
		w.once.Do(func() { close(w.seen); first = true })
	}
	w.mu.Unlock()
	if first && w.released != nil {
		<-w.released
	}
	return n, err
}

func (w *signalWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}

// updateHold is a streams-update hold set without its steps, with each of deleted deleted inside
// it, as a lost stream would be; and the operator's JetStream, the one client a held row admits.
func (h *heldStack) updateHold(deleted ...string) (string, nats.JetStreamContext) {
	h.t.Helper()
	ctx := context.Background()
	id := h.s.Prepare(h.t, holdrecord.WorkflowStreamsUpdate)
	h.s.HoldWithoutTheSteps(h.t, id)
	nc, err := h.s.ConnectOperator(ctx)
	require.NoError(h.t, err)
	h.t.Cleanup(nc.Close)
	js, err := nc.JetStream(nats.MaxWait(10 * time.Second))
	require.NoError(h.t, err)
	for _, stream := range deleted {
		require.NoError(h.t, js.DeleteStream(stream))
	}
	return id, js
}

// JetStream refusing to place a three-copy create (code 10005, JSClusterNoPeersErrF) makes `streams
// update` send its run again (RetryPlacement), and the update in its hold is done once placement is
// possible again: for the merge-state bucket, which update makes by its program's own open
// (streamset.Ensure), and for the spent-proof bucket, a row of the topology table, which update makes
// by the topology service's rules (internal/topology.Apply), whose refusal is that package's own
// API error. Each row's stream, which the seed made, is deleted inside the hold, as a lost stream
// would be. The refusal is the real server's, planted on one member by a config reload with the
// server tag "!jetstream" (jsExcludePlacement), which takes the member out of placement; a
// three-copy create of the row's stream as the operator, refused with that code, shows the plant
// took before the command runs, and one placed before the plant took is deleted again. When the
// command prints its first retry, the tag is lifted by another reload, and the update must then
// make the stream and be done. The retry's line is printed just before the next attempt, and the
// write holding it returns only once the lift's reload has returned (signalWriter's released), so
// that attempt never runs while the member reloads, when a STREAM.NAMES can go unanswered for its
// whole wait and stop the update UNKNOWN.
//
// Controls: an update that does not go through RetryPlacement, whose one attempt fails with that
// code (exit 1); and a PlacementRefused that reads nats.go's and jsm.go's errors alone, whose table
// row fails the same way.
func TestHoldAnUpdateJetStreamCannotPlaceYetIsMadeOncePlacementIsPossible(t *testing.T) {
	declared := streamset.Declared(streamset.Settings{Replicas: 3})
	mergeState, ok := streamset.Find(declared, kvStreamPrefix+bus.MergeStateBucket)
	require.True(t, ok)
	require.Nil(t, mergeState.Row)
	proofs, ok := streamset.Find(declared, kvStreamPrefix+bus.DPoPProofBucket)
	require.True(t, ok)
	require.NotNil(t, proofs.Row)
	for _, row := range []struct {
		name    string
		stream  streamset.Stream
		deleted []string
	}{
		{"a bucket outside the topology table", mergeState, []string{mergeState.Name}},
		{"a store of the topology table", proofs, []string{proofs.Name}},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := newHeldStack(t)
			h.seedProtectedStreams()
			ctx := context.Background()
			id, js := h.updateHold(row.deleted...)
			cluster := h.s.Cluster // its members, for the plant
			member := cluster.Servers[len(cluster.Servers)-1]
			config := member.Config(t)
			require.NoError(t, member.Reload(t, config+"\nserver_tags: [\"!jetstream\"]\n"), "setup: reload with the exclude tag")
			conn, err := h.s.ConnectOperator(ctx)
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			var refused error
			testwait.Eventually(t, "a three-copy create of "+row.stream.Name+" refused with code 10005 once the exclude tag took", func() bool {
				err := streamset.EnsureFixture(ctx, conn, js, row.stream)
				switch {
				case err == nil:
					require.NoError(t, js.DeleteStream(row.stream.Name), "setup: delete the probe placed before the tag took")
					return false
				case PlacementRefused(err):
					refused = err
					return true
				default:
					t.Fatalf("setup: the probe create: %v", err)
					return false
				}
			})
			t.Logf("setup: a three-copy create is refused: %v", refused)

			lifted := make(chan struct{})
			stdout := &signalWriter{mark: "JetStream could not place it yet", seen: make(chan struct{}), released: lifted}
			go func() {
				defer close(lifted)
				select {
				case <-stdout.seen:
				case <-time.After(time.Minute):
				}
				if err := member.Reload(t, config); err != nil {
					t.Errorf("lift the exclude tag: %v", err)
				}
			}()
			t.Cleanup(func() { <-lifted })

			var stderr bytes.Buffer
			code := StreamsCommand(ctx, h.streamsArgs("update", "--hold", id), stdout, &stderr, h.d)
			t.Logf("envoy-infra streams update: exit %d\n%s%s", code, stdout.String(), stderr.String())
			require.Zero(t, code, "streams update while placement is refused")
			require.Contains(t, stdout.String(), "JetStream could not place it yet", "the create was placed at its first attempt, so the refusal was not planted")
			require.Contains(t, stdout.String(), "CHANGED "+row.stream.Name+": made")
			require.Contains(t, stdout.String(), "streams update done in hold")
			require.Contains(t, h.journalCommands(id), CommandStreamsUpdate+" done")
			<-lifted
			_, err = js.StreamInfo(row.stream.Name, nats.MaxWait(30*time.Second))
			require.NoError(t, err, "%s after the update", row.stream.Name)
		})
	}
}

// A create JetStream refuses with the same code for a reason no retry mends, a row of five copies on
// a three-member cluster, is sent again until the restart's limit and then stops the update as
// UNKNOWN (exit 2), naming the command, the code and the last refusal's text, so an operator can
// tell it from a restarted peer still held offline. The update writes a stop, no done entry, and
// makes nothing. Control: an update that does not go through RetryPlacement, which makes one
// attempt, a FAIL (exit 1) that names no code.
func TestHoldAnUpdateJetStreamCanNeverPlaceStopsUnknownNamingTheCode(t *testing.T) {
	h := newHeldStack(t)
	h.seedProtectedStreams()
	id, js := h.updateHold(kvStreamPrefix + bus.DPoPProofBucket)
	h.op.RestartLimit = 3 * time.Second
	t.Cleanup(func() { h.op.RestartLimit = 3 * time.Minute })
	h.d.Table = func(inputs topology.Inputs) []topology.Store {
		for _, row := range topology.DeclaredFor(inputs) {
			if row.Name() == kvStreamPrefix+bus.DPoPProofBucket {
				bucket := *row.Bucket
				bucket.Replicas = 5
				row.Bucket = &bucket
				return []topology.Store{row}
			}
		}
		t.Fatal("the topology table declares no spent-proof bucket")
		return nil
	}

	code, stdout, stderr := h.streamsRun(nil, "update", "--hold", id)
	require.Equal(t, 2, code, "an update whose create can never be placed")
	require.Contains(t, stderr, "UNKNOWN")
	require.Contains(t, stderr, "streams update")
	require.Contains(t, stderr, "code 10005")
	require.Contains(t, stderr, "no suitable peers for placement", "the last refusal's text")
	require.Contains(t, stdout, "JetStream could not place it yet (attempt 2)", "the create was not sent again")
	require.NotContains(t, stdout, "CLEAN")
	require.NotContains(t, h.journalCommands(id), CommandStreamsUpdate+" done")
	require.Equal(t, holdrecord.StateStop, latestState(h.journal(id), CommandStreamsUpdate))
	_, err := js.StreamInfo(kvStreamPrefix + bus.DPoPProofBucket)
	require.ErrorIs(t, err, nats.ErrStreamNotFound, "a stream no member set could hold was made")
}
