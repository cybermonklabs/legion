package daemon

// The readers of the admission-pass load rig (admission_load_live_test.go, which
// scripts/e2e/admission-pass-load.sh runs): what the rig reads of the daemon's JSON log, of
// GET /legion/v1/state's consumers and of pg_stat_statements. They carry no build tag, so the
// package's ordinary test run holds them to the lines the fixtures under testdata/admission-load/
// hold, each captured from a real daemon or a real PostgreSQL before its reader was written.

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	// loadStageMsg is the #7901 stage sample's line on the base arm (main still writes it; the
	// head removed it and writes none), read so every RESULT names the base's median handler at X.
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
	// (workflow.go's taskConfirmed), which it drops for the next tick to decide.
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
	// loadHoldMsg is admission's line for the roots a reconcile holds back until the Dispatch
	// consumer reaches a stream position (admit's reconcile), with their count, that target and the
	// consumer's ack floor when it held them: the boot's catch-up writes it, a repository's recovery
	// writes it too, and a reconcile retried after its transaction failed writes it again.
	loadHoldMsg = holdingMessage
	// loadReleaseMsg is admission's line for the release of every root it holds so, once the
	// consumer's position reached the target (admit's release), with their count, the ack floor,
	// whether the consumer was idle and how many roots the release's pass admitted. It is a hook of
	// the release's commit, so once it is written the roots the release recorded are in the records.
	loadReleaseMsg = releaseMessage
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

// loadStage is one sampled fact line from the base arm's #7901 stage sample (loadStageMsg): its
// consumer, fact, outcome and stage durations.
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

// loadSettle is how long each step of c-same-decisions settles, on both arms alike, sized for the
// rest, one pass, one rank read and its pass at INFRA's size. The daemon's rest is twice the summed
// passes of its cycle, never less than 2 s, so at X = 1.5 s that is about 2 × (2.3 + 2.5) + 2.3 +
// 2.5 ≈ 14.4 s, and 30 s leaves it a margin. It shows none of that happened: the rank wait
// (loadRankSettle) reads the rank, and the catch-up step's wait (loadCatchUpBound) reads its
// release, rather than trust the settle.
const loadSettle = 30 * time.Second

// loadRankSettle bounds the wait for a current rank after loadSettle, because a rank read and
// the pass that applies it can still be pending when the fixed settle ends.
const loadRankSettle = 120 * time.Second

// loadCatchUpStep is the c-same-decisions step that stops the daemon, publishes a new root while
// it is down and boots it again, so the boot's catch-up holds the root until the Dispatch consumer
// reaches the stream position the boot measured.
const loadCatchUpStep = "a-catch-up-hold-and-its-release"

// loadCatchUpBound bounds each catch-up wait: observing the held listing while the root's
// event read-back is gated, then, after opening that gate, observing the release and root state.
const loadCatchUpBound = 5 * time.Minute

// loadHeldRoot is the root's durable Dispatch mirror row, read while its event read-back is
// gated. Reconcile writes this row from its listing before admission holds the summary.
// A positive sequence in this row, no issue record and no applied event distinguish an actual
// listed, held root from a key absent simply because the daemon never saw it. The row is read by
// the catch-up's own root key (loadCatchUp's Root).
type loadHeldRoot struct {
	At           time.Time `json:"at"`
	Seq          int64     `json:"seq"`
	Status       string    `json:"status"`
	Parent       string    `json:"parent"`
	Labels       []string  `json:"labels"`
	Recorded     bool      `json:"recorded"`
	EventApplied bool      `json:"eventApplied"`
}

// loadCatchUp records both bounded waits and their evidence. Target is the stream's last
// sequence after publishing the root while the daemon is down. HeldRoot is read after this
// boot's hold line, before allowing that root's event read-back to finish.
type loadCatchUp struct {
	Root             string        `json:"root"`
	EventID          string        `json:"eventId"`
	Seq              int64         `json:"seq"`
	Target           int64         `json:"target"`
	Boot             int           `json:"boot"`
	Booted           time.Time     `json:"booted"`
	Hold             *loadHold     `json:"hold,omitempty"`
	HeldRoot         *loadHeldRoot `json:"heldRoot,omitempty"`
	ReadBackBlocked  time.Time     `json:"readBackBlocked,omitzero"`
	ReadBackReleased time.Time     `json:"readBackReleased,omitzero"`
	Release          *loadRelease  `json:"release,omitempty"`
	RootState        string        `json:"rootState,omitempty"`
	RootRead         time.Time     `json:"rootRead,omitzero"`
	HoldWaited       time.Duration `json:"holdWaited"`
	Waited           time.Duration `json:"waited"`
	Bound            bool          `json:"bound"`
	Error            string        `json:"error,omitempty"`
}

// loadDump is the state c-same-decisions compares after a step: every issue's key, phase, status,
// tree, whether it holds a slot, its hold and its awaiting kind; the admission block of the state
// route with its times removed and its lists sorted; and the set of notices the daemon published
// to the project's controller role topic during the step (kind and issue), excluding other topics.
type loadDump struct {
	Issues    []string        `json:"issues"`
	Admission json.RawMessage `json:"admission"`
	Notices   []string        `json:"notices"`
}

// loadStepReport is one step of c-same-decisions: its name, when it began, its rank wait after
// loadSettle (zero if the first read is current), whether the wait reached its bound, when its
// dump began to be read, the dump, what the step drove, and, on the catch-up step alone, what it
// read of its hold, release and root before it settled (loadCatchUp).
type loadStepReport struct {
	Name        string        `json:"name"`
	Began       time.Time     `json:"began"`
	RankSettled time.Duration `json:"rankSettled"`
	RankBound   bool          `json:"rankBound"`
	Dumped      time.Time     `json:"dumped"`
	Dump        loadDump      `json:"dump"`
	Note        string        `json:"note,omitempty"`
	CatchUp     *loadCatchUp  `json:"catchUp,omitempty"`
}

// dumpDiff is the first difference of two dumps, "" where they are equal.
func dumpDiff(base, head loadDump) string {
	if !slices.Equal(base.Issues, head.Issues) {
		for n := range max(len(base.Issues), len(head.Issues)) {
			b, h := "", ""
			if n < len(base.Issues) {
				b = base.Issues[n]
			}
			if n < len(head.Issues) {
				h = head.Issues[n]
			}
			if b != h {
				return fmt.Sprintf("issue %q at the base, %q at the head", b, h)
			}
		}
	}
	if string(base.Admission) != string(head.Admission) {
		return admissionDiff(base.Admission, head.Admission)
	}
	if !slices.Equal(base.Notices, head.Notices) {
		return fmt.Sprintf("notices %v at the base, %v at the head", base.Notices, head.Notices)
	}
	return ""
}

// rankSettleResult leaves a dump comparison not run if either arm's rank wait reached its bound,
// naming every such arm and step. It always reports both arms' waits and the steps that were
// still unread after loadSettle, and otherwise keeps the comparison's outcome and reason.
func rankSettleResult(outcome, reason string, base, head []loadStepReport) (string, string) {
	var bounds, waits, unread []string
	for _, arm := range []struct {
		name  string
		steps []loadStepReport
	}{{"base", base}, {"head", head}} {
		var armWaits, armUnread []string
		for _, step := range arm.steps {
			armWaits = append(armWaits, fmt.Sprintf("%s %.1fs", step.Name, step.RankSettled.Seconds()))
			if step.RankBound {
				bounds = append(bounds, arm.name+" "+step.Name)
			}
			if step.RankSettled > 0 {
				armUnread = append(armUnread, step.Name)
			}
		}
		waits = append(waits, arm.name+": "+strings.Join(armWaits, ", "))
		unread = append(unread, arm.name+": "+cmp.Or(strings.Join(armUnread, ", "), "none"))
	}
	if len(bounds) > 0 {
		outcome, reason = "not-run", fmt.Sprintf("rank not current within %s: %s", loadRankSettle, strings.Join(bounds, ", "))
	}
	return outcome, reason + "; rank waits " + strings.Join(waits, "; ") +
		fmt.Sprintf("; rank unread after %s %s", loadSettle, strings.Join(unread, "; "))
}

// The admission states a released root may stand in, as the catch-up step reads them
// (loadCatchUp's RootState) and as the judge reads them in a dump (rootInDump).
const (
	rootSlotted = "slotted"
	rootWaiting = "waiting"
)

