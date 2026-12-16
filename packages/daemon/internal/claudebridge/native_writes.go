package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// rereadDelay is how long the bridge waits, on its clock, before it reads the native transcript
// again after a read that failed, for the deliveries and the stops that read left waiting
// (reconciled, readAgain): a transcript that cannot be read costs one read a second, not one read
// straight after another.
const rereadDelay = time.Second

// unreadBound bounds how long a delivery waits for a read of the native transcript to decide it,
// counted on the bridge's clock from when it began to wait: its step's end without its echo
// (boundReads), or, before the first snapshot loads, its arrival (deliver). Reads that keep
// failing and a read that never ends, whose open alone can wait, are bounded alike: at the bound
// the bridge answers the delivery (expireUnechoed, expireQueue). claude-envoy sets no timer of its
// own on an inbox answer, the relay holding the frame meanwhile with a progress reply every 20 s
// (RELAY_PROGRESS_INTERVAL_MS in packages/envoy-client), and it runs a session's frames one after
// another (queued in src/envoy-channel-server.ts), so a wait without this bound would hold every
// later delivery to the session. Thirty seconds is thirty reads, which outlast a transcript that
// cannot be read for a moment, such as one being replaced.
const unreadBound = 30 * time.Second

// nativeSnapshot is what one read of the native transcript found (nativeWrites): which read it
// was, counted from 1 (bridge.reads), the user UUIDs of the rows it read, where those rows lie in
// each file, and those a hook dropped, where it ended in each transcript file, how many bytes it
// read, each span it skipped as no transcript row, and how long it took, or why it could not be
// read. Where restoring, it read every file from its start, and restored is the rows it found that
// a card or Send may match past the newest of the journal's transcript_read records (restoredRow),
// and places where it found each row that bounds a gap of this start (JournalGap.holds).
type nativeSnapshot struct {
	read      uint64
	written   map[string]struct{}
	found     []transcriptFile
	dropped   map[string]struct{}
	files     map[string]nativeFile
	bytes     int64
	skipped   []skippedText
	took      time.Duration
	err       error
	restoring bool
	restored  []restoredRow
	places    map[string][]rowPlace
}

// nativeFile is where a read of one transcript file ended: the file it read, the offset just past
// the last complete line it read, and the UUID of the last row up to there. The next read of the
// same path starts there, while the file is the same one and no shorter; a file replaced or cut is
// read from its start (readNativeFile).
type nativeFile struct {
	info os.FileInfo
	end  int64
	last string
}

// readNative starts a read of this session's native transcript, apart from the loop, which takes
// its snapshot from reading (reconciled). It reads each transcript file on from where the last
// read that succeeded ended, so its cost is what Claude Code wrote since, not the session's
// length. Even its open can wait, so the loop waits on it no more than on any other input, and
// Run ends without it: the read's goroutine is never waited for, and its one send cannot block.
// The deliveries in unechoed when it starts are the ones it answers (covered), and the stops in
// settling whose readFrom it reaches are the ones it settles, wholly where it succeeds.
func (b *bridge) readNative() {
	read := make(chan nativeSnapshot, 1)
	b.reading = read
	b.reads++
	b.covered = len(b.unechoed)
	b.readWanted = false
	cfg, files, number := b.cfg, b.nativeFiles, b.reads
	restoring := !b.restoredLoaded && b.journal != nil
	var marks, kept map[string]struct{}
	var places map[string][]rowPlace
	if restoring {
		files = nil
		marks, kept = b.restoredMarks()
		places = gapPlaces(b.gaps)
	}
	go func() {
		start := time.Now()
		var restored []restoredRow
		collect := (*[]restoredRow)(nil)
		if restoring {
			collect = &restored
		}
		rows, ended, total, skipped, err := cfg.nativeWritesRestoring(files, collect, marks, kept, places)
		read <- nativeSnapshot{read: number, written: rows.written, found: rows.found, dropped: rows.dropped, files: ended, bytes: total, skipped: skipped, took: time.Since(start), err: err,
			restoring: restoring, restored: restored, places: places}
	}()
}

// reconciled takes the snapshot of the read readNative started. A read that succeeded adds its
// user UUIDs to the loaded snapshot, or becomes it where none is loaded, and is where the next
// read starts; the first one also loads the restored transcript's rows the first-start rule may
// match a card or Send to (bridge.restored) before any queued line is decided. Each UUID refused
// because no read decided it stays refused until a read that started after its step's end
// succeeds, so this one frees only those it is such a read for (unread). One that failed proves
// nothing and leaves all of them as they were. The deliveries whose steps ended unechoed before
// the read started are answered next (answerUnechoed). Then each queued delivery with a native
// UUID is answered as deliver answers one once a snapshot is loaded, in the order they came, or
// else keeps its place in the queue, and the cards and Sends of that pass the first-start rule
// counts are decided together once it ends (decideRestored); once that pass has ended, each unsent
// queued line whose UUID an exact line claimed is superseded (supersedeQueued). Once the first
// read that loads the restored transcript has decided its queue so, the rows of a bridge that kept
// no journal it loaded are recorded, and from then on the journal's own rewrites record how far
// they read the transcript first (recordRestoredRows). Those queued before the first snapshot
// loaded wait for a read that succeeds, each within the bound its arrival started (expireQueue). A
// read that fails refuses among them only a delivery of a UUID already refused at such a bound,
// the same way and unwritten (unread, refuseUnread), and decides none of the rest, since an
// earlier process may have written any of them.
//
// The stops whose turns ended while their withdrawals waited for a read are settled next, in
// order, each unless its bound passed first (abandonStop). A stop whose step ended a delivery with
// a native UUID unechoed waits for a read that started after that step's end (readFrom), and
// keeps waiting in settling until one has. Where this read reaches it, each such delivery the
// loaded snapshot records was taken, so the stop neither withdraws it nor answers it not taken
// (takeWritten), whether or not this read succeeded: one that failed proves nothing by itself, but
// leaves the snapshot what the reads before it and the echoes proved. Where this read succeeded,
// or no such delivery is left, the stop is settled (settleStop). Where it failed and one is left,
// whether Claude Code wrote that one is unknown: the stop withdraws at once the person's
// deliveries it captured from the queue, none of which was written (withdrawCaptured), and keeps
// waiting in settling with the rest, for a read that succeeds or for its bound. A stop that waits
// for the first snapshot (awaitsTranscript) keeps waiting in settling where this read failed and
// none is loaded: an earlier process may have written a delivery it captured, so it withdraws none
// of them until a read succeeds, and its bound answers it, withdrawing nothing (abandonStop). A
// stop the read no longer holds that still waits on a frame it targeted (awaitsTarget) keeps
// waiting in settling for that alone, as it would have at its result (settleOrWait).
//
// The next read then starts, where a delivery or a stop still waits for one and none is under way
// (awaitsRead): at once where this read succeeded or a stop waits that no read has reached, and
// rereadDelay later on the bridge's clock where this read failed (readAgain); a delivery kept to
// be written (delivery.rewrite), and a queued delivery with a native UUID while no snapshot is
// loaded, is one that waits so. Then the queue goes on.
func (b *bridge) reconciled(snapshot nativeSnapshot) {
	b.reading = nil
	if snapshot.err == nil {
		b.log.Printf("read %d bytes of the native transcript in %v", snapshot.bytes, snapshot.took)
		for _, text := range snapshot.skipped {
			if text.rowAfter {
				b.log.Printf("skipped %d bytes at offset %d of %s before the row that ends that line", text.bytes, text.offset, text.path)
			} else {
				b.log.Printf("skipped %d bytes at offset %d of %s: a complete line of the native transcript that is not a transcript row proves no write", text.bytes, text.offset, text.path)
			}
		}
		for row := range snapshot.dropped {
			b.leftQueue(row, dropByHook)
		}
		b.asLines(snapshot.written)
		b.asLines(snapshot.dropped)
		if b.native == nil {
			b.native = snapshot.written
		} else {
			maps.Copy(b.native, snapshot.written)
		}
		for uuid := range snapshot.written {
			b.indexFamily(uuid)
		}
		b.nativeFiles = snapshot.files
		if snapshot.restoring {
			b.restored, b.restoredLoaded = snapshot.restored, true
			b.indexRestored(snapshot.places)
		}
		b.rows.found(snapshot.found)
		b.readFailure = nil
		b.decideLate()
		maps.DeleteFunc(b.unread, func(_ string, from uint64) bool { return from <= snapshot.read })
		b.transcriptEvidence(snapshot.written, snapshot.dropped)
	} else {
		b.log.Printf("the read of the native transcript failed after %v: %v", snapshot.took, snapshot.err)
		b.readFailure = snapshot.err
	}
	b.answerUnechoed(snapshot.err)
	kept := b.queue[:0]
	b.counting = []delivery{}
	for _, d := range b.queue {
		switch {
		case d.uuid == "":
		case snapshot.err != nil && b.native == nil:
			if _, unread := b.unread[d.uuid]; unread {
				b.log.Printf("Envoy delivery %s is refused: a delivery of its UUID was, since no read of the native transcript decided it, and none has since", d.id)
				b.refuseUnread(d)
				b.settleWaiting(d.uuid, b.refuseUnread)
				continue
			}
		case b.answeredNatively(d, kept, true):
			continue
		}
		kept = append(kept, d)
	}
	clear(b.queue[len(kept):])
	b.queue = kept
	counted := b.counting
	b.counting = nil
	b.decideRestored(counted)
	if snapshot.restoring && snapshot.err == nil {
		b.recordRestoredRows()
	}
	b.supersedeQueued()
	settling := b.settling
	b.settling = nil
	for _, p := range settling {
		if p.readFrom > snapshot.read {
			b.settling = append(b.settling, p)
			continue
		}
		if p.answer == nil {
			select {
			case <-p.bound:
				if !b.answerWhileReading(p) {
					continue
				}
			default:
			}
		}
		if p.readFrom != 0 {
			b.takeWritten(p)
			if snapshot.err != nil && len(p.taking) > 0 {
				b.log.Printf("stop %s waits for a read of the native transcript that succeeds: whether Claude Code wrote what its step ended unechoed is unknown", p.requests[0].id)
				b.withdrawCaptured(p)
				b.settling = append(b.settling, p)
				continue
			}
		}
		if b.native == nil && b.awaitsTranscript(p) {
			b.log.Printf("stop %s waits for a read of the native transcript that succeeds: whether the transcript records what it captured is unknown", p.requests[0].id)
			b.settling = append(b.settling, p)
			continue
		}
		if b.awaitsTarget(p) {
			// The read it waited for has reached it: it waits on its targets alone now
			// (awaitsTranscript).
			p.readFrom = 0
			b.settling = append(b.settling, p)
			continue
		}
		b.settleStop(p)
	}
	unreached := slices.ContainsFunc(b.settling, func(p *turnStop) bool { return p.readFrom > snapshot.read })
	switch {
	case b.reading != nil || !b.awaitsRead():
	case snapshot.err == nil || unreached:
		b.readNative()
	case b.retryRead == nil:
		b.log.Printf("the native transcript is read again in %v", rereadDelay)
		b.retryRead = b.cfg.clock().After(rereadDelay)
	}
	b.startQueued()
}

// asLines adds to rows, UUIDs a read of the transcript found, the attempt each row id of the
// bridge's own among them stands for (lineUUID): a row of a frame handed over again under its row,
// a fold of it and a hook's drop of it are its attempt's.
func (b *bridge) asLines(rows map[string]struct{}) {
	for row := range rows {
		if uuid, ok := b.rowAttempts[row]; ok {
			rows[uuid] = struct{}{}
		}
	}
}

