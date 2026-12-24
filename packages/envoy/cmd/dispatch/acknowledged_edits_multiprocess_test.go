//go:build multiprocess && testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	acknowledgedEach = 50
	browserWindow    = 4
	burstEdits       = 5
	killHold         = 30 * time.Second
	releaseHold      = docs.ShutdownDrainBudget + 3*time.Second
	droppedHold      = 6 * time.Second
	closedLongAgo    = 10 * time.Second
	pastCloseMargin  = 3 * time.Second
)

// The process that holds a document's room is killed with SIGKILL, as a task replaced mid-deploy
// or killed for memory ends, and a process of the same build takes its place:
//   - while-the-browser-sends is the scenario (runAcknowledgedEdits) with a kill for its stop. A
//     holds the burst's appends past the kill, so no store of the burst commits before it, and the
//     burst is the run's edits with no 1;
//   - with-an-append-held-at-the-kill has one edit's append in flight at the kill, its insert
//     waiting on a lock of the test's own (killWithAnAppendHeld).
func TestNoAcknowledgedEditIsLostWhenTheRoomsProcessIsKilled(t *testing.T) {
	t.Parallel()
	t.Run("while-the-browser-sends", func(t *testing.T) {
		t.Parallel()
		runAcknowledgedEdits(t, roomStop{hold: killHold, stop: func(t *testing.T, run *acknowledgedEditsRun) *dispatchProcess {
			run.pair.a.kill(t)
			return startReplacement(t, run.pair)
		}})
	})
	t.Run("with-an-append-held-at-the-kill", func(t *testing.T) {
		t.Parallel()
		killWithAnAppendHeld(t)
	})
}

// The process that holds a document's room is stopped with SIGTERM, as a release stops it, and a
// process of the same build takes its place: the scenario (runAcknowledgedEdits) with a release
// for its stop. Document shutdown waits for the room's durable appends for at most its drain budget
// (docs.ShutdownDrainBudget) and then closes the room's editors. A holds the burst's appends past
// that budget, so the browser's socket closes with the burst unanswered, and ends inside the
// document service's own budget (documentShutdownTimeout), so the held appends store the burst
// before the process exits. The browser sends the burst again to the process that takes A's
// place, each edit of it reads 1, and each is stored once.
func TestNoAcknowledgedEditIsLostWhenTheRoomsProcessIsReleased(t *testing.T) {
	t.Parallel()
	if releaseHold <= docs.ShutdownDrainBudget || releaseHold >= documentShutdownTimeout {
		t.Fatalf("the release holds the burst's appends for %v, which has to fall past the drain budget, %v, and inside the document service's budget, %v",
			releaseHold, docs.ShutdownDrainBudget, documentShutdownTimeout)
	}
	runAcknowledgedEdits(t, roomStop{hold: releaseHold, stop: func(t *testing.T, run *acknowledgedEditsRun) *dispatchProcess {
		run.pair.a.Terminate(t)
		run.pair.a.WaitExit(t, "SIGTERM")
		return startReplacement(t, run.pair)
	}})
}

type acknowledgedEditsRun struct {
	pair       *dispatchPair
	artifactID string
	browser    *statusPeer
	ledger     *markerLedger
}

type roomStop struct {
	hold time.Duration
	stop func(t *testing.T, run *acknowledgedEditsRun) *dispatchProcess
}

func runAcknowledgedEdits(t *testing.T, stop roomStop) *acknowledgedEditsRun {
	t.Helper()
	run := newAcknowledgedEditsRun(t, 3)
	run.sendWhileTheAgentWrites(t)
	run.pair.a.holdPersistence(t, run.artifactID, stop.hold)
	for range burstEdits {
		run.browser.send(t, run.ledger.marker(browserWriter))
	}
	run.browser.barrier(t)
	t.Logf("the browser's edits before the stop: %+v", run.browser.tally(t))
	run.requireEveryAcknowledgedEditStoredOnce(t, stop.stop(t, run))
	return run
}

func newAcknowledgedEditsRun(t *testing.T, slots int) *acknowledgedEditsRun {
	t.Helper()
	dispatchSlots.reserve(t, slots)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "ACK")
	pair.a.createProject(t, project, "Acknowledged edits")
	_, artifactID := pair.a.createIssueIn(t, project, "Every acknowledged edit is stored once", "Acknowledged edits.")
	run := &acknowledgedEditsRun{
		pair: pair, artifactID: artifactID, ledger: newMarkerLedger(),
		browser: openStatusPeer(t, pair.a, dispatchTestLogin, artifactID),
	}
	run.ledger.countBrowser(run.browser)
	return run
}

func (run *acknowledgedEditsRun) sendWhileTheAgentWrites(t *testing.T) {
	t.Helper()
	agent := run.startAgent(t, run.pair.b, acknowledgedEach)
	agentEnded := false
	agentEnd := func(err error) {
		agentEnded = true
		if err != nil {
			t.Fatalf("the agent's writes through B: %v\nB:\n%s", err, run.pair.b.Output.String())
		}
	}
	requireNoDrop := func(tally browserTally) {
		if tally.ended || tally.notStored > 0 || tally.noAnswer > 0 {
			t.Fatalf("while nothing stopped A, the browser's socket ended or the room answered one of its edits 0: %+v\nA:\n%s",
				tally, run.pair.a.Output.String())
		}
	}
	for {
		select {
		case err := <-agent:
			agentEnd(err)
		default:
		}
		tally := run.browser.awaitTally(t, fmt.Sprintf("fewer than %d of the browser's edits to wait for their answer", browserWindow),
			func(tally browserTally) bool { return tally.pending < browserWindow || tally.notStored > 0 })
		requireNoDrop(tally)
		if tally.acknowledged >= acknowledgedEach {
			break
		}
		if tally.acknowledged+tally.pending < acknowledgedEach {
			run.browser.send(t, run.ledger.marker(browserWriter))
			continue
		}
		requireNoDrop(run.browser.awaitTally(t, "the room's next answer to the browser's edits",
			func(next browserTally) bool { return next.pending < tally.pending || next.notStored > 0 }))
	}
	if !agentEnded {
		agentEnd(testwait.Receive(t, "the agent's writes through B to end", agent))
	}
	requireNoDrop(run.browser.awaitTally(t, "the room's answer to every edit the browser sent",
		func(tally browserTally) bool { return tally.pending == 0 || tally.notStored > 0 }))
}