// rootInDump is root's issue line in d, "" where d holds none, and root's admission state there:
// rootSlotted where that line holds a slot, rootWaiting where the admission block's waiting list
// names root, and "" where it is in neither.
func rootInDump(d loadDump, root string) (line, state string) {
	n := slices.IndexFunc(d.Issues, func(l string) bool { return strings.HasPrefix(l, root+" ") })
	if n < 0 {
		return "", ""
	}
	line = d.Issues[n]
	if strings.Contains(line, " slot=true ") {
		return line, rootSlotted
	}
	var admission struct {
		Waiting []string `json:"waiting"`
	}
	if json.Unmarshal(d.Admission, &admission) == nil && slices.Contains(admission.Waiting, root) {
		return line, rootWaiting
	}
	return line, ""
}

// loadStamp is t as a RESULT line names a time.
func loadStamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// heldRootUnsettled checks positive listing evidence, not absence from issues alone.
// With the root's own event read-back blocked, the committed mirror row came from Reconcile's
// listing. Its fresh todo summary, absent issue record and unprocessed event satisfy
// applySummary's hold rule; the boot's hold line supplies the actual target and ack floor.
func heldRootUnsettled(c *loadCatchUp) string {
	switch {
	case c.EventID == "" || c.Seq <= 0 || c.Target <= 0:
		return "no published root event, issue sequence or stream target was recorded"
	case c.Hold == nil || c.Hold.Count <= 0 || c.Hold.Target != c.Target || c.Hold.AckFloor >= c.Target:
		return "the hold line does not show roots held at the published stream target"
	case c.HeldRoot == nil:
		return "no committed listing of the held root was read"
	}
	h := c.HeldRoot
	switch {
	case h.Seq != c.Seq || h.Status != "todo" || h.Parent != "" || !slices.Contains(h.Labels, dispatch.LegionLabel):
		return "the held listing does not show the published labelled todo root at its sequence"
	case h.Recorded || h.EventApplied:
		return "the listing was read after the root was recorded or its event applied"
	case h.At.Before(c.Hold.At) || h.At.Before(c.Booted):
		return "the held root's listing was read before this boot's hold"
	case c.ReadBackBlocked.IsZero() || c.ReadBackBlocked.Before(c.Booted) || c.ReadBackBlocked.After(h.At):
		return "the root's event read-back was not blocked when its held listing was read"
	}
	return ""
}

// catchUpUnsettled is why step, one arm's catch-up step, cannot be compared, "" where it can. Its
// evidence (loadCatchUp) must name the root the step drove; hold a hold line of the step's own boot
// and the release of that hold, at a position that reaches the hold's target, before the dump; hold
// the root's admission state, read between that release and the dump; and not have reached its
// bound. The dump itself must hold the root, recorded and holding a slot or waiting in the
// admission line (rootInDump). Neither the root's applied event nor a current rank shows any of
// this: admission holds the root in its own memory, and only the release records it.
func catchUpUnsettled(step loadStepReport) string {
	c := step.CatchUp
	if c == nil {
		return "recorded no catch-up evidence"
	}
	var why string
	switch {
	case c.Root != step.Note:
		why = fmt.Sprintf("its evidence names the root %s, not the step's %s", c.Root, step.Note)
	case c.Root == "" || c.Boot <= 0 || c.Booted.IsZero() || c.Booted.Before(step.Began):
		why = "no start of this step's boot was recorded"
	case c.Hold == nil:
		why = fmt.Sprintf("no hold line since boot %d began at %s", c.Boot, loadStamp(c.Booted))
	case c.Hold.At.Before(c.Booted):
		why = fmt.Sprintf("its hold line at %s came before boot %d began at %s", loadStamp(c.Hold.At), c.Boot, loadStamp(c.Booted))
	case c.Release == nil:
		why = heldRootUnsettled(c)
		if why == "" {
			why = fmt.Sprintf("no release line followed the hold at %s", loadStamp(c.Hold.At))
		}
	case !c.Release.At.After(c.Hold.At):
		why = fmt.Sprintf("its release line at %s does not follow the hold at %s", loadStamp(c.Release.At), loadStamp(c.Hold.At))
	case !c.Release.reaches(c.Hold.Target):
		why = fmt.Sprintf("the release at %s read ack floor %d of a consumer not idle, short of the hold's target %d", loadStamp(c.Release.At),
			c.Release.AckFloor, c.Hold.Target)
	case step.Dumped.IsZero():
		why = fmt.Sprintf("the release at %s was read, but the step took no dump", loadStamp(c.Release.At))
	case !c.Release.At.Before(step.Dumped):
		why = fmt.Sprintf("the release at %s came %.3fs after the dump at %s", loadStamp(c.Release.At), c.Release.At.Sub(step.Dumped).Seconds(),
			loadStamp(step.Dumped))
	case (c.RootState != rootSlotted && c.RootState != rootWaiting) || c.RootRead.Before(c.Release.At) || !c.RootRead.Before(step.Dumped):
		why = fmt.Sprintf("%s's admission state was not read between the release at %s and the dump at %s", c.Root, loadStamp(c.Release.At),
			loadStamp(step.Dumped))
	default:
		if why = heldRootUnsettled(c); why != "" {
			break
		}
		if c.ReadBackReleased.Before(c.HeldRoot.At) || !c.ReadBackReleased.Before(c.Release.At) || c.Release.Count <= 0 {
			why = "the read-back gate was not opened between the held listing and its release"
			break
		}
		switch line, state := rootInDump(step.Dump, c.Root); {
		case line == "":
			why = fmt.Sprintf("%s is absent from the dump's issues", c.Root)
		case state == "":
			why = fmt.Sprintf("%s's issue line %q holds no slot, and the dump's admission line does not name it", c.Root, line)
		}
	}
	if c.Bound {
		bound := fmt.Sprintf("a catch-up wait reached its bound of %s (held listing %.3fs, release/root %.3fs)", loadCatchUpBound,
			c.HoldWaited.Seconds(), c.Waited.Seconds())
		if why == "" {
			return bound
		}
		return bound + ": " + why
	}
	return why
}

// String names what c shows: the root, the boot and its start, the hold with its position and the
// time from the boot's start to it, the release with its position and the time from the hold to
// it, the root's state and when it was read, and the wait against its bound.
func (c loadCatchUp) String() string {
	parts := []string{fmt.Sprintf("root %s event %s seq %d target %d, boot %d began %s", c.Root, c.EventID, c.Seq, c.Target, c.Boot, loadStamp(c.Booted))}
	if c.Hold != nil {
		parts = append(parts, fmt.Sprintf("hold at %s, %.3fs after the boot began (count %d, target %d, ack floor %d)", loadStamp(c.Hold.At),
			c.Hold.At.Sub(c.Booted).Seconds(), c.Hold.Count, c.Hold.Target, c.Hold.AckFloor))
	} else {
		parts = append(parts, "no hold")
	}
	if h := c.HeldRoot; h != nil {
		parts = append(parts, fmt.Sprintf("held listing %s seq %d status %s parent %q labels %v recorded %t event applied %t at %s",
			c.Root, h.Seq, h.Status, h.Parent, h.Labels, h.Recorded, h.EventApplied, loadStamp(h.At)))
	} else {
		parts = append(parts, "no held listing")
	}
	parts = append(parts, "read-back blocked "+loadStamp(c.ReadBackBlocked)+", opened "+loadStamp(c.ReadBackReleased))
	switch {
	case c.Release == nil:
		parts = append(parts, "no release")
	case c.Hold == nil:
		parts = append(parts, fmt.Sprintf("release at %s (count %d, ack floor %d, idle %t, admitted %d)", loadStamp(c.Release.At),
			c.Release.Count, c.Release.AckFloor, c.Release.Idle, c.Release.Admitted))
	default:
		parts = append(parts, fmt.Sprintf("release at %s, %.3fs after the hold (count %d, ack floor %d, idle %t, admitted %d)", loadStamp(c.Release.At),
			c.Release.At.Sub(c.Hold.At).Seconds(), c.Release.Count, c.Release.AckFloor, c.Release.Idle, c.Release.Admitted))
	}
	if c.RootState != "" {
		parts = append(parts, fmt.Sprintf("%s %s at %s", c.Root, c.RootState, loadStamp(c.RootRead)))
	} else {
		parts = append(parts, c.Root+"'s state not read")
	}
	parts = append(parts, fmt.Sprintf("waits held listing %.3fs, release/root %.3fs, each bounded at %s (bound reached %t)",
		c.HoldWaited.Seconds(), c.Waited.Seconds(), loadCatchUpBound, c.Bound))
	if c.Error != "" {
		parts = append(parts, "last read error: "+strings.ReplaceAll(c.Error, "\n", " "))
	}
	return strings.Join(parts, ", ")
}