// answerUnechoed answers the deliveries in unechoed that the read just ended covers, those that
// were there when it started and each redelivery that joined one of them: as taken where the
// loaded snapshot records its UUID, since Claude Code wrote it, once its take record is durable
// (answerTaken). Where this read succeeded without its row, a delivery whose line a hook dropped
// from Claude Code's queue for good, or a prompt_check result named (lastingDrop), is decided not
// taken as the evidence rule decides one (decideNotTaken): the drop counts toward the give-up of a
// Send of claude-envoy 7.3.0 or 9.0.x, whose line goes to Claude Code again where it goes again
// (goesAgain). This is how a Claude Code that reports no lifecycle states shows a hook's drop. One
// that left the queue for good at a stop's cancel alone, which follows a person's Stop and counts
// toward no give-up, is errNotTaken, which has Envoy deliver it again once. Any other is undecided
// (undecide): a read that finds no row may have passed a write still to come, and absence decides
// an undecided frame only in a restart's recovery. A read that failed, or one an error cut short
// (failed), proves nothing by itself and adds nothing to the snapshot, but the snapshot still holds
// what the reads before it and the echoes proved, so a delivery it records is taken whatever this
// read found; every other delivery it covers keeps its place and waits for a read that succeeds,
// no longer than its bound (delivery.readBound, expireUnechoed). A delivery kept past its bound to
// be written (delivery.rewrite) is owed no answer: where its row is there, Claude Code took it and
// it is never written again, and where this read succeeded without it, the bridge writes it, once,
// behind the queued deliveries. A delivery kept past its bound while waiting for the first snapshot
// (expireQueue) is covered by the read under way too: this bridge never wrote it, so that read
// cannot have passed a row this bridge wrote later. Each delivery whose step ended once the read
// was under way waits for the next read.
func (b *bridge) answerUnechoed(failed error) {
	left := b.unechoed[:0]
	var unfound []string
	var dropped []delivery
	for i, d := range b.unechoed {
		_, written := b.native[d.uuid]
		switch {
		case i >= b.covered, failed != nil && !written:
		case written:
			b.log.Printf("Envoy delivery %s is in the native transcript, so Claude Code took it", d.id)
			b.answerTaken(d, JournalEvidenceRow)
			b.settleWaiting(d.uuid, func(w delivery) { b.answerTaken(w, JournalEvidenceRow) })
			delete(b.handed, d.uuid)
			continue
		case b.stepEnded(d):
			b.log.Printf("Envoy delivery %s is not in the native transcript, which decides nothing of a frame Claude Code reports states of", d.id)
			d.readBound = nil
			b.pending = append(b.pending, d)
			continue
		case d.rewrite:
			b.log.Printf("Envoy delivery %s is not in the native transcript, so the bridge writes it, once", d.id)
			d.rewrite = false
			d.seq = b.arrivals
			b.arrivals++
			b.queue = append(b.queue, d)
			continue
		case b.gone(d) && b.lastingDrop(d) == "":
			b.log.Printf("Envoy delivery %s is not in the native transcript, and Claude Code dropped it unrun: %v", d.id, errNotTaken)
			b.refusedLine(d, false)
			d.respond(errNotTaken)
			b.settleWaiting(d.uuid, func(w delivery) {
				b.refusedLine(w, false)
				w.respond(errNotTaken)
			})
			delete(b.handed, d.uuid)
			continue
		case b.gone(d):
			if !slices.ContainsFunc(dropped, func(f delivery) bool { return f.uuid == d.uuid }) {
				dropped = append(dropped, d)
			}
		case !slices.Contains(unfound, d.uuid):
			unfound = append(unfound, d.uuid)
		}
		left = append(left, d)
	}
	clear(b.unechoed[len(left):])
	b.unechoed = left
	b.covered = 0
	b.oldestBoundKnown = false
	// decideNotTaken and undecide take each delivery of the frame out of unechoed, a redelivery the
	// read did not cover among them, so they run once the list is whole again; a frame's drop counts
	// once, however many of its deliveries wait.
	for _, d := range dropped {
		b.decideNotTaken(d.uuid, b.lastingDrop(d), "the read of the native transcript after its step found no row of it, and Claude Code dropped it unrun")
	}
	for _, uuid := range unfound {
		b.undecide(uuid, "the read of the native transcript after its step found no row of it, which decides nothing while Claude Code runs")
	}
}

// settleWaiting answers each line that waits in pending or undecided on the frame of uuid, which a
// route other than the evidence rule has just answered for good, as answer answers that frame's
// own line: a resubmission that joined the frame (joinHeld) and a card answered from its attempt
// (answeredAsCard) wait on it, and nothing would decide them once it is answered.
func (b *bridge) settleWaiting(uuid string, answer func(delivery)) {
	if uuid == "" {
		return
	}
	var waiting []delivery
	match := func(d delivery) bool {
		if d.uuid != uuid {
			return false
		}
		waiting = append(waiting, d)
		return true
	}
	b.pending = slices.DeleteFunc(b.pending, match)
	b.undecided = slices.DeleteFunc(b.undecided, match)
	for _, d := range waiting {
		answer(d)
	}
}

// readAgain starts the read that a failed one put off by rereadDelay (reconciled), where a
// delivery or a stop still waits for one (awaitsRead) and none is under way.
func (b *bridge) readAgain() {
	b.retryRead = nil
	if b.reading == nil && b.awaitsRead() {
		b.readNative()
	}
}

// awaitsRead is whether a delivery or a stop waits for a read of the native transcript: one in
// unechoed, a stop in settling that waits for the transcript (awaitsTranscript), a frame that
// became undecided since the last read started (readWanted), or, while no snapshot is loaded, a
// queued delivery with a native UUID (deliver).
func (b *bridge) awaitsRead() bool {
	return len(b.unechoed) > 0 || slices.ContainsFunc(b.settling, b.awaitsTranscript) || b.readWanted ||
		b.native == nil && slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid != "" })
}

// transcriptEvidence decides each frame the evidence rule holds after its step ended (stepEnded,
// undecided among them) that the transcript records: taken where it holds the frame's row or a
// fold of it, and not taken where it holds the frame's removal by a UserPromptSubmit hook and no
// write of it. A frame whose step a Claude Code with no lifecycle states ended before the frame's
// bound keeps the reads' own rule (answerUnechoed); one its bound left undecided first is decided
// here, as any undecided frame is.
func (b *bridge) transcriptEvidence(written, dropped map[string]struct{}) {
	for _, uuid := range b.handedUUIDs() {
		if !b.handed[uuid].stepEnded {
			continue
		}
		_, row := written[uuid]
		_, drop := dropped[uuid]
		switch {
		case row:
			b.decideTaken(uuid, JournalEvidenceRow)
		case drop:
			if _, earlier := b.native[uuid]; !earlier {
				b.decideNotTaken(uuid, droppedByHook, "a UserPromptSubmit hook dropped it from Claude Code's queue")
			}
		}
	}
}

// boundReads starts the bound of each delivery of ds with a native UUID: ds are the deliveries a
// step ended without their echo (result), each of which waits for a read of the transcript from
// now, in unechoed or in the stop that holds it. They share one timer of the bridge's clock, which
// takes the place of the bound each one's hand-over started (handOver): the read after the step
// decides it. A frame the evidence rule takes (stepEnded) has a bound of its own instead.
func (b *bridge) boundReads(ds []delivery) {
	var bound <-chan time.Time
	for i := range ds {
		if b.stepEnded(ds[i]) {
			continue
		}
		if ds[i].uuid == "" {
			continue
		}
		if h := b.handed[ds[i].uuid]; h != nil {
			h.bound = nil
		}
		if bound == nil {
			bound = b.cfg.clock().After(unreadBound)
		}
		ds[i].readBound = bound
	}
}

// unechoedBound is the bound of the deliveries in unechoed that have waited longest for a read
// that decides them, and nil where none has a bound or Claude Code has exited, which answers each
// of them errClaudeExited (Run). Each delivery's bound starts at its step's end (boundReads), they
// join unechoed in that order, and a redelivery that joins one takes its bound
// (answeredNatively), so the first delivery that has a bound has the oldest; one kept to be
// written has none (rewrite). It looks for that delivery once after each change to unechoed and
// answers what it found until the next (oldestBound), since Run asks at each input it takes.
func (b *bridge) unechoedBound() <-chan time.Time {
	if b.claudeExited {
		return nil
	}
	if !b.oldestBoundKnown {
		b.oldestBound, b.oldestBoundKnown = nil, true
		for _, d := range b.unechoed {
			if d.readBound != nil {
				b.oldestBound = d.readBound
				break
			}
		}
	}
	return b.oldestBound
}

// expireUnechoed refuses the deliveries in unechoed whose bound has passed (unechoedBound) before
// a read of the native transcript that started after their step's end succeeded, whether reads
// failed or the read under way never ended: whether Claude Code wrote them is unknown
// (refuseUnread), and Envoy's later deliveries to the session no longer wait behind their answers.
// Each one's UUID stays refused until a read that started after its step's end succeeds (unread):
// the read under way, where it covers the delivery, and otherwise the next. A person's Send, one
// that names its Dispatch message, is given up: its answer proves no write, and claude-envoy
// delivers it no more. Any other delivery whose answer was owed keeps its place, owed no other
// answer (delivery.answer), to be written once where the first read that started after its step's
// end and succeeds does not find its row (rewrite): Envoy delivers it again, and gives the frame up
// after a few refusals, so only the bridge can still write it. One whose answer was given already,
// which the bridge wrote so, is not kept again.
func (b *bridge) expireUnechoed() {
	bound := b.unechoedBound()
	if bound == nil {
		return
	}
	left, covered := b.unechoed[:0], b.covered
	for i, d := range b.unechoed {
		if d.readBound != bound {
			left = append(left, d)
			continue
		}
		from := b.reads + 1
		if i < b.covered {
			from = b.reads
		}
		if b.unread == nil {
			b.unread = make(map[string]uint64)
		}
		b.unread[d.uuid] = max(b.unread[d.uuid], from)
		if d.answer == nil {
			b.log.Printf("Envoy delivery %s, which the bridge wrote again owing no answer, is given up: no read of the native transcript has decided it within %v", d.id, unreadBound)
		} else {
			b.log.Printf("Envoy delivery %s is refused: no read of the native transcript has decided it within %v", d.id, unreadBound)
			b.refuseUnread(d)
			b.markUnread(d)
		}
		if d.answer != nil && d.message == "" {
			b.log.Printf("Envoy delivery %s waits on, owed no answer, for a read of the native transcript that started after its step's end and succeeds, which has it written where Claude Code did not write it", d.id)
			d.answer, d.readBound, d.rewrite = nil, nil, true
			left = append(left, d)
			continue
		}
		if i < b.covered {
			covered--
		}
		b.settleWaiting(d.uuid, b.refuseUnread)
	}
	clear(b.unechoed[len(left):])
	b.unechoed, b.covered, b.oldestBoundKnown = left, covered, false
}

// queueBound is the bound of the oldest delivery in the queue that waits for a read of the native
// transcript to load the snapshot (deliver), and nil once one has loaded, where Claude Code has
// exited, or where none waits so. Each such delivery's bound starts at its arrival, so the first
// that has one has the oldest.
func (b *bridge) queueBound() <-chan time.Time {
	if b.native != nil || b.claudeExited {
		return nil
	}
	for _, d := range b.queue {
		if d.readBound != nil {
			return d.readBound
		}
	}
	return nil
}

