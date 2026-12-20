package daemon

// The readers of the admission-pass load rig (admission_load_live_test.go, which
// scripts/e2e/admission-pass-load.sh runs): what the rig reads of the daemon's JSON log, of
// GET /legion/v1/state's consumers and of pg_stat_statements.

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

// The messages of the log lines the rig reads, as the daemon writes them.
const (
	// loadPassMsg is admission's line for each pass it ran, once the pass's transaction committed
	// (admit's logPass).
	loadPassMsg = "admission: pass"
	// loadOwedFailedMsg is the owed-pass timer's line for an apply of the owed pass that failed
	// (wakeForOwedPasses).
	loadOwedFailedMsg = "admission: the owed pass failed; the pass stays owed"
	// loadCompletionMsg is the completion route's line for each answer (api's handoffComplete).
	loadCompletionMsg = "api: handoff completion answered"
	// loadBehindMsg is intake's line for a durable consumer behind its stream (intake's lagWatch).
	loadBehindMsg = "intake: a durable consumer is behind its stream; every event it has not reached yet waits for it"
	// loadListenerOldMsg is the idle release's refusal for an old listener report (wake.go's
	// listenerLive).
	loadListenerOldMsg = "idle release: the Envoy listener's newest report is too old to release a pod on; a released pod would not be woken by a role or agent message"
	// The base arm's stage sample calibrates handler cost at X; the head supplies no such sample.
	loadStageMsg = "intake: fact stage timing"
	// loadRefreshMsg is the line of each timed read of the live records, which only a tree with
	// temporary instrumentation writes (a base through LOAD_BASE_PATCH); a head without it writes
	// none, and its run reads no refresh.
	loadRefreshMsg = "daemon: live records refresh timing (temporary)"
	// loadTurnHolderMsg is the line of each fact that held the fact turn long, which the rig's
	// temporary turn patch adds (scripts/e2e/admission-pass-load-turn-holder.patch).
	loadTurnHolderMsg = "intake: a fact held the fact turn (temporary)"
	// loadRankReadMsg is the line of each ask the rank reader took, which the rig's temporary rank
	// patch adds (scripts/e2e/admission-pass-load-rank-reader.patch).
	loadRankReadMsg = "delivery rank: a read (temporary)"
	// loadConfirmFailedMsg is the workflow runtime's line for a task confirmation whose apply failed
	// (workflow_supervision.go's taskConfirmed), which it drops for the next tick to decide.
	loadConfirmFailedMsg = "apply the confirmation of a task"
	// loadWaitsMsg is admission's line naming what one issue waits on (admit's logWaits).
	loadWaitsMsg = "admission waits for what this issue waits on"
	// loadRankFallbackMsg opens the line a daemon writes when Dispatch serves no delivery-rank
	// route (delivery_rank.go): a run whose daemon writes it never read a rank, so it is not run.
	loadRankFallbackMsg = "delivery rank fallback: Dispatch serves no delivery-rank route"
	// loadOpenedRunsMsg is the boot's line for the runs it opened that no start of this release
	// counted (internal/daemon's openUncountedRuns), with their count.
	loadOpenedRunsMsg = "opened the runs a start of an earlier release began"
	// loadCutoverRepairMsg opens the boot's line of the cutover merger repair (workflow's
	// cutoverMergerRepair), which goes on with the count of mergers it owed a start;
	// loadCutoverDuplicate ends the line of a boot that took the repair as a duplicate, since an
	// earlier boot ran it (internal/daemon's repairCutoverMergers).
	loadCutoverRepairMsg = "cutover merger repair: owed a start to "
	loadCutoverDuplicate = "; the repair ran at an earlier boot"
	// loadNotStoredMsg is intake's line for a delivered Dispatch fact it dropped because its
	// read-back found no event Dispatch stores of its event_id, or because its event_id names none
	// (intake's dropNotStored): load the rig published that the daemon never applied.
	loadNotStoredMsg = intake.DispatchEventNotStoredLine
)

// loadLine is one line of the daemon's JSON log: its time, level and message, and each attribute
// as the handler wrote it.
type loadLine struct {
	Time  time.Time
	Level string
	Msg   string
	attrs map[string]json.RawMessage
}

// readLoadLine decodes one line of the daemon's JSON log (slog's JSON handler: time, level, msg
// and the attributes beside them).
func readLoadLine(text []byte) (loadLine, error) {
	var attrs map[string]json.RawMessage
	if err := json.Unmarshal(text, &attrs); err != nil {
		return loadLine{}, fmt.Errorf("decode the log line: %w", err)
	}
	var line loadLine
	for _, field := range []struct {
		name string
		into any
	}{{"time", &line.Time}, {"level", &line.Level}, {"msg", &line.Msg}} {
		raw, ok := attrs[field.name]
		if !ok {
			return loadLine{}, fmt.Errorf("the log line has no %s: %s", field.name, text)
		}
		if err := json.Unmarshal(raw, field.into); err != nil {
			return loadLine{}, fmt.Errorf("decode the log line's %s: %w", field.name, err)
		}
	}
	line.attrs = attrs
	return line, nil
}

// field decodes the attribute name into into, failing where the line has none.
func (l loadLine) field(name string, into any) error {
	raw, ok := l.attrs[name]
	if !ok {
		return fmt.Errorf("the %q line of %s has no %s", l.Msg, l.Time.Format(time.RFC3339Nano), name)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("decode %s of the %q line of %s: %w", name, l.Msg, l.Time.Format(time.RFC3339Nano), err)
	}
	return nil
}

// fields decodes each named attribute, the first failure ending the read.
func (l loadLine) fields(named map[string]any) error {
	for name, into := range named {
		if err := l.field(name, into); err != nil {
			return err
		}
	}
	return nil
}

// has says whether the line carries the attribute name.
func (l loadLine) has(name string) bool {
	_, ok := l.attrs[name]
	return ok
}

// loadPass is one `admission: pass` line: the fact that ran the pass, whether it was the owed
// pass, when it began and its duration to its commit, the owed count it paid, the reads of the
// project it made, whether the pause stopped it, and what it admitted and released.
type loadPass struct {
	At       time.Time
	Fact     string
	Owed     bool
	Began    time.Time
	Duration time.Duration
	Paid     uint64
	Reads    int
	Paused   bool
	Admitted int
	Released int
}

// Ended is when the pass committed: its beginning and its duration.
func (p loadPass) Ended() time.Time { return p.Began.Add(p.Duration) }

func (l loadLine) pass() (loadPass, error) {
	p := loadPass{At: l.Time}
	err := l.fields(map[string]any{"fact": &p.Fact, "owed": &p.Owed, "began": &p.Began, "duration": &p.Duration,
		"paid": &p.Paid, "reads": &p.Reads, "paused": &p.Paused, "admitted": &p.Admitted, "released": &p.Released})
	return p, err
}

// loadOwedFailure is one line of a failed apply of the owed pass: the error and the failures in a
// row it counts.
type loadOwedFailure struct {
	At       time.Time
	Error    string
	Failures int
}

