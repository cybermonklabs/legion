//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// identifierCompactionWait is a settle's wait for the document compactions the stack's serving
// process makes that may land within its lead (identifierCompactionOwed): its queue's, a document
// the settle noted on that queue itself among them (identifierCompactionNotes), and the one the
// eviction of a room it wrote makes. Each compaction it starts waiting for must land by its own
// due moment plus identifierCompactionGrace, its due moment the time of the read that first found
// it owed plus how long that read put its latest landing off (identifierCompactionCompactsIn); one
// already overdue by more than the grace fails at once. The whole wait must end by the latest due
// moment of any compaction at its first read plus the grace, or of a document the settle noted
// after it, read when the wait first finds it noted: no request runs during a settle, so no
// document is written that a compaction could come due for later. A compaction has landed once its
// document leaves the reading, comes due again later than the moment the wait recorded, or is no
// longer one the serving process will make.
type identifierCompactionWait struct {
	lead  time.Duration
	bound time.Time
	owed  map[string]time.Time
	// noted is each document the settle noted that the bound counts.
	noted map[string]bool
}

func newIdentifierCompactionWait(lead time.Duration) *identifierCompactionWait {
	return &identifierCompactionWait{lead: lead, owed: map[string]time.Time{}, noted: map[string]bool{}}
}

// identifierCompactionMoment is how a compaction's failure names a moment: UTC to the millisecond.
func identifierCompactionMoment(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

// observe takes one reading of the documents (compactionReading), read at now, and answers a busy
// reason for each compaction still owed, by artifact, or the failure of the first bound the wait
// has passed, naming the documents.
func (w *identifierCompactionWait) observe(now time.Time, docs map[string]identifierCompactionDoc) ([]string, error) {
	first := w.bound.IsZero()
	if first {
		w.bound = now.Add(identifierCompactionGrace)
	}
	for artifact, doc := range docs {
		if !first && (!doc.Noted || w.noted[artifact]) {
			continue
		}
		in, ok := identifierCompactionCompactsIn(doc)
		if !ok {
			continue
		}
		w.noted[artifact] = doc.Noted
		if latest := now.Add(in + identifierCompactionGrace); latest.After(w.bound) {
			w.bound = latest
		}
	}
	for artifact, at := range w.owed {
		doc, listed := docs[artifact]
		in, ok := identifierCompactionCompactsIn(doc)
		if !listed || !ok || now.Add(in).After(at.Add(identifierCompactionSlack)) {
			delete(w.owed, artifact)
		}
	}
	for artifact, doc := range docs {
		if _, waiting := w.owed[artifact]; !waiting && identifierCompactionOwed(doc, w.lead) {
			in, _ := identifierCompactionCompactsIn(doc)
			w.owed[artifact] = now.Add(in)
		}
	}
	artifacts := slices.Sorted(maps.Keys(w.owed))
	for _, artifact := range artifacts {
		at := w.owed[artifact]
		if now.After(at.Add(identifierCompactionGrace)) {
			return nil, fmt.Errorf("the compaction of artifact %s, due at %s, is still owed %s past its due moment, beyond the %s grace",
				artifact, identifierCompactionMoment(at), now.Sub(at).Round(time.Millisecond), identifierCompactionGrace)
		}
	}
	if len(artifacts) > 0 && now.After(w.bound) {
		owed := make([]string, len(artifacts))
		for i, artifact := range artifacts {
			owed[i] = fmt.Sprintf("artifact %s due at %s", artifact, identifierCompactionMoment(w.owed[artifact]))
		}
		return nil, fmt.Errorf("the compaction wait passed %s, the latest due moment of any compaction at its start or of a document the settle noted since, plus the %s grace, and still owes: %s",
			identifierCompactionMoment(w.bound), identifierCompactionGrace, strings.Join(owed, "; "))
	}
	busy := make([]string, len(artifacts))
	for i, artifact := range artifacts {
		busy[i] = fmt.Sprintf("doc compaction of artifact %s due in %s", artifact, w.owed[artifact].Sub(now).Round(time.Millisecond))
		if docs[artifact].Noted {
			busy[i] += ", noted by the settle"
		}
	}
	return busy, nil
}

// identifierAwaitCompactions reads the documents (read) until no compaction is owed within lead
// (identifierCompactionWait), asking again by clock, and answers how long it waited, zero where its
// first read owed none, or the failure of the first bound passed.
func identifierAwaitCompactions(lead time.Duration, clock identifierDrainClock, read func() (map[string]identifierCompactionDoc, error)) (time.Duration, error) {
	wait := newIdentifierCompactionWait(lead)
	began := clock.now()
	var waited time.Duration
	var failed error
	reads := 0
	clock.until("no document compaction owed within "+lead.String(), func() bool {
		docs, err := read()
		if err != nil {
			waited, failed = clock.now().Sub(began), fmt.Errorf("read the document compactions due: %w", err)
			return true
		}
		owed, err := wait.observe(clock.now(), docs)
		if err != nil {
			waited, failed = clock.now().Sub(began), err
			return true
		}
		if len(owed) == 0 {
			if reads > 0 {
				waited = clock.now().Sub(began)
			}
			return true
		}
		reads++
		return false
	})
	return waited, failed
}

// identifierSettleBudget is how a settle's polls spend its deadline: of the time from one poll to
// the next that finds work busy, time in which a document compaction alone was busy moves the
// deadline later by as much, since a compaction has bounds of its own (identifierCompactionWait),
// and time in which any other kind was busy, beside a compaction or not, counts against it in full.
type identifierSettleBudget struct {
	polled          time.Time
	compactionAlone time.Duration
}

// identifierCompactionAlone reports whether a settle's poll found a document compaction the only
// work busy.
func identifierCompactionAlone(kinds map[string]bool) bool {
	return len(kinds) == 1 && kinds["compaction"]
}

// spent accounts the poll at now, which found kinds busy, and reports whether the settle has run
// past deadline.
func (b *identifierSettleBudget) spent(now, deadline time.Time, kinds map[string]bool) bool {
	alone := identifierCompactionAlone(kinds)
	if alone {
		b.compactionAlone += now.Sub(b.polled)
	}
	b.polled = now
	return !alone && now.After(deadline.Add(b.compactionAlone))
}

// servingLines is each line holding text that the Dispatch process serving the stack's database
// has logged: its own Process's, or, on a stack that runs none, what its servingOutput reads.
func (s *identifierRoleStack) servingLines(text string) (string, error) {
	switch {
	case s.Process != nil:
		return s.Process.Output.Lines(text), nil
	case s.servingOutput != nil:
		return s.servingOutput(text)
	}
	return "", fmt.Errorf("the stack has no serving Dispatch process")
}

// servingSince is when the stack's serving Dispatch process registered, as its own log says
// ("dispatch: registered this server process", cmd/dispatch/registry.go:82 at W 6cece6d2, :83 at B
// ccd91893 and H). It serves no request before then (joinRegistry, registry.go), so a document
// row created since is that process's write, and one created before an earlier process's.
func (s *identifierRoleStack) servingSince() (time.Time, error) {
	registered, err := s.servingLines("dispatch: registered this server process")
	if err != nil {
		return time.Time{}, err
	}
	for line := range strings.Lines(registered) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != "dispatch: registered this server process" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, parts[1])
		if err != nil {
			return time.Time{}, fmt.Errorf("read when the serving Dispatch process registered: %w", err)
		}
		return at, nil
	}
	return time.Time{}, fmt.Errorf("the serving Dispatch process has logged no registration")
}

// identifierUnfoldableMessage is the line a Dispatch process logs once for each fold point of a
// room whose rows a compaction found do not fold (recordUnfoldable, compaction.go:375-376 at W
// 6cece6d2, :286-287 at B d00d0711 and H, on misreadWarning, persistence.go:26 at W, :24 at B and H), naming the
// room.
const identifierUnfoldableMessage = "dispatch: a document's stored updates do not fold into a state that reads back as them; compaction leaves them as stored"

// identifierUnfoldableRooms is, by room, when output last logged identifierUnfoldableMessage.
func identifierUnfoldableRooms(output string) map[string]time.Time {
	rooms := map[string]time.Time{}
	for line := range strings.Lines(output) {
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != identifierUnfoldableMessage {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, parts[1])
		if err != nil {
			continue
		}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			if room := strings.Trim(attr[2], `"`); attr[1] == "room" && at.After(rooms[room]) {
				rooms[room] = at
			}
		}
	}
	return rooms
}