// expireQueue answers the delivery in the queue whose bound passed while it waited for a read of
// the native transcript to load the snapshot, whether reads failed or the read under way never
// ended (queueBound). The bridge never wrote it. A delivery of a UUID refused at such a bound
// before (unread) is refused the same way (refuseUnread), and nothing else. A person's Send
// (delivery.message) is given up: its answer, codeTranscriptUnread, says the bridge never wrote
// it and proves no write, and the bridge never writes a line of its UUID afterwards, since
// claude-envoy then counts the Send unknown and the person may send it again: the UUID stays
// refused for the bridge's life, freed by no read (unread). So does the legacy UUID the Send
// names, where it is an exact line (delivery.legacy): an older client's line of that UUID is a
// line of the same Send, so one queued behind it, or one that comes later, is taken where the
// snapshot records its own row and is otherwise refused the same way, never written
// (answeredNatively). The Send does not claim that UUID instead (claimLegacy), since a read that
// fails would then supersede the queued line before a snapshot could show its row
// (supersedeQueued). Any other delivery is refused so that Envoy delivers it again, and the bridge
// keeps it, owed no other answer, in unechoed to be written once (delivery.rewrite): the first
// read that succeeds takes it where its row is and has it written behind the queue where none is
// (answerUnechoed), the read under way included. Until then each later delivery of its UUID waits
// in the queue, and a read that fails, or its own bound, refuses it the same way, unwritten. Envoy
// gives the frame up after a few refusals, so only the bridge can still write it. A delivery
// behind it that needs no snapshot goes on (sendable). An exact line refused here has claimed
// nothing (superseded).
func (b *bridge) expireQueue() {
	bound := b.queueBound()
	if bound == nil {
		return
	}
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		if d.readBound != bound {
			return false
		}
		if _, unread := b.unread[d.uuid]; unread {
			b.log.Printf("Envoy delivery %s is refused: a delivery of its UUID was, since no read of the native transcript decided it, and none has since", d.id)
			b.refuseUnread(d)
			b.settleWaiting(d.uuid, b.refuseUnread)
			return true
		}
		b.log.Printf("Envoy delivery %s is refused: no read of the native transcript has succeeded within %v of its arrival", d.id, unreadBound)
		b.refuseUnread(d)
		if b.unread == nil {
			b.unread = make(map[string]uint64)
		}
		if d.message != "" {
			b.log.Printf("Envoy delivery %s is given up: the bridge never wrote it, and never writes it", d.id)
			b.unread[d.uuid] = math.MaxUint64
			if d.legacy != "" {
				b.unread[d.legacy] = math.MaxUint64
			}
			b.settleWaiting(d.uuid, b.refuseUnread)
			return true
		}
		b.log.Printf("Envoy delivery %s waits on, owed no answer, for a read of the native transcript that succeeds, which has it written where Claude Code did not write it", d.id)
		b.unread[d.uuid] = b.reads + 1
		d.answer, d.readBound, d.rewrite = nil, nil, true
		if b.reading == nil {
			b.unechoed = append(b.unechoed, d)
			b.oldestBoundKnown = false
			return true
		}
		// No step of this bridge wrote it after the read started: the read under way can decide
		// it too, unlike a delivery whose step ended unechoed (expireUnechoed). It goes right after
		// the entries that read covers, since answerUnechoed takes the first covered as that read's.
		b.unread[d.uuid] = b.reads
		b.unechoed = slices.Insert(b.unechoed, b.covered, d)
		b.covered++
		b.oldestBoundKnown = false
		return true
	})
	b.startQueued()
}

// refuseUnread answers d, a delivery of a UUID no read of the native transcript has decided within
// its bound, or a later delivery of that UUID (unread): a person's Send (delivery.message) with
// codeTranscriptUnread, which proves no write, and any other delivery with the refusal that has
// Envoy deliver it again. Where the bridge wrote a line of the UUID to Claude Code (offered), it
// waited for a read that started after its step ended (expireUnechoed), and whether Claude Code
// wrote it is unknown. Where it never wrote one, it waited for a read to load the snapshot
// (expireQueue), and the answer says the bridge never wrote it. Each names why no read decided
// it, and the newest read's failure where that failed (readFailure). This retires d's local held
// count, unless d holds the undecided input (retireUnread), without clearing its unresolved
// Dispatch attempt, and keeps a person's Send's refusal (refused).
func (b *bridge) refuseUnread(d delivery) {
	b.retireUnread(d)
	b.refusedLine(d, false)
	_, wrote := b.offered[d.uuid]
	var why error
	if wrote {
		why = errors.New("no read of the native transcript that started after its step ended has succeeded")
	} else {
		why = fmt.Errorf("no read of the native transcript succeeded within %v of the first delivery of its UUID", unreadBound)
	}
	if b.readFailure != nil {
		why = fmt.Errorf("%w; the newest failed: %w", why, b.readFailure)
	}
	switch {
	case d.message == "":
		d.respond(fmt.Errorf("cannot reconcile this delivery with the native transcript: %w", why))
	case wrote:
		d.refuse(codeTranscriptUnread, fmt.Sprintf("whether Claude Code wrote this Send is unknown: the bridge wrote a line of its UUID to Claude Code, and %v; it is not written again, and this answer proves no write", why))
	default:
		d.refuse(codeTranscriptUnread, fmt.Sprintf("the bridge never wrote this Send to Claude Code, and %v; it is never written, and this answer proves no write", why))
	}
}

// awaitUnechoed takes d, a delivery whose step ended without its echo. One with a native UUID
// waits, within the bound its step's end started (boundReads), for a read of the transcript that
// starts after the step's end and succeeds (answerUnechoed): one it starts now, or, where a read
// is under way, the next, since the one under way may have passed the row Claude Code wrote. One
// with none has nothing to look for and is answered errNotTaken.
func (b *bridge) awaitUnechoed(d delivery) {
	if b.stepEnded(d) {
		d.readBound = nil
	}
	if d.uuid == "" {
		b.refusedLine(d, false)
		d.respond(errNotTaken)
		return
	}
	b.log.Printf("Envoy delivery %s waits for the native transcript: its step ended without its echo", d.id)
	b.unechoed = append(b.unechoed, d)
	b.oldestBoundKnown = false
	if b.reading == nil {
		b.readNative()
	}
}

// answeredNatively answers d, a delivery with a native UUID, where the loaded snapshot already
// settles it: the transcript, or an echo since, records its user row, or a delivery of that UUID
// waits ahead of it in earlier, for its echo in taking, or out of the queue in a stop's withdrawal
// until that stop's outcome (withholds). A delivery of a UUID in unechoed joins that wait instead,
// right behind the last delivery of its UUID there and with its bound, so the read that answers
// that one answers d too and d is never written to Claude Code a second time. So does one of a
// UUID a stop's ended step left unechoed (turnStop.taking) while that stop waits in settling: d
// joins the stop's taking, and what the read and the stop decide for that delivery they decide for
// d. A delivery of a UUID refused because no read decided it is refused the same way, and never
// written, until a read that covers the refused delivery succeeds, or for the bridge's life where a
// person's Send waited past its bound before the first snapshot (unread, refuseUnread). It starts a
// read where none is under way, so a later delivery of the UUID can find it decided. It reports
// whether it answered d or made it wait so.
//
// An exact line, one that names a legacy UUID (delivery.legacy), claims that UUID for its family
// (claimLegacy) before any of those answers or waits, since its own UUID's row or line is the
// message's write. Where nothing above holds its own UUID, a take of d's attempt the journal holds
// answers it (answerSynced), as after a restart a take recorded from one of the rows below does.
// Where the snapshot records its legacy UUID, Claude Code took a line of its message: d is taken
// from that row, never written, and claims nothing (takeByLegacyRow). Where a line of its legacy
// UUID that the bridge wrote to Claude Code, or that waits in earlier, may be or become the
// message's write (legacyWrite), d is answered legacy_unknown and claims nothing. Where nothing
// links d to a row, d is a card or a person's Send that gives its message's time, and the restored
// transcript holds a row of its words the first-start rule may take for it, that rule decides it
// (takeByRestoredRow). Otherwise it claims the UUID and waits in the queue. Another attempt's row
// of the same message is no such line: each attempt's exact line is its own. A line of a UUID that
// rule refused, its own or its legacy UUID, which nothing above holds, is refused the same way
// and never written (outnumbered). A frame a restart hands over once more, or a later line of its
// attempt (replayOf), that nothing above holds goes through that rule first, whatever its line
// names, since a bridge that kept no journal may have run it after its handover under a row id no
// record names: a row of its words takes it, and it is never written again. A line that names no
// legacy UUID, and that nothing above holds, is superseded where an exact line has claimed its UUID
// or where the snapshot records a row of the same message (familyOf, superseded). Only the legacy
// UUID's own row, or such a restored row, answers an exact line taken: a line that names no legacy
// UUID is answered by its own UUID alone, and a match of a message's UUIDs proves no write.
//
// queued is d's being a line of the queue that a read just reconciled (reconciled). Lines that wait
// in pending on its UUID then wait on d itself, unless a frame of that UUID is handed over, being
// recorded, unechoed, in a stop's taking or queued ahead of d: they leave d in the queue, and an
// answer that decides d for good decides them too (settleWaiting).
func (b *bridge) answeredNatively(d delivery, earlier []delivery, queued bool) bool {
	same := func(other delivery) bool { return other.uuid == d.uuid }
	for _, held := range b.undecided {
		if held.uuid == d.uuid {
			b.holdUndecided(d)
			return true
		}
	}
	_, written := b.native[d.uuid]
	waiting := slices.ContainsFunc(earlier, same)
	awaiting := slices.ContainsFunc(b.taking, same) || b.recordingUUID == d.uuid || b.withholds(d.uuid)
	unechoed := slices.ContainsFunc(b.unechoed, same)
	_, unread := b.unread[d.uuid]
	var stop *turnStop
	for _, p := range b.settling {
		if slices.ContainsFunc(p.taking, same) {
			stop = p
			break
		}
	}
	elsewhere := b.handed[d.uuid] != nil || waiting || awaiting || unechoed || stop != nil
	for _, held := range b.pending {
		if held.uuid == d.uuid && (!queued || elsewhere) {
			b.pending = append(b.pending, d)
			return true
		}
	}
	held := written || waiting || awaiting || unechoed || stop != nil || unread
	if reason, refused := b.outnumbered[d.uuid]; refused && !held {
		b.refuseOutnumbered(d, reason)
		b.settleWaiting(d.uuid, func(w delivery) { b.refuseOutnumbered(w, reason) })
		return true
	}
	if b.replayOf(d) != nil && !held && b.takeByRestoredRow(d) {
		return true
	}
	switch {
	case d.legacy != "" && held:
		b.claimLegacy(d)
	case d.legacy != "":
		if s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]; s != nil && s.taken {
			b.log.Printf("Envoy delivery %s is taken: the journal holds a take of it, so it is not written", d.id)
			b.answerSynced(d)
			b.settleWaiting(d.uuid, b.answerSynced)
			return true
		}
		if _, recorded := b.native[d.legacy]; recorded {
			b.takeByLegacyRow(d)
			return true
		}
		if why := b.legacyWrite(d.legacy, earlier); why != "" {
			b.log.Printf("Envoy delivery %s is not written: %s, so which attempt was written is unknown", d.id, why)
			reason := why + "; this line was not written, and its answer proves no write"
			b.refusedLine(d, false)
			d.refuse(codeLegacyUnknown, reason)
			b.settleWaiting(d.uuid, func(w delivery) {
				b.refusedLine(w, false)
				w.refuse(codeLegacyUnknown, reason)
			})
			return true
		}
		if b.takeByRestoredRow(d) {
			return true
		}
		b.claimLegacy(d)
		return false
	case !held:
		if why := b.superseded(d.uuid); why != "" {
			b.supersede(d, why)
			return true
		}
	}
	switch {
	case written:
		b.answerTaken(d, JournalEvidenceRow)
		b.settleWaiting(d.uuid, func(w delivery) { b.answerTaken(w, JournalEvidenceRow) })
	case unread:
		b.log.Printf("Envoy delivery %s is refused: a delivery of its UUID was, since no read of the native transcript decided it, and none has since", d.id)
		b.refuseUnread(d)
		b.settleWaiting(d.uuid, b.refuseUnread)
		if b.reading == nil {
			b.readNative()
		}
	case (waiting || awaiting) && d.receipts:
		b.joinHeld(d, earlier)
	case waiting:
		d.respond(errors.New("this native turn is already waiting for Claude Code"))
	case awaiting:
		d.respond(errors.New("this native turn is awaiting Claude Code's write acknowledgement"))
	case unechoed:
		last := len(b.unechoed) - 1
		for b.unechoed[last].uuid != d.uuid {
			last--
		}
		b.log.Printf("Envoy delivery %s joins the read of the native transcript its UUID waits for", d.id)
		d.readBound = b.unechoed[last].readBound
		b.unechoed = slices.Insert(b.unechoed, last+1, d)
		b.oldestBoundKnown = false
		if last < b.covered {
			b.covered++
		}
	case stop != nil:
		b.log.Printf("Envoy delivery %s joins the read of the native transcript that settles stop %s", d.id, stop.requests[0].id)
		d.readBound = stop.taking[slices.IndexFunc(stop.taking, same)].readBound
		stop.taking = append(stop.taking, d)
	default:
		return false
	}
	return true
}