func (l loadLine) owedFailure() (loadOwedFailure, error) {
	f := loadOwedFailure{At: l.Time}
	err := l.fields(map[string]any{"error": &f.Error, "failures": &f.Failures})
	return f, err
}

// loadCompletion is one completion route answer: the issue, role and claim of its grant, the
// record it named, the status and refusal code it was answered with, and, where the line carries
// them (a release that writes them), took, from the request's arrival to its answer, and started,
// the next step's worker its own fact queued.
type loadCompletion struct {
	At         time.Time
	Issue      string
	Role       string
	Claim      string
	HandoffID  string
	Status     int
	Code       string
	Took       time.Duration
	HasTook    bool
	Started    string
	HasStarted bool
}

func (l loadLine) completion() (loadCompletion, error) {
	c := loadCompletion{At: l.Time, HasTook: l.has("took"), HasStarted: l.has("started")}
	named := map[string]any{"issue": &c.Issue, "role": &c.Role, "claim": &c.Claim, "handoffId": &c.HandoffID,
		"status": &c.Status, "code": &c.Code}
	if c.HasTook {
		named["took"] = &c.Took
	}
	if c.HasStarted {
		named["started"] = &c.Started
	}
	err := l.fields(named)
	return c, err
}

// loadBehind is one line of a durable consumer behind its stream: how far behind the message it
// reached was, how many wait behind it, and where it stands.
type loadBehind struct {
	At            time.Time
	Consumer      string
	BehindSeconds int64
	Pending       uint64
	Delivered     int
	Subject       string
	StreamSeq     uint64
	PublishedAt   time.Time
}

func (l loadLine) behind() (loadBehind, error) {
	b := loadBehind{At: l.Time}
	err := l.fields(map[string]any{"consumer": &b.Consumer, "behindSeconds": &b.BehindSeconds, "pending": &b.Pending,
		"delivered": &b.Delivered, "subject": &b.Subject, "stream_seq": &b.StreamSeq, "published_at": &b.PublishedAt})
	return b, err
}

// loadListenerOld is one refusal of the idle release for an old listener report: the report's
// time, its age and the window it was held to.
type loadListenerOld struct {
	At       time.Time
	Reported time.Time
	Age      time.Duration
	Window   time.Duration
}

func (l loadLine) listenerOld() (loadListenerOld, error) {
	o := loadListenerOld{At: l.Time}
	var age, window string
	if err := l.fields(map[string]any{"reported": &o.Reported, "age": &age, "window": &window}); err != nil {
		return o, err
	}
	var err error
	if o.Age, err = time.ParseDuration(age); err != nil {
		return o, fmt.Errorf("the idle release's age %q: %w", age, err)
	}
	if o.Window, err = time.ParseDuration(window); err != nil {
		return o, fmt.Errorf("the idle release's window %q: %w", window, err)
	}
	return o, nil
}

// loadRefresh is one timed read of the live records (loadRefreshMsg): the wait for the fact
// lock, the read, and the time the lock was held.
type loadRefresh struct {
	At       time.Time
	LockWait time.Duration
	Read     time.Duration
	Held     time.Duration
	Failed   bool
}

func (l loadLine) refresh() (loadRefresh, error) {
	r := loadRefresh{At: l.Time}
	err := l.fields(map[string]any{"lock_wait": &r.LockWait, "read": &r.Read, "held": &r.Held, "failed": &r.Failed})
	return r, err
}

type loadStage struct {
	At       time.Time
	Consumer string
	Fact     string
	Outcome  string
	Handler  time.Duration
	LockWait time.Duration
	TurnWait time.Duration
	Total    time.Duration
}

func (l loadLine) stage() (loadStage, error) {
	s := loadStage{At: l.Time}
	err := l.fields(map[string]any{"consumer": &s.Consumer, "fact": &s.Fact, "outcome": &s.Outcome,
		"handler": &s.Handler, "lock_wait": &s.LockWait, "turn_wait": &s.TurnWait, "total": &s.Total})
	return s, err
}

// dispatchStageHandlers is the handler durations of applied Dispatch issue stage lines in stages,
// within [from, to] where either bound is non-zero.
func dispatchStageHandlers(stages []loadStage, consumer, fact string, from, to time.Time) []time.Duration {
	var found []time.Duration
	for _, s := range stages {
		if s.Consumer != consumer || s.Fact != fact || s.Outcome != "applied" {
			continue
		}
		if !from.IsZero() && s.At.Before(from) {
			continue
		}
		if !to.IsZero() && s.At.After(to) {
			continue
		}
		found = append(found, s.Handler)
	}
	return found
}