// compactionReading is compactionsDue for the stack's serving process, registered at serving
// (servingSince), as a settle with lead reads it: it notes on that process's compaction queue each
// document such a settle notes itself (identifierCompactionToNote, noteCompaction) and reads the
// documents again after any note, so each document it has noted reads as noted, and how long ago
// (identifierCompactionNotes.mark), and each reads Unfoldable whose room that process logged as
// not folding (identifierUnfoldableRooms) at or after its last write of the document's rows, or at
// all where it wrote none of them: its queue let the room go then.
func (s *identifierRoleStack) compactionReading(ctx context.Context, serving time.Time, lead time.Duration) (map[string]identifierCompactionDoc, error) {
	docs, read, err := s.compactionReadingOnce(ctx, serving, lead)
	if err != nil {
		return nil, err
	}
	noted, err := s.compactionNotes.note(docs, lead, read, time.Now, func(artifact string) error {
		return s.noteCompaction(ctx, artifact)
	})
	if err != nil || !noted {
		return docs, err
	}
	docs, _, err = s.compactionReadingOnce(ctx, serving, lead)
	return docs, err
}

// compactionReadingOnce is one reading of compactionReading, with no note, and the moment just
// before it read the database: it reads the log only where a document would otherwise be owed or
// noted within lead, the only reading the Unfoldable mark changes for a settle with that lead.
func (s *identifierRoleStack) compactionReadingOnce(ctx context.Context, serving time.Time, lead time.Duration) (map[string]identifierCompactionDoc, time.Time, error) {
	read := time.Now()
	docs, err := s.compactionsDue(ctx, serving)
	if err != nil {
		return nil, read, err
	}
	s.compactionNotes.mark(docs, serving, read)
	reads := false
	for _, doc := range docs {
		reads = reads || identifierCompactionOwed(doc, lead) || identifierCompactionToNote(doc, lead)
	}
	if !reads {
		return docs, read, nil
	}
	unfoldable, err := s.servingLines(identifierUnfoldableMessage)
	if err != nil {
		return nil, read, err
	}
	warned := identifierUnfoldableRooms(unfoldable)
	for artifact, doc := range docs {
		if at, ok := warned[artifact]; ok && (!doc.Written || !at.Before(doc.LastWritten)) {
			doc.Unfoldable = true
			docs[artifact] = doc
		}
	}
	return docs, read, nil
}

// identifierCompactionNotes is each document of a stack a settle noted on the compaction queue of
// the stack's serving process itself (compactionReading), by artifact, the only notes of a room the
// harness sees but that process's own writes (identifierNextCompaction); mu guards it. Where off is
// set, a control's, the settle notes no document.
type identifierCompactionNotes struct {
	mu  sync.Mutex
	off bool
	by  map[string]identifierCompactionNote
}

// identifierCompactionNote is one note: when it was taken, once Dispatch had answered the read
// that took it, and the document's due moment read before it.
type identifierCompactionNote struct{ at, due time.Time }

// mark marks each document of docs, read at read, that a settle has noted since the serving process
// registered at serving, with how long before read it did, and forgets each note whose document has
// left the reading or comes due later than at the note: its compaction has landed.
func (n *identifierCompactionNotes) mark(docs map[string]identifierCompactionDoc, serving, read time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for artifact, noted := range n.by {
		doc, listed := docs[artifact]
		if !listed || noted.at.Before(serving) || read.Add(doc.DueIn).After(noted.due.Add(identifierCompactionSlack)) {
			delete(n.by, artifact)
			continue
		}
		doc.Noted, doc.NotedAgo = true, max(read.Sub(noted.at), 0)
		docs[artifact] = doc
	}
}

// note notes, through note, each document of docs, read at read, that a settle with lead notes
// itself (identifierCompactionToNote), in artifact order, keeping when now says each note was
// taken, and reports whether it noted any. It notes none while off is set, and fails on the first
// note that fails.
func (n *identifierCompactionNotes) note(docs map[string]identifierCompactionDoc, lead time.Duration, read time.Time, now func() time.Time, note func(artifact string) error) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.off {
		return false, nil
	}
	noted := false
	for _, artifact := range slices.Sorted(maps.Keys(docs)) {
		doc := docs[artifact]
		if !identifierCompactionToNote(doc, lead) {
			continue
		}
		if err := note(artifact); err != nil {
			return noted, err
		}
		if n.by == nil {
			n.by = map[string]identifierCompactionNote{}
		}
		n.by[artifact] = identifierCompactionNote{at: now(), due: read.Add(doc.DueIn)}
		noted = true
	}
	return noted, nil
}

// setOff sets whether a settle on the stack notes documents itself, for a control that removes the
// note.
func (n *identifierCompactionNotes) setOff(off bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.off = off
}

// holds reports whether a settle has noted artifact and its compaction has not landed since.
func (n *identifierCompactionNotes) holds(artifact string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.by[artifact]
	return ok
}

// identifierCompactionNoteAgent is the User-Agent of the read by which a settle notes a document.
const identifierCompactionNoteAgent = "identifier-compaction-note"

// identifierServingAPI is how a settle reaches the Dispatch process serving a stack's database:
// its base URL, the Host its requests carry ("" for the URL's own) and its shared agent token.
type identifierServingAPI struct{ URL, Host, AgentToken string }

// noteCompaction notes artifact's room on the compaction queue of the Dispatch process serving the
// stack's database, its own Process or, on a stack that runs none, the one servingAPI reaches: it
// reads the document's text (GET /api/v1/artifacts/{id}/text) as the shared agent, a credential
// whose check reads and writes no row (credentialOf, api/server.go), on a route that writes
// nothing (readWritesNothing), so the read leaves no row a window could compare. The read either
// loads the document, which notes its room once the load's transaction has ended
// (PgVersioned.loadStored, docs/persistence.go), before the answer, or answers from a room or a
// cached read of the same stored state, which a load or a write of that process noted when it made
// them.
func (s *identifierRoleStack) noteCompaction(ctx context.Context, artifact string) error {
	api, client := s.servingAPI, s.DirectHTTP
	if s.Process != nil {
		api = identifierServingAPI{URL: s.Process.url(""), Host: idRefCanonicalHost, AgentToken: dispatchTestAgentToken}
	}
	if api.URL == "" {
		return fmt.Errorf("the settle cannot note artifact %s on the compaction queue: no serving Dispatch process is known to reach", artifact)
	}
	if client == nil {
		client = identifierDirectClient()
	}
	path := "/api/v1/artifacts/" + artifact + "/text"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(api.URL, "/")+path, nil)
	if err != nil {
		return fmt.Errorf("note artifact %s on the compaction queue: %w", artifact, err)
	}
	if api.Host != "" {
		req.Host = api.Host
	}
	req.Header.Set("Authorization", "Bearer "+api.AgentToken)
	req.Header.Set("User-Agent", identifierCompactionNoteAgent)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("note artifact %s on the compaction queue: GET %s: %w", artifact, path, err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		return fmt.Errorf("note artifact %s on the compaction queue: read the answer to GET %s: %w", artifact, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("note artifact %s on the compaction queue: GET %s answered %d", artifact, path, resp.StatusCode)
	}
	return nil
}

// identifierCompactionSweepLease is the lease Dispatch's hourly document compaction sweep runs
// under (compactionSweepLease, internal/dispatch/docs/compaction_sweep.go:25 at W 6cece6d2, :16 at B
// d00d0711 and H), which every stack holds among its idle duties (identifierIdleDuties).
const identifierCompactionSweepLease = "document-compaction"

// identifierMaintenanceSweepLease is the lease Dispatch's maintenance sweep runs under
// (maintenanceLease, internal/dispatch/api/maintenance.go:26 at W 6cece6d2, :24 at B d00d0711 and
// H), one pass each DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL, a day on a comparing stack
// (identifierQuietBackground), the first one interval after the start (duty.TickAfterInterval,
// maintenance.go:67 at W, :59 at B and H). The pass ends with the delivery sweep (resumeDeliveries,
// :93 at W, :98 at B and H), which sends each pending attempt no claim holds past the claim lease:
// the attempts no window's settle waits for (identifierDeliveryOwedSQL). The lease carries the
// suggestion outcome sweep's old name, but the hold a window takes of that sweep
// (identifierTakeSweepHold, a lock of its cursor table) does not hold this one.
const identifierMaintenanceSweepLease = "suggestion-outcomes"

// identifierWindowSweeps names, by its lease, each leased sweep whose pass no window may start
// inside, since the pass writes what the window's settle did not wait for.
var identifierWindowSweeps = map[string]string{
	identifierCompactionSweepLease:  "the hourly document compaction sweep",
	identifierMaintenanceSweepLease: "the maintenance sweep, whose delivery sweep sends the attempts no claim holds",
}

