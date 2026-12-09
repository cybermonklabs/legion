package daemon

// The readers of the admission-pass load rig (admission_load_live_test.go, which
// scripts/e2e/admission-pass-load.sh runs): what the rig reads of the daemon's JSON log, of
// GET /legion/v1/state's consumers and of pg_stat_statements. They carry no build tag, so the
// package's ordinary test run holds them to the lines the fixtures under testdata/admission-load/
// hold, each captured from a real daemon or a real PostgreSQL before its reader was written.

import (
	"bufio"
	"bytes"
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
	// loadStageMsg is the intake stage sample's line for one sampled fact (intake's stage_timing.go).
	loadStageMsg = "intake: fact stage timing"
	// Keep the reader's message independent of the temporary production instrumentation, so a
	// final-head-only run still reads the measurement commit and base logs after its removal.
	loadRefreshMsg = "daemon: live records refresh timing (temporary)"
	// loadWaitsMsg is admission's line naming what one issue waits on (admit's logWaits).
	loadWaitsMsg = "admission waits for what this issue waits on"
	// loadRankFallbackMsg opens the line a daemon writes when Dispatch serves no delivery-rank
	// route (delivery_rank.go): a run whose daemon writes it never read a rank, so it is not run.
	loadRankFallbackMsg = "delivery rank fallback: Dispatch serves no delivery-rank route"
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

// loadStage is one sampled fact of the intake stage sample: its consumer, class and fact type, the
// hash of its event id, its outcome, and the time each stage took.
type loadStage struct {
	At             time.Time
	Consumer       string
	SubjectClass   string
	Fact           string
	EventKey       string
	Outcome        string
	Delivered      int
	Prepare        time.Duration
	TurnWait       time.Duration
	LockWait       time.Duration
	Handler        time.Duration
	Commit         time.Duration
	AfterCommit    time.Duration
	Total          time.Duration
	LastStage      string
	CommitObserved bool
}

func (l loadLine) stage() (loadStage, error) {
	s := loadStage{At: l.Time}
	err := l.fields(map[string]any{"consumer": &s.Consumer, "subject_class": &s.SubjectClass, "fact": &s.Fact,
		"event_key": &s.EventKey, "outcome": &s.Outcome, "delivered": &s.Delivered, "prepare": &s.Prepare,
		"turn_wait": &s.TurnWait, "lock_wait": &s.LockWait, "handler": &s.Handler, "commit": &s.Commit,
		"after_commit": &s.AfterCommit, "total": &s.Total, "last_stage": &s.LastStage, "commit_observed": &s.CommitObserved})
	return s, err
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
	Waits         []loadWaits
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
	case loadWaitsMsg:
		var w loadWaits
		if w, err = line.waits(); err == nil {
			g.Waits = append(g.Waits, w)
		}
	default:
		if strings.HasPrefix(line.Msg, loadRankFallbackMsg) {
			g.RankFallbacks++
		} else {
			g.Other++
		}
	}
	return err
}

// readLoadLog reads a daemon's JSON log whole. A line that is not JSON is one the daemon did not
// write through its handler (a panic's trace, a child's stderr), and is counted as Other.
func readLoadLog(r io.Reader) (loadLog, error) {
	var log loadLog
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for scanner.Scan() {
		text := bytes.TrimSpace(scanner.Bytes())
		if len(text) == 0 || text[0] != '{' {
			log.Other++
			continue
		}
		line, err := readLoadLine(text)
		if err != nil {
			return log, err
		}
		if err := log.add(line); err != nil {
			return log, err
		}
	}
	return log, scanner.Err()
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
		len(log.Stages) + len(log.Refreshes) + len(log.Waits)
	if log.Other != 0 || log.RankFallbacks != 0 || read != lines {
		t.Fatalf("%s: read %d of its %d lines (%d of another kind, %d rank fallbacks)", name, read, lines, log.Other, log.RankFallbacks)
	}
	return log
}

// The rig's readers read each line its fixtures hold, every field each check reads, from a
// production daemon's log, the head arm's log of the rig's smoke, and the state route's consumers,
// and the event mix the Dispatch publisher draws by.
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
		if len(log.Stages) != 1 {
			t.Fatalf("stage lines = %+v, want one", log.Stages)
		}
		s := log.Stages[0]
		if s.Consumer != "legion-go-ACME-dispatch" || s.Fact != "intake.DispatchIssue" || s.Outcome != "applied" || len(s.EventKey) != 64 ||
			s.Total < s.Handler || s.Handler <= 0 || !s.CommitObserved {
			t.Errorf("stage line = %+v, want an applied Dispatch issue fact with its stages", s)
		}
		if len(log.Refreshes) != 1 || log.Refreshes[0].Held < log.Refreshes[0].Read || log.Refreshes[0].Read <= 0 || log.Refreshes[0].Failed {
			t.Errorf("refresh lines = %+v, want one read held under the lock", log.Refreshes)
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