// catchUpReading names what step's catch-up evidence shows, for a RESULT line (loadCatchUp's
// String), and the dump with the time from the release to it.
func catchUpReading(step loadStepReport) string {
	c := step.CatchUp
	if c == nil {
		return "no evidence, dump at " + loadStamp(step.Dumped)
	}
	dumped := "dump at " + loadStamp(step.Dumped)
	if step.Dumped.IsZero() {
		return c.String() + ", no dump"
	}
	if c.Release != nil {
		dumped += fmt.Sprintf(", %.3fs after the release", step.Dumped.Sub(c.Release.At).Seconds())
	}
	return c.String() + ", " + dumped
}

// loadArmSteps is one arm's c-same-decisions steps, by the arm's name.
type loadArmSteps struct {
	name  string
	steps []loadStepReport
}

// catchUpSettleResult leaves a result not run where any of arms ran no catch-up step or its
// catch-up step cannot be compared (catchUpUnsettled), naming each such arm and why ahead of the
// reason the result had. It always reports each of arms' catch-up evidence (catchUpReading), and
// otherwise keeps the result's outcome and reason: where every arm's catch-up settled before its
// dump, a difference of the dumps still fails.
func catchUpSettleResult(outcome, reason string, arms ...loadArmSteps) (string, string) {
	var unsettled, readings []string
	for _, arm := range arms {
		n := slices.IndexFunc(arm.steps, func(s loadStepReport) bool { return s.Name == loadCatchUpStep })
		if n < 0 {
			unsettled = append(unsettled, arm.name+": ran no "+loadCatchUpStep+" step")
			readings = append(readings, arm.name+": no step")
			continue
		}
		if why := catchUpUnsettled(arm.steps[n]); why != "" {
			unsettled = append(unsettled, arm.name+": "+why)
		}
		readings = append(readings, arm.name+": "+catchUpReading(arm.steps[n]))
	}
	if len(unsettled) > 0 {
		outcome, reason = "not-run", fmt.Sprintf("%s not settled before its dump (%s); %s", loadCatchUpStep, strings.Join(unsettled, "; "), reason)
	}
	return outcome, reason + "; catch-up " + strings.Join(readings, "; ")
}