// identifierSweepPass is one pass of a sweep of identifierWindowSweeps that a process's own log
// records: duty.Exclusive writes "dispatch duty: leased pass ran" naming the lease once the pass ends
// (duty/exclusive.go:431 at W 6cece6d2, :430 at B d00d0711 and H), with the moment its tick was due,
// after which the pass starts (Due), and the aligned period it served; the maintenance sweep's
// duty.RunLeasedOn runs each pass through it too (duty/ticker.go:155 at W, :164 at B and H). The
// compaction sweep's only caller is the goroutine each process starts with its store loops
// (startup_store_loops.go:149 at W, :206 at B and H), a tick at its start and one each hour
// (compaction_sweep.go:38-41); the maintenance sweep's is startup_late_background.go:51 at W, :67 at
// B and H.
type identifierSweepPass struct {
	Lease       string
	Due, Logged time.Time
	Period      string
}

// identifierSweepPassesIn is each pass of a sweep of identifierWindowSweeps output records.
func identifierSweepPassesIn(output string) []identifierSweepPass {
	var passes []identifierSweepPass
	for line := range strings.Lines(output) {
		if !strings.Contains(line, "dispatch duty: leased pass ran") {
			continue
		}
		parts := identifierProcessLogLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if parts == nil || parts[2] != "dispatch duty: leased pass ran" {
			continue
		}
		attrs := map[string]string{}
		for _, attr := range identifierProcessLogAttr.FindAllStringSubmatch(parts[3], -1) {
			attrs[attr[1]] = strings.Trim(attr[2], `"`)
		}
		if _, watched := identifierWindowSweeps[attrs["lease"]]; !watched {
			continue
		}
		due, err := time.Parse(time.RFC3339Nano, attrs["due"])
		if err != nil {
			continue
		}
		logged, _ := time.Parse(time.RFC3339Nano, parts[1])
		passes = append(passes, identifierSweepPass{Lease: attrs["lease"], Due: due, Logged: logged, Period: attrs["period"]})
	}
	return passes
}

// identifierSweepPassesOn is each pass of a sweep of identifierWindowSweeps that a process the
// stack launched on the database at databaseURL records in its log now (identifierLaunches).
func identifierSweepPassesOn(databaseURL string) []identifierSweepPass {
	identifierPresentedMu.Lock()
	outputs := slices.Clone(identifierLaunches[identifierDatabaseKey(databaseURL)])
	identifierPresentedMu.Unlock()
	var passes []identifierSweepPass
	for _, output := range outputs {
		passes = append(passes, identifierSweepPassesIn(output.String())...)
	}
	return passes
}

// identifierSweepsStartedIn is a line naming each of passes that started inside window: its tick
// was due there. A pass still running as the window closes logs its line only once it ends, so
// this reads it at the next window's close; a write it made inside this one fails this window's
// table guard (identifierCompactionLandings).
func identifierSweepsStartedIn(passes []identifierSweepPass, window identifierTimeWindow) []string {
	var lines []string
	for _, pass := range passes {
		if identifierInsideWindow(pass.Due, window) {
			lines = append(lines, fmt.Sprintf("a pass of %s (lease %s) started inside the window from %s to %s: its tick was due at %s, and it ended at %s serving the period %s",
				identifierWindowSweeps[pass.Lease], pass.Lease, identifierCompactionMoment(window.Start), identifierCompactionMoment(window.End), identifierCompactionMoment(pass.Due), identifierCompactionMoment(pass.Logged), pass.Period))
		}
	}
	return lines
}

// identifierCompactionStandIn is one document of a stand-in compaction schedule: listed from
// written, the moment the serving process wrote its first row after the first, or an earlier
// process did where earlier is set; written again by the serving process at edited, where set, with
// two rows the eviction of its room then folds, or folds only if it comes late enough where late is
// set; due by docs' due rule at due; and gone from the reading from compacted on, or, where
// compacted is zero, never, or where compactsOnNote is set from the queue's compaction after a
// settle noted it at noted: the later of its due moment and the queue's first check after that note.
type identifierCompactionStandIn struct {
	artifact                        string
	written, edited, due, compacted time.Time
	earlier, late                   bool
	noted                           time.Time
	compactsOnNote                  bool
}

// identifierCompactionReading is the stand-in schedule's reading at now, as compactionReading reads
// the database: each document listed then.
func identifierCompactionReading(now time.Time, docs []identifierCompactionStandIn) map[string]identifierCompactionDoc {
	reading := map[string]identifierCompactionDoc{}
	for _, d := range docs {
		compacted := d.compacted
		if compacted.IsZero() && d.compactsOnNote && !d.noted.IsZero() {
			compacted = d.noted.Add(identifierCompactTail)
			if d.due.After(compacted) {
				compacted = d.due
			}
		}
		if now.Before(d.written) || (!compacted.IsZero() && !now.Before(compacted)) {
			continue
		}
		doc := identifierCompactionDoc{DueIn: d.due.Sub(now)}
		if !d.earlier {
			last := d.written
			if d.edited.After(last) {
				last = d.edited
			}
			doc.Written, doc.FirstWritten, doc.LastWritten, doc.LastWrittenAgo = true, now.Sub(d.written), last, now.Sub(last)
			edited := !d.edited.IsZero()
			doc.EvictionFolds, doc.EvictionMayFold = edited && !d.late, edited
		}
		reading[d.artifact] = doc
	}
	return reading
}

// identifierCompactionNotedReading reads the stand-in schedule at *now as compactionReading reads
// the database through notes for a settle with lead: it marks each document notes holds, notes each
// such a settle notes itself at *now, the stand-in's noted, and reads the schedule again after a
// note. The serving process registered an hour before identifierCompactionTestStart.
func identifierCompactionNotedReading(now *time.Time, docs []identifierCompactionStandIn, notes *identifierCompactionNotes, lead time.Duration) func() (map[string]identifierCompactionDoc, error) {
	serving := identifierCompactionTestStart.Add(-time.Hour)
	once := func() map[string]identifierCompactionDoc {
		reading := identifierCompactionReading(*now, docs)
		notes.mark(reading, serving, *now)
		return reading
	}
	return func() (map[string]identifierCompactionDoc, error) {
		reading := once()
		noted, err := notes.note(reading, lead, *now, func() time.Time { return *now }, func(artifact string) error {
			for i := range docs {
				if docs[i].artifact == artifact {
					docs[i].noted = *now
				}
			}
			return nil
		})
		if err != nil || !noted {
			return reading, err
		}
		return once(), nil
	}
}

// identifierCompactionLongAgo is when a stand-in document due at due was written under the tail-age
// rule, so its due moment, not the queue's first check, is when it is compacted.
func identifierCompactionLongAgo(due time.Time) time.Time {
	return due.Add(-identifierCompactMaxTailAge)
}

// identifierCompactionTestClock is a drain clock that starts at start and moves by step after each
// question that answers false, and the time it stands at.
func identifierCompactionTestClock(start time.Time, step time.Duration) (*time.Time, identifierDrainClock) {
	now := start
	return &now, identifierDrainClock{now: func() time.Time { return now }, until: func(_ string, done func() bool) {
		for !done() {
			now = now.Add(step)
		}
	}}
}

func identifierCompactionArtifact(n int) string {
	return fmt.Sprintf("0195d1a0-0000-7000-8000-%012x", 0xc000+n)
}

var identifierCompactionTestStart = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// TestIdentifierCompactionWaitFailsAStuckCompactionAtItsOwnGrace holds a compaction that never
// lands to its own bound: owed from its first read, it fails the wait just past its due moment
// plus identifierCompactionGrace, naming the document, its due moment and how far past it the
// wait stands, rather than dropping out of the wait unnamed.
func TestIdentifierCompactionWaitFailsAStuckCompactionAtItsOwnGrace(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	due := start.Add(10 * time.Second)
	docs := []identifierCompactionStandIn{{artifact: identifierCompactionArtifact(1), written: identifierCompactionLongAgo(due), due: due}}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err == nil {
		t.Fatalf("a compaction that never lands ended the wait after %s with no failure", waited)
	}
	for _, part := range []string{docs[0].artifact, "due at 2026-12-16T12:00:10.000Z", "still owed 1m0.1s past its due moment"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("failure %q does not name %q", err, part)
		}
	}
	if got, want := now.Sub(start), 70*time.Second; got < want || got > want+time.Second {
		t.Errorf("failed %s after the wait began, want just past %s", got, want)
	}
}

// TestIdentifierCompactionWaitFailsAnOverdueCompactionAtOnce holds a compaction the serving process
// owes to its own bound from the wait's first read: one already overdue by more than
// identifierCompactionGrace when the wait starts fails it at once, named, rather than being taken
// for one no process holds and left out.
func TestIdentifierCompactionWaitFailsAnOverdueCompactionAtOnce(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	due := start.Add(-5 * time.Minute)
	docs := []identifierCompactionStandIn{{artifact: identifierCompactionArtifact(1), written: identifierCompactionLongAgo(due), due: due}}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err == nil {
		t.Fatalf("a compaction overdue by 5m ended the wait after %s with no failure", waited)
	}
	for _, part := range []string{docs[0].artifact, "due at 2026-12-16T11:55:00.000Z", "still owed 5m0s past its due moment"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("failure %q does not name %q", err, part)
		}
	}
	if !now.Equal(start) {
		t.Errorf("failed %s after the wait began, want at its first read", now.Sub(start))
	}
}