// joinHeld answers d, a marked client's resubmission of a frame the bridge holds queued or handed
// over, from what it holds, and never hands the frame over a second time: a frame the bridge keeps
// unwritten until it can record it is answered frame_unrecorded again, and any other is answered
// as that frame is decided (pending).
func (b *bridge) joinHeld(d delivery, earlier []delivery) {
	if i := slices.IndexFunc(earlier, func(q delivery) bool { return q.uuid == d.uuid }); i >= 0 && earlier[i].held && earlier[i].answer == nil {
		b.log.Printf("Envoy delivery %s is a resubmission of a frame held unwritten", d.id)
		d.refuse(codeFrameUnrecorded, "the bridge still holds this frame unwritten, and hands it over once it can record it")
		return
	}
	b.log.Printf("Envoy delivery %s is a resubmission of a frame Claude Code has not decided: it is answered as that frame is", d.id)
	b.pending = append(b.pending, d)
}

// legacyWrite is why a line of legacy UUID m may be, or become, the write of the message an exact
// line names m for, and "" where nothing says so: the bridge wrote a line of m to Claude Code
// (offered), however that line was answered, or a line of m waits in earlier to be written. A
// queued line of m that an exact line has already claimed m from is no such line: it is
// superseded unsent (supersedeQueued). A row of m the loaded snapshot records is the message's
// write, which takeByLegacyRow answers before this is asked.
func (b *bridge) legacyWrite(m string, earlier []delivery) string {
	_, offered := b.offered[m]
	_, claimed := b.claimed[m]
	switch {
	case offered:
		return "the bridge wrote a line of legacy UUID " + m + " to Claude Code"
	case !claimed && slices.ContainsFunc(earlier, func(other delivery) bool { return other.uuid == m }):
		return "a line of legacy UUID " + m + " waits to be written"
	}
	return ""
}

// takeByLegacyRow takes d, an exact line whose legacy UUID m the loaded snapshot records, and each
// line that waits on d's UUID (settleWaiting), on that row: Claude Code took a line of d's message,
// an earlier release's line of the Send or a card of it, so d is never written and nothing of it
// is handed over. Its take is recorded as any take is (answerTaken), naming m as the row it rests
// on (takeRows), so a restart answers a later line of it from the journal. Its answer follows that
// record as any take's does (answerSynced): a person's Send whose client takes receipts is held
// take_unrecorded until a sync covers m's row, its settled line then going out, and answered
// transcript_unread where no sync can cover that row; every other line is answered taken.
func (b *bridge) takeByLegacyRow(d delivery) {
	m := d.legacy
	take := func(w delivery) {
		b.log.Printf("Envoy delivery %s is taken: the native transcript records legacy UUID %s, a row of its message, so it is not written", w.id, m)
		b.restsOn(JournalAttempt{ID: w.id, UUID: w.uuid}, m)
		b.answerTaken(w, JournalEvidenceRow)
	}
	take(d)
	b.settleWaiting(d.uuid, take)
}

// takeByRestoredRow decides d by the first-start rule where that rule counts it, and answers
// whether it did. The rule is the one exception to a line's identity by its UUID, for a start
// where nothing else can link a row to its line: a bridge that kept no journal ran before it, and
// one that passed Claude Code no UUID of its own left Claude Code to write each row under a UUID
// Claude Code made. Its rows are the restored transcript's user rows and mid-turn attachments that
// no journal-keeping bridge read (bridge.restored). It counts d, a card or a person's Send that
// gives its message's time (restoredWords) and that nothing else links to a row
// (answeredNatively), where a row has d's words as the line rule reads both, was written no
// earlier than restoredSkew before that time, and is linked to no other line (restoredRowsOf): a
// row d may take, whether a card or Send took it already or not. A line of a UUID a row took is
// taken by it again, as a Send's line and its card share their attempt's UUID. While a read
// decides the queue (reconciled), each card or Send it counts waits for that pass to end
// (bridge.counting), so those that waited together for that read are counted together
// (decideRestored); any other is counted alone, as it comes.
func (b *bridge) takeByRestoredRow(d delivery) bool {
	if i := slices.IndexFunc(b.restored, func(row restoredRow) bool { return row.took == d.uuid }); i >= 0 {
		b.takeOnRestored(d, b.restored[i].uuid)
		return true
	}
	if len(b.restoredRowsOf(d)) == 0 {
		return false
	}
	if b.counting != nil {
		b.counting = append(b.counting, d)
	} else {
		b.decideRestored([]delivery{d})
	}
	return true
}

// decideRestored decides ds, the cards and Sends the first-start rule counts that wait together,
// in their order, and each line that waits on each one's UUID. It counts them by their words, one
// per attempt UUID, against the rows any of them may take (restoredRowsOf): the count of a text
// is fixed here, over these cards and Sends and those rows. Where a text's cards and Sends
// outnumber its rows that no card or Send took, none is taken: each is refused transcript_unread
// and never written, and each of those rows is outnumbered, so no later card or Send takes it
// (outnumber). Otherwise each takes, in order, the first of its rows that no card or Send took,
// and one that finds none is refused so. A card or Send that comes later is counted against the
// rows left, so it never takes a row an earlier one took, and Claude Code never reads words a row
// already holds: the earlier take stands, though that row may be the later one's, which a bridge
// that answers the earlier one at once cannot tell. A take is recorded resting on its row
// (takeRows), and a refusal as an outnumbered record, so a restart answers a later line of either
// from the journal and counts no row of either again (indexRestored).
func (b *bridge) decideRestored(ds []delivery) {
	var texts []string
	byText := make(map[string][]delivery)
	for _, d := range ds {
		words, _, _ := b.restoredWords(d)
		if _, seen := byText[words]; !seen {
			texts = append(texts, words)
		}
		byText[words] = append(byText[words], d)
	}
	for _, words := range texts {
		group := byText[words]
		var sends []string
		var rows []int
		for _, d := range group {
			if !slices.Contains(sends, d.uuid) {
				sends = append(sends, d.uuid)
			}
			for _, i := range b.restoredRowsOf(d) {
				if !slices.Contains(rows, i) {
					rows = append(rows, i)
				}
			}
		}
		free := 0
		for _, i := range rows {
			if b.restored[i].free() {
				free++
			}
		}
		if len(sends) > free {
			b.outnumber(group, rows)
			continue
		}
		for _, d := range group {
			if i := slices.IndexFunc(b.restored, func(row restoredRow) bool { return row.took == d.uuid }); i >= 0 {
				b.takeOnRestored(d, b.restored[i].uuid)
				continue
			}
			mine := b.restoredRowsOf(d)
			if i := slices.IndexFunc(mine, func(i int) bool { return b.restored[i].free() }); i >= 0 {
				b.restored[mine[i]].took = d.uuid
				b.takeOnRestored(d, b.restored[mine[i]].uuid)
				continue
			}
			b.outnumber([]delivery{d}, mine)
		}
	}
}

// takeOnRestored takes d, and each line that waits on its UUID, on the restored row row: nothing
// of d is handed over, and its take is recorded naming that row (takeRows).
func (b *bridge) takeOnRestored(d delivery, row string) {
	take := func(w delivery) {
		b.log.Printf("Envoy delivery %s is taken: row %s of the restored transcript holds its message's words, and no journal links that row to a line, so it is not written", w.id, row)
		b.restsOn(JournalAttempt{ID: w.id, UUID: w.uuid}, row)
		b.answerTaken(w, JournalEvidenceRow)
	}
	take(d)
	b.settleWaiting(d.uuid, take)
}

// outnumberedReason is the error of the transcript_unread answer the first-start rule gives a
// card or Send it refuses (outnumber).
const outnumberedReason = "the restored transcript holds fewer rows of this message's words that no record links to a line than cards and Sends of those words, so which of them Claude Code wrote cannot be told: no row takes this line, it is never written, and this answer proves no write"

// outnumber refuses each of ds, cards and Sends of one text that outnumber the rows of that text
// any of them may take, rows, which are never written, and outnumbers each of rows, so no later
// card or Send takes one. Each refusal is recorded naming one of rows, those no card or Send took
// first, so every row a later card or Send could take is named and a restart outnumbers it again
// (indexRestored); d, and each line that waits on its UUID, is answered once that record is
// durable, and so is each later line of its UUID or its legacy UUID (bridge.outnumbered).
func (b *bridge) outnumber(ds []delivery, rows []int) {
	named := slices.Clone(rows)
	slices.SortStableFunc(named, func(i, j int) int {
		switch fi, fj := b.restored[i].free(), b.restored[j].free(); {
		case fi && !fj:
			return -1
		case fj && !fi:
			return 1
		}
		return 0
	})
	for _, i := range rows {
		b.restored[i].outnumbered = true
	}
	for k, d := range ds {
		b.log.Printf("Envoy delivery %s is not written: the restored transcript holds fewer rows of its words than cards and Sends of them", d.id)
		op := &journalOp{records: []JournalRecord{{Kind: JournalOutnumbered, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy,
			Row: b.restored[named[k%len(named)]].uuid, Reason: outnumberedReason}}, unwritable: keepTrying}
		op.durable = func() {
			b.keepOutnumbered(d.uuid, d.legacy, outnumberedReason)
			b.refuseOutnumbered(d, outnumberedReason)
			b.settleWaiting(d.uuid, func(w delivery) { b.refuseOutnumbered(w, outnumberedReason) })
		}
		b.record(op)
	}
}

// keepOutnumbered keeps reason as the answer of every later line of uuid and of legacy, the UUIDs
// of a card or Send the first-start rule refused (bridge.outnumbered).
func (b *bridge) keepOutnumbered(uuid, legacy, reason string) {
	if b.outnumbered == nil {
		b.outnumbered = make(map[string]string)
	}
	b.outnumbered[uuid] = reason
	if legacy != "" {
		b.outnumbered[legacy] = reason
	}
}

// refuseOutnumbered answers d, a line of a card or Send the first-start rule refused, with
// codeTranscriptUnread and reason, which proves no write. This retires d's local held count, as
// refuseUnread does, and keeps a person's Send's refusal (refused).
func (b *bridge) refuseOutnumbered(d delivery, reason string) {
	b.retireUnread(d)
	b.refusedLine(d, false)
	d.refuse(codeTranscriptUnread, reason)
}

// restsOn records row as the row the take of attempt a rests on (takeRows).
func (b *bridge) restsOn(a JournalAttempt, row string) {
	if b.takeRows == nil {
		b.takeRows = make(map[JournalAttempt]string)
	}
	b.takeRows[a] = row
}