// sameDecisionsSettleResult applies c-same-decisions' settlement rules to one arm's result: the
// rank waits of both arms (rankSettleResult), then the catch-up evidence the result rests on. The
// base's result is its own run's, so only the base's catch-up step can leave it not run, and a
// head that is missing or unsettled never hides the base's own failure; the head's result compares
// both arms' dumps, so either arm's catch-up step can leave it not run.
func sameDecisionsSettleResult(arm, outcome, reason string, base, head []loadStepReport) (string, string) {
	outcome, reason = rankSettleResult(outcome, reason, base, head)
	if arm == "base" {
		return catchUpSettleResult(outcome, reason, loadArmSteps{"base", base})
	}
	return catchUpSettleResult(outcome, reason, loadArmSteps{"base", base}, loadArmSteps{"head", head})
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

// loadHold is one line of the roots a reconcile holds back (loadHoldMsg): how many, the stream
// position the Dispatch consumer must reach to release them, and its ack floor when they were held.
type loadHold struct {
	At       time.Time `json:"at"`
	Count    int       `json:"count"`
	Target   int64     `json:"target"`
	AckFloor int64     `json:"ackFloor"`
}

func (l loadLine) hold() (loadHold, error) {
	h := loadHold{At: l.Time}
	err := l.fields(map[string]any{"count": &h.Count, "target": &h.Target, "ack_floor": &h.AckFloor})
	return h, err
}

// loadRelease is one line of the release of the held roots (loadReleaseMsg): how many, the Dispatch
// consumer's ack floor and whether it was idle, and how many roots the release's pass admitted.
type loadRelease struct {
	At       time.Time `json:"at"`
	Count    int       `json:"count"`
	AckFloor int64     `json:"ackFloor"`
	Idle     bool      `json:"idle"`
	Admitted int       `json:"admitted"`
}

func (l loadLine) release() (loadRelease, error) {
	r := loadRelease{At: l.Time}
	err := l.fields(map[string]any{"count": &r.Count, "ack_floor": &r.AckFloor, "idle": &r.Idle, "admitted": &r.Admitted})
	return r, err
}

// reaches says whether the consumer's position the release read reaches target, by the daemon's
// own rule (intake.DispatchConsumerPosition's Reached): an ack floor at or past it, or an idle
// consumer.
func (r loadRelease) reaches(target int64) bool {
	return intake.DispatchConsumerPosition{AckFloorStream: r.AckFloor, Idle: r.Idle}.Reached(target)
}

// catchUpLines is the hold and the release of the boot that began at booted, read from the hold and
// release lines of a daemon's log: the first hold line at or after booted, and the first release
// line after that hold whose position reaches the hold's target. Either is nil where the lines
// hold none, and so a release whose hold came before booted, an earlier boot's, is never this
// boot's. Admission releases every root it holds at once, at a target no lower than any hold's
// (admit's holdDeferred), so a hold line that repeats, or a later hold before the release, does
// not move which release released the first hold's roots.
func catchUpLines(holds []loadHold, releases []loadRelease, booted time.Time) (*loadHold, *loadRelease) {
	n := slices.IndexFunc(holds, func(h loadHold) bool { return !h.At.Before(booted) })
	if n < 0 {
		return nil, nil
	}
	hold := &holds[n]
	for n := range releases {
		r := &releases[n]
		if r.At.After(hold.At) && r.reaches(hold.Target) {
			return hold, r
		}
	}
	return hold, nil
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
	Holds         []loadHold
	Releases      []loadRelease
	RankFallbacks int
	// Other counts the lines of every other message, which the rig reads nothing of.
	Other int
}

// add reads one line into the log, by its message: a line of a kind the rig reads that does not
// decode is an error, so a reader never counts a line it could not read.
func (g *loadLog) add(line loadLine) error {
	var err error
	switch line.Msg {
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
	case loadHoldMsg:
		var h loadHold
		if h, err = line.hold(); err == nil {
			g.Holds = append(g.Holds, h)
		}
	case loadReleaseMsg:
		var r loadRelease
		if r, err = line.release(); err == nil {
			g.Releases = append(g.Releases, r)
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

// readLoadLog reads a daemon's JSON log whole.
func readLoadLog(r io.Reader) (loadLog, error) {
	var log loadLog
	err := log.read(r)
	return log, err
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

// readLoadStatements reads the rows loadStatementsQuery printed.
func readLoadStatements(r io.Reader) ([]loadStatement, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = 4
	var rows []loadStatement
	for {
		record, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read the statements: %w", err)
		}
		calls, err := strconv.ParseInt(record[0], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the calls of %q: %w", record[3], err)
		}
		millis, err := strconv.ParseFloat(record[1], 64)
		if err != nil {
			return nil, fmt.Errorf("the total time of %q: %w", record[3], err)
		}
		returned, err := strconv.ParseInt(record[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("the rows of %q: %w", record[3], err)
		}
		rows = append(rows, loadStatement{Calls: calls, TotalTime: time.Duration(millis * float64(time.Millisecond)), Rows: returned, Query: record[3]})
	}
}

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

// readEveryLine reads the log fixture name whole and fails where a line is of no kind the rig
// reads or a kind's reader cannot decode it, so a line the fixture holds is never passed over.
func readEveryLine(t *testing.T, name string) loadLog {
	t.Helper()
	raw := loadFixture(t, name)
	log, err := readLoadLog(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	lines := 0
	for _, line := range bytes.Split(raw, []byte("\n")) {
		if len(bytes.TrimSpace(line)) > 0 {
			lines++
		}
	}
	read := len(log.Passes) + len(log.OwedFailures) + len(log.Completions) + len(log.Behind) + len(log.ListenerOld) +
		len(log.Stages) + len(log.Refreshes) + len(log.TurnHolds) + len(log.RankReads) + len(log.ConfirmFails) + len(log.Waits) + len(log.OpenedRuns) + len(log.Repairs) +
		len(log.NotStored) + len(log.Holds) + len(log.Releases)
	if log.Other != 0 || log.RankFallbacks != 0 || read != lines {
		t.Fatalf("%s: read %d of its %d lines (%d of another kind, %d rank fallbacks)", name, read, lines, log.Other, log.RankFallbacks)
	}
	return log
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

// The rig's readers read each line its fixtures hold, every field each check reads, from a
// production daemon's log, the head arm's log of the rig's smoke, a base daemon's boot and stage
// sample, both arms' turn-holder lines of a smoke, both arms' rank read lines of a measured
// c-same-decisions run, a measured head's failed task confirmations, and the state route's
// consumers, and the event mix the Dispatch publisher draws by.
func TestTheLoadRigReadsEveryLineItsFixturesHold(t *testing.T) {
	t.Parallel()
	t.Run("production-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "production-lines.jsonl")
		if len(log.Behind) != 1 || len(log.ListenerOld) != 1 || len(log.Completions) != 1 || len(log.Waits) != 1 {
			t.Fatalf("production lines = %d behind, %d listener refusals, %d completions, %d waits; want one of each", len(log.Behind), len(log.ListenerOld), len(log.Completions), len(log.Waits))
		}
		behind := log.Behind[0]
		if behind.Consumer != "legion-go-ACME-github" || behind.BehindSeconds != 1860 || behind.Pending != 7339 || behind.StreamSeq == 0 || behind.PublishedAt.IsZero() {
			t.Errorf("behind line = %+v", behind)
		}
		if old := log.ListenerOld[0]; old.Age != 35*time.Minute+56*time.Second || old.Window != 15*time.Minute || old.Reported.IsZero() {
			t.Errorf("listener refusal = %+v, want an age of 35m56s in a window of 15m", old)
		}
		// A release before the completion line's took and started: the reader tells their absence
		// apart, which c-production reads as not run.
		if c := log.Completions[0]; c.Status != 200 || c.Issue != "ACME-1" || c.HasTook || c.HasStarted {
			t.Errorf("completion = %+v, want status 200 of ACME-1 with neither took nor started", c)
		}
		if w := log.Waits[0]; w.Issue != "ACME-2" || len(w.Blockers) != 7 {
			t.Errorf("waits line = %+v", w)
		}
	})
	t.Run("head-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "head-lines.jsonl")
		facts := map[string]loadPass{}
		for _, p := range log.Passes {
			if p.Duration <= 0 || p.Began.IsZero() || p.At.Before(p.Ended()) || p.Reads <= 0 {
				t.Errorf("pass line = %+v, want a duration, a beginning, its line at or after its end and a read", p)
			}
			facts[p.Fact] = p
		}
		for _, fact := range []string{"intake.OwedPass", "intake.P0BoundChanged", "intake.ControllerTick", "intake.DispatchIssue",
			"intake.ProjectUpdated", "intake.DaemonBooted", "intake.RankDecisionRead", "intake.DispatchConsumerPosition"} {
			p, ok := facts[fact]
			if !ok {
				t.Errorf("no pass line of %s", fact)
				continue
			}
			if p.Owed != (fact == "intake.OwedPass") {
				t.Errorf("the pass of %s reads owed=%t", fact, p.Owed)
			}
		}
		if owed := facts["intake.OwedPass"]; owed.Paid == 0 {
			t.Errorf("the owed pass = %+v, want the count it paid", owed)
		}
		if len(log.OwedFailures) != 1 || log.OwedFailures[0].Failures < 1 || log.OwedFailures[0].Error == "" {
			t.Errorf("owed failures = %+v, want one line with its error and its failures in a row", log.OwedFailures)
		}
		if len(log.Completions) != 1 {
			t.Fatalf("completions = %+v, want one", log.Completions)
		}
		if c := log.Completions[0]; c.Status != 200 || !c.HasTook || c.Took <= 0 || !c.HasStarted || c.Started != "implementer" {
			t.Errorf("completion = %+v, want status 200 with took and started implementer", c)
		}
		if len(log.Refreshes) != 1 || log.Refreshes[0].Held < log.Refreshes[0].Read || log.Refreshes[0].Read <= 0 || log.Refreshes[0].Failed {
			t.Errorf("refresh lines = %+v, want one read held under the lock", log.Refreshes)
		}
	})
	t.Run("boot-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "boot-lines.jsonl")
		if len(log.OpenedRuns) != 1 || log.OpenedRuns[0].Count != 3090 {
			t.Errorf("opened runs = %+v, want the one boot's 3090", log.OpenedRuns)
		}
		if len(log.Repairs) != 2 || log.Repairs[0].Duplicate || !log.Repairs[1].Duplicate || log.Repairs[0].Count != 0 || log.Repairs[1].Count != 0 {
			t.Errorf("cutover repairs = %+v, want one that ran and one taken as a duplicate, each owing no merger", log.Repairs)
		}
	})
	t.Run("turn-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "turn-lines.jsonl")
		if len(log.TurnHolds) != 5 {
			t.Fatalf("turn holds = %+v, want the fixture's five", log.TurnHolds)
		}
		for _, h := range log.TurnHolds {
			if !strings.HasPrefix(h.Fact, "intake.") || h.Source == "" || h.EventID == "" || h.Held < 50*time.Millisecond ||
				h.LockWait <= 0 || h.LockWait >= h.Held || len(h.Handlers) != 3 {
				t.Errorf("turn hold = %+v, want a fact, its source and event, a hold over the smoke's 50 ms with its lock wait inside it, and three handlers", h)
			}
			var handled time.Duration
			for _, handler := range h.Handlers {
				if !strings.HasPrefix(handler.Handler, "*") || handler.Took <= 0 {
					t.Errorf("handler time = %+v, want a handler's Go type and its time", handler)
				}
				handled += handler.Took
			}
			if handled+h.LockWait+h.Settle > h.Held {
				t.Errorf("turn hold = %+v: its lock wait, handlers and settle add up past the time it held the turn", h)
			}
		}
		longest := longestTurnHolds(log.TurnHolds, 2)
		if len(longest) != 2 || longest[0].Held != 4312118926 || longest[1].Held != 3213471875 {
			t.Errorf("the two longest holds = %+v, want the base's and the head's first boots", longest)
		}
		if got := longest[0].String(); !strings.HasPrefix(got, "intake.DaemonBooted daemon/boot:ACME:1 at 2026-12-10T10:01:25.295009751Z held 4.312s (lock 0.002s, *blockers.Mirror 0.000s, *workflow.Engine 3.778s") {
			t.Errorf("the longest hold reads %q", got)
		}
		if all := longestTurnHolds(log.TurnHolds, 10); len(all) != 5 {
			t.Errorf("the ten longest of five holds = %d, want all five", len(all))
		}
	})
	t.Run("rank-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "rank-lines.jsonl")
		if len(log.RankReads) != 6 {
			t.Fatalf("rank reads = %+v, want the fixture's six", log.RankReads)
		}
		head := log.RankReads[:3]
		base := log.RankReads[3:]
		for _, r := range log.RankReads {
			if r.Ask == 0 || r.At.IsZero() || r.Asked.IsZero() || r.Took.IsZero() || r.Took.Before(r.Asked) || r.At.Before(r.Took) || r.Fetch <= 0 {
				t.Errorf("rank read = %+v, want an ask id, ordered asked/took/applied times and a positive fetch duration", r)
			}
		}
		if head[0].Taken || !head[0].Answered || head[0].Failures != 1 || head[0].Backoff != 826*time.Millisecond {
			t.Errorf("head ask 5 = %+v, want answered not taken, failures 1, backoff 826ms", head[0])
		}
		if !head[1].Taken || !head[1].Answered || head[1].Failures != 1 || head[1].Backoff != 0 {
			t.Errorf("head ask 8 = %+v, want taken, failures 1, backoff 0", head[1])
		}
		if !head[2].Taken || head[2].Failures != 0 || head[2].Backoff != 0 {
			t.Errorf("head ask 14 = %+v, want taken, failures 0, backoff 0", head[2])
		}
		if base[1].Answered || base[1].Taken || !strings.Contains(base[1].Unread, "terminated signal received") || base[1].Backoff != 885*time.Millisecond {
			t.Errorf("base ask 32 = %+v, want unread terminated signal, backoff 885ms", base[1])
		}
		if got := head[0].outcome(); got != "answer not taken (failures 1, backoff 0.826s)" {
			t.Errorf("head[0].outcome() = %q", got)
		}
		if got := head[2].outcome(); got != "answer taken" {
			t.Errorf("head[2].outcome() = %q", got)
		}
		if got := base[1].outcome(); !strings.HasPrefix(got, "unread: Dispatch did not answer the read:") || !strings.HasSuffix(got, "(failures 1, backoff 0.885s)") {
			t.Errorf("base[1].outcome() = %q", got)
		}
		gaps := askGaps(head)
		if len(gaps) != 3 || gaps[0].Read.Ask != 5 || gaps[0].Taken.Ask != 8 || gaps[0].Gap().Round(time.Millisecond) != 11883*time.Millisecond {
			t.Errorf("head ask gaps = %+v, want ask 5 taken by ask 8 after 11.883s", gaps)
		}
		longest := longestAskGaps(gaps, 2)
		if len(longest) != 2 || longest[0].Read.Ask != 5 || longest[1].Read.Ask != 8 {
			t.Errorf("longest head ask gaps = %+v, want ask 5 then ask 8", longest)
		}
		reading := rankReadingAt(head, head[1].At.Add(10*time.Second))
		if !strings.Contains(reading, "the last read before it: ask 8 ") || !strings.Contains(reading, "the next read: ask 14 ") || !strings.Contains(reading, "after it") {
			t.Errorf("rankReadingAt = %q, want ask 8 before and ask 14 after", reading)
		}
	})
	t.Run("confirm-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "confirm-lines.jsonl")
		if len(log.ConfirmFails) != 2 {
			t.Fatalf("confirmation failures = %+v, want the fixture's two", log.ConfirmFails)
		}
		for n, claim := range []string{"legion-acme-acme-243-planner", "legion-acme-acme-242-planner"} {
			f := log.ConfirmFails[n]
			if f.Claim != claim || f.At.IsZero() || !strings.HasSuffix(f.Error, "context deadline exceeded") {
				t.Errorf("confirmation failure %d = %+v, want %s's, at its time, failed on its context's deadline", n, f, claim)
			}
		}
	})
	t.Run("base-stage-lines.jsonl", func(t *testing.T) {
		t.Parallel()
		log := readEveryLine(t, "base-stage-lines.jsonl")
		if len(log.Stages) != 3 {
			t.Fatalf("stage lines = %+v, want the fixture's three", log.Stages)
		}
		all := dispatchStageHandlers(log.Stages, "legion-go-ACME-dispatch", "intake.DispatchIssue", time.Time{}, time.Time{})
		if len(all) != 3 || medianDuration(all) != float64(2031785089)/float64(time.Second) {
			t.Errorf("all handlers = %v, median = %.6f, want 3 lines with median 2.031785s", all, medianDuration(all))
		}
		win := dispatchStageHandlers(log.Stages, "legion-go-ACME-dispatch", "intake.DispatchIssue", log.Stages[0].At.Add(time.Second), log.Stages[2].At.Add(-time.Second))
		if len(win) != 1 || medianDuration(win) != float64(2020243927)/float64(time.Second) {
			t.Errorf("windowed handlers = %v, median = %.6f, want the middle line 2.020244s", win, medianDuration(win))
		}
	})
	t.Run("state-consumers.json", func(t *testing.T) {
		t.Parallel()
		consumers, err := readLoadConsumers(loadFixture(t, "state-consumers.json"))
		if err != nil {
			t.Fatal(err)
		}
		read, unavailable := map[string]bool{}, 0
		for _, c := range consumers {
			if !strings.HasPrefix(c.Name, "legion-go-ACME-") {
				t.Errorf("consumer %+v names no consumer of ACME", c)
			}
			if c.Unavailable != "" {
				unavailable++
				continue
			}
			if c.Waiting == 0 || c.OldestAt == nil || c.OldestAgeSeconds == nil || c.LastHandledAt == nil {
				t.Errorf("production consumer %+v, want its waiting count, its oldest message and its age, and its last handling", c)
			}
			read[c.Name] = true
		}
		if len(read) != 3 || unavailable != 1 {
			t.Fatalf("consumers = %+v, want the three of production's reading and the rig's one read unavailable", consumers)
		}
	})
	t.Run("event-mix.json", func(t *testing.T) {
		t.Parallel()
		mix, err := readLoadMix(loadFixture(t, "event-mix.json"))
		if err != nil {
			t.Fatal(err)
		}
		for class := range mix.Classes {
			if !slices.Contains([]string{"line-root", "slot-holder", "recorded-other", "unrecorded-out-of-todo", "unrecorded-todo-unlabelled", "new-labelled-root"}, class) {
				t.Errorf("the mix names class %s, which the rig does not draw", class)
			}
		}
	})
}

// The rig finds the live records read's row in pg_stat_statements by the text that survives the
// extension's normalization, in each arm's capture from the rig's smoke, and refuses a reading
// where that row is missing or doubled.
func TestTheLoadRigFindsTheLiveIssuesStatement(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"pg-stat-statements.csv", "pg-stat-statements-base.csv"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rows, err := readLoadStatements(bytes.NewReader(loadFixture(t, name)))
			if err != nil {
				t.Fatal(err)
			}
			found, err := liveIssuesStatement(rows)
			if err != nil {
				t.Fatal(err)
			}
			if found.Calls <= 0 || found.TotalTime <= 0 || !strings.Contains(found.Query, "union all") || !strings.Contains(found.Query, "$1") {
				t.Errorf("the live records read = %+v, want calls, a total time and the normalized union", found)
			}
			without := slices.DeleteFunc(slices.Clone(rows), func(row loadStatement) bool { return row.Query == found.Query })
			if _, err := liveIssuesStatement(without); err == nil {
				t.Error("a reading without the live records read found one")
			}
			if _, err := liveIssuesStatement(append(slices.Clone(rows), found)); err == nil {
				t.Error("a reading with the live records read twice found one")
			}
		})
	}
}

