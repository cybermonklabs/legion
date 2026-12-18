//go:build e2e

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The lines of Dispatch's log about a scan of a cursor whose baseline the stream does not place,
// which these tests keep as evidence: the scan's own line, and the WARN of retained messages that
// nothing places before or after the cursor's baseline (packages/envoy/internal/dispatch/legion's
// positionLine and unplacedLine).
const (
	snapshotPositionLine = "legion intake: a scan of a cursor whose baseline the stream does not place"
	snapshotUnplacedLine = "legion intake: retained state messages that nothing places before or after the cursor's baseline are passed"
)

// TestLegionStateSnapshotAddressFallbackListenerCutLive drives the address read Dispatch makes in
// place of a snapshot no daemon accepted, while the daemon's state lane cannot reach the stream.
// Base Dispatch and TESTR's base daemon record TESTR-1 with TESTR's address typed by hand, as k5
// does. TESTR's daemon of this checkout then comes up on the same store with its listener behind a
// proxy, the proxy cut, and makes three moves: neither its state lane nor part 0 of any snapshot
// answer reaches the stream, while its NATS connection still takes the snapshot request. Dispatch
// of this checkout takes over: its read asks for a snapshot, gets no part 0, and reads the typed
// address over HTTP. The daemon's observed view waits for its state lane, which publishes nothing,
// and refuses the read with 503 at its bound, so the read records no body ahead of the three
// moves. The listener comes back, the lane publishes the three moves, and every move is recorded,
// each as its own change.
func TestLegionStateSnapshotAddressFallbackListenerCutLive(t *testing.T) {
	// Not parallel: a live proof whose Dispatch, listeners and daemons run on the one NATS server
	// LEGION_E2E_NATS_URL names, and which writes its evidence beside LEGION_E2E_DAEMON_LOG.
	snapshotAddressFallback(t, true)
}

// TestLegionStateSnapshotAddressFallbackListenerUpLive is the control of the test above: the same
// steps with the listener reachable, where the read takes the daemon's snapshot over the bus and
// every move is recorded.
func TestLegionStateSnapshotAddressFallbackListenerUpLive(t *testing.T) {
	// Not parallel: a live proof whose Dispatch, listeners and daemons run on the one NATS server
	// LEGION_E2E_NATS_URL names, and which writes its evidence beside LEGION_E2E_DAEMON_LOG.
	snapshotAddressFallback(t, false)
}

// snapshotAddressFallback is the run of both tests above, cut naming whether the proxy to the
// listener of TESTR's daemon of this checkout is cut from its boot until Dispatch's first whole
// read after the take-over.
func snapshotAddressFallback(t *testing.T, cut bool) {
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skip("scripts/e2e/lib/live-daemon-proof.sh supplies its own NATS server")
	}
	r := newSnapshotRun(t, natsURL)
	r.group("fallback", func() {
		r.stage("BaseSetup", func(tr *snapshotTranscript) { r.k5Base(tr) })
		r.stage("TakeOverWithTheListener", func(tr *snapshotTranscript) {
			key := r.issues["r1"].Key
			r.hosted.stop()
			r.hosted = nil
			proxy := startSnapshotProxy(r.top, "nats://"+strings.TrimPrefix(r.listeners[snapshotBuildHead], "http://"))
			spec := r.spec
			spec.Envoy = "http://" + strings.TrimPrefix(proxy.url(), "nats://")
			spec.StateDir = shortTempDir(r.top)
			spec.Log = filepath.Join(r.evidence, "daemon-TESTR-head.log")
			if cut {
				proxy.cut(true)
				tr.say("cut the proxy to the listener of TESTR's daemon of this checkout: neither its state lane nor part 0 of a snapshot answer reaches the stream")
			}
			end := r.laneEnd(snapshotR)
			r.testr = newSnapshotDaemon(r.top, r.t, "TESTR's daemon of this checkout, its listener behind a proxy", spec)
			holdPortAt(r.top, "127.0.0.1", spec.Port)
			r.testr.boot()
			r.toggle(tr, r.testr, key, 3)
			want := slices.Clone(r.moves[key])
			if cut {
				for _, message := range r.laneMessages(snapshotR, 0) {
					if message.Snapshot == nil && message.Run == r.testr.d.state().Daemon.StateRun {
						r.t.Fatalf("premise: a message of the daemon of this checkout reached the stream through the cut listener: %s", message.describe())
					}
				}
			}
			r.disp.halt()
			r.awaitReadDue(tr, snapshotR)
			r.disp.as(snapshotBuildHead)
			mark := r.disp.mark()
			r.disp.begin()
			defer func() {
				r.logExcerpt(tr, mark, snapshotWholeReadLine, snapshotR)
				r.logExcerpt(tr, mark, snapshotPositionLine, snapshotR)
				r.logExcerpt(tr, mark, snapshotUnplacedLine, snapshotR)
				r.cursorRow(tr, "cursor at the end", snapshotR)
				r.recordRows(tr, "rows at the end", snapshotR)
			}()
			if cut {
				read := r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the take-over's first whole read",
					func(map[string]string) bool { return true })
				if read.attrs["ok"] != "false" || read.attrs["transport"] != "address" || !strings.Contains(read.attrs["error"], "answered 503") {
					r.t.Fatalf("the take-over's first whole read, made while the daemon's state lane could not reach the stream, is %s; want the address read the daemon refused with 503, not a body ahead of the lane", read.line)
				}
				tr.say("the address read made while the lane could not publish was refused: %s", read.attrs["error"])
				proxy.cut(false)
				tr.say("the listener is reachable again")
			} else {
				r.awaitRecord(tr, mark, snapshotWholeReadLine, snapshotR, "the take-over's first good whole read",
					func(attrs map[string]string) bool { return attrs["ok"] == "true" })
			}
			r.awaitLaneThrough(tr, snapshotR, end, r.testr)
			r.awaitCaughtUp(tr, snapshotR, key, r.testr)
			r.within(snapshotWait, fmt.Sprintf("TESTR-1's phase rows to be every move %v", want), func() (string, bool) {
				got := snapshotPhases(r.observations(snapshotR), key)
				return fmt.Sprintf("%v", got), slices.Equal(got, want)
			})
			tr.say("TESTR-1's phase rows are every move the daemons made, in order: %v", want)
		})
	})
}