// medianDuration is the median of values in seconds, 0 for none.
func medianDuration(values []time.Duration) float64 {
	if len(values) == 0 {
		return 0
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	if len(sorted)%2 == 1 {
		return sorted[len(sorted)/2].Seconds()
	}
	return (sorted[len(sorted)/2-1].Seconds() + sorted[len(sorted)/2].Seconds()) / 2
}

// loadTurnHold is one fact that held the fact turn long (loadTurnHolderMsg): the fact's type, its
// source and event id, how long it held the turn, its wait for the fact lock, each handler's
// time, named by the handler's Go type, and its settle's time.
type loadTurnHold struct {
	At       time.Time
	Fact     string
	Source   string
	EventID  string
	Held     time.Duration
	LockWait time.Duration
	Handlers []loadTurnHandler
	Settle   time.Duration
}

// loadTurnHandler is one handler's time on a fact that held the turn long.
type loadTurnHandler struct {
	Handler string        `json:"handler"`
	Took    time.Duration `json:"took"`
}

func (l loadLine) turnHold() (loadTurnHold, error) {
	h := loadTurnHold{At: l.Time}
	err := l.fields(map[string]any{"fact": &h.Fact, "source": &h.Source, "event_id": &h.EventID, "held": &h.Held,
		"lock_wait": &h.LockWait, "handlers": &h.Handlers, "settle": &h.Settle})
	return h, err
}

// String names the hold for a TURNS line: the fact, its event, and its times in seconds.
func (h loadTurnHold) String() string {
	parts := []string{fmt.Sprintf("lock %.3fs", h.LockWait.Seconds())}
	for _, handler := range h.Handlers {
		parts = append(parts, fmt.Sprintf("%s %.3fs", handler.Handler, handler.Took.Seconds()))
	}
	parts = append(parts, fmt.Sprintf("settle %.3fs", h.Settle.Seconds()))
	return fmt.Sprintf("%s %s/%s at %s held %.3fs (%s)", h.Fact, h.Source, h.EventID, h.At.UTC().Format(time.RFC3339Nano), h.Held.Seconds(),
		strings.Join(parts, ", "))
}

// longestTurnHolds is the n holds of holds that held the turn longest, longest first.
func longestTurnHolds(holds []loadTurnHold, n int) []loadTurnHold {
	sorted := slices.Clone(holds)
	slices.SortStableFunc(sorted, func(a, b loadTurnHold) int { return cmp.Compare(b.Held, a.Held) })
	return sorted[:min(n, len(sorted))]
}

// loadConfirmFailure is one task confirmation whose apply failed (loadConfirmFailedMsg): the
// claim it confirmed and the error.
type loadConfirmFailure struct {
	At    time.Time
	Claim string
	Error string
}

func (l loadLine) confirmFailure() (loadConfirmFailure, error) {
	f := loadConfirmFailure{At: l.Time}
	err := l.fields(map[string]any{"claim": &f.Claim, "error": &f.Error})
	return f, err
}

// confirmationsSettled is whether every claim of unconfirmed, whose task confirmation has not
// committed since the boot at booted, had it fail since then (a loadConfirmFailedMsg line naming
// the claim after booted), and whether no confirmation failed in the 5 s before now. The workflow
// runtime drops a failed confirmation for the next tick to decide, so a claim whose confirmation
// failed is as settled as one whose confirmation committed.
func confirmationsSettled(unconfirmed []string, failures []loadConfirmFailure, booted, now time.Time) bool {
	failed := map[string]bool{}
	for _, f := range failures {
		if !f.At.After(booted) {
			continue
		}
		if f.At.After(now.Add(-5 * time.Second)) {
			return false
		}
		failed[f.Claim] = true
	}
	for _, claim := range unconfirmed {
		if !failed[claim] {
			return false
		}
	}
	return true
}

// loadRankRead is one ask the rank reader took (loadRankReadMsg), written once the read's fact
// applied: the ask's id, when the ask committed, when the reader took it, the fetch's duration,
// whether Dispatch answered or why the read is unread, whether admission took the answer, and the
// reader's failures and the backoff it kept after it.
type loadRankRead struct {
	At       time.Time     `json:"at"`
	Ask      uint64        `json:"ask"`
	Asked    time.Time     `json:"asked"`
	Took     time.Time     `json:"took"`
	Fetch    time.Duration `json:"fetch"`
	Answered bool          `json:"answered"`
	Unread   string        `json:"unread,omitempty"`
	Taken    bool          `json:"taken"`
	Failures int           `json:"failures"`
	Backoff  time.Duration `json:"backoff"`
}

func (l loadLine) rankRead() (loadRankRead, error) {
	r := loadRankRead{At: l.Time}
	var fetchMs, backoffMs int64
	err := l.fields(map[string]any{"ask": &r.Ask, "asked": &r.Asked, "took": &r.Took, "fetch_ms": &fetchMs, "answered": &r.Answered,
		"unread": &r.Unread, "taken": &r.Taken, "failures": &r.Failures, "backoff_ms": &backoffMs})
	r.Fetch, r.Backoff = time.Duration(fetchMs)*time.Millisecond, time.Duration(backoffMs)*time.Millisecond
	return r, err
}

// outcome is the read's outcome: the answer admission took, an answer it did not take, or the
// reason the read is unread, with the reader's failures and backoff where it was not taken.
func (r loadRankRead) outcome() string {
	switch {
	case r.Taken:
		return "answer taken"
	case r.Answered:
		return fmt.Sprintf("answer not taken (failures %d, backoff %.3fs)", r.Failures, r.Backoff.Seconds())
	}
	return fmt.Sprintf("unread: %s (failures %d, backoff %.3fs)", r.Unread, r.Failures, r.Backoff.Seconds())
}

// String names the read: its ask, the ask's commit, the take, the fetch, the apply and the outcome.
func (r loadRankRead) String() string {
	return fmt.Sprintf("ask %d asked %s, taken %s, fetched in %.3fs, applied %s, %s", r.Ask, r.Asked.UTC().Format(time.RFC3339Nano),
		r.Took.UTC().Format(time.RFC3339Nano), r.Fetch.Seconds(), r.At.UTC().Format(time.RFC3339Nano), r.outcome())
}

// rankReadingAt names the rank reads of reads, in the log's order, around at (a step's dump): the
// last one applied at or before it, and the next one applied after it, with how long after.
func rankReadingAt(reads []loadRankRead, at time.Time) string {
	last, next := "none", "none"
	for _, r := range reads {
		if !r.At.After(at) {
			last = r.String()
			continue
		}
		next = fmt.Sprintf("%s, %.3fs after it", r, r.At.Sub(at).Seconds())
		break
	}
	return fmt.Sprintf("the last read before it: %s; the next read: %s", last, next)
}

// loadAskGap is one read's ask and the first read at or after it, in the log's order, whose
// answer admission took: the wait for a rank the ask asked for.
type loadAskGap struct {
	Read  loadRankRead `json:"read"`
	Taken loadRankRead `json:"taken"`
}

// Gap is the time from the ask's commit to the apply of the taken read.
func (g loadAskGap) Gap() time.Duration { return g.Taken.At.Sub(g.Read.Asked) }

// askGaps is each read of reads with the first taken read at or after it; a read that no taken
// read follows has none.
func askGaps(reads []loadRankRead) []loadAskGap {
	var gaps []loadAskGap
	taken := -1
	for n := len(reads) - 1; n >= 0; n-- {
		if reads[n].Taken {
			taken = n
		}
		if taken >= 0 {
			gaps = append(gaps, loadAskGap{Read: reads[n], Taken: reads[taken]})
		}
	}
	slices.Reverse(gaps)
	return gaps
}

// longestAskGaps is the n gaps of gaps that waited longest, longest first.
func longestAskGaps(gaps []loadAskGap, n int) []loadAskGap {
	sorted := slices.Clone(gaps)
	slices.SortStableFunc(sorted, func(a, b loadAskGap) int { return cmp.Compare(b.Gap(), a.Gap()) })
	return sorted[:min(n, len(sorted))]
}

// admissionDiff names up to three differing paths between two admission dumps on one line, never
// containing a newline so a RESULT line stays whole through line-based readers. Both inputs are
// already known to differ (dumpDiff).
func admissionDiff(base, head json.RawMessage) string {
	var b, h any
	if json.Unmarshal(base, &b) != nil || json.Unmarshal(head, &h) != nil {
		return fmt.Sprintf("admission %s at the base, %s at the head", compactJSON(base), compactJSON(head))
	}
	var diffs []string
	collectJSONDiffs("admission", b, h, &diffs, 3)
	if len(diffs) == 0 {
		return fmt.Sprintf("admission %s at the base, %s at the head", compactJSON(base), compactJSON(head))
	}
	return strings.Join(diffs, ", ")
}

func compactJSON(raw json.RawMessage) string {
	var buf bytes.Buffer
	if json.Compact(&buf, raw) != nil {
		return strings.ReplaceAll(string(raw), "\n", " ")
	}
	return buf.String()
}

func compactValue(v any) string {
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(encoded)
}

func collectJSONDiffs(path string, base, head any, out *[]string, limit int) {
	if len(*out) >= limit {
		return
	}
	bm, bok := base.(map[string]any)
	hm, hok := head.(map[string]any)
	if bok && hok {
		seen := map[string]bool{}
		var keys []string
		for k := range bm {
			seen[k] = true
			keys = append(keys, k)
		}
		for k := range hm {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			if len(*out) >= limit {
				return
			}
			bv, hasB := bm[k]
			hv, hasH := hm[k]
			switch {
			case !hasB:
				*out = append(*out, fmt.Sprintf("%s.%s: absent at the base, %s at the head", path, k, compactValue(hv)))
			case !hasH:
				*out = append(*out, fmt.Sprintf("%s.%s: %s at the base, absent at the head", path, k, compactValue(bv)))
			default:
				collectJSONDiffs(path+"."+k, bv, hv, out, limit)
			}
		}
		return
	}
	bs, bsok := base.([]any)
	hs, hsok := head.([]any)
	if bsok && hsok {
		for n := range max(len(bs), len(hs)) {
			if len(*out) >= limit {
				return
			}
			switch {
			case n >= len(bs):
				*out = append(*out, fmt.Sprintf("%s[%d]: absent at the base, %s at the head", path, n, compactValue(hs[n])))
			case n >= len(hs):
				*out = append(*out, fmt.Sprintf("%s[%d]: %s at the base, absent at the head", path, n, compactValue(bs[n])))
			default:
				collectJSONDiffs(fmt.Sprintf("%s[%d]", path, n), bs[n], hs[n], out, limit)
			}
		}
		return
	}
	cb, ch := compactValue(base), compactValue(head)
	if cb != ch {
		*out = append(*out, fmt.Sprintf("%s: %s at the base, %s at the head", path, cb, ch))
	}
}

// loadListed is one listed fact the rig drove: its fact, when it was driven, the processed event
// it applied as where it has one, and the pass lines of its fact that began after it was driven.
type loadListed struct {
	Fact      string     `json:"fact"`
	Driven    time.Time  `json:"driven"`
	EventID   string     `json:"eventId,omitempty"`
	Processed time.Time  `json:"processed,omitzero"`
	Passes    []loadPass `json:"passes"`
}

// listedOwnPass is l's fact's own pass, nil where none was read. A pass is matched by where it
// stands against the fact's own transaction, never by its fact's type alone, since another fact of
// the same type (another position fact of the same boot, say) can run its pass after l was driven
// and before l's own. Where the fact has a processed event, its processed time is when its
// transaction wrote its processed_events row, before its handlers ran, so its own pass is the
// first not-owed pass of its type that began at or after that time: a pass of its type that began
// before it is another fact's, which committed before this one's transaction began. Where it has
// none (the P0 bound, the boot, the rank read the boot asks for), its own pass is the first
// not-owed pass of its type after it was driven.
func listedOwnPass(l loadListed) *loadPass {
	for n := range l.Passes {
		p := &l.Passes[n]
		if !p.Owed && (l.Processed.IsZero() || !p.Began.Before(l.Processed)) {
			return p
		}
	}
	return nil
}

// ownTransaction is why l's fact did not run its pass in its own transaction, "" where it did: its
// own pass (listedOwnPass), with no owed pass beginning between the fact's transaction (its
// processed event, where it has one, else when it was driven) and that pass's end.
func ownTransaction(l loadListed, passes []loadPass) string {
	own := listedOwnPass(l)
	if own == nil {
		if l.Processed.IsZero() {
			return l.Fact + " ran no pass of its own after it was driven"
		}
		return fmt.Sprintf("%s ran no pass of its own in its transaction, which began at %s", l.Fact, l.Processed.UTC().Format(time.RFC3339Nano))
	}
	from := l.Driven
	if !l.Processed.IsZero() {
		from = l.Processed
	}
	for _, p := range passes {
		if p.Owed && p.Began.After(from) && p.Began.Before(own.Ended()) {
			return fmt.Sprintf("an owed pass began between %s's transaction and its pass", l.Fact)
		}
	}
	return ""
}

// loadWaits is one line naming what an issue waits on.
type loadWaits struct {
	At       time.Time
	Issue    string
	Blockers []string
}

func (l loadLine) waits() (loadWaits, error) {
	w := loadWaits{At: l.Time}
	err := l.fields(map[string]any{"issue": &w.Issue, "blockers": &w.Blockers})
	return w, err
}

// loadOpenedRuns is one boot's line of the runs it opened that no start of this release counted.
type loadOpenedRuns struct {
	At    time.Time
	Count int
}

func (l loadLine) openedRuns() (loadOpenedRuns, error) {
	o := loadOpenedRuns{At: l.Time}
	err := l.field("count", &o.Count)
	return o, err
}

// loadCutoverRepair is one boot's line of the cutover merger repair: the count of mergers it owed
// a start, and whether the boot took the repair as a duplicate.
type loadCutoverRepair struct {
	At        time.Time
	Count     int
	Duplicate bool
}

func (l loadLine) cutoverRepair() (loadCutoverRepair, error) {
	c := loadCutoverRepair{At: l.Time, Duplicate: strings.HasSuffix(l.Msg, loadCutoverDuplicate)}
	err := l.field("count", &c.Count)
	return c, err
}

// loadNotStored is one line of a Dispatch fact the daemon dropped as not stored (loadNotStoredMsg):
// the envelope's event_id, the issue and project its subject names, and the sequence its payload
// claims.
type loadNotStored struct {
	At      time.Time
	EventID string
	Issue   string
	Project string
	Seq     int64
}

func (l loadLine) notStored() (loadNotStored, error) {
	n := loadNotStored{At: l.Time}
	err := l.fields(map[string]any{"event_id": &n.EventID, "issue": &n.Issue, "project": &n.Project, "seq": &n.Seq})
	return n, err
}

// notStoredResult is the outcome and reason of a check's result at an arm whose daemon's log held
// notStored lines of loadNotStoredMsg: not-run, naming the count ahead of the reason the check's
// own rule gave, since each line is a Dispatch event the run published that the daemon dropped
// unapplied, so the arm ran less load than its check states. An arm with none keeps its result.
func notStoredResult(outcome, reason string, notStored int) (string, string) {
	if notStored == 0 {
		return outcome, reason
	}
	return "not-run", fmt.Sprintf("the daemon's log holds %d %q line(s), each a Dispatch event dropped unapplied; %s", notStored, loadNotStoredMsg, reason)
}

// loadLog is what the rig reads of a daemon's log: each line of a kind it reads, in the log's order,
// and whether the daemon wrote the rank fallback.
type loadLog struct {
	Passes        []loadPass
	OwedFailures  []loadOwedFailure
	Completions   []loadCompletion
	Behind        []loadBehind
	ListenerOld   []loadListenerOld
	Stages        []loadStage
	Refreshes     []loadRefresh
	TurnHolds     []loadTurnHold
	RankReads     []loadRankRead
	ConfirmFails  []loadConfirmFailure
	Waits         []loadWaits
	OpenedRuns    []loadOpenedRuns
	Repairs       []loadCutoverRepair
	NotStored     []loadNotStored
	Minutes       []loadMinuteReading
	Acks          []loadAckReading
	RankFallbacks int
	// Other counts the lines of every other message, which the rig reads nothing of.
	Other int
}

// add reads one line into the log, by its message: a line of a kind the rig reads that does not
// decode is an error, so a reader never counts a line it could not read.
func (g *loadLog) add(line loadLine) error {
	var err error
	switch line.Msg {
	case "trees: facts in flight over the last minute":
		var minute loadMinuteReading
		var consumers map[string]struct {
			PrefixLagSeconds *float64 `json:"prefixLagSeconds"`
		}
		if err = line.fields(map[string]any{"minute": &minute.Minute, "consumers": &consumers}); err != nil {
			break
		}
		minute.Consumers = make(map[string]float64, len(consumers))
		for name, consumer := range consumers {
			if consumer.PrefixLagSeconds == nil || *consumer.PrefixLagSeconds < 0 {
				return fmt.Errorf("minute line: invalid prefix lag for %s", name)
			}
			minute.Consumers[name] = *consumer.PrefixLagSeconds
		}
		g.Minutes = append(g.Minutes, minute)
	case "intake: rig acknowledgement":
		ack := loadAckReading{At: line.Time}
		if err = line.field("stream_seq", &ack.Sequence); err == nil {
			g.Acks = append(g.Acks, ack)
		}
	case loadPassMsg:
		var p loadPass
		if p, err = line.pass(); err == nil {
			g.Passes = append(g.Passes, p)
		}
	case loadOwedFailedMsg:
		var f loadOwedFailure
		if f, err = line.owedFailure(); err == nil {
			g.OwedFailures = append(g.OwedFailures, f)
		}
	case loadCompletionMsg:
		var c loadCompletion
		if c, err = line.completion(); err == nil {
			g.Completions = append(g.Completions, c)
		}
	case loadBehindMsg:
		var b loadBehind
		if b, err = line.behind(); err == nil {
			g.Behind = append(g.Behind, b)
		}
	case loadListenerOldMsg:
		var o loadListenerOld
		if o, err = line.listenerOld(); err == nil {
			g.ListenerOld = append(g.ListenerOld, o)
		}
	case loadStageMsg:
		var s loadStage
		if s, err = line.stage(); err == nil {
			g.Stages = append(g.Stages, s)
		}
	case loadRefreshMsg:
		var r loadRefresh
		if r, err = line.refresh(); err == nil {
			g.Refreshes = append(g.Refreshes, r)
		}
	case loadTurnHolderMsg:
		var h loadTurnHold
		if h, err = line.turnHold(); err == nil {
			g.TurnHolds = append(g.TurnHolds, h)
		}
	case loadRankReadMsg:
		var r loadRankRead
		if r, err = line.rankRead(); err == nil {
			g.RankReads = append(g.RankReads, r)
		}
	case loadConfirmFailedMsg:
		var f loadConfirmFailure
		if f, err = line.confirmFailure(); err == nil {
			g.ConfirmFails = append(g.ConfirmFails, f)
		}
	case loadWaitsMsg:
		var w loadWaits
		if w, err = line.waits(); err == nil {
			g.Waits = append(g.Waits, w)
		}
	case loadOpenedRunsMsg:
		var o loadOpenedRuns
		if o, err = line.openedRuns(); err == nil {
			g.OpenedRuns = append(g.OpenedRuns, o)
		}
	case loadNotStoredMsg:
		var n loadNotStored
		if n, err = line.notStored(); err == nil {
			g.NotStored = append(g.NotStored, n)
		}
	default:
		switch {
		case strings.HasPrefix(line.Msg, loadCutoverRepairMsg):
			var c loadCutoverRepair
			if c, err = line.cutoverRepair(); err == nil {
				g.Repairs = append(g.Repairs, c)
			}
		case strings.HasPrefix(line.Msg, loadRankFallbackMsg):
			g.RankFallbacks++
		default:
			g.Other++
		}
	}
	return err
}

// read adds each line r holds to the log. A line that is not JSON is one the daemon did not write
// through its handler (a panic's trace, a child's stderr), and is counted as Other.
func (g *loadLog) read(r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		text := bytes.TrimSpace(scanner.Bytes())
		if len(text) == 0 || text[0] != '{' {
			g.Other++
			continue
		}
		line, err := readLoadLine(text)
		if err != nil {
			return err
		}
		if err := g.add(line); err != nil {
			return err
		}
	}
	return scanner.Err()
}