// rowOf is the row whose sync answers the take of attempt a: the row it rests on where that is
// not its own (takeRows), and its own row otherwise.
func (b *bridge) rowOf(a JournalAttempt) string {
	if row, ok := b.takeRows[a]; ok {
		return row
	}
	return a.UUID
}

// restoredSkew is how long before the time of a message's event, as a card's envelope or a
// person's Send's line gives it, a restored row of its words may have been written and still take
// it: that time is the listener's clock and the row's Claude Code's, which can differ.
const restoredSkew = 2 * time.Second

// deliveryDuplicateWindow is how long Envoy's stream keeps a frame, its MaxAge, past which no
// relay can bring the frame again: contracts.DeliveryDuplicateWindow in
// packages/envoy/internal/contracts/generated.go, which this module cannot import;
// TestTheDuplicateWindowIsTheContractsOwn fails while the two differ.
const deliveryDuplicateWindow = 72 * time.Hour

// restoredWords is the words of d's message as the line rule reads them (comparableWords) and the
// time of that message's event, by which the first-start rule matches d to a restored row, and
// false where d gives neither. A delivery of an attempt a restart hands over again (replayOf), its
// frame or a later line of it, gives the words of the frame its newest handover recorded and the
// time of that handover: whatever ran it since, a bridge that kept no journal among them, wrote its
// row after then. A card, a line that names a legacy UUID and no Dispatch message, whose content
// lays out the envelope of the message that UUID names (cardWords), gives the message's body and
// the time the envelope gives its event, floored to the second as the card writes it. A person's
// Send's line gives its own words and the time of its frame's envelope (delivery.published); a
// line that gives no time, as an older plugin's, gives neither.
func (b *bridge) restoredWords(d delivery) (string, time.Time, bool) {
	if s := b.replayOf(d); s != nil {
		words := frameWords(s.handover.Line)
		return words, s.handover.At, words != ""
	}
	if d.message == "" {
		message, body, published, ok := cardWords(d.wireID(), d.content)
		return comparableWords(body), published, ok && heldTag(message) == d.legacy
	}
	published, err := time.Parse(time.RFC3339, d.published)
	return comparableWords(d.content), published, err == nil
}

// replayOf is the attempt d is a delivery of where a restart hands that attempt's frame over once
// more (replay), and nil otherwise. A later line of it is counted as the frame is, so it is decided
// with that frame though the record of the frame's take or refusal is not yet durable.
func (b *bridge) replayOf(d delivery) *attemptState {
	s := b.attempts[JournalAttempt{ID: d.id, UUID: d.uuid}]
	if s == nil || s.outcome != recoveredReplayed {
		return nil
	}
	return s
}

// frameWords is the words of a user message frame the bridge writes to Claude Code's stdin, as the
// line rule reads a row's (restoredRowOf).
func frameWords(line []byte) string {
	var frame struct {
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &frame) != nil {
		return ""
	}
	return comparableWords(contentText(frame.Message.Content))
}

// restoredRowsOf is each restored row d may take, by its index in bridge.restored, whether a card
// or Send took it or not: one restoredRowsAt gives for the time of d's message's event whose words
// are d's (restoredWords). Such a match proves no write: a row of the same words that is not d,
// such as text typed into the pane from restoredSkew before d's message was published on, is one d
// may take though d never ran.
func (b *bridge) restoredRowsOf(d delivery) []int {
	words, published, ok := b.restoredWords(d)
	if !ok || words == "" {
		return nil
	}
	return slices.DeleteFunc(b.restoredRowsAt(d, published), func(i int) bool { return b.restored[i].words != words })
}

// restoredRowsAt is each restored row a card or Send d whose message's event came at published may
// take, whatever its words, by its index in bridge.restored: one written no earlier than
// restoredSkew before that time, where neither the row's UUID nor the input it names is a row id of
// d's message (familyOf), which the rules before this one decide, or a UUID a journal record names
// as a line's own, legacy or row id (journalClaims).
func (b *bridge) restoredRowsAt(d delivery, published time.Time) []int {
	family, tagged := familyOf(d.legacy)
	linked := func(uuid string) bool {
		if uuid == "" {
			return false
		}
		f, ok := familyOf(uuid)
		return tagged && ok && f == family || b.journalClaims(uuid)
	}
	var rows []int
	for i, row := range b.restored {
		if !row.at.Before(published.Add(-restoredSkew)) && !linked(row.uuid) && !linked(row.source) {
			rows = append(rows, i)
		}
	}
	return rows
}

// decidedByRestoredBody decides d, claude-envoy 7.3.0's card of message, a Send the bridge holds no
// attempt of and that Dispatch's record shows not withdrawn, by the first-start rule where that
// rule may take it (keptCardRows), and answers whether it did. A plugin an upgrade kept in its
// pane sends a Send that an earlier bridge handed to Claude Code again after the restart only as
// such a card, since it records the Send's attempt handled before Dispatch accepts it; and that
// bridge, keeping no journal, had Claude Code write the Send's row under a UUID no line names. The
// rule counts the card as the Send's own line (keptCardLine): its words are Dispatch's body, whole
// where the card cuts its own, and its time the envelope's. A card of a Send the rule refused is
// refused again (outnumbered). Where Dispatch's record gives no body, as of a deleted message, the
// card is undecided: it is refused plainly (errHeldLine) and never written, since no later read
// decides it and an unanswered card holds back every later delivery of that client, and its Send
// is reported held undecided_input (hold), which no answer of the bridge's clears. Otherwise the
// rule decides it as any card or Send it counts (decideRestored): taken on a row of its words,
// which ends any hold of its Send once the take is durable (answerTaken), or refused
// transcript_unread, its Send reported held. Each refusal keeps that whether Claude Code took the
// Send cannot be told (refusedUntold), and each card the rule decides its Send (keptCard), so the
// relay's notice that gives the card up never reaches Claude Code. Before the snapshot loads the
// card waits in the queue, which asks again at its send (sendNext); a card the rule may not take
// goes on (cardGoesOn).
func (b *bridge) decidedByRestoredBody(d delivery, message string) bool {
	if b.native == nil {
		return false
	}
	line, at, ok := keptCardLine(d, message)
	if !ok {
		return false
	}
	if reason, refused := b.outnumbered[line.uuid]; refused {
		b.keptCard(d.id, message)
		b.retireHeld(d)
		b.hold(line, HeldUndecidedInput)
		b.refusedUntold(line)
		b.refuseOutnumbered(line, reason)
		return true
	}
	if len(b.keptCardRows(d, line, at)) == 0 {
		b.cardGoesOn(d, line)
		return false
	}
	if d.dispatchBody == "" {
		b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, whose body Dispatch's record does not give, and the restored transcript holds rows the first-start rule may take for it: whether Claude Code took that Send cannot be told, so the card is refused, never written, and the Send reported held", d.id, message)
		b.keptCard(d.id, message)
		b.retireHeld(d)
		b.hold(line, HeldUndecidedInput)
		b.refusedUntold(line)
		line.respond(errHeldLine)
		return true
	}
	if !b.takeByRestoredRow(line) {
		b.cardGoesOn(d, line)
		return false
	}
	b.keptCard(d.id, message)
	b.retireHeld(d)
	if !slices.ContainsFunc(b.restored, func(row restoredRow) bool { return row.took == line.uuid }) {
		b.hold(line, HeldUndecidedInput)
		b.refusedUntold(line)
	}
	return true
}

// cardGoesOn lets d, a card of a person's Send the first-start rule takes nothing for, go on, and
// ends any hold a failed read reported of its Send (dropHold). It goes as a card, except at the
// first start after a run of a bridge that kept no journal (restoredFirst), where Dispatch's record
// shows its attempt never reached Claude Code (dispatchUnreached) and no rule row holds its body's
// words: a plugin an upgrade kept accepted that Send as the old pane stopped, so Claude Code never
// had it, and that plugin sends it back only as this card. There it goes as the person's own line,
// line (keptCardLine), its body as Dispatch's record gives it, under its attempt's row id, and is
// answered on the card's request by the card's own id; a picture of it reaches Claude Code as its
// link, as in the card. That happens where the card waits at the queue's head, as its send asks
// (sendNext), whose line then takes the card's place.
func (b *bridge) cardGoesOn(d, line delivery) {
	b.dropHold(line)
	words := comparableWords(d.dispatchBody)
	if !b.restoredFirst || !d.dispatchUnreached || words == "" ||
		slices.ContainsFunc(b.restored, func(row restoredRow) bool { return row.words == words }) {
		return
	}
	if len(b.queue) == 0 || b.queue[0].id != d.id || b.queue[0].uuid != d.uuid {
		return
	}
	b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, which Dispatch's record shows never reached Claude Code and no row of the restored transcript holds: it goes as the person's own line, under row %s", d.id, line.message, line.uuid)
	own := d
	own.id, own.uuid, own.message, own.content, own.card = line.id, line.uuid, line.message, line.content, d.id
	own.derived, own.dispatchRead, own.dispatchBody, own.dispatchUnreached = false, false, "", false
	b.queue[0] = own
}

// keptCardLine is the line of claude-envoy 7.3.0's Send of message that d, a card of it, stands for
// under the first-start rule, and the time of the card's event: the Send's own attempt, under which
// that client writes the Send's line (heldTag), its words the Send's body in Dispatch's record
// (delivery.dispatchBody) and its time the envelope's at (cardAt), answered on d's request by d's
// own id (delivery.card); and false where the envelope gives no time.
func keptCardLine(d delivery, message string) (delivery, time.Time, bool) {
	at, ok := cardAt(d.content)
	if !ok {
		return delivery{}, time.Time{}, false
	}
	return delivery{id: message, uuid: heldTag(message), message: message, published: at.Format(time.RFC3339),
		content: d.dispatchBody, answer: d.answer, card: d.id}, at, true
}

// keptCardRows is each restored row the first-start rule may take for d, claude-envoy 7.3.0's card
// that line stands for (keptCardLine), whose event came at at: one restoredRowsAt gives, holding the
// card's own words where the card gives them whole (wholeCardWords), whatever Dispatch's record
// gives, since a person's direct message is never edited.
func (b *bridge) keptCardRows(d, line delivery, at time.Time) []int {
	rows := b.restoredRowsAt(line, at)
	if words, whole := wholeCardWords(d.id, d.content); whole {
		rows = slices.DeleteFunc(rows, func(i int) bool { return b.restored[i].words != words })
	}
	return rows
}

// holdKeptCard reports the Send of message held undecided_input where the first-start rule may take
// card, claude-envoy 7.3.0's card of it, which waits on a read of Dispatch's record that failed
// (keptCardRows), and keeps that Send (keptCard): until a read gives the Send's body, whether Claude
// Code took it already cannot be told, and the person's card in Dispatch would read delivered.
// Before the snapshot loads those rows are not known: nothing else may start the read that loads
// it while the card waits on Dispatch, so this starts it, and the next read of Dispatch's record
// asks again.
func (b *bridge) holdKeptCard(card delivery, message string) {
	if b.native == nil {
		if b.reading == nil {
			b.readNative()
		}
		return
	}
	if line, at, ok := keptCardLine(card, message); ok && len(b.keptCardRows(card, line, at)) > 0 {
		b.keptCard(card.id, message)
		b.hold(line, HeldUndecidedInput)
	}
}

// keptCard keeps message as the Send of id, claude-envoy 7.3.0's card that the first-start rule
// decided or holds on a read (bridge.cardMessages).
func (b *bridge) keptCard(id, message string) {
	if b.cardMessages == nil {
		b.cardMessages = make(map[string]string)
	}
	b.cardMessages[id] = message
}