// A completion planner whose task confirmation failed after the boot is as settled as one whose
// confirmation committed, over the two failures of the measured c-same-decisions head's second
// boot (confirm-lines.jsonl), which started at 12:25:08.692875077Z by that log's
// `legion daemon started` line; a planner neither committed nor failed, a failure before the boot,
// and a failure in the last 5 s are not.
func TestTheLoadRigCountsAFailedConfirmationAsSettled(t *testing.T) {
	t.Parallel()
	log := readEveryLine(t, "confirm-lines.jsonl")
	booted := time.Date(2026, 12, 10, 12, 25, 8, 692875077, time.UTC)
	last := log.ConfirmFails[len(log.ConfirmFails)-1].At
	for _, row := range []struct {
		name        string
		unconfirmed []string
		booted, now time.Time
		settled     bool
	}{
		{"each unconfirmed planner failed after the boot", []string{"legion-acme-acme-243-planner", "legion-acme-acme-242-planner"}, booted, last.Add(10 * time.Second), true},
		{"every planner committed", nil, booted, last.Add(10 * time.Second), true},
		{"a planner neither committed nor failed", []string{"legion-acme-acme-243-planner", "legion-acme-acme-246-planner"}, booted, last.Add(10 * time.Second), false},
		{"the failures came before the boot", []string{"legion-acme-acme-243-planner"}, last.Add(time.Second), last.Add(10 * time.Second), false},
		{"a failure in the last 5 s", []string{"legion-acme-acme-243-planner", "legion-acme-acme-242-planner"}, booted, last.Add(3 * time.Second), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := confirmationsSettled(row.unconfirmed, log.ConfirmFails, row.booted, row.now); got != row.settled {
				t.Errorf("confirmationsSettled = %t, want %t", got, row.settled)
			}
		})
	}
}