// loadRates is one mode's stated rates a second: Dispatch issue events, GitHub messages and
// listener wakes.
type loadRates struct {
	dispatch, github, wake float64
}

// loadModeRates is mode's stated rates: c-keeps-up-9x's 2/s, 4.5/s and 1.5/s, and every other
// mode's c-keeps-up rates, 1/s, 0.5/s and 2/s. A measured GitHub mix replaces the GitHub rate of
// c-keeps-up-9x and c-hot-tree (loadInputsOf).
func loadModeRates(mode string) loadRates {
	if mode == "c-keeps-up-9x" {
		return loadRates{2, 4.5, 1.5}
	}
	return loadRates{1, 0.5, 2}
}

func TestTheLoadRigReadsItsRatesFromItsMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode string
		want loadRates
	}{
		{"c-keeps-up", loadRates{1, 0.5, 2}},
		{"c-hot-tree", loadRates{1, 0.5, 2}},
		{"c-keeps-up-9x", loadRates{2, 4.5, 1.5}},
	} {
		if got := loadModeRates(tc.mode); got != tc.want {
			t.Errorf("%s rates = %+v, want %+v", tc.mode, got, tc.want)
		}
	}
}

// loadPushPayload is the payload Envoy's listener publishes for a push of one commit to branch of
// repo (intake/testdata/github/push.json's fields).
func loadPushPayload(repo, branch, head string) map[string]string {
	return map[string]string{
		"kind": "push", "repo": repo, "ref": "refs/heads/" + branch, "after": head,
		"before": "before", "pusher": "author", "sender": "author",
		"head_subject": "Update branch", "commit_count": "1",
	}
}