func (run *acknowledgedEditsRun) startAgent(t *testing.T, process *dispatchProcess, n int) <-chan error {
	t.Helper()
	done := make(chan error, 1)
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		done <- func() error {
			for range n {
				select {
				case <-stop:
					return errors.New("the test ended before the agent's writes did")
				default:
				}
				marker := run.ledger.marker(agentWriter)
				answer, err := process.trySend(http.MethodPost, editPath(run.artifactID), agentEdit(marker), asAgent())
				if err != nil {
					return fmt.Errorf("the agent's write of %s got no answer: %w", marker, err)
				}
				if answer.status/100 != 2 {
					return fmt.Errorf("the agent's write of %s was answered %s, want a 2xx answer", marker, answer)
				}
				run.ledger.acknowledgeAgent(marker)
			}
			return nil
		}()
	}()
	return done
}

func (run *acknowledgedEditsRun) requireEveryAcknowledgedEditStoredOnce(t *testing.T, replacement *dispatchProcess) {
	t.Helper()
	first := run.ledger.count(t, storedText(t, run.pair, run.artifactID))
	t.Log(first.line(t))
	if first.missing != 0 || first.twice != 0 {
		t.Errorf("before any socket reconnected, %d acknowledged edits are missing from the stored text and %d are stored more than once, want none of either: %s",
			first.missing, first.twice, first.line(t))
	}
	if first.unacknowledged == 0 {
		t.Fatalf("every edit the browser sent was acknowledged before the stop, so the stop met no edit in flight: %s", first.line(t))
	}
	run.browser.reconnect(t, replacement)
	resent := run.browser.resendUnacknowledged(t)
	if len(resent) == 0 {
		t.Fatalf("the browser held no edit with no 1 to send again after it reconnected: %s", first.line(t))
	}
	for _, edit := range resent {
		if state := run.browser.answer(t, edit); state != editAcknowledged {
			t.Errorf("the browser's edit %s, sent again to the process that took A's place, is %s, want acknowledged:\n%s",
				edit.marker, state, replacement.Output.String())
		}
	}
	second := run.ledger.count(t, storedText(t, run.pair, run.artifactID))
	t.Log(second.line(t))
	if second.missing != 0 || second.twice != 0 || second.unacknowledged != 0 || second.replayedOnce != len(resent) {
		t.Errorf("after the browser sent %d edits again, %d acknowledged edits are missing, %d stored more than once, %d unacknowledged and %d of the edits sent again stored once, want %d stored once and none of the others: %s",
			len(resent), second.missing, second.twice, second.unacknowledged, second.replayedOnce, len(resent), second.line(t))
	}
}

func killWithAnAppendHeld(t *testing.T) {
	t.Helper()
	run := newAcknowledgedEditsRun(t, 2)
	first := run.browser.send(t, run.ledger.marker(browserWriter))
	if state := run.browser.answer(t, first); state != editAcknowledged {
		t.Fatalf("the browser's first edit %s is %s, want acknowledged:\n%s", first.marker, state, run.pair.a.Output.String())
	}
	awaitNoSettlementOwed(t, run.pair, run.artifactID)
	gate := holdDocUpdates(t, run.pair)
	held := run.browser.send(t, run.ledger.marker(browserWriter))
	waiting := roomAppendsWaitingOnTheLock(t, run.pair)
	if len(waiting) != 1 {
		t.Fatalf("room-appends backends %v wait on doc_updates' lock with an insert, want exactly one, the append of the browser's edit %s", waiting, held.marker)
	}
	requireHeldEditUnstored(t, run.pair, run.artifactID, held)
	run.browser.barrier(t)
	t.Logf("the browser's edit %s, whose append waits on the lock in backend %d, is %s at the kill", held.marker, waiting[0], run.browser.state(t, held))
	run.pair.a.kill(t)
	terminateBackend(t, run.pair, waiting[0])
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("let the lock on doc_updates go: %v", err)
	}
	run.requireEveryAcknowledgedEditStoredOnce(t, startReplacement(t, run.pair))
}

func startReplacement(t *testing.T, pair *dispatchPair) *dispatchProcess {
	t.Helper()
	replacement := pair.startProcess(t, nil)
	replacement.waitHealthy(t)
	return replacement
}

