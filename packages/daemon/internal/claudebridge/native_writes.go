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

const rereadDelay = time.Second

const unreadBound = 30 * time.Second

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
}

type nativeFile struct {
	info os.FileInfo
	end  int64
	last string
}

func (b *bridge) readNative() {
	read := make(chan nativeSnapshot, 1)
	b.reading = read
	b.reads++
	b.covered = len(b.unechoed)
	b.readWanted = false
	cfg, files, number := b.cfg, b.nativeFiles, b.reads
	restoring := !b.restoredLoaded && b.journal != nil
	var marks, kept map[string]struct{}
	if restoring {
		files = nil
		marks, kept = b.restoredMarks()
	}
	go func() {
		start := time.Now()
		var restored []restoredRow
		collect := (*[]restoredRow)(nil)
		if restoring {
			collect = &restored
		}
		rows, ended, total, skipped, err := cfg.nativeWritesRestoring(files, collect, marks, kept)
		read <- nativeSnapshot{read: number, written: rows.written, found: rows.found, dropped: rows.dropped, files: ended, bytes: total, skipped: skipped, took: time.Since(start), err: err,
			restoring: restoring, restored: restored}
	}()
}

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
			b.indexRestored()
		}
		b.rows.found(snapshot.found)
		b.missedRows(snapshot.read)
		b.readFailure = nil
		b.decideLate()
		maps.DeleteFunc(b.unread, func(_ string, from uint64) bool { return from <= snapshot.read })
		b.transcriptEvidence(snapshot.written, snapshot.dropped)
		b.takeSought()
	} else {
		b.log.Printf("the read of the native transcript failed after %v: %v", snapshot.took, snapshot.err)
		b.readFailure = snapshot.err
	}
	b.answerUnechoed(snapshot.err)
	switch {
	case snapshot.err != nil || !b.restoredLoaded:
	case len(b.owedAttempts()) == 0:
		b.releaseWithOwed()
	case snapshot.restoring && len(b.withOwed) > 0 && b.recoveryReading == nil:
		b.log.Printf("the read of the native transcript that loaded the restored transcript starts the read that decides the attempts the restart's failed read left owed, and what waits with them")
		b.startRecoveryRead()
	}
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
			p.readFrom = 0
			b.settling = append(b.settling, p)
			continue
		}
		b.settleStop(p)
	}
	unreached := slices.ContainsFunc(b.settling, func(p *turnStop) bool { return p.readFrom > snapshot.read })
	switch {
	case b.reading != nil:
	case b.awaitsRead() && (snapshot.err == nil || unreached):
		b.readNative()
	case b.awaitsRead() && b.retryRead == nil:
		b.log.Printf("the native transcript is read again in %v", rereadDelay)
		b.retryRead = b.cfg.clock().After(rereadDelay)
	case b.seeking() && b.retryRead == nil:
		b.retryRead = b.cfg.clock().After(rereadDelay)
	}
	b.startQueued()
}

func (b *bridge) asLines(rows map[string]struct{}) {
	for row := range rows {
		if uuid, ok := b.rowAttempts[row]; ok {
			rows[uuid] = struct{}{}
		}
	}
}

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
	for _, d := range dropped {
		b.decideNotTaken(d.uuid, b.lastingDrop(d), "the read of the native transcript after its step found no row of it, and Claude Code dropped it unrun")
	}
	for _, uuid := range unfound {
		b.undecide(uuid, "the read of the native transcript after its step found no row of it, which decides nothing while Claude Code runs")
	}
}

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

func (b *bridge) readAgain() {
	b.retryRead = nil
	switch {
	case b.reading == nil && (b.awaitsRead() || b.seeking()):
		b.readNative()
	case b.reading != nil && b.seeking():
		b.readWanted = true
	}
}

func (b *bridge) awaitsRead() bool {
	return len(b.unechoed) > 0 || slices.ContainsFunc(b.settling, b.awaitsTranscript) || b.readWanted ||
		b.native == nil && slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid != "" }) ||
		len(b.withOwed) > 0 && !b.restoredLoaded || b.native != nil && b.journal != nil && !b.restoredLoaded
}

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