// loadGitHubMixKinds is every kind of stored GitHub envelope scripts/e2e/github_mix.py counts, by
// the subject the listener stored it on: a workflow run, its default-branch copy, an Actions job,
// a merge group, a mention copy, a push to an issue's branch, to another branch and of a tag, a
// checks settlement, a review, a comment, a pull request's lifecycle and an issue's.
var loadGitHubMixKinds = []string{"base_push", "comment", "default_branch_workflow", "issue", "issue_push", "job",
	"mention", "merge_group", "pull_request", "push_other", "review", "settlement", "workflow"}

// loadMixedGitHubEnvelope is the subject and payload of the n-th envelope of kind that names no
// seeded issue: a run, a job, a merge group, a tag push, an issue, and a pull request with its
// review, comment or mention copy that no issue records. The daemon acknowledges each with no
// fact transaction. The seed's own kinds (settlement, issue_push, base_push) are the publishers'.
func loadMixedGitHubEnvelope(kind string, n int, repo string) (string, map[string]string, error) {
	prefix := "notifications.github." + strings.ReplaceAll(strings.ReplaceAll(repo, ".", "_"), "/", ".") + "."
	number := strconv.Itoa(900000 + n)
	payload := map[string]string{"repo": repo}
	var subject string
	switch kind {
	case "workflow", "default_branch_workflow":
		subject = prefix + "workflow.ci_yaml.completed"
		if kind == "default_branch_workflow" {
			subject = prefix + "default_branch.workflow.ci_yaml.completed.push"
		}
		maps.Copy(payload, map[string]string{"kind": "workflow", "action": "completed", "workflow": "ci", "path": ".github/workflows/ci.yaml",
			"branch": "main", "head_branch": "main", "status": "completed", "conclusion": "success", "event": "push",
			"run_id": number, "run_attempt": "1", "head_sha": fmt.Sprintf("%040x", n+1)})
	case "job":
		subject = prefix + "job." + number + ".completed"
		maps.Copy(payload, map[string]string{"kind": "job", "run_id": number, "job_id": number, "name": "unit", "status": "completed",
			"conclusion": "success", "head_sha": fmt.Sprintf("%040x", n+1)})
	case "pull_request":
		subject = prefix + "pr." + number
		maps.Copy(payload, map[string]string{"kind": "pr", "action": "synchronize", "number": number, "head_ref": "feature/unrecorded",
			"head_repo": repo, "head_sha": fmt.Sprintf("%040x", n+1), "base_ref": "main", "title": "unrecorded", "author": "author"})
	case "review":
		subject = prefix + "pr." + number + ".review"
		maps.Copy(payload, map[string]string{"kind": "review", "action": "submitted", "number": number, "parent_kind": "pr", "state": "commented",
			"author": "reviewer", "commit_id": fmt.Sprintf("%040x", n+1), "head_sha": fmt.Sprintf("%040x", n+1), "review_id": number, "body": "review"})
	case "comment", "mention":
		subject = prefix + "pr." + number + "." + kind
		maps.Copy(payload, map[string]string{"kind": "comment", "action": "created", "number": number, "parent_kind": "pr", "author": "author", "body": "comment"})
	case "issue":
		subject = prefix + "issue." + number
		maps.Copy(payload, map[string]string{"kind": "issue", "action": "opened", "number": number, "title": "unrecorded", "author": "author"})
	case "merge_group":
		subject = prefix + "merge_group"
		maps.Copy(payload, map[string]string{"kind": "merge_group", "action": "checks_requested", "head_sha": fmt.Sprintf("%040x", n+1),
			"head_ref": "gh-readonly-queue/main/pr-1", "base_sha": fmt.Sprintf("%040x", n+2), "base_ref": "refs/heads/main"})
	case "push_other":
		subject = prefix + "push.tag.v" + number
		maps.Copy(payload, loadPushPayload(repo, "unused", fmt.Sprintf("%040x", n+1)))
		payload["ref"] = "refs/tags/v" + number
	default:
		return "", nil, fmt.Errorf("no envelope of GitHub mix kind %q names no seeded issue", kind)
	}
	return subject, payload, nil
}