// The rig reads a real line of a Dispatch event the daemon dropped as not stored, from the base arm
// of a measured c-keeps-up run (not-stored-lines.jsonl), and an arm whose log holds any such line
// is not run, its result naming how many lines it held ahead of the reason its rule gave; an arm
// whose log holds none keeps its result.
func TestTheLoadRigReadsDispatchEventsDroppedAsNotStored(t *testing.T) {
	t.Parallel()
	log := readEveryLine(t, "not-stored-lines.jsonl")
	if len(log.NotStored) != 1 {
		t.Fatalf("not-stored lines = %+v, want the fixture's one", log.NotStored)
	}
	if n := log.NotStored[0]; n.EventID != "dispatch-ACME-15-2" || n.Issue != "ACME-15" || n.Project != "" || n.Seq != 2 || n.At.IsZero() {
		t.Errorf("not-stored line = %+v, want event dispatch-ACME-15-2 of ACME-15, no project, at sequence 2, at its time", n)
	}
	outcome, reason := notStoredResult("pass", "the rule held", len(log.NotStored))
	if want := `the daemon's log holds 1 "intake: a Dispatch event that Dispatch does not store was dropped" line(s), each a Dispatch event dropped unapplied; the rule held`; outcome != "not-run" || reason != want {
		t.Errorf("notStoredResult = %s %q, want not-run %q", outcome, reason, want)
	}
	if outcome, reason := notStoredResult("fail", "a rule broke", 0); outcome != "fail" || reason != "a rule broke" {
		t.Errorf("notStoredResult with no line = %s %q, want the result unchanged", outcome, reason)
	}
}

// The judge matches a listed fact's pass by where it stands against the fact's own transaction,
// never by its type alone: the measured c-coalesce head's listed DispatchConsumerPosition
// (driven at 12:06:20.767986051Z, its transaction from 12:08:31.914798Z)
// recorded only another position fact's pass, which began at 12:07:25.131295396Z, and its own
// pass began at 12:08:32.120533Z for 2.052 s, by that daemon's log.
func TestTheLoadRigJudgesAListedFactByItsOwnPass(t *testing.T) {
	t.Parallel()
	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, "2026-12-10T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	fact := "intake.DispatchConsumerPosition"
	another := loadPass{Fact: fact, Began: at("12:07:25.131295396"), Duration: 2363017232}
	own := loadPass{Fact: fact, Began: at("12:08:32.120533"), Duration: 2052000000}
	position := func(passes ...loadPass) loadListed {
		return loadListed{Fact: fact, Driven: at("12:06:20.767986051"), EventID: "dispatch-1000001", Processed: at("12:08:31.914798"), Passes: passes}
	}
	owed := loadPass{Fact: "intake.OwedPass", Owed: true, Began: at("12:08:33"), Duration: time.Second}
	booted := loadListed{Fact: "intake.DaemonBooted", Driven: at("12:06:20.767986051"),
		Passes: []loadPass{{Fact: "intake.DaemonBooted", Began: at("12:08:27"), Duration: 2 * time.Second}}}
	for _, row := range []struct {
		name   string
		listed loadListed
		passes []loadPass
		why    string
	}{
		{"another fact's pass of the same type before the transaction, and its own", position(another, own), []loadPass{another, own}, ""},
		{"only another fact's pass of the same type, as the failed run recorded", position(another), []loadPass{another},
			"intake.DispatchConsumerPosition ran no pass of its own in its transaction, which began at 2026-12-10T12:08:31.914798Z"},
		{"an owed pass between its transaction and its own pass's end", position(another, own), []loadPass{another, owed, own},
			"an owed pass began between intake.DispatchConsumerPosition's transaction and its pass"},
		{"a fact with no processed event, by its first pass after it was driven", booted, booted.Passes, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if why := ownTransaction(row.listed, row.passes); why != row.why {
				t.Errorf("ownTransaction = %q, want %q", why, row.why)
			}
		})
	}
}

func TestTheLoadRigComparesOnlyControllerNotices(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		publish listenerPublish
		want    string
	}{
		{"controller slot wake", listenerPublish{Topic: notify.RoleTopicPrefix + string(claim.ControllerToken("acme")),
			Payload: `{"kind":"slot-free","issue":"ACME-1"}`}, "slot-free ACME-1"},
		{"architect catch-up", listenerPublish{Topic: notify.RoleTopicPrefix + "legion-acme-acme-1-architect",
			Payload: `{"kind":"catch-up","issue":"ACME-1"}`}, ""},
		{"another project's controller", listenerPublish{Topic: notify.RoleTopicPrefix + string(claim.ControllerToken("other")),
			Payload: `{"kind":"slot-free","issue":"OTHER-1"}`}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := noticeOf(row.publish, "acme"); got != row.want {
				t.Errorf("noticeOf = %q, want %q", got, row.want)
			}
		})
	}
}

// admissionDiff reports differing fields of two pretty-printed admission dumps on one line, with
// no newline so RESULT stays intact through line-based grep.
func TestTheLoadRigFormatsAdmissionDiffsOnOneLine(t *testing.T) {
	t.Parallel()
	base := json.RawMessage("{\n  \"rank\": {\n    \"order\": [\"ACME-383\"],\n    \"unread\": null\n  }\n}")
	head := json.RawMessage("{\n  \"rank\": {\n    \"order\": [\"ACME-255\"],\n    \"unread\": {\"reason\": \"does not match\"}\n  }\n}")
	got := admissionDiff(base, head)
	if strings.Contains(got, "\n") {
		t.Fatalf("admissionDiff contains a newline: %q", got)
	}
	if !strings.Contains(got, `admission.rank.order[0]: "ACME-383" at the base, "ACME-255" at the head`) ||
		!strings.Contains(got, `admission.rank.unread: null at the base, {"reason":"does not match"} at the head`) {
		t.Errorf("admissionDiff = %q, want both differing paths", got)
	}
}

// A rank wait that reached its bound on either arm makes the comparison not run even for equal
// dumps. Once both ranks settle, the dump comparison still decides pass or fail, including rank.
func TestTheLoadRigDoesNotJudgeStepsWhoseRankWaitReachedItsBound(t *testing.T) {
	t.Parallel()
	current := loadDump{Admission: json.RawMessage(`{"rank":{"order":["ACME-1"],"unread":null}}`)}
	different := loadDump{Admission: json.RawMessage(`{"rank":{"order":["ACME-2"],"unread":null}}`)}
	for _, row := range []struct {
		name                 string
		baseBound, headBound bool
		headDump             loadDump
		wantOutcome          string
		wantBounds           string
	}{
		{"base bound", true, false, current, "not-run", "base a-slot-released"},
		{"head bound", false, true, current, "not-run", "head a-slot-released"},
		{"both bound", true, true, current, "not-run", "base a-slot-released, head a-slot-released"},
		{"bound with different dumps", true, false, different, "not-run", "base a-slot-released"},
		{"settled equal dumps", false, false, current, "pass", ""},
		{"settled different rank", false, false, different, "fail", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base := loadStepReport{Name: "a-slot-released", RankSettled: 2 * time.Second, RankBound: row.baseBound, Dump: current}
			head := loadStepReport{Name: "a-slot-released", RankBound: row.headBound, Dump: row.headDump}
			if base.RankBound {
				base.RankSettled = loadRankSettle
			}
			if head.RankBound {
				head.RankSettled = loadRankSettle
			}
			outcome, reason := "pass", "the dumps are equal"
			if diff := dumpDiff(base.Dump, head.Dump); diff != "" {
				outcome, reason = "fail", diff
			}
			compared := reason
			outcome, reason = rankSettleResult(outcome, reason, []loadStepReport{base}, []loadStepReport{head})
			if outcome != row.wantOutcome {
				t.Errorf("rankSettleResult = %s %q, want %s", outcome, reason, row.wantOutcome)
			}
			if row.wantBounds != "" {
				want := fmt.Sprintf("rank not current within %s: %s; ", loadRankSettle, row.wantBounds)
				if !strings.HasPrefix(reason, want) {
					t.Errorf("reason = %q, want prefix %q", reason, want)
				}
			} else if !strings.HasPrefix(reason, compared+"; ") {
				t.Errorf("reason = %q, want the dump comparison %q kept", reason, compared)
			}
			wantWaits := fmt.Sprintf("rank waits base: a-slot-released %.1fs; head: a-slot-released %.1fs",
				base.RankSettled.Seconds(), head.RankSettled.Seconds())
			if !strings.Contains(reason, wantWaits) {
				t.Errorf("reason = %q, want %q", reason, wantWaits)
			}
			headUnread := "none"
			if head.RankSettled > 0 {
				headUnread = head.Name
			}
			wantUnread := "rank unread after 30s base: a-slot-released; head: " + headUnread
			if !strings.Contains(reason, wantUnread) {
				t.Errorf("reason = %q, want %q", reason, wantUnread)
			}
		})
	}
}