// A browser's edit is answered 1 only once a committed transaction holds what the room integrated
// of it. A statusPeer P and another editor Q are on A, P's handshake answered first. A test
// transaction takes doc_updates in share mode, and P sends H: the room's append of H waits on the
// lock, Q receives H as the room applies it, the store holds no H, and once P's barrier has read
// every answer the room sent as it applied H, P holds no status for H. P's reader stamps each
// frame as it reads it, and from just before the lock's transaction commits, which is no later
// than the append's commit, P reads one status for H, a 1, within a second, and the store then
// holds H. With no lock, another writer's commit leaves the answers at 1: an agent's write through
// A, which A publishes into its room, and one through B, which A's catch-up lands in its room (Q
// receives each), each followed by an edit of P's that reads 1; and P's handshake once it
// reconnects, whose SyncStep2 carries nothing new, reads 1 too.
func TestABrowserEditIsAnsweredOnlyOnceItIsStored(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "HELD")
	pair.a.createProject(t, project, "Held edits")
	_, artifactID := pair.a.createIssueIn(t, project, "A browser's edit is answered once stored", "Held edits.")
	ledger := newMarkerLedger()
	browser := openStatusPeer(t, pair.a, dispatchTestLogin, artifactID)
	other := pair.a.openEditorAs(t, "bob", artifactID, "Held edits.\n")
	awaitNoSettlementOwed(t, pair, artifactID)

	gate := holdDocUpdates(t, pair)
	held := browser.send(t, ledger.marker(browserWriter))
	roomAppendsWaitingOnTheLock(t, pair)
	awaitReceived(t, other, held.marker)
	requireHeldEditUnstored(t, pair, artifactID, held)
	browser.barrier(t)
	if state := browser.state(t, held); state != editPending {
		t.Fatalf("the browser's edit %s is %s while the lock holds its insert, want no status before a commit stores it", held.marker, state)
	}
	released := time.Now()
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatalf("let the lock on doc_updates go: %v", err)
	}
	if state := browser.answer(t, held); state != editAcknowledged {
		t.Fatalf("the browser's edit %s is %s once the lock went, want acknowledged:\n%s", held.marker, state, pair.a.Output.String())
	}
	after := browser.answeredAt(t, held).Sub(released)
	t.Logf("the browser read the 1 for its edit %s %v after the lock's transaction began its commit", held.marker, after)
	if after < 0 || after > time.Second {
		t.Errorf("the browser read the 1 for its edit %s %v after the lock's transaction began its commit, want within a second of it and not before", held.marker, after)
	}
	browser.barrier(t)
	if tally := browser.tally(t); tally.pending != 0 || tally.acknowledged != 1 {
		t.Errorf("the browser's edits are %+v once H was answered, want H alone, acknowledged", tally)
	}
	if stored := countMarkers(storedText(t, pair, artifactID))[held.marker]; stored != 1 {
		t.Errorf("the stored text holds the browser's edit %s %d times once it was answered 1, want once", held.marker, stored)
	}

	for _, write := range []struct {
		through *dispatchProcess
		what    string
	}{
		{pair.a, "a write through A, which A publishes into its room"},
		{pair.b, "a write through B, which A's catch-up lands in its room"},
	} {
		marker := ledger.marker(agentWriter)
		requireAgentWrite(t, write.through, artifactID, marker)
		awaitReceived(t, other, marker)
		edit := browser.send(t, ledger.marker(browserWriter))
		if state := browser.answer(t, edit); state != editAcknowledged {
			t.Errorf("after the agent's %s, the browser's edit %s is %s, want acknowledged", write.what, edit.marker, state)
		}
	}
	browser.reconnect(t, pair.a)
	if state := browser.awaitHandshake(t); state != editAcknowledged {
		t.Errorf("the handshake of the browser's new socket, whose SyncStep2 carries nothing new, is %s, want acknowledged", state)
	}
}