// restoredMarks is the UUID of the last row of each transcript file that the newest of the
// journal's transcript_read records names, marks: a journal-keeping bridge read every row of that
// file up to it once its first read of the restored transcript had decided what waited for it, so
// the first-start rule takes none of them (JournalTranscriptRead) but the rows of a bridge that
// kept no journal, kept, which the journal's restored_rows records hold while a frame one of them
// could take can still come (JournalRestoredRows, restoredRowsLive).
func (b *bridge) restoredMarks() (marks, kept map[string]struct{}) {
	var newest []string
	kept = make(map[string]struct{})
	for _, r := range b.journal.Records() {
		switch {
		case r.Kind == JournalTranscriptRead:
			newest = r.Rows
		case r.Kind == JournalRestoredRows && restoredRowsLive(r):
			for _, row := range r.Rows {
				kept[row] = struct{}{}
			}
		}
	}
	marks = make(map[string]struct{}, len(newest))
	for _, row := range newest {
		marks[row] = struct{}{}
	}
	return marks, kept
}

// recordRestoredRows records the rows the first read of this start loaded for the first-start rule
// that no record names as a line's own, legacy or row UUID and no restored_rows record holds yet,
// the rows of a bridge that kept no journal (JournalRestoredRows), which makes this start the first
// after that bridge's run (restoredFirst), and, in the same batch, that this start decided its
// gaps (JournalRunGap), so no later start decides them again (launchGaps). Only once that batch
// is durable has the journal's own rewrites record how far they read
// (transcriptRows.markReads): a rewrite's transcript_read record never covers such a row before
// the journal keeps it.
func (b *bridge) recordRestoredRows() {
	_, known := b.restoredMarks()
	for _, r := range b.journal.Records() {
		for _, uuid := range []string{r.UUID, r.LegacyUUID, r.RowUUID} {
			known[uuid] = struct{}{}
		}
	}
	var rows []string
	for _, row := range b.restored {
		_, own := known[row.uuid]
		_, source := known[row.source]
		if !own && !(row.source != "" && source) {
			rows = append(rows, row.uuid)
		}
	}
	var records []JournalRecord
	if len(rows) > 0 {
		b.restoredFirst = true
		records = append(records, JournalRecord{Kind: JournalRestoredRows, Rows: rows})
	}
	if len(b.gaps) > 0 {
		records = append(records, JournalRecord{Kind: JournalRunGap, Launch: b.launch.id})
	}
	if len(records) == 0 {
		b.rows.markReads()
		return
	}
	b.record(&journalOp{records: records, durable: b.rows.markReads, unwritable: keepTrying})
}

// indexRestored keeps of the rows the first read loaded those of a bridge that kept no journal
// (bridge.restored): the restored_rows records' rows, and the others only where they lie in a gap
// of this start (JournalGap.holds), places being where that read found the rows that bound the
// gaps. A row the bridge gave a prompt of the daemon's (bridgePrompt) is never such a row. It
// marks each row a take the journal holds rests on taken by that take's attempt, and each row an
// outnumbered record names outnumbered, so a restart's first-start rule counts a card or Send
// against what an earlier start decided (decideRestored).
func (b *bridge) indexRestored(places map[string][]rowPlace) {
	_, kept := b.restoredMarks()
	b.restored = slices.DeleteFunc(b.restored, func(row restoredRow) bool {
		if _, era := kept[row.uuid]; era {
			return false
		}
		return bridgePrompt(row.uuid) || !slices.ContainsFunc(b.gaps, func(g JournalGap) bool { return g.holds(row.place, places) })
	})
	takes, outnumbered := make(map[string]string), make(map[string]bool)
	for _, r := range b.journal.Records() {
		switch {
		case r.Row == "":
		case r.Kind == JournalTake:
			takes[r.Row] = r.UUID
		case r.Kind == JournalOutnumbered:
			outnumbered[r.Row] = true
		}
	}
	for i := range b.restored {
		row := &b.restored[i]
		if took, ok := takes[row.uuid]; ok {
			row.took = took
		}
		row.outnumbered = outnumbered[row.uuid]
	}
}

// launchGaps is the gaps a launch's first-start rule reads (JournalRunStart), from records, those
// the journal held when it opened, and tails, where the transcript's files ended before its
// Claude Code started. A journal that holds no record at all gives one gap of every row up to
// tails: no run before kept one, as after an upgrade from a bridge that kept none. One that holds
// no start record, as one a build before the marker wrote, gives none: which of its rows a run
// that kept no journal wrote cannot be told. Otherwise the newest start record decides: its gaps
// no run_gap record says it decided, which are still to decide, and, where its launch ended
// cleanly (JournalRunEnd), the rows after that end's tails and up to tails, unless the two are
// the same, as at an ordinary restart. A start whose launch ended with no end record, a crash or
// a kill, adds no gap: its own Claude Code's rows and a later run's cannot be told apart. Nor does
// a launch whose tails could not be read, or that found no transcript.
func launchGaps(records []JournalRecord, tails []JournalTail) []JournalGap {
	if len(records) == 0 {
		if len(tails) == 0 {
			return nil
		}
		return []JournalGap{{UpTo: tails}}
	}
	newest := -1
	for i, r := range records {
		if r.Kind == JournalRunStart {
			newest = i
		}
	}
	if newest < 0 {
		return nil
	}
	start := records[newest]
	var gaps []JournalGap
	if !slices.ContainsFunc(records, func(r JournalRecord) bool { return r.Kind == JournalRunGap && r.Launch == start.Launch }) {
		gaps = append(gaps, start.Gaps...)
	}
	end := slices.IndexFunc(records, func(r JournalRecord) bool { return r.Kind == JournalRunEnd && r.Launch == start.Launch })
	if end >= 0 && len(tails) > 0 && !sameTails(records[end].Tails, tails) {
		gaps = append(gaps, JournalGap{From: records[end].Tails, UpTo: tails})
	}
	return gaps
}

// sameTails is whether a and b, each in the order of their paths, name the same files ending at
// the same offset and row: nothing was written between them. The device and inode are left out, so
// a transcript restored from the store into a new pod is still the same.
func sameTails(a, b []JournalTail) bool {
	return slices.EqualFunc(a, b, func(x, y JournalTail) bool { return x.Path == y.Path && x.Size == y.Size && x.Row == y.Row })
}

// rowPlace is where a read from the files' start found a row: its file, by the order the read
// found them in, and its line's offset in that file.
type rowPlace struct {
	file   int
	offset int64
}

// gapPlaces is the map a restoring read fills with where it finds each row the tails of gaps name
// (nativeRows.places), for JournalGap.holds.
func gapPlaces(gaps []JournalGap) map[string][]rowPlace {
	places := make(map[string][]rowPlace)
	for _, g := range gaps {
		for _, tail := range slices.Concat(g.From, g.UpTo) {
			if tail.Row != "" {
				places[tail.Row] = nil
			}
		}
	}
	return places
}

// holds is whether a row at at lies in g: after each row of g.From the read found in the same
// file, and at or before a row of g.UpTo it found there. A row of a file g.From names no row of
// lies after that file's end, as a file that was empty at the end or that the later run made does.
// Rows are told by their UUID, not by an offset, so a transcript the store restored, under another
// inode or in another project directory, is read the same. Where the read found no row a tail of
// g.From names, the transcript was cut or restored from a save older than that end, so whether a
// row came after it cannot be told, and no row lies in g. A file g.UpTo names no row of was made
// after the launch, and holds that launch's own rows.
func (g JournalGap) holds(at rowPlace, places map[string][]rowPlace) bool {
	for _, tail := range g.From {
		if tail.Row == "" {
			continue
		}
		found := places[tail.Row]
		if len(found) == 0 || slices.ContainsFunc(found, func(p rowPlace) bool { return p.file == at.file && p.offset >= at.offset }) {
			return false
		}
	}
	return slices.ContainsFunc(g.UpTo, func(tail JournalTail) bool {
		return tail.Row != "" && slices.ContainsFunc(places[tail.Row], func(p rowPlace) bool { return p.file == at.file && at.offset <= p.offset })
	})
}

// journalClaims is whether a record of the journal names uuid as a line's own, legacy or row UUID.
func (b *bridge) journalClaims(uuid string) bool {
	if b.journal == nil {
		return false
	}
	return slices.ContainsFunc(b.journal.Records(), func(r JournalRecord) bool {
		return r.UUID == uuid || r.LegacyUUID == uuid || r.RowUUID == uuid
	})
}

// superseded is why a line of uuid that names no legacy UUID of its own must never be written, and
// "" where nothing says so: an exact line has claimed uuid (claimLegacy), or the loaded snapshot
// records a row whose UUID matches uuid in all but its low 31 bits, another attempt's row of the
// same message after a restart (familyOf). Its one caller, answeredNatively, asks only once a
// snapshot is loaded and nothing holds uuid itself: a row or a line of uuid answers the line
// first. By then every exact line ahead of it in the queue has claimed its legacy UUID: one that
// came before the first snapshot loaded claimed it, or was refused, as the read that loaded it
// ended, before any line behind it was decided (reconciled). So a line of uuid that came after an
// exact line is superseded, and the exact line, which came first, is never left beside a write of
// uuid. An exact line that names no Dispatch message, refused at its bound before a read loaded
// the snapshot (expireQueue), is the one exception: it left the queue having claimed nothing, so
// a line of uuid queued behind it meanwhile is decided as though that exact line had never come.
// That exact line is still never left beside a write of uuid: it comes back, kept to be written,
// behind the queue the read that loads the snapshot decides (answerUnechoed), where a row of uuid
// that the snapshot records takes it (takeByLegacyRow), and a line of uuid that the bridge wrote or
// that waits ahead of it keeps it unwritten (legacyWrite). A person's Send refused at that bound
// claimed nothing either, and superseded is not asked about uuid after it: uuid stays refused with
// that Send for the bridge's life (unread), which holds uuid itself, so a line of uuid is taken
// where the snapshot records its own row and is otherwise refused as that Send was, never written.
func (b *bridge) superseded(uuid string) string {
	if _, claimed := b.claimed[uuid]; claimed {
		return "an attempt's line named " + uuid + " as its legacy UUID first"
	}
	if family, ok := familyOf(uuid); ok {
		if _, recorded := b.nativeFamilies[family]; recorded {
			return "the native transcript records a row of another attempt of the message of " + uuid
		}
	}
	return ""
}

// claimLegacy records d's legacy UUID as its family's for the bridge's life: a line of that UUID
// that names no legacy UUID of its own is superseded from then on, a later one at once
// (answeredNatively) and one that waits unsent in the queue (supersedeQueued). A line of it the
// bridge already wrote to Claude Code cannot be taken back, which it logs.
func (b *bridge) claimLegacy(d delivery) {
	if _, offered := b.offered[d.legacy]; offered {
		b.log.Printf("Envoy delivery %s claims legacy UUID %s, a line of which the bridge already wrote to Claude Code", d.id, d.legacy)
	}
	b.claimed[d.legacy] = struct{}{}
}

// supersedeQueued takes out of the queue, and answers superseded, each line that names no legacy
// UUID of its own and whose UUID an exact line has claimed. None of them was written, and the
// exact line's family writes the message. The rest keep their order. Each caller runs it once it
// has stopped ranging over the queue.
func (b *bridge) supersedeQueued() {
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		if _, claimed := b.claimed[d.uuid]; !claimed || d.legacy != "" {
			return false
		}
		b.supersede(d, "an attempt's line named "+d.uuid+" as its legacy UUID")
		return true
	})
}

// supersede answers d, a line another attempt of its message supersedes for why, which the bridge
// never writes, and so each line that waits on it (settleWaiting).
func (b *bridge) supersede(d delivery, why string) {
	b.log.Printf("Envoy delivery %s is superseded: %s", d.id, why)
	reason := why + "; this line was not written"
	b.refusedLine(d, false)
	d.refuse(codeSuperseded, reason)
	b.settleWaiting(d.uuid, func(w delivery) {
		b.refusedLine(w, false)
		w.refuse(codeSuperseded, reason)
	})
}

