//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// identifierCompactionSlack is how far apart two reads may put one compaction's due moment: each
// adds the database's dueIn to the harness's clock at its own read, so the two differ by the
// read's latency. A due moment later than the one first read by more than this is a later
// compaction: the first has folded the rows it was due for.
const identifierCompactionSlack = time.Second

// identifierCompactionWait is a settle's wait for the document compactions due within its lead
// (identifierCompactionOwed). Each compaction it starts waiting for must land by its own due
// moment plus identifierCompactionGrace, its due moment the time of the read that first found it
// owed plus the dueIn that read gave. The whole wait must end by the latest due moment of any
// document at its first read plus the grace: no request runs during a settle, so no document is
// written that a compaction could come due for later. A compaction has landed once its document
// leaves the reading, or comes due again later than the moment the wait recorded.
type identifierCompactionWait struct {
	lead  time.Duration
	bound time.Time
	owed  map[string]time.Time
}

func newIdentifierCompactionWait(lead time.Duration) *identifierCompactionWait {
	return &identifierCompactionWait{lead: lead, owed: map[string]time.Time{}}
}

// identifierCompactionMoment is how a compaction's failure names a moment: UTC to the millisecond.
func identifierCompactionMoment(at time.Time) string {
	return at.UTC().Format("2006-01-02T15:04:05.000Z")
}