// An edit the server drops is never answered 1. Each row has a document of its own, a statusPeer P
// and another editor Q on A, and drops P's edit D one way of the adapter's rule: its append fails,
// its room fails, its issue's close refuses its run whole, or the close cuts it from the run that
// stores the edit before it. Each drop closes the room, which ends P's socket, and the reader reads
// it to the end: D read no 1 before then, each status P read for it is 0, P still holds it as an
// edit with no 1, the store holds no D, and A's room counters show the drop - a room failure in the
// two failure rows, and in the two closed-issue rows a room close with no notification of the
// issue's close applied, since the row closes the issue with that notification off. In the two
// failure rows P then reconnects to the room loaded again and sends D again: D reads 1 and is
// stored once.
func TestADroppedBrowserEditIsNeverAnsweredAsStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		failed bool
		drop   func(t *testing.T, r *droppedEditRoom) droppedEdit
	}{
		{name: "append-failed", failed: true, drop: func(t *testing.T, r *droppedEditRoom) droppedEdit {
			undo := failDocumentUpdateCommits(t, r.pair, r.artifactID, true)
			return droppedEdit{dropped: r.sendAndRelay(t), undo: undo}
		}},
		{name: "room-failed", failed: true, drop: func(t *testing.T, r *droppedEditRoom) droppedEdit {
			held := time.Now()
			r.pair.a.holdPersistence(t, r.artifactID, droppedHold)
			dropped := r.sendAndRelay(t)
			undo := failDocumentUpdateCommits(t, r.pair, r.artifactID, false)
			marker := r.ledger.marker(agentWriter)
			if answer := r.pair.a.send(t, http.MethodPost, editPath(r.artifactID), agentEdit(marker), asAgent()); answer.status/100 == 2 {
				t.Fatalf("the agent's write of %s through A was answered %s, want its commit failed by the row's trigger", marker, answer)
			}
			testwait.Until(t, "the agent's failed write to fail the room on A", func() (docs.RoomCounters, bool) {
				counters := r.pair.a.roomCounters(t, r.artifactID)
				return counters, counters.RoomFailures > r.before.RoomFailures
			})
			if since := time.Since(held); since >= droppedHold {
				t.Fatalf("the room failed %v after A began holding D's append, past the %v hold: D's append may have been stored before the failure", since, droppedHold)
			}
			return droppedEdit{dropped: dropped, undo: undo}
		}},
		{name: "issue-closed-refuses-the-run-whole", drop: func(t *testing.T, r *droppedEditRoom) droppedEdit {
			closeIssueUnheard(t, r.pair, r.issue, closedLongAgo)
			return droppedEdit{dropped: r.sendAndRelay(t)}
		}},
		{name: "past-the-close-cut", drop: func(t *testing.T, r *droppedEditRoom) droppedEdit {
			r.pair.a.holdPersistence(t, r.artifactID, droppedHold)
			inTime := r.sendAndRelay(t)
			closeIssueUnheard(t, r.pair, r.issue, 0)
			waitPastTheClose(t, r.pair, r.issue, pastCloseMargin)
			return droppedEdit{dropped: r.sendAndRelay(t), stored: []*keptEdit{inTime}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDroppedEditRoom(t)
			r.before = r.pair.a.roomCounters(t, r.artifactID)
			drop := row.drop(t, r)
			dropped := drop.dropped
			r.browser.awaitEnd(t)
			after := testwait.Until(t, "the close of the room on A to return", func() (docs.RoomCounters, bool) {
				counters := r.pair.a.roomCounters(t, r.artifactID)
				return counters, counters.RoomCloses > r.before.RoomCloses
			})
			states := r.browser.frameStates(t, dropped)
			t.Logf("the dropped edit %s's frames are %q at the end of P's socket; A's room counters went from %d failures and %d closes to %d and %d",
				dropped.marker, states, r.before.RoomFailures, r.before.RoomCloses, after.RoomFailures, after.RoomCloses)
			if slices.Contains(states, editAcknowledged) {
				t.Errorf("the dropped edit %s was answered 1 before P's socket ended: its frames are %q, want each not-stored or no-answer:\n%s",
					dropped.marker, states, r.pair.a.Output.String())
			}
			stored := countMarkers(storedText(t, r.pair, r.artifactID))
			if stored[dropped.marker] != 0 {
				t.Errorf("the stored text holds the dropped edit %s %d times, want none", dropped.marker, stored[dropped.marker])
			}
			for _, edit := range drop.stored {
				if stored[edit.marker] != 1 {
					t.Errorf("the stored text holds the edit %s %d times, want once: it was taken before the issue's close", edit.marker, stored[edit.marker])
				}
			}
			if row.failed {
				if after.RoomFailures != r.before.RoomFailures+1 {
					t.Errorf("rooms of the document failed %d times on A during the row, want once", after.RoomFailures-r.before.RoomFailures)
				}
			} else if after.RoomCloses != r.before.RoomCloses+1 || after.NotifiedIssueCloses != r.before.NotifiedIssueCloses {
				t.Errorf("A closed rooms of the document %d times and applied %d notifications of its issue's close during the row, want one close and no notification",
					after.RoomCloses-r.before.RoomCloses, after.NotifiedIssueCloses-r.before.NotifiedIssueCloses)
			}
			if !row.failed {
				return
			}
			drop.undo()
			r.browser.reconnect(t, r.pair.a)
			resent := r.browser.resendUnacknowledged(t)
			if !slices.Contains(resent, dropped) {
				t.Fatalf("P did not send the dropped edit %s again after it reconnected", dropped.marker)
			}
			for _, edit := range resent {
				if state := r.browser.answer(t, edit); state != editAcknowledged {
					t.Errorf("P's edit %s, sent again to the room loaded again, is %s, want acknowledged:\n%s", edit.marker, state, r.pair.a.Output.String())
				}
			}
			if n := countMarkers(storedText(t, r.pair, r.artifactID))[dropped.marker]; n != 1 {
				t.Errorf("the stored text holds the edit %s %d times once P sent it again, want once", dropped.marker, n)
			}
		})
	}
}

type droppedEditRoom struct {
	pair              *dispatchPair
	issue, artifactID string
	ledger            *markerLedger
	browser           *statusPeer
	other             *docstest.Peer
	before            docs.RoomCounters
}

type droppedEdit struct {
	dropped *keptEdit
	stored  []*keptEdit
	undo    func()
}

func newDroppedEditRoom(t *testing.T) *droppedEditRoom {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DROP")
	pair.a.createProject(t, project, "Dropped edits")
	issue, artifactID := pair.a.createIssueIn(t, project, "A dropped edit is never answered as stored", "Dropped edits.")
	r := &droppedEditRoom{pair: pair, issue: issue, artifactID: artifactID, ledger: newMarkerLedger()}
	r.browser = openStatusPeer(t, pair.a, dispatchTestLogin, artifactID)
	r.other = pair.a.openEditorAs(t, "bob", artifactID, "Dropped edits.\n")
	awaitNoSettlementOwed(t, pair, artifactID)
	return r
}

func (r *droppedEditRoom) sendAndRelay(t *testing.T) *keptEdit {
	t.Helper()
	edit := r.browser.send(t, r.ledger.marker(browserWriter))
	awaitReceived(t, r.other, edit.marker)
	return edit
}

type statusPeer struct {
	login      string
	artifactID string
	doc        *crdt.Doc
	mu         sync.Mutex
	socket     *statusSocket
	edits      []*keptEdit
}

type keptEdit struct {
	marker  string
	update  []byte
	carried []carriedFrame
	resent  bool
}

type carriedFrame struct {
	socket *statusSocket
	index  int
}

type statusSocket struct {
	conn     *gws.Conn
	writes   sync.Mutex
	trace    []traceFrame
	readAt   []time.Time
	answered int
	ended    bool
	readErr  error
	failure  error
	changed  chan struct{}
	stopped  chan struct{}
}

func openStatusPeer(t *testing.T, process *dispatchProcess, login, artifactID string) *statusPeer {
	t.Helper()
	peer := &statusPeer{login: login, artifactID: artifactID, doc: crdt.New()}
	peer.connect(t, process)
	if state := peer.awaitHandshake(t); state != editAcknowledged {
		t.Fatalf("the room answered the handshake of %s's socket %s, want acknowledged:\n%s", login, state, process.Output.String())
	}
	return peer
}