// The rig reads each boot's catch-up hold and its release from both arms' real lines of a measured
// c-same-decisions run (catch-up-lines.jsonl): the base's catch-up boot held 401 roots at target 5
// and released them, and a later hold of 400 roots at target 6 was released in turn; the head's
// catch-up boot logged its hold twice before its one release. It pairs a boot's first hold with the
// first release after it that reaches the hold's target, and takes no release whose hold came
// before the boot, nor one not yet logged.
func TestTheLoadRigReadsCatchUpHoldAndRelease(t *testing.T) {
	t.Parallel()
	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, "2026-12-11T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	log := readEveryLine(t, "catch-up-lines.jsonl")
	wantHolds := []loadHold{
		{At: at("02:14:16.681073402"), Count: 401, Target: 5, AckFloor: 4},
		{At: at("02:16:17.171445874"), Count: 400, Target: 6, AckFloor: 5},
		{At: at("02:29:40.253816355"), Count: 401, Target: 5, AckFloor: 4},
		{At: at("02:29:59.074063765"), Count: 401, Target: 5, AckFloor: 4},
	}
	wantReleases := []loadRelease{
		{At: at("02:16:06.76625851"), Count: 401, AckFloor: 5, Idle: true},
		{At: at("02:16:31.276424576"), Count: 400, AckFloor: 6, Idle: true},
		{At: at("02:31:29.115776912"), Count: 401, AckFloor: 5, Idle: true},
	}
	if len(log.Holds) != len(wantHolds) || len(log.Releases) != len(wantReleases) {
		t.Fatalf("holds %+v and releases %+v, want the fixture's %d and %d", log.Holds, log.Releases, len(wantHolds), len(wantReleases))
	}
	for n, want := range wantHolds {
		if got := log.Holds[n]; !got.At.Equal(want.At) || got.Count != want.Count || got.Target != want.Target || got.AckFloor != want.AckFloor {
			t.Errorf("hold %d = %+v, want %+v", n, got, want)
		}
	}
	for n, want := range wantReleases {
		if got := log.Releases[n]; !got.At.Equal(want.At) || got.Count != want.Count || got.AckFloor != want.AckFloor || got.Idle != want.Idle ||
			got.Admitted != want.Admitted {
			t.Errorf("release %d = %+v, want %+v", n, got, want)
		}
	}
	for _, row := range []struct {
		name                  string
		since                 time.Time
		releases              []loadRelease
		wantHold, wantRelease int
	}{
		// The catch-up step's beginning on each arm, from that run's reports: its boot began after it.
		{"the base's catch-up boot", at("02:13:24.70461129"), log.Releases, 0, 0},
		{"the head's catch-up boot, whose hold line repeats", at("02:28:48.939201881"), log.Releases, 2, 2},
		// The base's next step's beginning: after its catch-up dump, and before that catch-up's
		// release at 02:16:06, whose hold came earlier and so is not taken, and its later hold at 02:16:17.
		{"a later hold of the base's boot, after the catch-up's release", at("02:16:02.276741336"), log.Releases, 1, 1},
		// The head's lines as they stood at its catch-up dump: its hold, and no release yet.
		{"the head's catch-up boot before its release", at("02:28:48.939201881"), log.Releases[:2], 2, -1},
		// The head's catch-up dump, after its hold lines and before its release.
		{"a release whose hold came before the boot", at("02:31:24.981044787"), log.Releases, -1, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold, release := catchUpLines(log.Holds, row.releases, row.since)
			if row.wantHold < 0 && hold != nil || row.wantHold >= 0 && (hold == nil || !hold.At.Equal(log.Holds[row.wantHold].At)) {
				t.Errorf("hold = %+v, want hold %d of the fixture (-1 for none)", hold, row.wantHold)
			}
			if row.wantRelease < 0 && release != nil || row.wantRelease >= 0 && (release == nil || !release.At.Equal(log.Releases[row.wantRelease].At)) {
				t.Errorf("release = %+v, want release %d of the fixture (-1 for none)", release, row.wantRelease)
			}
		})
	}
}