// loadMixKind is the kind a draw in [0, 1) picks by shares: the kinds in name order, each taking a
// slice of [0, 1) as wide as its share, the last taking whatever rounding leaves.
func loadMixKind(shares map[string]float64, draw float64) string {
	kinds := slices.Sorted(maps.Keys(shares))
	for _, kind := range kinds {
		if draw -= shares[kind]; draw < 0 {
			return kind
		}
	}
	return kinds[len(kinds)-1]
}

// loadGitHubMix is the measured GitHub mix scripts/e2e/github_mix.py writes: the window [From, To)
// of the listener's log it read, its subject filters and its two log queries, each kind's count
// (loadGitHubMixKinds) and each subject's, their total, each kind's share and the rate a second.
// The head run and each planted-fault run read one recorded file, and each report keeps it.
type loadGitHubMix struct {
	From          time.Time          `json:"from"`
	To            time.Time          `json:"to"`
	Filters       []string           `json:"filters"`
	Queries       []string           `json:"queries"`
	Counts        map[string]int     `json:"counts"`
	SubjectCounts map[string]int     `json:"subjectCounts"`
	Total         int                `json:"total"`
	Shares        map[string]float64 `json:"shares"`
	Rate          float64            `json:"rate"`
	Source        string             `json:"source"`
}

// readGitHubMix reads a measured mix and refuses one whose window is not 24 hours, that names no
// filter, not both queries or a kind with no publisher, or whose counts, total, shares and rate
// disagree.
func readGitHubMix(data []byte) (*loadGitHubMix, error) {
	var mix loadGitHubMix
	if err := json.Unmarshal(data, &mix); err != nil {
		return nil, fmt.Errorf("decode the GitHub mix: %w", err)
	}
	if mix.To.Sub(mix.From) != 24*time.Hour || len(mix.Filters) == 0 || len(mix.Queries) != 2 || mix.Total <= 0 || len(mix.Counts) == 0 {
		return nil, errors.New("the GitHub mix needs a 24-hour window, its subject filters, its two queries and a total above 0")
	}
	total := 0
	for kind, count := range mix.Counts {
		if !slices.Contains(loadGitHubMixKinds, kind) {
			return nil, fmt.Errorf("the GitHub mix names kind %q, which no publisher sends", kind)
		}
		if count <= 0 || math.Abs(mix.Shares[kind]-float64(count)/float64(mix.Total)) > 1e-9 {
			return nil, fmt.Errorf("the GitHub mix's count or share of %s is wrong", kind)
		}
		total += count
	}
	if total != mix.Total || len(mix.Shares) != len(mix.Counts) || math.Abs(mix.Rate-float64(total)/86400) > 1e-9 {
		return nil, errors.New("the GitHub mix's counts, total, shares and rate disagree")
	}
	return &mix, nil
}

// loadObservedEvent is one envelope the hot-tree rig published: its event id, the source and tree
// it names (none for an envelope of no tree), its stream sequence, whether the rig expects a
// processed_events row of it, its publish time, the first observer poll that found its row, its
// acknowledgement in the rig's acknowledgement record, the first poll at which its consumer's
// acknowledgement floor covered it (context only), and the row's processed_at, read once after the
// window (evidence only: it is the transaction's start, never a completion).
type loadObservedEvent struct {
	ID, Source, Tree                                       string
	Sequence                                               uint64
	Fact                                                   bool
	Published, Committed, Acknowledged, Floor, ProcessedAt time.Time
}

// completed is when the envelope completed: the poll that found its processed_events row, else, for
// an envelope the daemon acknowledged with no fact transaction, its acknowledgement; zero when
// neither was seen.
func (e loadObservedEvent) completed() time.Time {
	if !e.Committed.IsZero() {
		return e.Committed
	}
	return e.Acknowledged
}

// loadHotTreeConsumers are the three consumers c-hot-tree judges apart, by the source the rig
// published each envelope as: Dispatch issue events, GitHub envelopes and listener wakes.
var loadHotTreeConsumers = []struct{ source, name string }{{"dispatch", "Dispatch"}, {"github", "GitHub"}, {"envoy", "wake"}}