// TestIdentifierCompactionWaitNotesADocumentOnlyAnEarlierProcessWrote holds the settle's note of a
// document whose rows an earlier process wrote, with a 30s lead. One overdue and never loaded is
// noted at the wait's first read and waited for until the queue's first check compacts it 2m on;
// with the note removed the wait ends at once and the document is never compacted, left for some
// window's own load to note. One a load noted, due in 10s as T6's was, is noted again and waited
// for until it lands at its due moment; with the note removed the wait ends at once and it lands 10s
// later, inside the window a capture opens then. One noted and never compacted fails the wait a
// minute past its latest landing, named.
func TestIdentifierCompactionWaitNotesADocumentOnlyAnEarlierProcessWrote(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	const lead = 30 * time.Second
	overdue, soon := start.Add(-5*time.Minute), start.Add(10*time.Second)
	for _, c := range []struct {
		name   string
		doc    identifierCompactionStandIn
		off    bool
		waited time.Duration
		failed []string
	}{
		{name: "overdue and never loaded", doc: identifierCompactionStandIn{due: overdue, compactsOnNote: true}, waited: identifierCompactTail},
		{name: "overdue and never loaded, the note removed", doc: identifierCompactionStandIn{due: overdue, compactsOnNote: true}, off: true},
		{name: "loaded and due in 10s", doc: identifierCompactionStandIn{due: soon, compacted: soon}, waited: 10 * time.Second},
		{name: "loaded and due in 10s, the note removed", doc: identifierCompactionStandIn{due: soon, compacted: soon}, off: true},
		{name: "noted and never compacted", doc: identifierCompactionStandIn{due: overdue}, failed: []string{"due at 2026-12-16T12:02:00.000Z", "still owed 1m0.1s past its due moment"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
			doc := c.doc
			doc.artifact, doc.written, doc.earlier = identifierCompactionArtifact(1), identifierCompactionLongAgo(doc.due), true
			docs := []identifierCompactionStandIn{doc}
			notes := &identifierCompactionNotes{off: c.off}
			waited, err := identifierAwaitCompactions(lead, clock, identifierCompactionNotedReading(now, docs, notes, lead))
			if c.failed != nil {
				if err == nil {
					t.Fatalf("a noted document that never lands ended the wait after %s with no failure", waited)
				}
				for _, part := range append([]string{doc.artifact}, c.failed...) {
					if !strings.Contains(err.Error(), part) {
						t.Errorf("failure %q does not name %q", err, part)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("the wait failed after %s: %v", waited, err)
			}
			if waited < c.waited || waited > c.waited+time.Second {
				t.Errorf("the wait ended after %s, want %s", waited, c.waited)
			}
			if noted := !docs[0].noted.IsZero(); noted == c.off {
				t.Errorf("the settle noted the document %v, want %v", noted, !c.off)
			}
			if _, listed := identifierCompactionReading(start.Add(time.Hour), docs)[doc.artifact]; listed != (c.off && doc.compactsOnNote) {
				t.Errorf("the document still owes its compaction an hour on %v, want %v", listed, c.off && doc.compactsOnNote)
			}
		})
	}
}

// TestIdentifierCompactionWaitHoldsADocumentNotedDuringTheSettleToItsOwnBound holds the wait's
// outer bound to a document the settle notes after its first read, with a capture's 2m20s lead: a
// document the serving process wrote, due 2m15s on, holds the wait, and its bound from the first
// read is 3m15s on; a document only an earlier process wrote, due 4m30s on, is noted 10s in, as it
// comes due within the lead plus identifierCompactTail, owed from 2m10s in and landing at its due
// moment, so the wait ends then without failing, its bound moved to that note's latest landing
// plus the grace.
func TestIdentifierCompactionWaitHoldsADocumentNotedDuringTheSettleToItsOwnBound(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	const lead = 2*time.Minute + 20*time.Second
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	written, earlier := start.Add(2*time.Minute+15*time.Second), start.Add(4*time.Minute+30*time.Second)
	docs := []identifierCompactionStandIn{
		{artifact: identifierCompactionArtifact(1), written: identifierCompactionLongAgo(written), due: written, compacted: written},
		{artifact: identifierCompactionArtifact(2), written: identifierCompactionLongAgo(earlier), due: earlier, earlier: true, compactsOnNote: true},
	}
	waited, err := identifierAwaitCompactions(lead, clock, identifierCompactionNotedReading(now, docs, &identifierCompactionNotes{}, lead))
	if err != nil {
		t.Fatalf("the wait failed after %s: %v", waited, err)
	}
	if want := earlier.Sub(start); waited < want || waited > want+time.Second {
		t.Errorf("the wait ended after %s, want once the noted document landed, %s", waited, want)
	}
	if want := start.Add(10 * time.Second); !docs[1].noted.Equal(want) {
		t.Errorf("the settle noted the earlier process's document at %s, want %s", docs[1].noted, want)
	}
}

// TestIdentifierCompactionWaitPassesALongRunOfOnTimeCompactions holds the wait to no bound on a
// run's length: 40 documents falling due 10 s apart, each owed before the one before it lands and
// each landing on time, keep the wait busy for over six minutes, and it ends with the last one.
func TestIdentifierCompactionWaitPassesALongRunOfOnTimeCompactions(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	var docs []identifierCompactionStandIn
	for i := range 40 {
		due := start.Add(5*time.Second + time.Duration(i)*10*time.Second)
		docs = append(docs, identifierCompactionStandIn{artifact: identifierCompactionArtifact(i), written: identifierCompactionLongAgo(due), due: due, compacted: due.Add(200 * time.Millisecond)})
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err != nil {
		t.Fatalf("a run of on-time compactions failed after %s: %v", waited, err)
	}
	if last := docs[len(docs)-1].compacted.Sub(start); waited < last || waited > last+time.Second {
		t.Errorf("the wait ended after %s, want once the last compaction landed, %s", waited, last)
	}
}

// TestIdentifierCompactionWaitFailsADocumentWrittenDuringTheSettle holds the wait to its outer
// bound: documents the serving process writes while it waits, each compacted at the queue's first
// check identifierCompactTail after its write and owed before the one before it lands, keep it busy
// past the latest due moment at its start plus identifierCompactionGrace, and it fails there naming
// the one still owed, though that one's own bound is still ahead.
func TestIdentifierCompactionWaitFailsADocumentWrittenDuringTheSettle(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	var docs []identifierCompactionStandIn
	for i, due := range []int{20, 45, 70, 95} {
		docs = append(docs, identifierCompactionStandIn{artifact: identifierCompactionArtifact(i), written: identifierCompactionLongAgo(at(due)), due: at(due), compacted: at(due)})
	}
	for i, written := range []int{1, 25, 50} {
		compacted := at(written).Add(identifierCompactTail)
		docs = append(docs, identifierCompactionStandIn{artifact: identifierCompactionArtifact(10 + i), written: at(written), due: compacted, compacted: compacted})
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err == nil {
		t.Fatalf("a compaction of a document written during the wait, due past its outer bound, ended the wait after %s with no failure", waited)
	}
	for _, part := range []string{"passed 2026-12-16T12:02:35.000Z", "artifact " + identifierCompactionArtifact(12) + " due at 2026-12-16T12:02:50.000Z"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("failure %q does not name %q", err, part)
		}
	}
	if got, want := now.Sub(start), 155*time.Second; got < want || got > want+time.Second {
		t.Errorf("failed %s after the wait began, want just past the outer bound, %s", got, want)
	}
}

// TestIdentifierCompactionWaitEndsWhenACompactionLandsOnADocumentDueAgainLater holds what landing
// is: a compaction that folds a document's older rows and leaves younger ones due later than the
// lead has landed, so the wait ends then rather than holding the document owed against its first
// due moment until that moment's grace fails it.
func TestIdentifierCompactionWaitEndsWhenACompactionLandsOnADocumentDueAgainLater(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	artifact := identifierCompactionArtifact(1)
	first, again, other := start.Add(10*time.Second), start.Add(200*time.Second), start.Add(300*time.Second)
	docs := []identifierCompactionStandIn{
		{artifact: artifact, written: identifierCompactionLongAgo(first), due: first, compacted: first},
		{artifact: artifact, written: first, due: again, compacted: again},
		{artifact: identifierCompactionArtifact(2), written: identifierCompactionLongAgo(other), due: other, compacted: other},
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err != nil {
		t.Fatalf("the wait failed after %s: %v", waited, err)
	}
	if want := 10 * time.Second; waited < want || waited > want+time.Second {
		t.Errorf("the wait ended after %s, want once the first compaction landed, %s", waited, want)
	}
}

// TestIdentifierCompactionWaitWaitsOutARoomEviction holds the wait to the eviction of a room the
// serving process wrote: a document written long ago and edited again 50 s before the wait, whose
// room's eviction folds two of its rows and lands 25 s into the wait, 75 s after the edit, is owed
// from the wait's first read, since that eviction may come within the 30 s lead, and the wait ends
// as it lands. Without the eviction branch the same document owes nothing, and the wait ends at its
// first read with the eviction 25 s away, inside the window a capture opens then, where
// TestIdentifierCompactionLandingNamesARoomEvictionFold shows the table guard names it.
func TestIdentifierCompactionWaitWaitsOutARoomEviction(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	due, evicted := start.Add(10*time.Minute), start.Add(25*time.Second)
	for _, c := range []struct {
		name   string
		edited time.Time
		waited time.Duration
	}{
		{"with the eviction branch", start.Add(-50 * time.Second), 25 * time.Second},
		{"without it", time.Time{}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
			docs := []identifierCompactionStandIn{{artifact: identifierCompactionArtifact(1), written: identifierCompactionLongAgo(due), edited: c.edited, due: due, compacted: evicted}}
			waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
				return identifierCompactionReading(*now, docs), nil
			})
			if err != nil {
				t.Fatalf("the wait failed after %s: %v", waited, err)
			}
			if waited < c.waited || waited > c.waited+time.Second {
				t.Errorf("the wait ended after %s, want %s", waited, c.waited)
			}
		})
	}
}

// TestIdentifierCompactionWaitWaitsOutARoomEvictionThatMayFold holds the wait to the eviction of a
// room whose two rows are a tail old only by its latest moment, 40 s into the wait for a document
// edited 50 s before it: owed from the first read, the wait ends where that eviction folds, 35 s in,
// and where the sweep evicted the room sooner and folded nothing, it ends without failing at
// identifierRoomEvictionSlack past the latest moment, by which the room has gone. Without the
// branch the document owes nothing, and a fold 35 s in would land inside the window a capture opens.
func TestIdentifierCompactionWaitWaitsOutARoomEvictionThatMayFold(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	due := start.Add(10 * time.Minute)
	latest := start.Add(identifierRoomIdleTimeout + identifierRoomIdleSweep - 50*time.Second)
	for _, c := range []struct {
		name              string
		edited, compacted time.Time
		waited            time.Duration
	}{
		{"its eviction folding late", start.Add(-50 * time.Second), start.Add(35 * time.Second), 35 * time.Second},
		{"its room evicted sooner, folding nothing", start.Add(-50 * time.Second), time.Time{}, latest.Sub(start) + identifierRoomEvictionSlack},
		{"without the branch", time.Time{}, start.Add(35 * time.Second), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
			docs := []identifierCompactionStandIn{{artifact: identifierCompactionArtifact(1), written: identifierCompactionLongAgo(due), edited: c.edited, due: due, compacted: c.compacted, late: true}}
			waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]identifierCompactionDoc, error) {
				return identifierCompactionReading(*now, docs), nil
			})
			if err != nil {
				t.Fatalf("the wait failed after %s: %v", waited, err)
			}
			if waited < c.waited || waited > c.waited+time.Second {
				t.Errorf("the wait ended after %s, want %s", waited, c.waited)
			}
		})
	}
}