type dialAttempt struct {
	conn    *gws.Conn
	refusal string
}

func (a dialAttempt) String() string { return a.refusal }

func (p *statusPeer) connect(t *testing.T, process *dispatchProcess) {
	t.Helper()
	url := process.documentURL(p.artifactID)
	header := asUser(p.login)
	conn := testwait.Until(t, fmt.Sprintf("the room at %s to take %s's socket", url, p.login), func() (dialAttempt, bool) {
		conn, response, err := gws.DefaultDialer.Dial(url, header)
		if err == nil {
			return dialAttempt{conn: conn}, true
		}
		refusal := err.Error()
		if response != nil {
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			refusal = fmt.Sprintf("%s %q: %v", response.Status, strings.TrimSpace(string(body)), err)
		}
		return dialAttempt{refusal: refusal}, false
	}).conn
	socket := &statusSocket{conn: conn, changed: make(chan struct{}), stopped: make(chan struct{})}
	p.mu.Lock()
	p.socket = socket
	p.mu.Unlock()
	t.Cleanup(func() {
		_ = conn.Close()
		<-socket.stopped
	})
	token := p.frame(roomMessageAuth, encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarUint(roomAuthToken)
		encoder.WriteVarString(strconv.Itoa(pmdoc.SchemaVersion()))
	}))
	if _, err := p.write(socket, token, nil); err != nil {
		t.Fatalf("send the token of %s's socket: %v", p.login, err)
	}
	go p.read(socket)
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeSyncStep1(p.doc)), nil); err != nil {
		t.Fatalf("send the SyncStep1 of %s's socket: %v", p.login, err)
	}
	synced, answered, scope := false, false, ""
	p.awaitSocket(t, socket, fmt.Sprintf("the room to answer %s's token and send its socket the document", p.login), func() (string, bool) {
		for _, message := range socket.trace {
			switch {
			case message.sent:
			case message.frame.kind == roomMessageSync && message.frame.syncKind == ygsync.MsgSyncStep2:
				synced = true
			case message.frame.kind == roomMessageAuth && !answered:
				answered, scope = true, message.frame.scope
			}
		}
		return fmt.Sprintf("%d frames sent and read", len(socket.trace)), (synced && answered) || socket.ended
	})
	if !synced || !answered {
		t.Fatalf("%s's socket ended before the room answered its token and sent the document (answered %t, synced %t): %v\n%s",
			p.login, answered, synced, p.ending(socket), process.Output.String())
	}
	if scope != "read-write" {
		t.Fatalf("the room answered the token of %s's socket with the scope %q, want read-write:\n%s", p.login, scope, process.Output.String())
	}
}

func (p *statusPeer) current() *statusSocket {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.socket
}

func (p *statusPeer) ending(s *statusSocket) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return s.readErr
}

func (p *statusPeer) frame(kind uint64, body []byte) []byte {
	return encoding.EncodeBytes(func(encoder *encoding.Encoder) {
		encoder.WriteVarString(p.artifactID)
		encoder.WriteVarUint(kind)
		encoder.WriteRaw(body)
	})
}

func (p *statusPeer) write(s *statusSocket, message []byte, edit *keptEdit) (int, error) {
	frame, err := readRoomFrame(message)
	if err != nil {
		return 0, fmt.Errorf("read the frame the browser sends: %w", err)
	}
	s.writes.Lock()
	defer s.writes.Unlock()
	p.mu.Lock()
	at := len(s.trace)
	s.trace = append(s.trace, traceFrame{sent: true, frame: frame})
	s.readAt = append(s.readAt, time.Time{})
	if frame.answeredWithStatus() {
		if edit != nil {
			edit.carried = append(edit.carried, carriedFrame{socket: s, index: s.answered})
		}
		s.answered++
	}
	s.changedLocked()
	p.mu.Unlock()
	return at, s.conn.WriteMessage(gws.BinaryMessage, message)
}

func (p *statusPeer) read(s *statusSocket) {
	defer close(s.stopped)
	for {
		_, message, err := s.conn.ReadMessage()
		at := time.Now()
		if err != nil {
			p.end(s, err, nil)
			return
		}
		frame, err := readRoomFrame(message)
		if err != nil {
			p.end(s, nil, fmt.Errorf("read a frame the room sent: %w", err))
			return
		}
		var reply []byte
		if frame.kind == roomMessageSync {
			if reply, err = p.apply(message); err != nil {
				p.end(s, nil, fmt.Errorf("apply a sync frame the room sent: %w", err))
				return
			}
		}
		p.mu.Lock()
		s.trace = append(s.trace, traceFrame{frame: frame})
		s.readAt = append(s.readAt, at)
		s.changedLocked()
		p.mu.Unlock()
		if frame.kind == roomMessageSync && frame.syncKind == ygsync.MsgSyncStep1 && reply != nil {
			_, _ = p.write(s, p.frame(roomMessageSync, reply), nil)
		}
	}
}

func (p *statusPeer) apply(message []byte) ([]byte, error) {
	decoder := encoding.NewDecoder(message)
	if _, err := decoder.ReadVarString(); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadVarUint(); err != nil {
		return nil, err
	}
	return ygsync.ApplySyncMessage(p.doc, decoder.RemainingBytes(), nil)
}