// observe takes one reading of compactionsDue, each document's dueIn read at now, and answers a
// busy reason for each compaction still owed, by artifact, or the failure of the first bound the
// wait has passed, naming the documents.
func (w *identifierCompactionWait) observe(now time.Time, due map[string]time.Duration) ([]string, error) {
	if w.bound.IsZero() {
		latest := now
		for _, dueIn := range due {
			if at := now.Add(dueIn); at.After(latest) {
				latest = at
			}
		}
		w.bound = latest.Add(identifierCompactionGrace)
	}
	for artifact, at := range w.owed {
		if dueIn, listed := due[artifact]; !listed || now.Add(dueIn).After(at.Add(identifierCompactionSlack)) {
			delete(w.owed, artifact)
		}
	}
	for artifact, dueIn := range due {
		if _, waiting := w.owed[artifact]; !waiting && identifierCompactionOwed(dueIn, w.lead) {
			w.owed[artifact] = now.Add(dueIn)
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
		return nil, fmt.Errorf("the compaction wait passed %s, the latest due moment of any document at its start plus the %s grace, and still owes: %s",
			identifierCompactionMoment(w.bound), identifierCompactionGrace, strings.Join(owed, "; "))
	}
	busy := make([]string, len(artifacts))
	for i, artifact := range artifacts {
		busy[i] = fmt.Sprintf("doc compaction of artifact %s due in %s", artifact, w.owed[artifact].Sub(now).Round(time.Millisecond))
	}
	return busy, nil
}

// identifierAwaitCompactions reads each document's dueIn (read) until no compaction is owed within
// lead (identifierCompactionWait), pausing between reads by clock, and answers how long it waited,
// zero where its first read owed none, or the failure of the first bound passed.
func identifierAwaitCompactions(lead time.Duration, clock identifierDrainClock, read func() (map[string]time.Duration, error)) (time.Duration, error) {
	wait := newIdentifierCompactionWait(lead)
	began := clock.now()
	for reads := 0; ; reads++ {
		due, err := read()
		if err != nil {
			return clock.now().Sub(began), fmt.Errorf("read the document compactions due: %w", err)
		}
		owed, err := wait.observe(clock.now(), due)
		if err != nil {
			return clock.now().Sub(began), err
		}
		if len(owed) == 0 {
			if reads == 0 {
				return 0, nil
			}
			return clock.now().Sub(began), nil
		}
		clock.pause()
	}
}

// identifierCompactionStandIn is one document of a stand-in compaction schedule: listed from
// written, due at due, and gone from the reading from compacted on, or never where compacted is
// zero.
type identifierCompactionStandIn struct {
	artifact                string
	written, due, compacted time.Time
}

// identifierCompactionReading is the stand-in schedule's reading at now, as compactionsDue reads
// the database: the dueIn of each document listed then.
func identifierCompactionReading(now time.Time, docs []identifierCompactionStandIn) map[string]time.Duration {
	due := map[string]time.Duration{}
	for _, d := range docs {
		if now.Before(d.written) || (!d.compacted.IsZero() && !now.Before(d.compacted)) {
			continue
		}
		due[d.artifact] = d.due.Sub(now)
	}
	return due
}

// identifierCompactionTestClock is a drain clock that starts at start and moves by step at each
// pause, and the time it stands at.
func identifierCompactionTestClock(start time.Time, step time.Duration) (*time.Time, identifierDrainClock) {
	now := start
	return &now, identifierDrainClock{now: func() time.Time { return now }, pause: func() { now = now.Add(step) }}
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
	docs := []identifierCompactionStandIn{{artifact: identifierCompactionArtifact(1), written: start, due: start.Add(10 * time.Second)}}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]time.Duration, error) {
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
		docs = append(docs, identifierCompactionStandIn{artifact: identifierCompactionArtifact(i), written: start, due: due, compacted: due.Add(200 * time.Millisecond)})
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]time.Duration, error) {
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
// bound: documents written while it waits, each owed before the one before it lands, keep it busy
// past the latest due moment of any document at its start plus identifierCompactionGrace, and it
// fails there naming the one still owed, though that one's own bound is still ahead.
func TestIdentifierCompactionWaitFailsADocumentWrittenDuringTheSettle(t *testing.T) {
	t.Parallel()
	start := identifierCompactionTestStart
	now, clock := identifierCompactionTestClock(start, 100*time.Millisecond)
	at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
	docs := []identifierCompactionStandIn{
		{artifact: identifierCompactionArtifact(1), written: at(0), due: at(20), compacted: at(20)},
		{artifact: identifierCompactionArtifact(2), written: at(15), due: at(45), compacted: at(45)},
		{artifact: identifierCompactionArtifact(3), written: at(40), due: at(70), compacted: at(70)},
		{artifact: identifierCompactionArtifact(4), written: at(65), due: at(95), compacted: at(95)},
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]time.Duration, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err == nil {
		t.Fatalf("a compaction of a document written during the wait, due past its outer bound, ended the wait after %s with no failure", waited)
	}
	for _, part := range []string{"passed 2026-12-16T12:01:20.000Z", "artifact " + docs[3].artifact + " due at 2026-12-16T12:01:35.000Z"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("failure %q does not name %q", err, part)
		}
	}
	if got, want := now.Sub(start), 80*time.Second; got < want || got > want+time.Second {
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
	docs := []identifierCompactionStandIn{
		{artifact: artifact, written: start, due: start.Add(10 * time.Second), compacted: start.Add(10 * time.Second)},
		{artifact: artifact, written: start.Add(10 * time.Second), due: start.Add(100 * time.Second), compacted: start.Add(100 * time.Second)},
		{artifact: identifierCompactionArtifact(2), written: start, due: start.Add(300 * time.Second), compacted: start.Add(300 * time.Second)},
	}
	waited, err := identifierAwaitCompactions(30*time.Second, clock, func() (map[string]time.Duration, error) {
		return identifierCompactionReading(*now, docs), nil
	})
	if err != nil {
		t.Fatalf("the wait failed after %s: %v", waited, err)
	}
	if want := 10 * time.Second; waited < want || waited > want+time.Second {
		t.Errorf("the wait ended after %s, want once the first compaction landed, %s", waited, want)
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
// lasts past the capture's own 120 s, and logs that wait on its quiesce-phases line. Dispatch's
// own process writes every row, so it notes each room and compacts it at its due moment.
func runIdentifierCompactionRunFamily(t *testing.T, h *identifierRefusalsHarness) {
	stack := startIdentifierRoleStackWith(t, h.Inputs.Head.Role+"-compaction-run", h.Inputs.Head, h.Rig, identifierStackOptions{DatabaseURL: storetest.Empty(t)})
	t.Cleanup(func() { stack.stop(t) })
	t.Run("a-capture-amid-a-run-of-compactions-opens-clear-of-them", func(t *testing.T) {
		identifierInventoryNoWToB(t, "the live proof of the capture's pre-settle runs one stack of the head build")
		ctx := context.Background()
		stack.ensureSeedProject(t, identifierCompactionRunProject)
		run := make([]string, 0, identifierCompactionRunDocuments)
		began := time.Now()
		for i := range identifierCompactionRunDocuments {
			time.Sleep(time.Until(began.Add(time.Duration(i) * identifierCompactionRunSpacing)))
			run = append(run, stack.compactionRunDocument(t, i))
		}
		firstDue := func() time.Duration {
			due, err := stack.compactionsDue(ctx)
			if err != nil {
				t.Fatalf("%s read the documents' compactions: %v", stack.Role, err)
			}
			dues := make([]time.Duration, 0, len(run))
			for _, artifact := range run {
				dueIn, listed := due[artifact]
				if !listed {
					t.Fatalf("%s: document %s of the run holds no row after its first", stack.Role, artifact)
				}
				dues = append(dues, dueIn)
			}
			return slices.Min(dues)
		}
		for first := firstDue(); first > identifierCompactionRunLead; first = firstDue() {
			time.Sleep(min(first-identifierCompactionRunLead, 30*time.Second))
		}
		effects := &identifierRequestEffectDelta{}
		ans, _, _, _, _ := stack.sendBuiltWitnessed(t, identifierBuiltRequest{
			Method:           http.MethodGet,
			Path:             "/api/v1/projects/" + identifierCompactionRunProject,
			Credential:       credPersonalPerson,
			UserAgent:        stack.nextUserAgent("compaction-run-capture"),
			inventoryEffects: effects,
		})
		if ans.status != http.StatusOK {
			t.Errorf("%s GET the run's project: status=%d body=%s", stack.Role, ans.status, string(ans.body))
		}
		// The run's identifiers are synthetic, so the failure's text names no seeded identifier.
		if effects.Failure != nil {
			t.Errorf("%s: the capture failed at %s: %s", stack.Role, effects.Failure.Stage, effects.FailureError)
		}
		due, err := stack.compactionsDue(ctx)
		if err != nil {
			t.Fatalf("%s read the documents' compactions: %v", stack.Role, err)
		}
		for _, artifact := range run {
			if dueIn, listed := due[artifact]; listed {
				t.Errorf("%s: document %s of the run still owes a compaction due in %s after the capture, so the capture's window did not open after the run", stack.Role, artifact, dueIn.Round(time.Millisecond))
			}
		}
	})
}

// compactionRunDocument writes document n of the compaction-run family's run through Dispatch's
// own routes: it creates the document in the run's project and edits it once, which gives it a
// row after its first, and answers its artifact id.
func (s *identifierRoleStack) compactionRunDocument(t *testing.T, n int) string {
	t.Helper()
	send := func(kind identifierCredentialKind, path string, body map[string]any, want ...int) httpAnswer {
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
	actor := map[string]string{"kind": "session", "id": idRefSharedAgentSess}
	created := send(credSharedAgent, "/api/v1/projects/"+identifierCompactionRunProject+"/artifacts", map[string]any{
		"name":    fmt.Sprintf("compaction-run-%02d.md", n),
		"content": "# Compaction run\n\nalpha beta\n",
		"actor":   actor,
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
	send(credPersonalPerson, "/api/v1/artifacts/"+doc.ID+"/edits", map[string]any{
		"ops":   []map[string]any{{"op": "replace", "find": "alpha beta", "with": "alpha edited"}},
		"actor": actor,
	}, http.StatusOK, http.StatusCreated)
	return doc.ID
}