// uuidFamily is a native UUID with its low 31 bits cleared. claude-envoy gives each attempt of a
// person's message the UUID of the message's legacy line with its low 31 bits XORed with the
// attempt's number, every other bit kept, so every native UUID of one message, its legacy UUID's
// and each attempt's, has one family. Two messages share one only by chance: a UUIDv4 message id
// keeps 91 random bits outside the low 31, so a match is evidence of the same message, never proof.
type uuidFamily [16]byte

// familyOf is id's family, and false where id is not a UUID in its 36-character text form, with
// hex digits in either case: such an ID is matched by equality alone. uuid.Parse also reads a UUID
// in braces, after a urn:uuid: prefix and as 32 bare hex digits, none of which is 36 characters
// long, so the length is checked first.
func familyOf(id string) (uuidFamily, bool) {
	if len(id) != 36 {
		return uuidFamily{}, false
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return uuidFamily{}, false
	}
	family := uuidFamily(parsed)
	family[12] &= 0x80
	family[13], family[14], family[15] = 0, 0, 0
	return family, true
}

// indexFamily records the family of uuid, a UUID the loaded snapshot now holds, where it has one
// (familyOf), so a line of the same message is matched against the snapshot without reading it
// again.
func (b *bridge) indexFamily(uuid string) {
	family, ok := familyOf(uuid)
	if !ok {
		return
	}
	if b.nativeFamilies == nil {
		b.nativeFamilies = make(map[uuidFamily]struct{})
	}
	b.nativeFamilies[family] = struct{}{}
}

// nativeWrites reads only this session's native user UUIDs, from its transcript in each project
// directory, a link to a directory included, as Claude Code's own lookup reads them
// (packages/claude-envoy's readClaudeProject). A regular file, and a link to one, is no project.
// Neither the plugin's handled markers nor matching text prove that Claude wrote a turn. A failed
// read cannot prove an existing write.
//
// from is where the last read that succeeded ended in each transcript file, nil before the first
// one. Each file is read on from there (readNativeFile), so rows holds what the rows written since
// say, all of the file for one read from its start, and where in each file those rows lie
// (rows.found), and ended is where this read ended in each file it found; total is how many bytes
// it read, and skipped each span it passed over as not a transcript row. The read syncs nothing:
// the rows it found settle a take only once a sync covers them (transcriptRows).
func (cfg Config) nativeWrites(from map[string]nativeFile) (rows nativeRows, ended map[string]nativeFile, total int64, skipped []skippedText, err error) {
	return cfg.nativeWritesRestoring(from, nil, nil, nil, nil)
}

// nativeWritesRestoring is nativeWrites, and where restored is set it also adds to it each row it
// reads that a card or Send may match (restoredRowOf), in the order it reads them, with where it
// found it, but none of a file that comes before or at a row whose UUID marks names, except those
// whose UUID kept names (restoredMarks); and it adds to places, where set, where it finds each row
// whose UUID is one of its keys (gapPlaces).
func (cfg Config) nativeWritesRestoring(from map[string]nativeFile, restored *[]restoredRow, marks, kept map[string]struct{}, places map[string][]rowPlace) (rows nativeRows, ended map[string]nativeFile, total int64, skipped []skippedText, err error) {
	rows = nativeRows{written: make(map[string]struct{}), dropped: make(map[string]struct{}), restored: restored, marks: marks, kept: kept, places: places}
	ended = make(map[string]nativeFile)
	files := 0
	err = cfg.eachTranscriptFile(os.Open, func(path, project string, file *os.File) error {
		fileRows := nativeRows{written: rows.written, spans: make(map[string]rowSpan), dropped: rows.dropped, restored: rows.restored, marks: rows.marks, kept: rows.kept,
			places: rows.places, file: files}
		files++
		if restored != nil {
			fileRows.restoredFrom = len(*restored)
		}
		end, read, spans, err := readNativeFile(file, from[path], fileRows)
		if err != nil {
			return fmt.Errorf("read native user UUIDs: %w", err)
		}
		if len(fileRows.spans) > 0 {
			if f, ok := foundIn(path, project, end.info, end.end-read, fileRows.spans); ok {
				rows.found = append(rows.found, f)
			}
		}
		ended[path] = end
		total += read
		skipped = append(skipped, spans...)
		return nil
	})
	if err != nil {
		return nativeRows{}, nil, 0, nil, err
	}
	return rows, ended, total, skipped, nil
}

