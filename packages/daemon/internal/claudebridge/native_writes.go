package claudebridge

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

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
// was, counted from 1 (bridge.reads), the user UUIDs of the rows it read, those of them a sync
// made durable, and those a hook dropped, where it ended in each transcript file, how many bytes
// it read, each span it skipped as no transcript row, and how long it took, or why it could not
// be read.
type nativeSnapshot struct {
	read    uint64
	written map[string]struct{}
	durable map[string]struct{}
	dropped map[string]struct{}
	files   map[string]nativeFile
	bytes   int64
	skipped []skippedText
	took    time.Duration
	err     error
}

// nativeFile is where a read of one transcript file ended: the file it read, and the offset just
// past the last complete line it read. The next read of the same path starts there, while the
// file is the same one and no shorter; a file replaced or cut is read from its start
// (readNativeFile).
type nativeFile struct {
	info os.FileInfo
	end  int64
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
	cfg, files, number, syncs := b.cfg, b.nativeFiles, b.reads, &b.rows.syncs
	go func() {
		start := time.Now()
		rows, ended, total, skipped, err := cfg.nativeWrites(files, syncs)
		read <- nativeSnapshot{read: number, written: rows.written, durable: rows.durable, dropped: rows.dropped, files: ended, bytes: total, skipped: skipped, took: time.Since(start), err: err}
	}()
}