func (p *statusPeer) end(s *statusSocket, readErr, failure error) {
	if failure != nil {
		_ = s.conn.Close()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s.ended, s.readErr, s.failure = true, readErr, failure
	s.changedLocked()
}

func (s *statusSocket) changedLocked() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (p *statusPeer) awaitSocket(t *testing.T, s *statusSocket, what string, holds func() (string, bool)) {
	t.Helper()
	var failure error
	testwait.UntilChanged(t, what, func() (string, bool, <-chan struct{}) {
		p.mu.Lock()
		defer p.mu.Unlock()
		if s.failure != nil {
			failure = s.failure
			return failure.Error(), true, s.changed
		}
		reading, held := holds()
		return reading, held, s.changed
	})
	if failure != nil {
		t.Fatalf("%s's socket: %v", p.login, failure)
	}
}

func (p *statusPeer) send(t *testing.T, marker string) *keptEdit {
	t.Helper()
	fragment := p.doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(p.doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: marker}}})
		changeErr = pmdoc.Update(txn, fragment, tree)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("append %s to the browser's document: %v (an update of %d bytes)", marker, changeErr, len(update))
	}
	edit := &keptEdit{marker: marker, update: update}
	p.mu.Lock()
	p.edits = append(p.edits, edit)
	socket := p.socket
	p.mu.Unlock()
	if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(update)), edit); err != nil {
		t.Fatalf("send the browser's edit %s: %v", marker, err)
	}
	return edit
}

func (p *statusPeer) barrier(t *testing.T) {
	t.Helper()
	s := p.current()
	query, err := p.write(s, p.frame(roomMessageQueryAwareness, nil), nil)
	if err != nil {
		t.Fatalf("send the room a QueryAwareness: %v", err)
	}
	answered := false
	p.awaitSocket(t, s, "the room's awareness in answer to the browser's QueryAwareness", func() (string, bool) {
		for _, message := range s.trace[query+1:] {
			if !message.sent && message.frame.kind == roomMessageAwareness {
				answered = true
			}
		}
		return fmt.Sprintf("%d frames after the query", len(s.trace)-query-1), answered || s.ended
	})
	if !answered {
		t.Fatalf("the browser's socket ended before the room answered its QueryAwareness: %v", p.ending(s))
	}
}

func (p *statusPeer) awaitEnd(t *testing.T) {
	t.Helper()
	s := p.current()
	p.awaitSocket(t, s, "the browser's socket to end", func() (string, bool) {
		return fmt.Sprintf("%d frames sent and read", len(s.trace)), s.ended
	})
}

func (p *statusPeer) reconnect(t *testing.T, process *dispatchProcess) {
	t.Helper()
	last := p.current()
	_ = last.conn.Close()
	testwait.Receive(t, "the reader of the browser's last socket to stop", last.stopped)
	p.connect(t, process)
}

func (p *statusPeer) resendUnacknowledged(t *testing.T) []*keptEdit {
	t.Helper()
	p.mu.Lock()
	states := socketStates{}
	var unacknowledged []*keptEdit
	var err error
	for _, edit := range p.edits {
		var state editState
		if state, err = states.edit(edit); err != nil {
			break
		}
		if state != editAcknowledged {
			edit.resent = true
			unacknowledged = append(unacknowledged, edit)
		}
	}
	socket := p.socket
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	for _, edit := range unacknowledged {
		if _, err := p.write(socket, p.frame(roomMessageSync, ygsync.EncodeUpdate(edit.update)), edit); err != nil {
			t.Fatalf("send the browser's edit %s again: %v", edit.marker, err)
		}
	}
	return unacknowledged
}

type socketStates map[*statusSocket][]editState

func (states socketStates) of(s *statusSocket) ([]editState, error) {
	if read, ok := states[s]; ok {
		return read, nil
	}
	read, err := pairStatuses(s.trace, s.ended)
	if err != nil {
		return nil, fmt.Errorf("pair the SyncStatus frames of the browser's socket: %w", err)
	}
	states[s] = read
	return read, nil
}

func (states socketStates) frames(edit *keptEdit) ([]editState, error) {
	read := make([]editState, 0, len(edit.carried))
	for _, frame := range edit.carried {
		socket, err := states.of(frame.socket)
		if err != nil {
			return nil, err
		}
		read = append(read, socket[frame.index])
	}
	return read, nil
}

func (states socketStates) edit(edit *keptEdit) (editState, error) {
	frames, err := states.frames(edit)
	if err != nil {
		return "", err
	}
	if slices.Contains(frames, editAcknowledged) {
		return editAcknowledged, nil
	}
	if len(frames) == 0 {
		return editPending, nil
	}
	return frames[len(frames)-1], nil
}