// eachTranscriptFile hands each this session's transcript file in each project directory, a link
// to a directory included, in the order of their names, as Claude Code's own lookup finds them
// (packages/claude-envoy's readClaudeProject), opened with open and closed after; a regular file,
// and a link to one, is no project, and a file open answers with neither a file nor an error is
// passed over. It ends at the first error, an open's or each's.
func (cfg Config) eachTranscriptFile(open func(string) (*os.File, error), each func(path, project string, file *os.File) error) error {
	if cfg.SessionID == "" || filepath.Base(cfg.SessionID) != cfg.SessionID {
		return errors.New("the native transcript needs this session's id")
	}
	config, err := claudeConfigDir(cfg.Env)
	if err != nil {
		return err
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		link := entry.Type()&os.ModeSymlink != 0
		if !entry.IsDir() && !link {
			continue
		}
		project := filepath.Join(projects, entry.Name())
		path := filepath.Join(project, cfg.SessionID+".jsonl")
		file, err := open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if link && errors.Is(err, syscall.ENOTDIR) {
			if info, statErr := os.Stat(project); statErr == nil && info.Mode().IsRegular() {
				continue
			}
		}
		if err != nil {
			return err
		}
		if file == nil {
			continue
		}
		err = each(path, project, file)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// transcriptTails is where each of this session's transcript files ends now, in the order of their
// paths (JournalTail): the files a read of the transcript reads (eachTranscriptFile), each read
// back from its end (fileTail). A file that is no regular file is passed over, unopened, and the
// open waits for no writer, so a pipe that takes a file's place meanwhile holds nothing up either:
// no gap bounds the rows such a file gives a read, so none of them is the first-start rule's.
func (cfg Config) transcriptTails() ([]JournalTail, error) {
	var tails []JournalTail
	open := func(path string) (*os.File, error) {
		if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
			return nil, err
		}
		return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	}
	err := cfg.eachTranscriptFile(open, func(path, _ string, file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || !ok {
			return nil
		}
		end, row, err := fileTail(file, info.Size())
		if err != nil {
			return fmt.Errorf("read the end of %s: %w", path, err)
		}
		tails = append(tails, JournalTail{Path: path, Dev: uint64(stat.Dev), Ino: stat.Ino, Size: end, Row: row})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tails, nil
}

// fileTail is where the rows of file, size bytes long, end, as a read of the whole file finds them
// (readNativeFile): the offset just past its last complete line, and the UUID of the last row up to
// there that has one (parseLine), "" where none does. It reads back from the end, in blocks that
// double, so it costs what the last lines take, not what the file does.
func fileTail(file io.ReaderAt, size int64) (int64, string, error) {
	var buf []byte // the file from off to size
	off := size
	back := func() error {
		n := min(off, max(int64(len(buf)), 64<<10))
		block := make([]byte, n, n+int64(len(buf)))
		if _, err := io.ReadFull(io.NewSectionReader(file, off-n, n), block); err != nil {
			return err
		}
		buf, off = append(block, buf...), off-n
		return nil
	}
	end := int64(-1)
	for end < 0 {
		switch i := bytes.LastIndexByte(buf, '\n'); {
		case i >= 0:
			end = off + int64(i) + 1
		case off == 0:
			return 0, "", nil
		default:
			if err := back(); err != nil {
				return 0, "", err
			}
		}
	}
	stop := end // just past the line looked at, its newline included
	for {
		i := bytes.LastIndexByte(buf[:stop-1-off], '\n')
		if i < 0 && off > 0 {
			if err := back(); err != nil {
				return 0, "", err
			}
			continue
		}
		if row, _ := parseLine(buf[i+1 : stop-off]); row.UUID != "" {
			return end, row.UUID, nil
		}
		if i < 0 {
			return end, "", nil
		}
		stop = off + int64(i) + 1
	}
}

// readNativeFile reads the rows of file into rows, from where last ended where file is the file
// last read and is no shorter than that, and from its start otherwise: a file replaced, or cut,
// holds rows the last read never saw before that offset. It answers where this read ended, the
// last row read up to there among it, how many bytes it read and each span it skipped, by its
// offset in the file. A file that cannot seek, such as a pipe, is read from the start, where it
// always begins.
func readNativeFile(file *os.File, last nativeFile, rows nativeRows) (nativeFile, int64, []skippedText, error) {
	info, err := file.Stat()
	if err != nil {
		return nativeFile{}, 0, nil, err
	}
	var start int64
	if last.info != nil && os.SameFile(last.info, info) && info.Mode().IsRegular() && info.Size() >= last.end {
		start = last.end
	}
	if start > 0 {
		if _, err := file.Seek(start, io.SeekStart); err != nil {
			return nativeFile{}, 0, nil, err
		}
	}
	var lastRow string
	rows.last = &lastRow
	read, skipped, err := readNativeWrites(file, rows)
	for i := range skipped {
		skipped[i].path, skipped[i].offset = file.Name(), start+skipped[i].offset
	}
	if lastRow == "" && start > 0 {
		lastRow = last.last
	}
	return nativeFile{info: info, end: start + read, last: lastRow}, read, skipped, err
}

// nativeRows is what reads of the native transcript found: the user UUIDs Claude Code wrote a row
// or a fold of (written), and those a UserPromptSubmit hook dropped from its queue (dropped). A
// read that keeps spans keeps where in its source each written UUID's row first lies, and found
// is those rows by file. A read that keeps restored adds each row a card or Send may match, from
// restoredFrom on for the file it reads, and drops those of that file but the ones kept names where
// it reads a row whose UUID marks names. One that keeps places adds where it finds each row whose
// UUID is one of its keys, file being the file's place in the read. One that keeps last sets it to
// the UUID of the last row it read.
type nativeRows struct {
	written      map[string]struct{}
	spans        map[string]rowSpan
	dropped      map[string]struct{}
	found        []transcriptFile
	restored     *[]restoredRow
	restoredFrom int
	marks, kept  map[string]struct{}
	places       map[string][]rowPlace
	file         int
	last         *string
}

// restoredRow is a user row of the restored transcript that the first-start rule may match a card
// or Send to (bridge.restored), or the queued_command attachment Claude Code writes for an input
// that came mid-turn: its UUID, the UUID of the input an attachment names, the words it carries as
// the line rule reads them (comparableWords), when Claude Code wrote it, where the read found it,
// the UUID of the card or Send it took, "" until one does, and whether the cards and Sends of its
// words outnumbered the rows of them, so none takes it (decideRestored).
type restoredRow struct {
	uuid, source, words string
	at                  time.Time
	place               rowPlace
	took                string
	outnumbered         bool
}

// free is whether a card or Send may still take the row: none took it, and its words were not
// outnumbered.
func (r restoredRow) free() bool { return r.took == "" && !r.outnumbered }

// restoredRowOf is the row data holds, where it carries words a card or Send may match and a
// time: a user row's text blocks, a picture crossing as an image block of its own that carries no
// text, and a queued_command attachment's rendered text, which wraps the person's words in Claude
// Code's mid-turn reminder (midTurnMessage).
func restoredRowOf(data []byte) (restoredRow, bool) {
	var row struct {
		Type      string    `json:"type"`
		UUID      string    `json:"uuid"`
		Timestamp time.Time `json:"timestamp"`
		Message   struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		Attachment struct {
			Type       string `json:"type"`
			SourceUUID string `json:"source_uuid"`
		} `json:"attachment"`
		Rendered []struct {
			Content json.RawMessage `json:"content"`
		} `json:"rendered"`
	}
	if json.Unmarshal(data, &row) != nil || row.UUID == "" || row.Timestamp.IsZero() {
		return restoredRow{}, false
	}
	r := restoredRow{uuid: row.UUID, at: row.Timestamp}
	switch {
	case row.Type == "user":
		r.words = comparableWords(contentText(row.Message.Content))
	case row.Type == "attachment" && row.Attachment.Type == "queued_command" && len(row.Rendered) > 0:
		text, ok := midTurnMessage(contentText(row.Rendered[0].Content))
		if !ok {
			return restoredRow{}, false
		}
		r.source, r.words = row.Attachment.SourceUUID, comparableWords(text)
	}
	return r, r.words != ""
}

// contentText is the text of a row's content: the content where it is a string, and its text
// blocks joined by line breaks where it is blocks, as claude-envoy reads a row (rowText).
func contentText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var pieces []string
	for _, block := range blocks {
		if block.Type == "text" {
			pieces = append(pieces, block.Text)
		}
	}
	return strings.Join(pieces, "\n")
}

// The reminder Claude Code wraps an input that came mid-turn in, as claude-envoy reads it
// (claudeMidTurnMessage in src/claude-rows.ts), held to that reading by
// packages/contracts/fixtures/claude-mid-turn-message.json, which a test on each side reads.
const (
	midTurnOpen         = "<system-reminder>"
	midTurnClose        = "</system-reminder>"
	midTurnAnnouncement = "The user sent a new message while you were working:"
	midTurnNote         = "This is how Claude Code surfaces messages the user sends mid-turn"
)

// midTurnMessage is the person's words text wraps in Claude Code's mid-turn reminder, and false
// where text is not that wrapper: everything between the announcement and the note, which is
// looked for from the end, so a person who quotes its first words keeps their own.
func midTurnMessage(text string) (string, bool) {
	body := strings.TrimFunc(text, jsSpace)
	if !strings.HasPrefix(body, midTurnOpen) || !strings.HasSuffix(body, midTurnClose) || len(body) < len(midTurnOpen)+len(midTurnClose) {
		return "", false
	}
	inner := strings.TrimLeftFunc(body[len(midTurnOpen):len(body)-len(midTurnClose)], jsSpace)
	if !strings.HasPrefix(inner, midTurnAnnouncement) {
		return "", false
	}
	note := strings.LastIndex(inner, midTurnNote)
	if note < len(midTurnAnnouncement) {
		return "", false
	}
	return strings.TrimFunc(inner[len(midTurnAnnouncement):note], jsSpace), true
}

// jsSpace is a rune JavaScript's trim takes off, its WhiteSpace and its LineTerminator, by which
// the TypeScript readers that midTurnMessage and comparableWords copy trim. Go's unicode.IsSpace
// is a different set: it holds U+0085, which trim keeps, and leaves U+FEFF, which trim takes.
func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', '\u2028', '\u2029', '\ufeff':
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

// jsBlank is JavaScript's `\s` inside a character class: RE2's own `\s` is the five ASCII blanks
// alone, so the vertical tab and the Unicode separators stand beside it. jsInLine is JavaScript's
// `.`, which refuses every line terminator where RE2's refuses a line feed alone.
const (
	jsBlank           = `\s\v\p{Zs}\x{2028}\x{2029}\x{feff}`
	jsInLine          = `[^\n\r\x{2028}\x{2029}]`
	pictureAddressRun = `[^` + jsBlank + `()]`
)

// pictureSyntax is a picture's markdown as packages/contracts writes it (pictureSyntax in
// src/dispatch-text-rules.ts), in RE2, whose repeat counts stop at 1000: the address's 1 to 2048
// characters are three runs. RE2 counts a repeat in code points where JavaScript counts UTF-16
// code units, which differ only past a length no writer reaches.
// packages/contracts/fixtures/comparable-lines.json holds it and comparableWords to that rule,
// read by a test on each side.
var pictureSyntax = regexp.MustCompile(`!\[(?:\\` + jsInLine + `|[^\\\]\n]){0,512}\]\(dispatch://` +
	pictureAddressRun + `{1,1000}` + pictureAddressRun + `{0,1000}` + pictureAddressRun + `{0,48}@v[1-9][0-9]{0,18}` +
	`(?:[` + jsBlank + `]{1,4}"(?:\\` + jsInLine + `|[^\\"]){0,256}")?\)`)

// comparableWords is text as the line rule a person's message is compared by reads it
// (comparableLines in packages/contracts/src/dispatch-text-rules.ts): its pictures' markdown taken
// out, a picture reaching Claude Code as a block of its own, and what is left trimmed line by line,
// with the empty lines dropped, joined back by line breaks.
func comparableWords(text string) string {
	var lines []string
	for line := range strings.SplitSeq(pictureSyntax.ReplaceAllString(text, ""), "\n") {
		if line = strings.TrimFunc(line, jsSpace); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// foundIn is the rows of spans, found in the transcript file path of info in directory dir, each
// span counted from base, by the file's inode, and false where info names no inode.
func foundIn(path, dir string, info os.FileInfo, base int64, spans map[string]rowSpan) (transcriptFile, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return transcriptFile{}, false
	}
	f := transcriptFile{path: path, dir: dir, inode: transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}, rows: make(map[string]rowSpan, len(spans))}
	for uuid, span := range spans {
		f.rows[uuid] = rowSpan{start: base + span.start, end: base + span.end}
	}
	return f, true
}

// readNativeWrites reads what source's complete rows say into rows, and answers how many bytes
// those rows take, the offset, from where source started, just past the last of them, and each
// span of a complete line that is not a transcript row (parseLine), by its offset and length.
// That span proves no write, and its bytes count as read, so it stops neither this read nor the
// next.
func readNativeWrites(source io.Reader, rows nativeRows) (int64, []skippedText, error) {
	reader := bufio.NewReader(source)
	var read int64
	var skipped []skippedText
	inputs := make(map[string]struct{})
	for {
		line, err := reader.ReadBytes('\n')
		// Claude may still be appending the last row. Only newline-terminated rows are evidence.
		if errors.Is(err, io.EOF) {
			return read, skipped, nil
		}
		if err != nil {
			return read, skipped, err
		}
		row, start := parseLine(line)
		if start > 0 {
			skipped = append(skipped, skippedText{offset: read, bytes: start, rowAfter: start < len(line)})
		}
		clear(inputs)
		row.addUserInputs(inputs)
		if rows.restored != nil && (row.Type == "user" && row.Message.Role == "user" || row.Type == "attachment" && row.Attachment.Type == "queued_command") {
			if r, ok := restoredRowOf(line[start:]); ok {
				r.place = rowPlace{file: rows.file, offset: read}
				*rows.restored = append(*rows.restored, r)
			}
		}
		if _, marked := rows.marks[row.UUID]; marked && rows.restored != nil {
			file := slices.DeleteFunc((*rows.restored)[rows.restoredFrom:], func(r restoredRow) bool {
				_, keep := rows.kept[r.uuid]
				return !keep
			})
			*rows.restored = (*rows.restored)[:rows.restoredFrom+len(file)]
		}
		if row.UUID != "" && rows.last != nil {
			*rows.last = row.UUID
		}
		if places, bound := rows.places[row.UUID]; bound && row.UUID != "" {
			rows.places[row.UUID] = append(places, rowPlace{file: rows.file, offset: read})
		}
		// A fold attachment names the input it folded by source_uuid; its delivery_id is an id of
		// Claude Code's own that no input carries.
		if row.Type == "attachment" && row.Attachment.Type == "queued_command" && row.Attachment.SourceUUID != "" {
			inputs[row.Attachment.SourceUUID] = struct{}{}
		}
		for uuid := range inputs {
			rows.written[uuid] = struct{}{}
			if _, seen := rows.spans[uuid]; rows.spans != nil && !seen {
				rows.spans[uuid] = rowSpan{start: read, end: read + int64(len(line))}
			}
		}
		// A hook's drop names the input by commandUuid (cg/fold-withheld-310, transcript line
		// 46). Every other removal's reason, absorbed_mid_turn among them, says nothing of a
		// refusal: an absorbed input was taken into the running turn.
		if row.Type == "queue-operation" && row.Operation == "remove" && row.RemovalCode == "dropped_by_hook" && row.CommandUUID != "" {
			rows.dropped[row.CommandUUID] = struct{}{}
		}
		read += int64(len(line))
	}
}

// transcriptRow is what a read takes from a row of the native transcript.
type transcriptRow struct {
	Type    string `json:"type"`
	UUID    string `json:"uuid"`
	Message struct {
		Role string `json:"role"`
	} `json:"message"`
	Attachment struct {
		Type       string `json:"type"`
		SourceUUID string `json:"source_uuid"`
	} `json:"attachment"`
	Operation string `json:"operation"`
	// RemovalCode is a remove operation's reason: Claude Code's code for why the input left its
	// queue, such as dropped_by_hook or absorbed_mid_turn.
	RemovalCode string `json:"reason"`
	CommandUUID string `json:"commandUuid"`
	// MergedSendUUIDs lists the earlier frames a fold's user row holds: the row's own uuid is
	// its last frame's (Claude Code 2.1.310 and 2.1.311, the promptId probe's fold rows).
	MergedSendUUIDs []string `json:"mergedSendUuids"`
}

// addUserInputs records the UUIDs of the inputs a user row holds as written: its own, and each
// one a fold merged into it.
func (row transcriptRow) addUserInputs(written map[string]struct{}) {
	if row.Type != "user" || row.Message.Role != "user" || row.UUID == "" {
		return
	}
	written[row.UUID] = struct{}{}
	for _, merged := range row.MergedSendUUIDs {
		if merged != "" {
			written[merged] = struct{}{}
		}
	}
}

// parseLine parses line, one complete line of the transcript, as a row, and answers the row and
// where in line it starts: the offset of the row's '{', 0 for a line that begins with its row. A
// process killed while it appended a row leaves a fragment with no newline, and the next row
// appended to the file follows it on the same line, so a line's row is the object that ends it:
// the suffix from the '{' that matches its last '}' (rowStart), parsed once. A line with no such
// suffix, or whose suffix is not a transcript row, answers no row, starting at its end.
func parseLine(line []byte) (transcriptRow, int) {
	start, ok := rowStart(line)
	var row transcriptRow
	if !ok || json.Unmarshal(line[start:], &row) != nil {
		return transcriptRow{}, len(line)
	}
	return row, start
}

// rowStart finds the '{' that matches line's last byte, once trailing whitespace is trimmed,
// where that byte is '}'. It scans back, counting braces outside strings only: a '"' starts or
// ends a string unless an odd number of backslashes comes just before it. The line's last byte is
// outside any string, and '{', '}', '"' and '\' never occur inside a multi-byte UTF-8 sequence,
// so the scan is exact inside a whole row, whatever fragment comes before it.
func rowStart(line []byte) (int, bool) {
	end := len(bytes.TrimRight(line, " \t\r\n"))
	if end == 0 || line[end-1] != '}' {
		return 0, false
	}
	depth, inString := 0, false
	for i := end - 1; i >= 0; i-- {
		switch line[i] {
		case '"':
			backslashes := 0
			for j := i - 1; j >= 0 && line[j] == '\\'; j-- {
				backslashes++
			}
			if backslashes%2 == 0 {
				inString = !inString
			}
		case '}':
			if !inString {
				depth++
			}
		case '{':
			if !inString {
				depth--
				if depth == 0 {
					return i, true
				}
			}
		}
	}
	return 0, false
}

// skippedText is a span of a transcript file that is not a transcript row, which a read counted
// as read and passed over (readNativeWrites): the file, the offset in it where the span starts,
// its length, and whether a row read after it ends its line.
type skippedText struct {
	path     string
	offset   int64
	bytes    int
	rowAfter bool
}