// TestIdentifierCompactionLandingNamesARoomEvictionFold holds the table guard to naming the
// compaction a room's eviction makes: it folds the rows a tail old into the newest of them and
// leaves the last write's younger rows, so the document keeps its doc_compaction_owed entry, and the
// guard names the fold.
func TestIdentifierCompactionLandingNamesARoomEvictionFold(t *testing.T) {
	t.Parallel()
	artifact := identifierCompactionArtifact(1)
	before := &identifierDocRows{Updates: map[string]map[int64]string{artifact: {1: "100", 2: "101", 3: "102"}}, Owed: map[string]bool{artifact: true}}
	after := &identifierDocRows{Updates: map[string]map[int64]string{artifact: {2: "201", 3: "102"}}, Owed: map[string]bool{artifact: true}}
	line := "artifact " + artifact + " folded 1 rows below version 2 into it"
	if got, want := identifierCompactionLandings(before, after), []identifierCompactionLanding{{Table: "doc_updates", Line: line}}; !slices.Equal(got, want) {
		t.Fatalf("landings %q, want %q", got, want)
	}
	unlisted := func(updates int64) map[string]identifierTableFingerprint {
		return map[string]identifierTableFingerprint{"doc_updates": {Rows: updates, Versions: fmt.Sprint(updates)}, "doc_compaction_owed": {Rows: 1, Versions: "1"}}
	}
	guard := identifierTableGuard(
		identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted(3), DocRows: before},
		identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted(2), DocRows: after},
	)
	want := "table doc_updates outside the compared set changed: a document compaction landed between its two snapshots: " + line + " (rows before=3 after=2)"
	if !slices.Equal(guard, []string{want}) {
		t.Errorf("the guard's findings %q, want only %q", guard, want)
	}
}

// TestIdentifierSettleCountsOtherWorkInFullBesideACompactionRun holds the settle's deadline
// (identifierSettleBudget, 20 s from its start): five minutes of a compaction run alone never spend
// it; another kind busy for 20 s beside the run spends it, counted from when that kind came; and the
// other kind alone spends it at 20 s.
func TestIdentifierSettleCountsOtherWorkInFullBesideACompactionRun(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	deadline := start.Add(20 * time.Second)
	compaction := map[string]bool{"compaction": true}
	beside := map[string]bool{"compaction": true, "coverage_fold": true}
	other := map[string]bool{"coverage_fold": true}
	for _, c := range []struct {
		name   string
		kinds  func(elapsed time.Duration) map[string]bool
		until  time.Duration
		spends time.Duration
	}{
		{"a compaction run alone for 5m", func(time.Duration) map[string]bool { return compaction }, 5 * time.Minute, 0},
		{"a coverage fold beside the run from 1m", func(elapsed time.Duration) map[string]bool {
			if elapsed <= time.Minute {
				return compaction
			}
			return beside
		}, 5 * time.Minute, 80 * time.Second},
		{"a coverage fold alone", func(time.Duration) map[string]bool { return other }, 5 * time.Minute, 20 * time.Second},
	} {
		t.Run(c.name, func(t *testing.T) {
			budget := identifierSettleBudget{polled: start}
			spent := time.Duration(0)
			for elapsed := 100 * time.Millisecond; elapsed <= c.until; elapsed += 100 * time.Millisecond {
				if budget.spent(start.Add(elapsed), deadline, c.kinds(elapsed)) {
					spent = elapsed
					break
				}
			}
			switch {
			case c.spends == 0 && spent != 0:
				t.Errorf("the settle timed out after %s, want no timeout", spent)
			case c.spends != 0 && (spent < c.spends || spent > c.spends+200*time.Millisecond):
				t.Errorf("the settle timed out after %s, want just past %s", spent, c.spends)
			}
		})
	}
}