// reconciled takes the snapshot of the read readNative started. A read that succeeded adds its
// user UUIDs to the loaded snapshot, or becomes it where none is loaded, and is where the next
// read starts; each UUID refused because no read decided it stays refused until a read that
// started after its step's end succeeds, so this one frees only those it is such a read for
// (unread). One that failed proves nothing and leaves all of them as they were. The deliveries
// whose steps ended unechoed before the read started are answered next (answerUnechoed). Then
// each queued delivery with a native UUID is answered as deliver answers one once a snapshot is
// loaded, in the order they came, or else keeps its place in the queue; once that pass has ended,
// each unsent queued line whose UUID an exact line claimed is superseded (supersedeQueued). Those
// queued before the first snapshot loaded wait for a read that succeeds, each within the bound its
// arrival started (expireQueue). A read that fails refuses among them only a delivery of a UUID
// already refused at such a bound, the same way and unwritten (unread, refuseUnread), and decides
// none of the rest, since an earlier process may have written any of them.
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
		if b.native == nil {
			b.native = snapshot.written
		} else {
			maps.Copy(b.native, snapshot.written)
		}
		for uuid := range snapshot.written {
			b.indexFamily(uuid)
		}
		b.nativeFiles = snapshot.files
		b.rows.add(snapshot.durable)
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
	b.supersedeQueued()
	settling := b.settling
	b.settling = nil
	for _, p := range settling {
		if p.readFrom > snapshot.read {
			b.settling = append(b.settling, p)
			continue
		}
		select {
		case <-p.bound:
			b.abandonStop(p, "not_taken", nil)
			continue
		default:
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

// answerUnechoed answers the deliveries in unechoed that the read just ended covers, those that
// were there when it started and each redelivery that joined one of them: as taken where the
// loaded snapshot records its UUID, since Claude Code wrote it, once its take record is durable
// (answerTaken), and, where this read succeeded, errNotTaken where it does not, which has Envoy
// deliver it again once. A read that failed, or one an error cut short (failed), proves nothing by
// itself and adds nothing to the snapshot, but the snapshot still holds what the reads before it
// and the echoes proved, so a delivery it records is taken whatever this read found; every other
// delivery it covers keeps its place and waits for a read that succeeds, no longer than its bound
// (delivery.readBound, expireUnechoed). A delivery kept past its bound to be written
// (delivery.rewrite) is owed no answer: where its row is there, Claude Code took it and it is
// never written again, and where this read succeeded without it, the bridge writes it, once,
// behind the queued deliveries. A delivery kept past its bound while waiting for the first
// snapshot (expireQueue) is covered by the read under way too: this bridge never wrote it, so that
// read cannot have passed a row this bridge wrote later. Each delivery whose step ended once the
// read was under way waits for the next read.
func (b *bridge) answerUnechoed(failed error) {
	left := b.unechoed[:0]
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
		default:
			b.log.Printf("Envoy delivery %s is not in the native transcript: %v", d.id, errNotTaken)
			b.refusedLine(d, false)
			d.respond(errNotTaken)
			b.settleWaiting(d.uuid, func(w delivery) {
				b.refusedLine(w, false)
				w.respond(errNotTaken)
			})
			delete(b.handed, d.uuid)
			continue
		}
		left = append(left, d)
	}
	clear(b.unechoed[len(left):])
	b.unechoed = left
	b.covered = 0
	b.oldestBoundKnown = false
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
				b.decideNotTaken(uuid, "a UserPromptSubmit hook dropped it from Claude Code's queue")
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
// waits ahead of it in earlier or for its echo in taking. A delivery of a UUID in unechoed joins
// that wait instead, right behind the last delivery of its UUID there and with its bound, so the
// read that answers that one answers d too and d is never written to Claude Code a second time.
// So does one of a UUID a stop's ended step left unechoed (turnStop.taking) while that stop waits
// in settling: d joins the stop's taking, and what the read and the stop decide for that delivery
// they decide for d. A delivery of a UUID refused because no read decided it is refused the same
// way, and never written, until a read that covers the refused delivery succeeds, or for the
// bridge's life where a person's Send waited past its bound before the first snapshot (unread,
// refuseUnread). It starts a read where none is under way, so a later delivery of the UUID can find
// it decided. It reports whether it answered d or made it wait so.
//
// An exact line, one that names a legacy UUID (delivery.legacy), claims that UUID for its family
// (claimLegacy) before any of those answers or waits, since its own UUID's row or line is the
// message's write. Where nothing above holds its own UUID, a line of its legacy UUID that the
// snapshot records, that the bridge wrote to Claude Code, or that waits in earlier may be or become
// the message's write (legacyWrite): d is answered legacy_unknown and claims nothing. Otherwise it
// claims the UUID and waits in the queue. Another attempt's row of the same message is no such
// line: each attempt's exact line is its own. A line that names no legacy UUID, and that nothing
// above holds, is superseded where an exact line has claimed its UUID or where the snapshot
// records a row of the same message (familyOf, superseded). Each answer is by the line's own UUID:
// neither family's write answers the other's line taken, and a match of a message's UUIDs proves
// no write.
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
	awaiting := slices.ContainsFunc(b.taking, same) || b.recordingUUID == d.uuid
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
	switch {
	case d.legacy != "" && held:
		b.claimLegacy(d)
	case d.legacy != "":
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
// line names m for, and "" where nothing says so: the loaded snapshot records m, the bridge wrote
// a line of m to Claude Code (offered), however that line was answered, or a line of m waits in
// earlier to be written. A queued line of m that an exact line has already claimed m from is no
// such line: it is superseded unsent (supersedeQueued).
func (b *bridge) legacyWrite(m string, earlier []delivery) string {
	_, recorded := b.native[m]
	_, offered := b.offered[m]
	_, claimed := b.claimed[m]
	switch {
	case recorded:
		return "the native transcript records legacy UUID " + m
	case offered:
		return "the bridge wrote a line of legacy UUID " + m + " to Claude Code"
	case !claimed && slices.ContainsFunc(earlier, func(other delivery) bool { return other.uuid == m }):
		return "a line of legacy UUID " + m + " waits to be written"
	}
	return ""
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
// behind the queue the read that loads the snapshot decides (answerUnechoed), where a line of uuid
// that the snapshot records, that the bridge wrote or that waits ahead of it keeps it unwritten
// (legacyWrite). A person's Send refused at that bound claimed nothing either, and superseded is
// not asked about uuid after it: uuid stays refused with that Send for the bridge's life (unread),
// which holds uuid itself, so a line of uuid is taken where the snapshot records its own row and
// is otherwise refused as that Send was, never written.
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
// say, all of the file for one read from its start, and ended is where this read ended in each
// file it found; total is how many bytes it read, and skipped each span it passed over as not a
// transcript row. Each file it found new rows in is synced through syncs, where given, and the
// rows of a file that sync made durable are rows.durable too; a file whose sync is to be tried
// again ends where its last read ended, so the next read finds its rows again.
func (cfg Config) nativeWrites(from map[string]nativeFile, syncs *transcriptSyncs) (rows nativeRows, ended map[string]nativeFile, total int64, skipped []skippedText, err error) {
	rows = nativeRows{written: make(map[string]struct{}), durable: make(map[string]struct{}), dropped: make(map[string]struct{})}
	ended = make(map[string]nativeFile)
	if cfg.SessionID == "" || filepath.Base(cfg.SessionID) != cfg.SessionID {
		return nativeRows{}, nil, 0, nil, errors.New("the native transcript needs this session's id")
	}
	config := envValue(cfg.Env, "CLAUDE_CONFIG_DIR")
	if config == "" {
		home := envValue(cfg.Env, "HOME")
		if home == "" {
			home, err = os.UserHomeDir()
			if err != nil {
				return nativeRows{}, nil, 0, nil, err
			}
		}
		config = filepath.Join(home, ".claude")
	}
	projects := filepath.Join(config, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return rows, ended, 0, nil, nil
	}
	if err != nil {
		return nativeRows{}, nil, 0, nil, err
	}
	for _, entry := range entries {
		link := entry.Type()&os.ModeSymlink != 0
		if !entry.IsDir() && !link {
			continue
		}
		project := filepath.Join(projects, entry.Name())
		path := filepath.Join(project, cfg.SessionID+".jsonl")
		file, err := os.Open(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if link && errors.Is(err, syscall.ENOTDIR) {
			if info, statErr := os.Stat(project); statErr == nil && info.Mode().IsRegular() {
				continue
			}
		}
		if err != nil {
			return nativeRows{}, nil, 0, nil, err
		}
		fileRows := nativeRows{written: make(map[string]struct{}), dropped: rows.dropped}
		end, read, spans, err := readNativeFile(file, from[path], fileRows)
		if syncs != nil && err == nil && read > 0 {
			switch syncs.sync(file, end.info, project, cfg.syncTranscript) {
			case transcriptSynced:
				maps.Copy(rows.durable, fileRows.written)
			case transcriptUnsynced:
				end = from[path]
			}
		}
		maps.Copy(rows.written, fileRows.written)
		closeErr := file.Close()
		if err != nil {
			return nativeRows{}, nil, 0, nil, fmt.Errorf("read native user UUIDs: %w", err)
		}
		if closeErr != nil {
			return nativeRows{}, nil, 0, nil, closeErr
		}
		ended[path] = end
		total += read
		skipped = append(skipped, spans...)
	}
	return rows, ended, total, skipped, nil
}

// readNativeFile reads the rows of file into rows, from where last ended where file is the file
// last read and is no shorter than that, and from its start otherwise: a file replaced, or cut,
// holds rows the last read never saw before that offset. It answers where this read ended, how
// many bytes it read and each span it skipped, by its offset in the file. A file that cannot
// seek, such as a pipe, is read from the start, where it always begins.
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
	read, skipped, err := readNativeWrites(file, rows)
	for i := range skipped {
		skipped[i].path, skipped[i].offset = file.Name(), start+skipped[i].offset
	}
	return nativeFile{info: info, end: start + read}, read, skipped, err
}

// nativeRows is what reads of the native transcript found: the user UUIDs Claude Code wrote a row
// or a fold of (written), those of them in a file a sync made durable (durable), and those a
// UserPromptSubmit hook dropped from its queue (dropped).
type nativeRows struct {
	written map[string]struct{}
	durable map[string]struct{}
	dropped map[string]struct{}
}

// transcriptSyncs makes the rows reads of the native transcript find durable before a rewrite of
// the journal counts a take settled for good by them (transcriptRows): Claude Code, which writes
// the transcript, never syncs it, so a machine crash on a disk that survives could drop a row a
// read found after the rewrite had dropped the take. It fsyncs each file a read found new rows in,
// through the descriptor that read them, and the file's directory the first time it sees the
// file's inode, since a new file's entry is not durable with its data. A failed fsync, of the file
// or of its directory, leaves the rows of that inode settling nothing for good, and the inode is
// never synced again: a retried fsync can succeed though the pages it should have written were
// dropped. A step before any fsync that fails, opening the directory, is tried again on the next
// read. log, where set, takes each failed fsync.
type transcriptSyncs struct {
	mu        sync.Mutex
	log       *log.Logger
	directory map[transcriptInode]bool
	failed    map[transcriptInode]bool
}

type transcriptInode struct{ dev, ino uint64 }

type transcriptSync int

const (
	transcriptSynced transcriptSync = iota
	transcriptUnsynced
	transcriptSyncFailed
)

// sync fsyncs file, of info, whose new rows a read has just found, through fsync where set and
// File.Sync otherwise, and dir, its directory, the first time it sees file's inode.
func (s *transcriptSyncs) sync(file *os.File, info os.FileInfo, dir string, fsync func(*os.File) error) transcriptSync {
	if fsync == nil {
		fsync = (*os.File).Sync
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return transcriptSyncFailed
	}
	inode := transcriptInode{dev: uint64(stat.Dev), ino: stat.Ino}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed[inode] {
		return transcriptSyncFailed
	}
	if err := fsync(file); err != nil {
		s.fail(inode, file.Name(), err)
		return transcriptSyncFailed
	}
	if s.directory[inode] {
		return transcriptSynced
	}
	directory, err := os.Open(dir)
	if err != nil {
		return transcriptUnsynced
	}
	err = fsync(directory)
	_ = directory.Close()
	if err != nil {
		s.fail(inode, dir, err)
		return transcriptSyncFailed
	}
	if s.directory == nil {
		s.directory = make(map[transcriptInode]bool)
	}
	s.directory[inode] = true
	return transcriptSynced
}

func (s *transcriptSyncs) fail(inode transcriptInode, path string, err error) {
	if s.failed == nil {
		s.failed = make(map[transcriptInode]bool)
	}
	s.failed[inode] = true
	if s.log != nil {
		s.log.Printf("the native transcript could not be synced at %s: %v; no rewrite of the journal settles a take by a row of that file, which is never synced again", path, err)
	}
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
		row.addUserInputs(rows.written)
		// A fold attachment names the input it folded by source_uuid; its delivery_id is an id of
		// Claude Code's own that no input carries.
		if row.Type == "attachment" && row.Attachment.Type == "queued_command" && row.Attachment.SourceUUID != "" {
			rows.written[row.Attachment.SourceUUID] = struct{}{}
		}
		// A hook's drop names the input by commandUuid (cg/fold-withheld-310, transcript line
		// 46). Every other removal's reason, absorbed_mid_turn among them, says nothing of a
		// refusal: an absorbed input was taken into the running turn.
		if row.Type == "queue-operation" && row.Operation == "remove" && row.Reason == "dropped_by_hook" && row.CommandUUID != "" {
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
	Operation   string `json:"operation"`
	Reason      string `json:"reason"`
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