// p99Of is the 99th percentile of durations, nearest rank; durations is sorted in place.
func p99Of(durations []time.Duration) time.Duration {
	slices.Sort(durations)
	return durations[(99*len(durations)+99)/100-1]
}

// hotTreeFailures is what of c-hot-tree's rule events break: an envelope with no completion, a hot
// burst event completing more than 10 minutes after the burst ends, and, for each consumer apart,
// the p99 completion of the other trees' facts published during the burst and the 10 minutes after
// it above 10 s, or no such fact at all (UNKNOWN). It also answers the pooled p99 over the three
// consumers, as context.
func hotTreeFailures(events []loadObservedEvent, hot string, burstStart, burstEnd time.Time) ([]string, string) {
	var failures, unfinished []string
	other := map[string][]time.Duration{}
	var pooled []time.Duration
	hotCount, hotLate := 0, 0
	for _, event := range events {
		done := event.completed()
		if done.IsZero() {
			unfinished = append(unfinished, event.ID)
			continue
		}
		if event.Tree == hot && strings.HasPrefix(event.ID, "hot-") {
			hotCount++
			if done.After(burstEnd.Add(10 * time.Minute)) {
				hotLate++
			}
		} else if event.Fact && event.Tree != "" && event.Tree != hot && !event.Published.Before(burstStart) && event.Published.Before(burstEnd.Add(10*time.Minute)) {
			other[event.Source] = append(other[event.Source], done.Sub(event.Published))
			pooled = append(pooled, done.Sub(event.Published))
		}
	}
	if len(unfinished) > 0 {
		failures = append(failures, fmt.Sprintf("%d envelopes never completed, the first %s", len(unfinished), strings.Join(unfinished[:min(5, len(unfinished))], ", ")))
	}
	if hotLate > 0 {
		failures = append(failures, fmt.Sprintf("%d hot events completed more than 10 minutes after the burst", hotLate))
	}
	if hotCount == 0 {
		failures = append(failures, "no completed hot events")
	}
	for _, consumer := range loadHotTreeConsumers {
		durations := other[consumer.source]
		if len(durations) == 0 {
			failures = append(failures, fmt.Sprintf("the %s consumer had no fact of another tree in the window: UNKNOWN", consumer.name))
		} else if p99 := p99Of(durations); p99 > 10*time.Second {
			failures = append(failures, fmt.Sprintf("the %s consumer's other-tree p99 is %s", consumer.name, p99))
		}
	}
	context := "no fact of another tree in the window"
	if len(pooled) > 0 {
		context = fmt.Sprintf("the pooled other-tree p99 is %s", p99Of(pooled))
	}
	return failures, context
}

type loadMinuteReading struct {
	Minute    time.Time
	Consumers map[string]float64
}

type loadAckReading struct {
	At       time.Time
	Sequence uint64
}

// loadPendingReading is one per-minute JetStream read of a consumer (loadConsumerReading): when, its
// pending count, how many seconds behind it is (its next message's age, NextAge), and the read's
// error, set when the read failed and its numbers mean nothing.
type loadPendingReading struct {
	At       time.Time
	Consumer string
	Pending  uint64
	Age      float64
	Error    string
}

// INFRA-9065's Verification run line for c-load-github-9x and c-hot-tree: the full seed (scale 1) and the
// 2de1253f run's read delays, Y in each live-records read and X in each pass read, in seconds.
const (
	loadMeasuredScale           = 1
	loadMeasuredLiveIssuesSleep = 0.158
	loadMeasuredPassReadSleep   = 1.5
)

// loadMeasuredShapeRefusal is why a head-only check's run is not at the Verification's run line, or "" when it is.
func loadMeasuredShapeRefusal(scale, liveIssuesSleep, passReadSleep float64) string {
	if scale != loadMeasuredScale || liveIssuesSleep != loadMeasuredLiveIssuesSleep || passReadSleep != loadMeasuredPassReadSleep {
		return fmt.Sprintf("the run's scale %g, Y %gs and X %gs are not the Verification's %g, %gs and %gs", scale, liveIssuesSleep, passReadSleep,
			float64(loadMeasuredScale), loadMeasuredLiveIssuesSleep, loadMeasuredPassReadSleep)
	}
	return ""
}

// loadMixRateRefusal is why a run's stated GitHub rate is not factor times its measured mix's rate
// (9 for c-load-github-9x, 1 for c-hot-tree), or "" when it is.
func loadMixRateRefusal(stated, mixRate, factor float64) string {
	want := factor * mixRate
	if math.Abs(stated-want) > 1e-9*max(1, want) {
		return fmt.Sprintf("the stated GitHub rate %.6f/s is not %g times the measured mix's %.6f/s", stated, factor, mixRate)
	}
	return ""
}