// TestIdentifierSweepStartedInsideAWindowFailsIt holds the sweeps' tripwire to the passes its log
// lines say started inside a window: a pass of the document compaction sweep, and one of the
// maintenance sweep, whose tick was due in the window is named, with its sweep, its due moment and
// period, and a pass due before the window, a skipped tick, another lease's pass and a pass due
// after the window are not.
func TestIdentifierSweepStartedInsideAWindowFailsIt(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	window := identifierTimeWindow{Start: start, End: start.Add(20 * time.Second)}
	line := func(logged, msg, attrs string) string {
		return fmt.Sprintf("time=%s level=INFO msg=%q %s\n", logged, msg, attrs)
	}
	output := line("2026-12-16T11:59:50.300Z", "dispatch duty: leased pass ran", "lease=document-compaction due=2026-12-16T11:59:50.000000001Z period=2026-12-16T11:00:00Z") +
		line("2026-12-16T11:59:55.200Z", "dispatch duty: leased pass ran", "lease=suggestion-outcomes due=2026-12-16T11:59:55.000000001Z period=2026-12-16T11:59:00Z") +
		line("2026-12-16T12:00:05.100Z", "dispatch duty: leased pass skipped", "lease=document-compaction due=2026-12-16T12:00:05.000000001Z period=2026-12-16T12:00:00Z") +
		line("2026-12-16T12:00:08.100Z", "dispatch duty: leased pass ran", "lease=block-index due=2026-12-16T12:00:08.000000001Z period=2026-12-16T12:00:00Z") +
		line("2026-12-16T12:00:12.400Z", "dispatch duty: leased pass ran", "lease=document-compaction due=2026-12-16T12:00:12.000000001Z period=2026-12-16T12:00:00Z") +
		line("2026-12-16T12:00:15.300Z", "dispatch duty: leased pass ran", "lease=suggestion-outcomes due=2026-12-16T12:00:15.000000001Z period=2026-12-16T12:00:00Z") +
		line("2026-12-16T12:00:25.100Z", "dispatch duty: leased pass ran", "lease=document-compaction due=2026-12-16T12:00:25.000000001Z period=2026-12-16T12:00:00Z")
	found := identifierSweepsStartedIn(identifierSweepPassesIn(output), window)
	if len(found) != 2 {
		t.Fatalf("the tripwire named %d passes, want the two due inside the window: %q", len(found), found)
	}
	for i, parts := range [][]string{
		{"document compaction sweep", "lease document-compaction", "due at 2026-12-16T12:00:12.000Z", "ended at 2026-12-16T12:00:12.400Z", "period 2026-12-16T12:00:00Z"},
		{"maintenance sweep", "lease suggestion-outcomes", "due at 2026-12-16T12:00:15.000Z", "ended at 2026-12-16T12:00:15.300Z", "period 2026-12-16T12:00:00Z"},
	} {
		for _, part := range parts {
			if !strings.Contains(found[i], part) {
				t.Errorf("finding %q does not name %q", found[i], part)
			}
		}
	}
}

// TestIdentifierCompactionLandingInsideAWindowFailsIt holds the table guard to naming each document
// compaction that wrote between two snapshots, by the writes only a compaction makes: a fold, and
// doc_compaction_owed letting go of a document whose rows stand, by a compaction or by the sweep. An
// append, a rebuild, a document's delete and a prune are not named. The guard names a compaction
// whether the snapshots hold the tables outside their compared set or compare them.
func TestIdentifierCompactionLandingInsideAWindowFailsIt(t *testing.T) {
	t.Parallel()
	folded, appended, rebuilt, deleted, pruned, forgotten := identifierCompactionArtifact(1), identifierCompactionArtifact(2), identifierCompactionArtifact(3), identifierCompactionArtifact(4), identifierCompactionArtifact(5), identifierCompactionArtifact(6)
	before := &identifierDocRows{
		Updates: map[string]map[int64]string{
			folded:    {1: "100", 2: "101", 3: "102"},
			appended:  {1: "110"},
			rebuilt:   {1: "120", 2: "121"},
			deleted:   {1: "130", 2: "131"},
			pruned:    {1: "140", 2: "141", 3: "142"},
			forgotten: {5: "150"},
		},
		Owed: map[string]bool{folded: true, rebuilt: true, deleted: true, forgotten: true},
	}
	after := &identifierDocRows{
		Updates: map[string]map[int64]string{
			folded:    {3: "200"},
			appended:  {1: "110", 2: "210"},
			rebuilt:   {3: "220"},
			pruned:    {1: "140", 2: "141"},
			forgotten: {5: "150"},
		},
		Owed: map[string]bool{appended: true},
	}
	want := []identifierCompactionLanding{
		{Table: "doc_updates", Line: "artifact " + folded + " folded 2 rows below version 3 into it"},
		{Table: "doc_compaction_owed", Line: "doc_compaction_owed let go of artifact " + folded + ", whose rows still stand"},
		{Table: "doc_compaction_owed", Line: "doc_compaction_owed let go of artifact " + forgotten + ", whose rows still stand"},
	}
	if got := identifierCompactionLandings(before, after); !slices.Equal(got, want) {
		t.Fatalf("landings %q, want %q", got, want)
	}
	unlisted := func(updates, owed int64) map[string]identifierTableFingerprint {
		return map[string]identifierTableFingerprint{"doc_updates": {Rows: updates, Versions: fmt.Sprint(updates)}, "doc_compaction_owed": {Rows: owed, Versions: fmt.Sprint(owed)}}
	}
	for _, c := range []struct {
		name          string
		before, after identifierEffectSnapshot
		want          string
	}{
		{
			"outside the compared set",
			identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted(12, 4), DocRows: before},
			identifierEffectSnapshot{Tables: map[string]string{}, Unlisted: unlisted(9, 1), DocRows: after},
			"table doc_updates outside the compared set changed: a document compaction landed between its two snapshots: artifact " + folded + " folded 2 rows below version 3 into it (rows before=12 after=9)",
		},
		{
			"compared",
			identifierEffectSnapshot{Tables: map[string]string{"doc_updates": "a", "doc_compaction_owed": "b"}, Unlisted: map[string]identifierTableFingerprint{}, DocRows: before},
			identifierEffectSnapshot{Tables: map[string]string{"doc_updates": "c", "doc_compaction_owed": "d"}, Unlisted: map[string]identifierTableFingerprint{}, DocRows: after},
			"table doc_updates: a document compaction landed between its two snapshots: artifact " + folded + " folded 2 rows below version 3 into it",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			guard := identifierTableGuard(c.before, c.after)
			if !slices.Contains(guard, c.want) {
				t.Errorf("the guard's findings %q hold no %q", guard, c.want)
			}
			owed := slices.ContainsFunc(guard, func(finding string) bool {
				return strings.Contains(finding, "doc_compaction_owed let go of artifact "+forgotten)
			})
			if !owed {
				t.Errorf("the guard's findings %q do not name the sweep letting go of artifact %s", guard, forgotten)
			}
		})
	}
}

func init() {
	registerIdentifierFamily(identifierFamilyHook{
		Name:        "compaction-run",
		Modes:       []string{idRefModeComplete},
		Implemented: true,
		Run:         runIdentifierCompactionRunFamily,
	})
}

// The compaction-run family's run: identifierCompactionRunDocuments documents, one edited every
// identifierCompactionRunSpacing, in project identifierCompactionRunProject. Each comes due
// identifierCompactMaxTailAge after its edit, its oldest row after its first: rows written before
// a request under the identifierCompactMinRows rule all come due within identifierCompactTail of
// the request, which a capture's 120 s outlasts, so only the tail-age rule can make a run that
// outlasts it. The capture's request is sent identifierCompactionRunLead before the run's first
// due moment.
const (
	identifierCompactionRunProject   = "CMPRUN"
	identifierCompactionRunDocuments = 14
	identifierCompactionRunSpacing   = 10 * time.Second
	identifierCompactionRunLead      = 25 * time.Second
)