func (p *statusPeer) state(t *testing.T, edit *keptEdit) editState {
	t.Helper()
	p.mu.Lock()
	state, err := socketStates{}.edit(edit)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (p *statusPeer) frameStates(t *testing.T, edit *keptEdit) []editState {
	t.Helper()
	p.mu.Lock()
	states, err := socketStates{}.frames(edit)
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return states
}

func (p *statusPeer) answer(t *testing.T, edit *keptEdit) editState {
	t.Helper()
	p.mu.Lock()
	last := edit.carried[len(edit.carried)-1].socket
	p.mu.Unlock()
	var state editState
	var err error
	p.awaitSocket(t, last, fmt.Sprintf("the room's answer to the browser's edit %s", edit.marker), func() (string, bool) {
		if state, err = (socketStates{}).edit(edit); err != nil {
			return err.Error(), true
		}
		return string(state), state != editPending
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (p *statusPeer) awaitHandshake(t *testing.T) editState {
	t.Helper()
	s := p.current()
	var state editState
	var err error
	p.awaitSocket(t, s, "the room's answer to the SyncStep2 of the browser's handshake", func() (string, bool) {
		var states []editState
		if states, err = (socketStates{}).of(s); err != nil {
			return err.Error(), true
		}
		if len(states) == 0 {
			return "no SyncStep2 sent", s.ended
		}
		state = states[0]
		return string(state), state != editPending
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func (p *statusPeer) answeredAt(t *testing.T, edit *keptEdit) time.Time {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	last := edit.carried[len(edit.carried)-1]
	statuses := 0
	for at, message := range last.socket.trace {
		if message.sent || message.frame.kind != roomMessageSyncStatus {
			continue
		}
		if statuses == last.index {
			return last.socket.readAt[at]
		}
		statuses++
	}
	t.Fatalf("the browser's socket read %d SyncStatus frames, and none in the place of its edit %s's frame, number %d", statuses, edit.marker, last.index+1)
	return time.Time{}
}

type browserTally struct {
	acknowledged, notStored, noAnswer, pending int
	ended                                      bool
}

func (p *statusPeer) tallyLocked() (browserTally, error) {
	states := socketStates{}
	tally := browserTally{ended: p.socket.ended}
	for _, edit := range p.edits {
		state, err := states.edit(edit)
		if err != nil {
			return tally, err
		}
		switch state {
		case editAcknowledged:
			tally.acknowledged++
		case editNotStored:
			tally.notStored++
		case editNoAnswer:
			tally.noAnswer++
		case editPending:
			tally.pending++
		}
	}
	return tally, nil
}

func (p *statusPeer) tally(t *testing.T) browserTally {
	t.Helper()
	p.mu.Lock()
	tally, err := p.tallyLocked()
	p.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return tally
}

func (p *statusPeer) awaitTally(t *testing.T, what string, holds func(browserTally) bool) browserTally {
	t.Helper()
	var tally browserTally
	var err error
	p.awaitSocket(t, p.current(), what, func() (string, bool) {
		if tally, err = p.tallyLocked(); err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("%+v", tally), holds(tally) || tally.ended
	})
	if err != nil {
		t.Fatal(err)
	}
	return tally
}

type editReading struct {
	marker string
	state  editState
	resent bool
}

func (p *statusPeer) readings(t *testing.T) []editReading {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	states := socketStates{}
	readings := make([]editReading, 0, len(p.edits))
	for _, edit := range p.edits {
		state, err := states.edit(edit)
		if err != nil {
			t.Fatal(err)
		}
		readings = append(readings, editReading{marker: edit.marker, state: state, resent: edit.resent})
	}
	return readings
}

const (
	browserWriter = 'b'
	agentWriter   = 'a'
)

var markerPattern = regexp.MustCompile(`ack[ab][0-9]{4}x`)

func countMarkers(text string) map[string]int {
	counts := make(map[string]int)
	for _, marker := range markerPattern.FindAllString(text, -1) {
		counts[marker]++
	}
	return counts
}

type markerLedger struct {
	mu       sync.Mutex
	issued   map[rune]int
	agent    []string
	browsers []*statusPeer
}

func newMarkerLedger() *markerLedger {
	return &markerLedger{issued: make(map[rune]int)}
}

func (l *markerLedger) marker(writer rune) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.issued[writer]++
	return fmt.Sprintf("ack%c%04dx", writer, l.issued[writer])
}

func (l *markerLedger) acknowledgeAgent(marker string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.agent = append(l.agent, marker)
}

func (l *markerLedger) countBrowser(browser *statusPeer) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.browsers = append(l.browsers, browser)
}

type editCounts struct {
	browser, agent, missing, twice, unacknowledged, replayedOnce int
}

func (l *markerLedger) count(t *testing.T, text string) editCounts {
	t.Helper()
	stored := countMarkers(text)
	l.mu.Lock()
	agent := slices.Clone(l.agent)
	browsers := slices.Clone(l.browsers)
	l.mu.Unlock()
	var counts editCounts
	acknowledged := func(marker string) {
		switch n := stored[marker]; {
		case n == 0:
			counts.missing++
		case n > 1:
			counts.twice++
		}
	}
	for _, marker := range agent {
		counts.agent++
		acknowledged(marker)
	}
	for _, browser := range browsers {
		for _, edit := range browser.readings(t) {
			if edit.state == editAcknowledged {
				counts.browser++
				acknowledged(edit.marker)
			} else {
				counts.unacknowledged++
			}
			if edit.resent && stored[edit.marker] == 1 {
				counts.replayedOnce++
			}
		}
	}
	return counts
}

func (c editCounts) line(t *testing.T) string {
	test, row, _ := strings.Cut(t.Name(), "/")
	if row == "" {
		row = "-"
	}
	return fmt.Sprintf("acknowledged edits: test=%s row=%s browser=%d agent=%d missing=%d twice=%d unacknowledged=%d replayed-once=%d",
		test, row, c.browser, c.agent, c.missing, c.twice, c.unacknowledged, c.replayedOnce)
}

func agentEdit(marker string) string {
	return fmt.Sprintf(`{"ops":[{"op":"insert","after":"end","markdown":%q}],"actor":{"kind":"session","id":%q}}`,
		marker+"\n", multiprocessAgentSession)
}

func requireAgentWrite(t *testing.T, process *dispatchProcess, artifactID, marker string) {
	t.Helper()
	if answer := process.send(t, http.MethodPost, editPath(artifactID), agentEdit(marker), asAgent()); answer.status/100 != 2 {
		t.Fatalf("the agent's write of %s: %s, want a 2xx answer:\n%s", marker, answer, process.Output.String())
	}
}

func awaitReceived(t *testing.T, editor *docstest.Peer, marker string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the other editor's copy of the document to hold %s", marker), func() (string, bool) {
		text := markdown(editor)
		if strings.Contains(text, marker) {
			return text, true
		}
		if peerEnded(editor) {
			t.Fatalf("the other editor's connection ended (close code %d) before its copy held %s: it reads %q", editor.CloseCode(), marker, text)
		}
		return text, false
	})
}

func awaitNoSettlementOwed(t *testing.T, pair *dispatchPair, artifactID string) {
	t.Helper()
	testwait.Until(t, "the document's owed settlement to commit", func() (string, bool) {
		return "owed", !settlementOwed(t, pair.database, artifactID)
	})
}

func roomAppendsWaitingOnTheLock(t *testing.T, pair *dispatchPair) []int32 {
	t.Helper()
	return testwait.Until(t, "a room append to wait on doc_updates' lock", func() ([]int32, bool) {
		rows, err := pair.database.Pool.Query(context.Background(), `
			select pid from pg_stat_activity
			where datname = current_database() and application_name = 'dispatch-room-appends'
				and `+lockwaittest.Waiting+` and query like '%insert into doc_updates%'
			order by pid`)
		if err != nil {
			t.Fatalf("read the room appends waiting on doc_updates' lock: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil {
			t.Fatalf("read the room appends waiting on doc_updates' lock: %v", err)
		}
		return pids, len(pids) > 0
	})
}

func holdDocUpdates(t *testing.T, pair *dispatchPair) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	gate, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds doc_updates: %v", err)
	}
	t.Cleanup(func() { _ = gate.Rollback(ctx) })
	if _, err := gate.Exec(ctx, `lock table doc_updates in share mode`); err != nil {
		t.Fatalf("lock doc_updates: %v", err)
	}
	return gate
}

func requireHeldEditUnstored(t *testing.T, pair *dispatchPair, artifactID string, held *keptEdit) {
	t.Helper()
	if stored := countMarkers(storedText(t, pair, artifactID))[held.marker]; stored != 0 {
		t.Fatalf("the stored text holds the browser's edit %s %d times while its append waits on the lock, want none", held.marker, stored)
	}
}

func terminateBackend(t *testing.T, pair *dispatchPair, pid int32) {
	t.Helper()
	ctx := context.Background()
	var signalled bool
	if err := pair.database.Pool.QueryRow(ctx, `select pg_terminate_backend($1)`, pid).Scan(&signalled); err != nil {
		t.Fatalf("terminate backend %d: %v", pid, err)
	}
	t.Logf("pg_terminate_backend(%d) answered %t", pid, signalled)
	testwait.Until(t, fmt.Sprintf("backend %d to be gone", pid), func() (string, bool) {
		var listed bool
		if err := pair.database.Pool.QueryRow(ctx, `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&listed); err != nil {
			t.Fatalf("read whether backend %d is gone: %v", pid, err)
		}
		return fmt.Sprintf("listed %t", listed), !listed
	})
}

func failDocumentUpdateCommits(t *testing.T, pair *dispatchPair, artifactID string, roomAppends bool) func() {
	t.Helper()
	ctx := context.Background()
	writers := "<>"
	if roomAppends {
		writers = "="
	}
	if _, err := pair.database.Pool.Exec(ctx, `
		create function fail_document_update_commit() returns trigger language plpgsql as $$
		begin
			raise exception 'the test fails this commit of a row of document %', new.artifact_id;
		end
		$$
	`); err != nil {
		t.Fatalf("create the commit-failing trigger function: %v", err)
	}
	if _, err := pair.database.Pool.Exec(ctx, fmt.Sprintf(`
		create constraint trigger fail_document_update_commit after insert on doc_updates
		deferrable initially deferred for each row
		when (new.artifact_id = '%s' and current_setting('application_name') %s 'dispatch-room-appends')
		execute function fail_document_update_commit()
	`, artifactID, writers)); err != nil {
		t.Fatalf("create the commit-failing trigger: %v", err)
	}
	return func() {
		t.Helper()
		if _, err := pair.database.Pool.Exec(ctx, `
			drop trigger fail_document_update_commit on doc_updates;
			drop function fail_document_update_commit();
		`); err != nil {
			t.Fatalf("drop the commit-failing trigger: %v", err)
		}
	}
}

func closeIssueUnheard(t *testing.T, pair *dispatchPair, key string, ago time.Duration) {
	t.Helper()
	ctx := context.Background()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the issue's close: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `alter table issues disable trigger issues_open_notify`); err != nil {
		t.Fatalf("turn off the issue-open notification: %v", err)
	}
	closed, err := tx.Exec(ctx, `update issues set closed_at = clock_timestamp() - make_interval(secs => $2) where key = $1`, key, ago.Seconds())
	if err != nil || closed.RowsAffected() != 1 {
		t.Fatalf("close %s: %v (%d rows)", key, err, closed.RowsAffected())
	}
	if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
		t.Fatalf("run the issue's deferred triggers before restoring its notification: %v", err)
	}
	if _, err := tx.Exec(ctx, `alter table issues enable trigger issues_open_notify`); err != nil {
		t.Fatalf("turn the issue-open notification on again: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the issue's close: %v", err)
	}
}

func waitPastTheClose(t *testing.T, pair *dispatchPair, key string, past time.Duration) {
	t.Helper()
	ctx := context.Background()
	if _, err := pair.database.Pool.Exec(ctx, `
		select pg_sleep(greatest(0::double precision,
			$2::double precision - extract(epoch from clock_timestamp() - closed_at)::double precision))
		from issues where key = $1
	`, key, past.Seconds()); err != nil {
		t.Fatalf("wait on the database's clock until %v past %s's close: %v", past, key, err)
	}
	var since float64
	if err := pair.database.Pool.QueryRow(ctx,
		`select extract(epoch from clock_timestamp() - closed_at)::float8 from issues where key = $1`, key).Scan(&since); err != nil {
		t.Fatalf("read how long ago %s closed: %v", key, err)
	}
	if since < past.Seconds() {
		t.Fatalf("the database's clock stands %.3fs past %s's close, want at least %v", since, key, past)
	}
}