// judgeNineX applies c-load-github-9x's rule to a run of [start, end) from its per-minute JetStream
// reads and the daemon's minute lines:
//   - the lag: every read at or after minute 5 has each consumer at most 10 s behind (its next
//     message's age), and every minute from minute 5 to the end has a read of each consumer;
//   - context: each consumer's prefixLagSeconds in a minute line after minute 5 above 10 s, a line
//     that names no consumer, and the minute lines missing are named, and decide nothing;
//   - the pending rule: no consumer's pending count is higher at its last read, at or after the end,
//     than at its first read at or after minute 10.
//
// A read that failed is no sample: it is named, and a lag or pending rule it leaves unread is
// unknown. A broken rule fails the run whatever else is unknown; an unknown one makes it not-run.
func judgeNineX(start, end time.Time, minutes []loadMinuteReading, readings []loadPendingReading, consumers []string) (string, string) {
	if len(consumers) == 0 {
		return "not-run", "no consumers"
	}
	lagFrom, pendingFrom := start.Add(5*time.Minute), start.Add(10*time.Minute)
	var failed, pendingFailed, unknown, notes, read []string
	for _, consumer := range consumers {
		var first, last, firstOver *loadPendingReading
		covered := map[int]bool{}
		over, judged, worst := 0, 0, 0.0
		for n := range readings {
			sample := &readings[n]
			if sample.Consumer != consumer {
				continue
			}
			if sample.Error != "" {
				if !sample.At.Before(lagFrom) {
					unknown = append(unknown, fmt.Sprintf("JetStream read of %s at %s failed: %s", consumer, sample.At.UTC().Format(time.RFC3339), sample.Error))
				}
				continue
			}
			if !sample.At.Before(lagFrom) {
				judged++
				covered[int(sample.At.Sub(start)/time.Minute)] = true
				worst = max(worst, sample.Age)
				if sample.Age > 10 {
					over++
					if firstOver == nil || sample.At.Before(firstOver.At) {
						firstOver = sample
					}
				}
			}
			if !sample.At.Before(pendingFrom) {
				if first == nil || sample.At.Before(first.At) {
					first = sample
				}
				if last == nil || sample.At.After(last.At) {
					last = sample
				}
			}
		}
		for minute := int(lagFrom.Sub(start) / time.Minute); start.Add(time.Duration(minute+1)*time.Minute).Compare(end) <= 0; minute++ {
			if !covered[minute] {
				unknown = append(unknown, fmt.Sprintf("no JetStream read of %s between minute %d and %d", consumer, minute, minute+1))
			}
		}
		switch {
		case firstOver != nil:
			failed = append(failed, fmt.Sprintf("%s %.3fs behind at %s (%d of %d reads above 10 s)", consumer, firstOver.Age, firstOver.At.UTC().Format(time.RFC3339), over, judged))
		case judged > 0:
			read = append(read, fmt.Sprintf("%s at most %.3fs behind", consumer, worst))
		}
		switch {
		case first == nil || last.At.Before(end):
			unknown = append(unknown, "pending of "+consumer+" was not read at minute 10 and at the end")
		case last.Pending > first.Pending:
			pendingFailed = append(pendingFailed, fmt.Sprintf("%s pending grew %d -> %d", consumer, first.Pending, last.Pending))
		default:
			read = append(read, fmt.Sprintf("%s pending %d -> %d", consumer, first.Pending, last.Pending))
		}
	}
	byMinute := make(map[time.Time]loadMinuteReading, len(minutes))
	for _, minute := range minutes {
		byMinute[minute.Minute.UTC()] = minute
	}
	firstMinute := lagFrom.Truncate(time.Minute)
	if firstMinute.Before(lagFrom) {
		firstMinute = firstMinute.Add(time.Minute)
	}
	missing := 0
	for at := firstMinute.UTC(); at.Add(time.Minute).Compare(end) <= 0; at = at.Add(time.Minute) {
		minute, ok := byMinute[at]
		if !ok {
			missing++
			continue
		}
		for _, consumer := range consumers {
			lag, ok := minute.Consumers[consumer]
			switch {
			case !ok:
				notes = append(notes, "prefixLagSeconds (context): the minute line of "+at.Format(time.RFC3339)+" names no "+consumer)
			case lag > 10:
				notes = append(notes, fmt.Sprintf("prefixLagSeconds (context): %s %.3fs at %s", consumer, lag, at.Format(time.RFC3339)))
			}
		}
	}
	if missing > 0 {
		notes = append(notes, fmt.Sprintf("prefixLagSeconds (context): %d minute lines missing after minute 5", missing))
	}
	failed = append(failed, pendingFailed...)
	reason := func(parts ...string) string {
		parts = append(parts, notes...)
		if len(read) > 0 {
			parts = append(parts, strings.Join(read, ", "))
		}
		return strings.Join(parts, "; ")
	}
	switch {
	case len(failed) > 0:
		return "fail", reason(append(failed, unknown...)...)
	case len(unknown) > 0:
		return "not-run", reason(unknown...)
	}
	return "pass", reason()
}

// readLoadConsumers reads the consumers member of GET /legion/v1/state, alone (`jq .consumers`) or
// in the whole body: every durable consumer's waiting count, its oldest message and its age, when
// it last handled one, whether it is stalled, and what NATS did not answer (Unavailable).
func readLoadConsumers(body []byte) ([]api.ConsumerLagView, error) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		var state struct {
			Consumers *[]api.ConsumerLagView `json:"consumers"`
		}
		if err := json.Unmarshal(trimmed, &state); err != nil {
			return nil, fmt.Errorf("decode the state's consumers: %w", err)
		}
		if state.Consumers == nil {
			return nil, errors.New("the state has no consumers member")
		}
		return *state.Consumers, nil
	}
	var consumers []api.ConsumerLagView
	if err := json.Unmarshal(trimmed, &consumers); err != nil {
		return nil, fmt.Errorf("decode the consumers: %w", err)
	}
	return consumers, nil
}

// loadStatement is one row of pg_stat_statements as the rig reads it: its calls, its total
// execution time, the rows it returned and its text as the extension normalizes it (constants as
// $n).
type loadStatement struct {
	Calls     int64
	TotalTime time.Duration
	Rows      int64
	Query     string
}

// loadStatementsQuery is the read of pg_stat_statements the rig makes, through `psql -At --csv`,
// which writes each row as CSV with no header.
const loadStatementsQuery = "select calls, total_exec_time, rows, query from pg_stat_statements where query like '%from issues%' order by calls desc"

// liveIssuesMark is the part of the live records read (record's liveIssuesSQL) that survives
// pg_stat_statements' normalization, which replaces its constants with $n, and that no other
// statement of the daemon's holds.
const liveIssuesMark = "key in (select issue from slots)"

// liveIssuesStatement is the one row of rows that is the live records read, found by
// liveIssuesMark; none, or more than one, is an error, since either would count reads that are not
// that statement's.
func liveIssuesStatement(rows []loadStatement) (loadStatement, error) {
	var found []loadStatement
	for _, row := range rows {
		if strings.Contains(row.Query, liveIssuesMark) {
			found = append(found, row)
		}
	}
	if len(found) != 1 {
		return loadStatement{}, fmt.Errorf("%d statements hold %q, want the one live records read", len(found), liveIssuesMark)
	}
	return found[0], nil
}

// loadMix is event-mix.json's reading of one hour of a project's Dispatch events: the share of the
// events on each class of issue, which the rig's Dispatch publisher draws each event's issue by,
// and the hour's rate.
type loadMix struct {
	Classes map[string]float64 `json:"classShares"`
	Rate    float64            `json:"ratePerSecond"`
}

// readLoadMix decodes event-mix.json, refusing a mix with no class, a share that is not positive,
// shares that do not sum to one (within the rounding of four decimals over six classes), or no
// rate.
func readLoadMix(raw []byte) (loadMix, error) {
	var mix loadMix
	if err := json.Unmarshal(raw, &mix); err != nil {
		return mix, fmt.Errorf("decode the event mix: %w", err)
	}
	total := 0.0
	for class, share := range mix.Classes {
		if share <= 0 {
			return mix, fmt.Errorf("the event mix gives class %s the share %v", class, share)
		}
		total += share
	}
	if len(mix.Classes) == 0 || total < 0.999 || total > 1.001 || mix.Rate <= 0 {
		return mix, fmt.Errorf("the event mix's %d class shares sum to %v at a rate of %v a second, want a sum of 1 and a rate", len(mix.Classes), total, mix.Rate)
	}
	return mix, nil
}

// loadFixture is one file of testdata/admission-load.
func loadFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "admission-load", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return raw
}

// noticeOf is a publish to project's controller role topic as kind and issue, where its payload
// names them, else its topic. Other topics are no controller notice and answer nothing.
// project is the normalized project token, as claim.ControllerToken takes it.
func noticeOf(p listenerPublish, project string) string {
	if p.Topic != notify.RoleTopicPrefix+string(claim.ControllerToken(project)) {
		return ""
	}
	var named struct {
		Kind  string `json:"kind"`
		Issue string `json:"issue"`
	}
	if json.Unmarshal([]byte(p.Payload), &named) == nil && named.Kind != "" {
		return named.Kind + " " + named.Issue
	}
	return p.Topic
}