// runIdentifierCompactionRunFamily proves on one stack of H, on a database of its own, that a
// request capture sent amid a run of compactions owes none of them and opens its window clear of
// them: the pre-settle before the capture (sendBuiltWitnessed) waits out the whole run, which
// lasts past the capture's own 120 s, and logs that wait on its quiesce-phases line. The stack's
// serving process writes every row through its own routes, so its queue holds each room and
// compacts it at its due moment (identifierCompactionCompactsIn). It then proves that a capture
// sent identifierCompactionEvictionLead after an edit of a document whose two rows the edit's
// room's eviction folds opens after that eviction's compaction has landed, and last that a settle
// notes and waits out each document only an earlier process wrote (runCompactionNotes).
func runIdentifierCompactionRunFamily(t *testing.T, h *identifierRefusalsHarness) {
	stack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-compaction-run", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { stack.stop(t) })
	ctx := context.Background()
	serving, err := stack.servingSince()
	if err != nil {
		t.Fatalf("%s: %v", stack.Role, err)
	}
	capture := func(t *testing.T, agent string) {
		effects := &identifierRequestEffectDelta{}
		ans, _, _, _, _ := stack.sendBuiltWitnessed(t, identifierBuiltRequest{
			Method:           http.MethodGet,
			Path:             "/api/v1/projects/" + identifierCompactionRunProject + "/artifacts",
			Credential:       credPersonalPerson,
			UserAgent:        stack.nextUserAgent(agent),
			inventoryEffects: effects,
		})
		if ans.status != http.StatusOK {
			t.Errorf("%s GET the run's project artifacts: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		// The run's identifiers are synthetic, so the failure's text names no seeded identifier.
		if effects.Failure != nil {
			t.Errorf("%s: the capture failed at %s: %s", stack.Role, effects.Failure.Stage, effects.FailureError)
		}
	}
	reach := func(t *testing.T, what string, at time.Time) {
		t.Helper()
		testwait.Until(t, what+" ("+at.Format(time.RFC3339Nano)+")", func() (time.Time, bool) {
			now := time.Now()
			return now, !now.Before(at)
		})
	}
	t.Run("a-capture-amid-a-run-of-compactions-opens-clear-of-them", func(t *testing.T) {
		identifierInventoryNoWToB(t, "the live proof of the capture's pre-settle runs one stack of the head build")
		stack.ensureSeedProject(t, identifierCompactionRunProject)
		run := make([]string, 0, identifierCompactionRunDocuments)
		began := time.Now()
		for i := range identifierCompactionRunDocuments {
			reach(t, fmt.Sprintf("document %d's moment in the run", i), began.Add(time.Duration(i)*identifierCompactionRunSpacing))
			run = append(run, stack.compactionRunDocument(t, i))
		}
		firstDue := func() time.Duration {
			docs, err := stack.compactionsDue(ctx, serving)
			if err != nil {
				t.Fatalf("%s read the documents' compactions: %v", stack.Role, err)
			}
			dues := make([]time.Duration, 0, len(run))
			for _, artifact := range run {
				in, ok := identifierCompactionCompactsIn(docs[artifact])
				if !ok {
					t.Fatalf("%s: document %s of the run is not one its serving process compacts: %+v", stack.Role, artifact, docs[artifact])
				}
				dues = append(dues, in)
			}
			return slices.Min(dues)
		}
		for first := firstDue(); first > identifierCompactionRunLead; first = firstDue() {
			reach(t, fmt.Sprintf("the moment the run's first compaction, due in %s, is %s away, or 30s on", first, identifierCompactionRunLead), time.Now().Add(min(first-identifierCompactionRunLead, 30*time.Second)))
		}
		capture(t, "compaction-run-capture")
		docs, err := stack.compactionsDue(ctx, serving)
		if err != nil {
			t.Fatalf("%s read the documents' compactions: %v", stack.Role, err)
		}
		for _, artifact := range run {
			if doc, listed := docs[artifact]; listed {
				t.Errorf("%s: document %s of the run still owes a compaction due in %s after the capture, so the capture's window did not open after the run", stack.Role, artifact, doc.DueIn.Round(time.Millisecond))
			}
		}
	})
	t.Run("a-capture-after-an-edit-opens-after-its-rooms-eviction", func(t *testing.T) {
		identifierInventoryNoWToB(t, "the live proof of the capture's pre-settle runs one stack of the head build")
		stack.ensureSeedProject(t, identifierCompactionRunProject)
		artifact := stack.compactionRunDocument(t, identifierCompactionRunDocuments)
		reach(t, fmt.Sprintf("document %s's first edit to be %s old", artifact, identifierRoomIdleTimeout+5*time.Second), time.Now().Add(identifierRoomIdleTimeout+5*time.Second))
		stack.compactionRunEdit(t, artifact, "alpha edited", "alpha edited again")
		edited := time.Now()
		first := func() int64 { return stack.compactionRunFirstRow(t, artifact) }
		before := first()
		docs, err := stack.compactionsDue(ctx, serving)
		if err != nil {
			t.Fatalf("%s read the documents' compactions: %v", stack.Role, err)
		}
		if doc := docs[artifact]; !doc.EvictionFolds {
			t.Fatalf("%s: document %s, edited again %s after its first edit, has no two rows its room's eviction folds: %+v", stack.Role, artifact, identifierRoomIdleTimeout+5*time.Second, doc)
		}
		reach(t, fmt.Sprintf("%s past the edit of document %s", identifierCompactionEvictionLead, artifact), edited.Add(identifierCompactionEvictionLead))
		capture(t, "compaction-run-eviction-capture")
		if after := first(); after == before {
			t.Errorf("%s: document %s's first row is still version %d after the capture sent %s after its edit, so its room's eviction compaction had not landed before the capture's window opened", stack.Role, artifact, before, identifierCompactionEvictionLead)
		}
	})
	t.Run("a-settle-notes-each-document-no-queue-of-its-process-holds", func(t *testing.T) {
		identifierInventoryNoWToB(t, "the live proof of the settle's notes runs one stack of the head build")
		stack.runCompactionNotes(t, ctx)
	})
}

// identifierCompactionNotesAge is how far back the notes step puts the rows of each document it
// has an earlier process write, while no process serves the database: 5 minutes past their due
// moment under the tail age.
const identifierCompactionNotesAge = 20 * time.Minute

// runCompactionNotes is the compaction-run family's proof of the settle's notes
// (identifierCompactionToNote), on its stack: it writes four documents, relaunches the stack's
// process and, while none serves the database, puts three of them identifierCompactionNotesAge
// back, so each reads as an earlier process's and overdue, which no queue of the new process holds.
// With the note removed (identifierCompactionNotes.setOff), the read that notes a document, made as
// T6's load was, leaves every table as it was, and the window that holds that document's
// compaction, landing at that read's first check, names it in its table guard, as T6's did. With
// the note, a document loaded so and one never loaded are both compacted before the window the
// settle readies opens, the latter by the settle's note alone, and the window names neither. Last,
// the window's own edit of the fourth document, which the settle does not note, makes its room's
// eviction fold its older rows inside the window, and the window's table guard names that fold.
func (s *identifierRoleStack) runCompactionNotes(t *testing.T, ctx context.Context) {
	t.Helper()
	s.ensureSeedProject(t, identifierCompactionRunProject)
	removed := s.compactionRunDocument(t, identifierCompactionRunDocuments+1)
	loaded := s.compactionRunDocument(t, identifierCompactionRunDocuments+2)
	unloaded := s.compactionRunDocument(t, identifierCompactionRunDocuments+3)
	edited := s.compactionRunDocument(t, identifierCompactionRunDocuments+4)
	earlier := []string{removed, loaded, unloaded}
	s.relaunch(t, false, func(*dispatchProcess) {
		if _, err := s.Pool.Exec(ctx, `UPDATE doc_updates SET created_at = created_at - make_interval(secs => $2) WHERE artifact_id = ANY($1::uuid[])`, earlier, identifierCompactionNotesAge.Seconds()); err != nil {
			t.Fatalf("%s put the rows of %v %s back: %v", s.Role, earlier, identifierCompactionNotesAge, err)
		}
	})
	serving, err := s.servingSince()
	if err != nil {
		t.Fatalf("%s: %v", s.Role, err)
	}
	docs, err := s.compactionsDue(ctx, serving)
	if err != nil {
		t.Fatalf("%s read the documents' compactions: %v", s.Role, err)
	}
	for _, artifact := range earlier {
		if doc, listed := docs[artifact]; !listed || doc.Written || doc.DueIn >= 0 {
			t.Fatalf("%s: document %s reads %+v (listed %v), want an earlier process's, overdue", s.Role, artifact, doc, listed)
		}
	}
	folds := func(t *testing.T, what, artifact string, from int64, bound time.Duration) {
		t.Helper()
		r4PreparedPoll(t, what, bound, func() (string, bool) {
			at := s.compactionRunFirstRow(t, artifact)
			return fmt.Sprintf("document %s's first row is version %d", artifact, at), at != from
		})
	}
	names := func(landings []identifierCompactionLanding, artifact string) bool {
		return slices.ContainsFunc(landings, func(l identifierCompactionLanding) bool { return strings.Contains(l.Line, artifact) })
	}
	t.Run("t6-with-the-note-removed-lands-inside-the-window", func(t *testing.T) {
		s.compactionNotes.setOff(true)
		defer s.compactionNotes.setOff(false)
		s.quiesce(t, s.Role+" before the T6 load of "+removed)
		quiet, err := captureEffectSnapshotResult(ctx, s.Pool, s.Probes, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		from := s.compactionRunFirstRow(t, removed)
		if err := s.noteCompaction(ctx, removed); err != nil {
			t.Fatalf("%s: %v", s.Role, err)
		}
		read := time.Now()
		after, err := captureEffectSnapshotResult(ctx, s.Pool, s.Probes, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		tables := s.compactionRunTables(t, ctx)
		var uncovered []string
		for _, table := range tables {
			_, compared := after.Tables[table]
			_, held := after.Unlisted[table]
			if !compared && !held {
				uncovered = append(uncovered, table)
			}
		}
		if len(uncovered) != 0 {
			t.Errorf("%s: the snapshots around the note hold no fingerprint of %q, so the check does not cover every table", s.Role, uncovered)
		}
		if changes := identifierSnapshotChanges(quiet, after); len(changes) != 0 {
			t.Errorf("%s: the read that notes document %s wrote rows: %q", s.Role, removed, changes)
		} else {
			t.Logf("note: the read that notes document %s left each of the %d tables of %s's schema public as it was: %d compared by every row, %d by the count and the ctid and xmin of every row version (identifierTableFingerprint)", removed, len(tables), s.Role, len(after.Tables), len(after.Unlisted))
		}
		label := s.Role + " window around the T6 load's compaction of " + removed
		s.openWindowWithin(t, label, identifierCompactTail+identifierCompactionGrace)
		before := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		folds(t, "the T6 load's compaction of document "+removed, removed, from, time.Until(read.Add(identifierCompactTail+identifierCompactionGrace)))
		s.quiesce(t, s.Role+" closing "+label)
		closed := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		landings := identifierCompactionLandings(before.DocRows, closed.DocRows)
		if !names(landings, removed) {
			t.Errorf("control: with the settle's note removed, the window that held document %s's compaction names no landing of it (%q), so it does not show T6's failure", removed, landings)
			return
		}
		t.Logf("control (note removed): the window's table guard names document %s's compaction, as T6's did: %q", removed, landings)
	})
	t.Run("an-overdue-document-is-compacted-before-the-window-opens", func(t *testing.T) {
		from := map[string]int64{loaded: s.compactionRunFirstRow(t, loaded), unloaded: s.compactionRunFirstRow(t, unloaded)}
		s.compactionRunRead(t, loaded)
		label := s.Role + " window after the settle's notes of " + loaded + " and " + unloaded
		s.openWindow(t, label)
		before := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		for _, artifact := range []string{loaded, unloaded} {
			if at := s.compactionRunFirstRow(t, artifact); at == from[artifact] {
				t.Errorf("%s: document %s's first row is still version %d when the window opens, so the settle did not wait out its compaction", s.Role, artifact, at)
			}
		}
		s.quiesce(t, s.Role+" closing "+label)
		closed := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		landings := identifierCompactionLandings(before.DocRows, closed.DocRows)
		for _, artifact := range []string{loaded, unloaded} {
			if names(landings, artifact) {
				t.Errorf("%s: the window names document %s's compaction: %q", s.Role, artifact, landings)
			}
		}
		t.Logf("note: documents %s (loaded as T6's was) and %s (never loaded, noted by the settle alone) were compacted before the window opened, which names %d landings", loaded, unloaded, len(landings))
	})
	t.Run("a-compaction-the-windows-own-request-causes-stays-inside", func(t *testing.T) {
		evicted := identifierRoomIdleTimeout + identifierRoomIdleSweep + identifierRoomEvictionSlack
		label := s.Role + " window of the edit of " + edited
		s.openWindowWithin(t, label, evicted+time.Minute)
		if s.compactionNotes.holds(edited) {
			t.Errorf("%s: the settle noted document %s, whose compaction only the window's own request causes", s.Role, edited)
		}
		before := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		from := s.compactionRunFirstRow(t, edited)
		s.compactionRunEdit(t, edited, "alpha edited", "alpha edited again")
		folds(t, "the eviction of the edited room of document "+edited, edited, from, evicted+identifierCompactionSlack)
		s.quiesce(t, s.Role+" closing "+label)
		closed := captureEffectSnapshot(t, ctx, s.Pool, s.Probes, nil)
		landings := identifierCompactionLandings(before.DocRows, closed.DocRows)
		if !names(landings, edited) {
			t.Errorf("control: the window whose own edit of document %s made its room's eviction fold names no landing of it (%q)", edited, landings)
			return
		}
		t.Logf("control (request-caused): the compaction the window's own edit caused stays inside it, and its table guard names it: %q", landings)
	})
}

// identifierSnapshotChanges is a line for each table two snapshots of one stack hold different
// rows of, compared or not, and for each document compaction between them, recording nothing.
func identifierSnapshotChanges(before, after identifierEffectSnapshot) []string {
	var out []string
	for _, table := range sortedMapKeys(before.Tables, after.Tables) {
		if before.Tables[table] != after.Tables[table] {
			out = append(out, "table "+table+" changed")
		}
	}
	for _, change := range identifierCompactionChanges(identifierUnlistedTableChanges(before, after), identifierCompactionLandings(before.DocRows, after.DocRows)) {
		out = append(out, change.message())
	}
	return out
}

// compactionRunFirstRow is the version of document artifact's oldest stored row, which a compaction
// moves up.
func (s *identifierRoleStack) compactionRunFirstRow(t *testing.T, artifact string) int64 {
	t.Helper()
	var version int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT min(version) FROM doc_updates WHERE artifact_id = $1::uuid`, artifact).Scan(&version); err != nil {
		t.Fatalf("%s read document %s's first row: %v", s.Role, artifact, err)
	}
	return version
}

// compactionRunTables is every table of the stack's database outside the system schemas as the
// guards name one (identifierGuardedTable), a partitioned table by its root's name and none of its
// partitions, named as a snapshot names a table of schema public, schema-qualified elsewhere.
func (s *identifierRoleStack) compactionRunTables(t *testing.T, ctx context.Context) []string {
	t.Helper()
	rows, err := s.Pool.Query(ctx, `
		SELECT CASE WHEN n.nspname = 'public' THEN c.relname ELSE n.nspname || '.' || c.relname END
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE `+identifierGuardedTable+` AND n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg\_toast%'
		ORDER BY 1`)
	if err != nil {
		t.Fatalf("%s list the database's tables: %v", s.Role, err)
	}
	defer rows.Close()
	var tables []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatalf("%s list the database's tables: %v", s.Role, err)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s list the database's tables: %v", s.Role, err)
	}
	return tables
}

// compactionRunRead reads document artifact's text as the shared agent, which loads it as a request
// of the compaction-run family's, not a settle's.
func (s *identifierRoleStack) compactionRunRead(t *testing.T, artifact string) {
	t.Helper()
	path := "/api/v1/artifacts/" + artifact + "/text"
	h := s.credentialHeaders(t, credSharedAgent, http.MethodGet, path)
	h.Set("User-Agent", s.nextUserAgent("compaction-run-load"))
	if ans := doHTTPRequest(t, s.DirectHTTP, http.MethodGet, s.Process.url(path), idRefCanonicalHost, h, ""); ans.status != http.StatusOK {
		t.Fatalf("%s GET %s: status=%d", s.Role, path, ans.status)
	}
}

// identifierCompactionEvictionLead is how long after the edit the eviction step sends its capture:
// the edit's room's eviction may come from identifierRoomIdleTimeout after it, within the capture's
// pre-settle lead, and its window, at most a window's bound long, would close before that eviction
// if no settle waited for it.
const identifierCompactionEvictionLead = 30 * time.Second

// compactionRunPost sends one POST of the compaction-run family through Dispatch's own routes as
// kind, failing t on any status but want.
func (s *identifierRoleStack) compactionRunPost(t *testing.T, kind identifierCredentialKind, path string, body map[string]any, want ...int) httpAnswer {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("%s marshal %s: %v", s.Role, path, err)
	}
	h := s.credentialHeaders(t, kind, http.MethodPost, path)
	h.Set("User-Agent", s.nextUserAgent("compaction-run-seed"))
	ans := doHTTPRequest(t, s.DirectHTTP, http.MethodPost, s.Process.url(path), idRefCanonicalHost, h, string(raw))
	if !slices.Contains(want, ans.status) {
		t.Fatalf("%s POST %s: status=%d want %v body=%s", s.Role, path, ans.status, want, string(ans.body))
	}
	return ans
}

// compactionRunEdit replaces find with with in the compaction-run family's document artifact,
// through the document's room (POST /api/v1/artifacts/{id}/edits), which gives it a row.
func (s *identifierRoleStack) compactionRunEdit(t *testing.T, artifact, find, with string) {
	t.Helper()
	s.compactionRunPost(t, credPersonalPerson, "/api/v1/artifacts/"+artifact+"/edits", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": find, "with": with}},
		"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusOK, http.StatusCreated)
}

// compactionRunDocument writes document n of the compaction-run family's run through Dispatch's
// own routes: it creates the document in the run's project and edits it once, which gives it a
// row after its first, and answers its artifact id.
func (s *identifierRoleStack) compactionRunDocument(t *testing.T, n int) string {
	t.Helper()
	created := s.compactionRunPost(t, credSharedAgent, "/api/v1/projects/"+identifierCompactionRunProject+"/artifacts", map[string]any{
		"name":    fmt.Sprintf("compaction-run-%02d.md", n),
		"content": "# Compaction run\n\nalpha beta\n",
		"actor":   map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	}, http.StatusCreated)
	var doc struct {
		ID       string `json:"id"`
		Artifact *struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created.body, &doc); err != nil {
		t.Fatalf("%s decode the run's document %d: %v (body=%s)", s.Role, n, err, string(created.body))
	}
	if doc.Artifact != nil && doc.Artifact.ID != "" {
		doc.ID = doc.Artifact.ID
	}
	if doc.ID == "" {
		t.Fatalf("%s: the run's document %d answered no id: %s", s.Role, n, string(created.body))
	}
	s.compactionRunEdit(t, doc.ID, "alpha beta", "alpha edited")
	return doc.ID
}