func (b *bridge) queueBound() <-chan time.Time {
	if b.claudeExited || b.restoredLoaded {
		return nil
	}
	if slices.ContainsFunc(b.queue, func(d delivery) bool { return d.uuid != "" }) {
		if pass := b.restartPass(); pass != nil {
			if b.pendingStop != nil || len(b.settling) > 0 {
				return nil
			}
			return pass
		}
	}
	if b.native != nil {
		return nil
	}
	for _, d := range b.queue {
		if d.readBound != nil {
			return d.readBound
		}
	}
	return nil
}

func (b *bridge) expireQueue() {
	bound := b.queueBound()
	if bound == nil {
		return
	}
	if b.passRestart(bound) {
		b.startQueued()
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
		b.unread[d.uuid] = b.reads
		b.unechoed = slices.Insert(b.unechoed, b.covered, d)
		b.covered++
		b.oldestBoundKnown = false
		return true
	})
	b.startQueued()
}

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
	if reason, refused := b.matched[d.uuid]; refused && !held {
		b.refuseMatched(d, reason)
		b.settleWaiting(d.uuid, func(w delivery) { b.refuseMatched(w, reason) })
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
		if b.refusedByWords(d) {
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
	a := JournalAttempt{ID: d.id, UUID: d.uuid}
	switch {
	case b.attempts[a] != nil && b.attempts[a].taken && b.journal.settledAcked(a):
		b.answerSynced(d)
		b.settleWaiting(d.uuid, b.answerSynced)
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

func (b *bridge) joinHeld(d delivery, earlier []delivery) {
	if i := slices.IndexFunc(earlier, func(q delivery) bool { return q.uuid == d.uuid }); i >= 0 && earlier[i].held && earlier[i].answer == nil {
		b.log.Printf("Envoy delivery %s is a resubmission of a frame held unwritten", d.id)
		d.refuse(codeFrameUnrecorded, "the bridge still holds this frame unwritten, and hands it over once it can record it")
		return
	}
	b.log.Printf("Envoy delivery %s is a resubmission of a frame Claude Code has not decided: it is answered as that frame is", d.id)
	b.pending = append(b.pending, d)
}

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

func (b *bridge) refusedByWords(d delivery) bool {
	rows := b.restoredRowsOf(d)
	if len(rows) == 0 {
		return false
	}
	b.refuseByWords(d, b.restored[rows[0]].uuid)
	return true
}

const wordsMatchedReason = "a row of the restored transcript that no record links to a line holds this message's words, so whether Claude Code took this line cannot be told: it is not written, and this answer proves no write and no take"

func (b *bridge) refuseByWords(d delivery, row string) {
	b.log.Printf("Envoy delivery %s is not written: row %s of the restored transcript holds its message's words, and no record links that row to a line, so whether Claude Code took it cannot be told", d.id, row)
	record := JournalRecord{Kind: JournalWordsMatched, ID: d.id, UUID: d.uuid, LegacyUUID: d.legacy, Row: row, Reason: wordsMatchedReason}
	if legacyOwnLine(d) {
		record.DispatchMessageID = d.message
	}
	key := JournalAttempt{ID: d.id, UUID: d.uuid}
	unsaved := false
	b.record(&journalOp{records: []JournalRecord{record},
		unwritable: func(error) bool {
			if _, held := b.heldSends[key]; !held {
				unsaved = true
				b.hold(d, HeldRecordUnsaved)
			}
			return true
		},
		durable: func() {
			if unsaved && b.heldSends[key].reason != HeldUndecidedInput {
				b.dropHold(d)
			}
			b.keepMatched(d.uuid, d.legacy, wordsMatchedReason)
			b.refuseMatched(d, wordsMatchedReason)
			b.settleWaiting(d.uuid, func(w delivery) { b.refuseMatched(w, wordsMatchedReason) })
			if record.DispatchMessageID != "" {
				b.replyCannotTell(record.DispatchMessageID)
			}
		}})
}

func legacyOwnLine(d delivery) bool {
	return d.message != "" && d.id == d.message && d.uuid == heldTag(d.message)
}

func (b *bridge) keepMatched(uuid, legacy, reason string) {
	if b.matched == nil {
		b.matched = make(map[string]string)
	}
	b.matched[uuid] = reason
	if legacy != "" {
		b.matched[legacy] = reason
	}
}

func (b *bridge) refuseMatched(d delivery, reason string) {
	b.retireUnread(d)
	b.refusedLine(d, false)
	d.refuse(codeTranscriptUnread, reason)
}

func (b *bridge) replyCannotTell(message string) {
	if _, replying := b.cannotTellReplies[message]; replying || b.cfg.Held == nil {
		return
	}
	if b.cannotTellReplies == nil {
		b.cannotTellReplies = make(map[string]int)
	}
	b.cannotTellReplies[message] = 0
	b.startCannotTellReply(message)
}

func (b *bridge) startCannotTellReply(message string) {
	replying, ends, stop := b.cfg.Held.CannotTellReply(message), b.replied, b.stop
	go func() {
		select {
		case replied := <-replying:
			send(ends, stop, replyEnd{message: message, replied: replied, cannotTell: true})
		case <-stop:
		}
	}()
}

func (b *bridge) cannotTellReplyEnded(end replyEnd) {
	switch {
	case end.retry:
		b.startCannotTellReply(end.message)
	case end.replied.Err != nil:
		b.cannotTellReplies[end.message]++
		wait := readBackoff(b.cannotTellReplies[end.message])
		b.log.Printf("could not post the cannot-tell reply of Dispatch message %s to Dispatch: %v; it is tried again in %v", end.message, end.replied.Err, wait)
		sendAfter(b.cfg.clock(), b.stop, wait, b.replied, replyEnd{message: end.message, cannotTell: true, retry: true})
	case end.replied.Attempt > 0:
		b.log.Printf("posted to Dispatch that whether Claude Code took attempt %d of Dispatch message %s cannot be told", end.replied.Attempt, end.message)
	default:
		b.log.Printf("Dispatch's record of Dispatch message %s shows no one attempt of this session that nothing answered: no cannot-tell reply is posted", end.message)
	}
}

func (b *bridge) replyCannotTells(records []JournalRecord) {
	for _, r := range records {
		if r.Kind == JournalWordsMatched && r.DispatchMessageID != "" {
			b.replyCannotTell(r.DispatchMessageID)
		}
	}
}

func (b *bridge) restsOn(a JournalAttempt, row string) {
	if b.takeRows == nil {
		b.takeRows = make(map[JournalAttempt]string)
	}
	b.takeRows[a] = row
}

func (b *bridge) rowOf(a JournalAttempt) string {
	if row, ok := b.takeRows[a]; ok {
		return row
	}
	return a.UUID
}

const restoredSkew = 2 * time.Second

const deliveryDuplicateWindow = 72 * time.Hour

func restoredWords(d delivery) (string, time.Time, bool) {
	if d.message == "" {
		message, body, published, ok := cardWords(d.wireID(), d.content)
		return comparableWords(body), published, ok && heldTag(message) == d.legacy
	}
	published, err := time.Parse(time.RFC3339, d.published)
	return comparableWords(d.content), published, err == nil
}

func (b *bridge) restoredRowsOf(d delivery) []int {
	words, published, ok := restoredWords(d)
	if !ok || words == "" {
		return nil
	}
	return slices.DeleteFunc(b.restoredRowsAt(d, published), func(i int) bool { return b.restored[i].words != words })
}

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

func (b *bridge) decidedByRestoredBody(d delivery, message string) bool {
	if b.native == nil {
		return false
	}
	line, at, ok := keptCardLine(d, message)
	if !ok {
		return false
	}
	if reason, refused := b.matched[line.uuid]; refused {
		b.keptCard(d.id, message)
		b.retireHeld(d)
		b.hold(line, HeldUndecidedInput)
		b.refusedUntold(line)
		b.refuseMatched(line, reason)
		b.replyCannotTell(message)
		return true
	}
	if len(b.keptCardRows(d, line, at)) == 0 {
		b.cardGoesOn(d, line)
		return false
	}
	if d.dispatchBody == "" {
		b.log.Printf("Envoy delivery %s is a card of Dispatch message %s, whose body Dispatch's record does not give, and the restored transcript holds rows the first-start rule may match it to: whether Claude Code took that Send cannot be told, so the card is refused, never written, and the Send reported held", d.id, message)
		b.keptCard(d.id, message)
		b.retireHeld(d)
		b.hold(line, HeldUndecidedInput)
		b.refusedUntold(line)
		line.respond(errHeldLine)
		return true
	}
	if !b.refusedByWords(line) {
		b.cardGoesOn(d, line)
		return false
	}
	b.keptCard(d.id, message)
	b.retireHeld(d)
	b.hold(line, HeldUndecidedInput)
	b.refusedUntold(line)
	return true
}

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

func keptCardLine(d delivery, message string) (delivery, time.Time, bool) {
	at, ok := cardAt(d.content)
	if !ok {
		return delivery{}, time.Time{}, false
	}
	return delivery{id: message, uuid: heldTag(message), message: message, published: at.Format(time.RFC3339),
		content: d.dispatchBody, answer: d.answer, card: d.id}, at, true
}

func (b *bridge) keptCardRows(d, line delivery, at time.Time) []int {
	rows := b.restoredRowsAt(line, at)
	if words, whole := wholeCardWords(d.id, d.content); whole {
		rows = slices.DeleteFunc(rows, func(i int) bool { return b.restored[i].words != words })
	}
	return rows
}

func (b *bridge) holdKeptCard(card delivery, message string) {
	line, at, ok := keptCardLine(card, message)
	if b.native == nil {
		if b.reading == nil {
			b.readNative()
		}
	} else if ok && len(b.keptCardRows(card, line, at)) == 0 {
		b.dropHold(line)
		return
	}
	if ok {
		b.keptCard(card.id, message)
		b.hold(line, HeldUndecidedInput)
	}
}

func (b *bridge) keptCard(id, message string) {
	if b.cardMessages == nil {
		b.cardMessages = make(map[string]string)
	}
	b.cardMessages[id] = message
}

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
	var read []string
	for _, f := range b.nativeFiles {
		if f.last != "" {
			read = append(read, f.last)
		}
	}
	slices.Sort(read)
	records = append(records, JournalRecord{Kind: JournalTranscriptRead, Rows: read})
	b.record(&journalOp{records: records, durable: b.rows.markReads, unwritable: keepTrying})
}

func (b *bridge) indexRestored() {
	if !slices.ContainsFunc(b.journal.Records(), func(r JournalRecord) bool { return r.Kind == JournalTranscriptRead }) {
		return
	}
	_, kept := b.restoredMarks()
	b.restored = slices.DeleteFunc(b.restored, func(row restoredRow) bool {
		_, era := kept[row.uuid]
		return !era
	})
}

func (b *bridge) journalClaims(uuid string) bool {
	if b.journal == nil {
		return false
	}
	return slices.ContainsFunc(b.journal.Records(), func(r JournalRecord) bool {
		return r.UUID == uuid || r.LegacyUUID == uuid || r.RowUUID == uuid
	})
}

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

func (b *bridge) claimLegacy(d delivery) {
	if _, offered := b.offered[d.legacy]; offered {
		b.log.Printf("Envoy delivery %s claims legacy UUID %s, a line of which the bridge already wrote to Claude Code", d.id, d.legacy)
	}
	b.claimed[d.legacy] = struct{}{}
}

func (b *bridge) supersedeQueued() {
	b.queue = slices.DeleteFunc(b.queue, func(d delivery) bool {
		if _, claimed := b.claimed[d.uuid]; !claimed || d.legacy != "" {
			return false
		}
		b.supersede(d, "an attempt's line named "+d.uuid+" as its legacy UUID")
		return true
	})
}

func (b *bridge) supersede(d delivery, why string) {
	b.log.Printf("Envoy delivery %s is superseded: %s", d.id, why)
	reason := why + "; this line was not written"
	b.dropHold(d)
	b.refusedLine(d, false)
	b.refuseSuperseded(d, reason)
	b.settleWaiting(d.uuid, func(w delivery) {
		b.refusedLine(w, false)
		w.refuse(codeSuperseded, reason)
	})
}

func (b *bridge) refuseSuperseded(d delivery, reason string) {
	if d.answer != nil || !d.receipts {
		d.refuse(codeSuperseded, reason)
		return
	}
	s := b.attemptOf(d)
	s.refused++
	b.record(&journalOp{records: []JournalRecord{{Kind: JournalRefused, ID: d.id, UUID: d.uuid, Count: s.refused, Reason: reason, Outcome: codeSuperseded}},
		durable: func() {}, unwritable: keepTrying})
}

type uuidFamily [16]byte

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

func (cfg Config) nativeWrites(from map[string]nativeFile) (rows nativeRows, ended map[string]nativeFile, total int64, skipped []skippedText, err error) {
	return cfg.nativeWritesRestoring(from, nil, nil, nil)
}

func (cfg Config) nativeWritesRestoring(from map[string]nativeFile, restored *[]restoredRow, marks, kept map[string]struct{}) (rows nativeRows, ended map[string]nativeFile, total int64, skipped []skippedText, err error) {
	rows = nativeRows{written: make(map[string]struct{}), dropped: make(map[string]struct{}), restored: restored, marks: marks, kept: kept}
	ended = make(map[string]nativeFile)
	err = cfg.eachTranscriptFile(os.Open, func(path, project string, file *os.File) error {
		fileRows := nativeRows{written: rows.written, spans: make(map[string]rowSpan), dropped: rows.dropped, restored: rows.restored, marks: rows.marks, kept: rows.kept}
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

type nativeRows struct {
	written      map[string]struct{}
	spans        map[string]rowSpan
	dropped      map[string]struct{}
	found        []transcriptFile
	restored     *[]restoredRow
	restoredFrom int
	marks, kept  map[string]struct{}
	last         *string
}

type restoredRow struct {
	uuid, source, words string
	at                  time.Time
}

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

const (
	midTurnOpen         = "<system-reminder>"
	midTurnClose        = "</system-reminder>"
	midTurnAnnouncement = "The user sent a new message while you were working:"
	midTurnNote         = "This is how Claude Code surfaces messages the user sends mid-turn"
)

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

func jsSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', '\u2028', '\u2029', '\ufeff':
		return true
	}
	return unicode.Is(unicode.Zs, r)
}

const (
	jsBlank           = `\s\v\p{Zs}\x{2028}\x{2029}\x{feff}`
	jsInLine          = `[^\n\r\x{2028}\x{2029}]`
	pictureAddressRun = `[^` + jsBlank + `()]`
)

var pictureSyntax = regexp.MustCompile(`!\[(?:\\` + jsInLine + `|[^\\\]\n]){0,512}\]\(dispatch://` +
	pictureAddressRun + `{1,1000}` + pictureAddressRun + `{0,1000}` + pictureAddressRun + `{0,48}@v[1-9][0-9]{0,18}` +
	`(?:[` + jsBlank + `]{1,4}"(?:\\` + jsInLine + `|[^\\"]){0,256}")?\)`)

func comparableWords(text string) string {
	var lines []string
	for line := range strings.SplitSeq(pictureSyntax.ReplaceAllString(text, ""), "\n") {
		if line = strings.TrimFunc(line, jsSpace); line != "" {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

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

func readNativeWrites(source io.Reader, rows nativeRows) (int64, []skippedText, error) {
	reader := bufio.NewReader(source)
	var read int64
	var skipped []skippedText
	inputs := make(map[string]struct{})
	for {
		line, err := reader.ReadBytes('\n')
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
		if row.Type == "attachment" && row.Attachment.Type == "queued_command" && row.Attachment.SourceUUID != "" {
			inputs[row.Attachment.SourceUUID] = struct{}{}
		}
		for uuid := range inputs {
			rows.written[uuid] = struct{}{}
			if _, seen := rows.spans[uuid]; rows.spans != nil && !seen {
				rows.spans[uuid] = rowSpan{start: read, end: read + int64(len(line))}
			}
		}
		if row.Type == "queue-operation" && row.Operation == "remove" && row.RemovalCode == "dropped_by_hook" && row.CommandUUID != "" {
			rows.dropped[row.CommandUUID] = struct{}{}
		}
		read += int64(len(line))
	}
}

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
	Operation       string   `json:"operation"`
	RemovalCode     string   `json:"reason"`
	CommandUUID     string   `json:"commandUuid"`
	MergedSendUUIDs []string `json:"mergedSendUuids"`
}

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

func parseLine(line []byte) (transcriptRow, int) {
	start, ok := rowStart(line)
	var row transcriptRow
	if !ok || json.Unmarshal(line[start:], &row) != nil {
		return transcriptRow{}, len(line)
	}
	return row, start
}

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

type skippedText struct {
	path     string
	offset   int64
	bytes    int
	rowAfter bool
}