// The captured catch-up rows have equal dumps and a current rank, but their releases came
// after their dumps and their root is absent. No successful evidence is added to those rows.
// Built rows separately exercise valid settlement, missing or misattributed evidence, bounds, a
// release read with no dump, and decision differences that must still fail after both arms
// settle; the base's own result rests on its own catch-up step alone, while the head's comparison
// is not run where either arm's is incomplete.
func TestTheLoadRigRequiresCatchUpReleaseBeforeComparing(t *testing.T) {
	t.Parallel()
	var captured struct {
		Base loadStepReport `json:"base"`
		Head loadStepReport `json:"head"`
	}
	if err := json.Unmarshal(loadFixture(t, "catch-up-steps.json"), &captured); err != nil {
		t.Fatalf("decode catch-up-steps.json: %v", err)
	}
	log := readEveryLine(t, "catch-up-lines.jsonl")
	judge := func(base, head loadStepReport) (string, string) {
		outcome, reason := "pass", "the dumps are equal"
		if diff := dumpDiff(base.Dump, head.Dump); diff != "" {
			outcome, reason = "fail", diff
		}
		return sameDecisionsSettleResult("head", outcome, reason, []loadStepReport{base}, []loadStepReport{head})
	}

	t.Run("the captured rows", func(t *testing.T) {
		t.Parallel()
		base, head := captured.Base, captured.Head
		if diff := dumpDiff(base.Dump, head.Dump); diff != "" {
			t.Fatalf("the captured dumps differ: %s", diff)
		}
		for _, step := range []loadStepReport{base, head} {
			var admission struct {
				Rank struct {
					Unread json.RawMessage `json:"unread"`
				} `json:"rank"`
				Waiting []string `json:"waiting"`
			}
			if err := json.Unmarshal(step.Dump.Admission, &admission); err != nil {
				t.Fatal(err)
			}
			line, _ := rootInDump(step.Dump, step.Note)
			if step.Name != loadCatchUpStep || step.Note != "ACME-4005" || line != "" || slices.Contains(admission.Waiting, step.Note) ||
				step.RankBound || step.RankSettled != 0 || string(admission.Rank.Unread) != "null" || step.CatchUp != nil {
				t.Fatalf("capture lost its absent root, current rank or missing evidence: %+v", step)
			}
		}
		if outcome, reason := judge(base, head); outcome != "not-run" {
			t.Errorf("captured rows judged %s: %s", outcome, reason)
		}

		// The reports record no boot start or hold observations, so the step's beginning, before
		// its stop and second boot, bounds the search: the actual hold and release lines that second
		// boot logged after it expose the late releases.
		logged := func(step loadStepReport) loadStepReport {
			hold, release := catchUpLines(log.Holds, log.Releases, step.Began)
			if hold == nil || release == nil || !release.At.After(step.Dumped) {
				t.Fatalf("capture does not show the late release: hold %+v, release %+v, dumped %s", hold, release, step.Dumped)
			}
			step.CatchUp = &loadCatchUp{Root: step.Note, Boot: 2, Booted: step.Began, Hold: hold, Release: release}
			return step
		}
		if outcome, reason := judge(logged(base), logged(head)); outcome != "not-run" {
			t.Errorf("captured rows with their actual late releases judged %s: %s", outcome, reason)
		}
	})

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	sec := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	waiting := loadDump{Issues: []string{"ACME-4005 admitted todo ACME-4005 slot=false hold= held_from= awaiting="},
		Admission: json.RawMessage(`{"rank":{"unread":null},"waiting":["ACME-4005"]}`)}
	slotted := loadDump{Issues: []string{"ACME-4005 admitted in_progress ACME-4005 slot=true hold= held_from= awaiting="},
		Admission: json.RawMessage(`{"rank":{"unread":null},"waiting":[]}`)}
	settled := func() loadStepReport {
		return loadStepReport{Name: loadCatchUpStep, Began: sec(0), Dumped: sec(150), Dump: waiting, Note: "ACME-4005",
			CatchUp: &loadCatchUp{Root: "ACME-4005", EventID: "dispatch-1", Seq: 1, Target: 5, Boot: 2, Booted: sec(5),
				Hold:            &loadHold{At: sec(55), Count: 401, Target: 5, AckFloor: 4},
				HeldRoot:        &loadHeldRoot{At: sec(75), Seq: 1, Status: "todo", Labels: []string{"legion"}},
				ReadBackBlocked: sec(71), ReadBackReleased: sec(76),
				Release: &loadRelease{At: sec(110), Count: 401, AckFloor: 5, Idle: true}, RootState: rootWaiting, RootRead: sec(111),
				HoldWaited: 5 * time.Second, Waited: 35 * time.Second}}
	}
	for _, row := range []struct {
		name string
		edit func(base, head *loadStepReport)
		want string
	}{
		{"settled equal dumps", func(_, _ *loadStepReport) {}, "pass"},
		{"settled slotted roots", func(base, head *loadStepReport) {
			base.Dump, head.Dump = slotted, slotted
			base.CatchUp.RootState, head.CatchUp.RootState = rootSlotted, rootSlotted
		}, "pass"},
		{"settled different slots", func(_, head *loadStepReport) { head.Dump, head.CatchUp.RootState = slotted, rootSlotted }, "fail"},
		{"settled different tree decision", func(_, head *loadStepReport) {
			head.Dump.Issues = []string{"ACME-4005 admitted todo ACME-255 slot=false hold= held_from= awaiting="}
		}, "fail"},
		{"settled different rank", func(_, head *loadStepReport) {
			head.Dump.Admission = json.RawMessage(`{"rank":{"order":["ACME-4005"],"unread":null},"waiting":["ACME-4005"]}`)
		}, "fail"},
		{"idle release below target", func(_, head *loadStepReport) { head.CatchUp.Release.AckFloor = 4 }, "pass"},
		{"base evidence missing", func(base, _ *loadStepReport) { base.CatchUp = nil }, "not-run"},
		{"head hold missing", func(_, head *loadStepReport) { head.CatchUp.Hold = nil }, "not-run"},
		{"release missing", func(_, head *loadStepReport) { head.CatchUp.Release = nil }, "not-run"},
		{"release before hold", func(_, head *loadStepReport) { head.CatchUp.Release.At = sec(54) }, "not-run"},
		{"release at dump", func(_, head *loadStepReport) { head.CatchUp.Release.At = head.Dumped }, "not-run"},
		{"release after dump", func(_, head *loadStepReport) { head.CatchUp.Release.At = sec(151) }, "not-run"},
		{"boot before step", func(_, head *loadStepReport) { head.CatchUp.Booted = sec(-1) }, "not-run"},
		{"hold before boot", func(_, head *loadStepReport) { head.CatchUp.Hold.At = sec(4) }, "not-run"},
		{"another root", func(_, head *loadStepReport) { head.CatchUp.Root = "ACME-4004" }, "not-run"},
		{"another target", func(_, head *loadStepReport) { head.CatchUp.Target = 6 }, "not-run"},
		{"release below target and not idle", func(_, head *loadStepReport) {
			head.CatchUp.Release.AckFloor, head.CatchUp.Release.Idle = 4, false
		}, "not-run"},
		{"held listing missing", func(_, head *loadStepReport) { head.CatchUp.HeldRoot = nil }, "not-run"},
		{"held listing of another sequence", func(_, head *loadStepReport) { head.CatchUp.HeldRoot.Seq++ }, "not-run"},
		{"root already recorded at hold", func(_, head *loadStepReport) { head.CatchUp.HeldRoot.Recorded = true }, "not-run"},
		{"event already applied at hold", func(_, head *loadStepReport) { head.CatchUp.HeldRoot.EventApplied = true }, "not-run"},
		{"no blocked read-back", func(_, head *loadStepReport) { head.CatchUp.ReadBackBlocked = time.Time{} }, "not-run"},
		{"read-back opened before observing held root", func(_, head *loadStepReport) { head.CatchUp.ReadBackReleased = sec(74) }, "not-run"},
		{"root read before release", func(_, head *loadStepReport) { head.CatchUp.RootRead = sec(100) }, "not-run"},
		{"bound reached despite later evidence", func(_, head *loadStepReport) {
			head.CatchUp.Waited, head.CatchUp.Bound = loadCatchUpBound, true
		}, "not-run"},
		{"hold wait bound without a dump", func(_, head *loadStepReport) {
			head.Dumped, head.Dump = time.Time{}, loadDump{}
			head.CatchUp.HoldWaited, head.CatchUp.Bound = loadCatchUpBound, true
			head.CatchUp.HeldRoot, head.CatchUp.Release = nil, nil
		}, "not-run"},
		{"release read but root state bound without a dump", func(_, head *loadStepReport) {
			head.Dumped, head.Dump = time.Time{}, loadDump{}
			head.CatchUp.RootState, head.CatchUp.RootRead = "", time.Time{}
			head.CatchUp.Waited, head.CatchUp.Bound = loadCatchUpBound, true
		}, "not-run"},
		{"root absent from equal dumps", func(base, head *loadStepReport) {
			base.Dump, head.Dump = loadDump{}, loadDump{}
		}, "not-run"},
		{"root neither slotted nor waiting", func(base, head *loadStepReport) {
			base.Dump.Admission = json.RawMessage(`{"rank":{"unread":null},"waiting":[]}`)
			head.Dump = base.Dump
		}, "not-run"},
		{"no catch-up step", func(_, head *loadStepReport) { head.Name = "a-slot-released" }, "not-run"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			base, head := settled(), settled()
			row.edit(&base, &head)
			if outcome, reason := judge(base, head); outcome != row.want {
				t.Errorf("judged %s, want %s: %s", outcome, row.want, reason)
			}
		})
	}
	t.Run("a release read with no dump names no zero time", func(t *testing.T) {
		t.Parallel()
		head := settled()
		head.Dumped, head.Dump = time.Time{}, loadDump{}
		head.CatchUp.RootState, head.CatchUp.RootRead = "", time.Time{}
		head.CatchUp.Waited, head.CatchUp.Bound = loadCatchUpBound, true
		why := catchUpUnsettled(head)
		if !strings.Contains(why, "the release at 2026-01-01T00:01:50Z was read, but the step took no dump") {
			t.Errorf("catchUpUnsettled = %q, want the release read and no dump named", why)
		}
		if outcome, reason := judge(settled(), head); outcome != "not-run" || strings.Contains(reason, "0001-01-01") {
			t.Errorf("judged %s %q, want not-run naming no zero time", outcome, reason)
		}
	})
	t.Run("each arm's result rests on the catch-up steps it compares", func(t *testing.T) {
		t.Parallel()
		unsettled := settled()
		unsettled.CatchUp.Release = nil
		for _, row := range []struct {
			name, arm, outcome string
			base, head         []loadStepReport
			want               string
		}{
			{"a settled base's failure, the head missing", "base", "fail", []loadStepReport{settled()}, nil, "fail"},
			{"a settled base's failure, the head unsettled", "base", "fail", []loadStepReport{settled()}, []loadStepReport{unsettled}, "fail"},
			{"an unsettled base's own result", "base", "pass", []loadStepReport{unsettled}, []loadStepReport{settled()}, "not-run"},
			{"the head's comparison, the head missing", "head", "pass", []loadStepReport{settled()}, nil, "not-run"},
			{"the head's comparison, the head unsettled", "head", "pass", []loadStepReport{settled()}, []loadStepReport{unsettled}, "not-run"},
			{"the head's comparison, the base unsettled", "head", "pass", []loadStepReport{unsettled}, []loadStepReport{settled()}, "not-run"},
		} {
			if outcome, reason := sameDecisionsSettleResult(row.arm, row.outcome, "the rule's reason", row.base, row.head); outcome != row.want {
				t.Errorf("%s: judged %s, want %s: %s", row.name, outcome, row.want, reason)
			}
		}
	})
}
