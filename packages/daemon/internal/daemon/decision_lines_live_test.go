//go:build e2e

// The daemon's log as production writes it, for the live proofs of a conflicting head
// (conflict_live_test.go's conflictLive), and the assertions those proofs share on the two lines
// the daemon writes for its conflict decisions: workflow.ConflictRuleLine, for each evaluation of
// the conflict rule, and workflow.PhaseEntryConflictLine, for the conflict state at each write
// that changes the phase of an issue with a pull request. recordingLog (live_agent_proof_test.go)
// turns a nested value into text, so bootLogged puts decisionLog beneath it: decisionLog writes
// every record through slog's JSON handler with the production handler's options, and a step reads
// each line back as JSON, where a missing key is missing and an empty list is []. Every expected
// value comes from what the proof seeded or drove, from a line the daemon wrote beside the line
// under test for the same event (the merge-state read line of the same read, the move line of the
// same commit), or from the record read back from the store at that moment, and never from the
// line under test; and each line is held to its exact set of keys.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The two sites of ConflictRuleLine: the read of GitHub's merge state that confirms or reads a
// conflict again, and the move of the issue into a phase.
const (
	ruleAtRead  = "merge-state-read"
	ruleAtEntry = "phase-entry"
)

// conflictUnconfirmedLine is the line the daemon writes where a first conflicting read is dropped
// unconfirmed: by a MERGEABLE read, or by the end of the second read's row while GitHub answered
// it unknown (workflow's conflictConfirmDone).
const conflictUnconfirmedLine = "workflow: a second read did not confirm the conflict"

// conflictConfirmGap is how long after a first conflicting read a read of the same head and base
// must come to confirm the conflict: the daemon's minute (workflow's conflictConfirmWait).
const conflictConfirmGap = time.Minute

// decisionLog is the slog.Handler bootLogged puts beneath the recording log, over the handler of
// the daemon's evidence file: it writes every record into decisionLines through slog's JSON
// handler with the production handler's options (redact.HandlerOptions), at debug, and hands the
// record on to that inner handler. A handler derived from it (WithAttrs, WithGroup) derives both
// and writes into the same decisionLines, under its one mutex.
type decisionLog struct {
	inner, encoded slog.Handler
	kept           *decisionLines
}

// newDecisionLog is a decisionLog over inner, with nothing written yet.
func newDecisionLog(inner slog.Handler) *decisionLog {
	kept := &decisionLines{}
	return &decisionLog{inner: inner, kept: kept,
		encoded: slog.NewJSONHandler(kept, redact.HandlerOptions(&slog.HandlerOptions{Level: slog.LevelDebug}))}
}

func (d *decisionLog) Enabled(ctx context.Context, level slog.Level) bool {
	return d.encoded.Enabled(ctx, level) || d.inner.Enabled(ctx, level)
}

func (d *decisionLog) Handle(ctx context.Context, entry slog.Record) error {
	var err error
	if d.encoded.Enabled(ctx, entry.Level) {
		err = d.encoded.Handle(ctx, entry.Clone())
	}
	if d.inner.Enabled(ctx, entry.Level) {
		err = errors.Join(err, d.inner.Handle(ctx, entry))
	}
	return err
}

func (d *decisionLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &decisionLog{inner: d.inner.WithAttrs(attrs), encoded: d.encoded.WithAttrs(attrs), kept: d.kept}
}

func (d *decisionLog) WithGroup(name string) slog.Handler {
	return &decisionLog{inner: d.inner.WithGroup(name), encoded: d.encoded.WithGroup(name), kept: d.kept}
}

// decisionLines is what decisionLog wrote: the bytes of the lines no step has read yet, and each
// line read so far that names an issue, oldest first. The daemon logs from many goroutines and the
// steps read from the test's, so one mutex guards both.
type decisionLines struct {
	mu      sync.Mutex
	pending []byte
	lines   []decisionLine
}

// Write keeps p, which slog's JSON handler writes as one whole line for each record.
func (k *decisionLines) Write(p []byte) (int, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.pending = append(k.pending, p...)
	return len(p), nil
}

// read decodes each whole line written since the last read, with a json.Decoder that keeps each
// number as written (UseNumber), keeps each that names an issue, and answers every line kept,
// oldest first. A line that names no issue is none a proof of one issue reads.
func (k *decisionLines) read(t *testing.T) []decisionLine {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	whole := bytes.LastIndexByte(k.pending, '\n') + 1
	decoder := json.NewDecoder(bytes.NewReader(k.pending[:whole]))
	decoder.UseNumber()
	for {
		var fields map[string]any
		err := decoder.Decode(&fields)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decode the daemon's JSON log: %v", err)
		}
		if line, named := decodedLine(t, len(k.lines), fields); named {
			k.lines = append(k.lines, line)
		}
	}
	k.pending = append(k.pending[:0], k.pending[whole:]...)
	return k.lines[:len(k.lines):len(k.lines)]
}

// decisionLine is one line of the daemon's JSON log that names an issue: its place among the lines
// kept (at), the time it is stamped with, its message, and every other key it carries, as decoded
// JSON.
type decisionLine struct {
	at    int
	time  time.Time
	msg   string
	attrs map[string]any
}

// decodedLine is fields, one decoded line, as the decisionLine kept at at, and whether it names an
// issue.
func decodedLine(t *testing.T, at int, fields map[string]any) (decisionLine, bool) {
	t.Helper()
	if _, named := fields["issue"].(string); !named {
		return decisionLine{}, false
	}
	stamp, _ := fields[slog.TimeKey].(string)
	written, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("the daemon's JSON line %v is stamped %q: %v", fields, stamp, err)
	}
	msg, _ := fields[slog.MessageKey].(string)
	line := decisionLine{at: at, time: written, msg: msg, attrs: map[string]any{}}
	for key, value := range fields {
		if key != slog.TimeKey && key != slog.LevelKey && key != slog.MessageKey {
			line.attrs[key] = value
		}
	}
	return line, true
}

// text is the string line carries under key, failing the test where it carries another value.
func (l decisionLine) text(t *testing.T, key string) string {
	t.Helper()
	text, ok := l.attrs[key].(string)
	if !ok {
		t.Fatalf("the daemon's line %q carries %s = %v, want a string", l.msg, key, l.attrs[key])
	}
	return text
}

// instant is the time line carries under key, failing the test where it carries none.
func (l decisionLine) instant(t *testing.T, key string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, l.text(t, key))
	if err != nil {
		t.Fatalf("the daemon's line %q carries %s = %v: %v", l.msg, key, l.attrs[key], err)
	}
	return at
}

// shown is line as a note prints it: its time, its message and its keys, as JSON.
func (l decisionLine) shown() string {
	return fmt.Sprintf("%s %q %s", l.time.Format(time.RFC3339Nano), l.msg, compactJSON(l.attrs))
}

// issueLines is every line of the daemon's JSON log that names the proof's issue, oldest first.
func (r *conflictLive) issueLines() []decisionLine {
	r.t.Helper()
	var lines []decisionLine
	for _, line := range r.decisions.kept.read(r.t) {
		if line.attrs["issue"] == r.key {
			lines = append(lines, line)
		}
	}
	return lines
}

// decided is every line of the daemon's JSON log with message for the proof's issue, oldest first.
func (r *conflictLive) decided(message string) []decisionLine {
	r.t.Helper()
	return withMessage(r.issueLines(), message)
}

// withMessage is each of lines with message, in their order.
func withMessage(lines []decisionLine, message string) []decisionLine {
	var matched []decisionLine
	for _, line := range lines {
		if line.msg == message {
			matched = append(matched, line)
		}
	}
	return matched
}

// mark is how many lines naming an issue the daemon has written so far: a line a step reads after
// a mark is one written after the mark was taken.
func (r *conflictLive) mark() int {
	r.t.Helper()
	return len(r.decisions.kept.read(r.t))
}

// issueAt is the proof's issue as the store holds it at one moment, read in one transaction: the
// issue, which is its tree's root, the pull request of its task as the phase-entry line reads it
// (PullRequestOfTask, on the task "" of a run with no plan rows), and its phases rows. The proofs'
// issue runs with no plan rows, which the read holds too, so it walks today's line (phase.Order)
// with no task and no place.
type issueAt struct {
	issue  record.Issue
	pr     record.PullRequest
	phases []record.PhaseRow
}

// recordNow is the proof's issue as the store holds it now.
func (r *conflictLive) recordNow() issueAt {
	r.t.Helper()
	var now issueAt
	r.write("nothing: a read of the record of "+r.key, func(tx pgx.Tx) error {
		ctx := context.Background()
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store records no issue %s", r.key)
		}
		plan, err := r.records.Plan(ctx, tx, r.key, issue.Generation)
		if err != nil {
			return err
		}
		if plan != nil {
			return fmt.Errorf("%s holds plan rows at generation %d, and these proofs read a run with none", r.key, issue.Generation)
		}
		pr, err := r.records.PullRequestOfTask(ctx, tx, r.key, "")
		if err != nil {
			return err
		}
		if pr == nil {
			return fmt.Errorf("the store records no pull request of %s's task", r.key)
		}
		phases, err := r.records.Phases(ctx, tx, r.key)
		if err != nil {
			return err
		}
		now = issueAt{issue: *issue, pr: *pr, phases: phases}
		return nil
	})
	return now
}

// conflictReplay is the conflict state of the issue's pull request as the daemon's lines of its
// reads of GitHub's merge state (workflow.MergeStateReadLine) leave it, replayed by the rule the
// workflow's mergeability applies, from the seed's, which holds no conflict, no first read and no
// read time. A read that answers for another head than the record stands at, or that GitHub
// answered before the read the record holds, is dropped. A CONFLICTING read of the head the record
// holds conflicting evaluates the rule again; one of the head and base of the first read that
// waits, a minute or more after it, confirms the conflict and evaluates the rule; any other is a
// first read of its own. A MERGEABLE read releases the conflict of its head and the first read.
// Each applied read stamps the record with its time, and a move of the record to another head,
// which the next read names as the head the record stands at, drops that time (classify's
// advance). settledRecord holds the replay against the store at each read of the record, so a step
// takes from it the conflict state at a moment it can no longer read the store at: a move's.
type conflictReplay struct {
	// head is the head the record stood at at the last read, "" before any.
	head        string
	conflicting string
	first       *record.ConflictRead
	stateReadAt time.Time
	// deciding is each read that evaluated the conflict rule, oldest first.
	deciding []decisionLine
}

// replayed is the replay of each line of lines before the line at before.
func (r *conflictLive) replayed(lines []decisionLine, before int) conflictReplay {
	t := r.t
	t.Helper()
	var c conflictReplay
	for _, line := range lines {
		if line.at >= before {
			break
		}
		switch line.msg {
		case workflow.MergeStateReadLine:
			c.read(t, line)
		case conflictUnconfirmedLine:
			first := line.instant(t, "firstReadAt")
			if c.first != nil && c.first.Head == line.text(t, "head") && c.first.At.Equal(first) {
				c.first = nil
			}
		}
	}
	return c
}

// read applies one read's line to the replay.
func (c *conflictReplay) read(t *testing.T, line decisionLine) {
	t.Helper()
	answered, recorded, base := line.text(t, "head"), line.text(t, "recordedHead"), line.text(t, "base")
	readAt := line.instant(t, "readAt")
	if readAt.IsZero() {
		t.Fatalf("the daemon logged the read %s with no time: every read of GitHub carries the moment it was answered", line.shown())
	}
	if recorded != c.head {
		c.head, c.stateReadAt = recorded, time.Time{}
	}
	// The record keeps its read time to the microsecond, and the drop compares with the record's.
	if answered != recorded || readAt.Before(c.stateReadAt.Truncate(time.Microsecond)) {
		return
	}
	switch record.Mergeability(line.text(t, "mergeable")) {
	case record.MergeabilityConflicting:
		switch {
		case c.conflicting == recorded:
			c.deciding = append(c.deciding, line)
		case c.first != nil && c.first.Head == recorded && c.first.Base == base:
			if readAt.Sub(c.first.At) >= conflictConfirmGap {
				c.conflicting, c.first = recorded, nil
				c.deciding = append(c.deciding, line)
			}
		default:
			c.first = &record.ConflictRead{Head: recorded, Base: base, At: readAt}
		}
	case record.MergeabilityMergeable:
		if c.conflicting == recorded {
			c.conflicting = ""
		}
		c.first = nil
	}
	c.stateReadAt = readAt
}

// differs names each value of pr's conflict state that the replay does not hold, none where they
// agree: the head held conflicting, the first read that waits, and the time of the last read,
// which the record holds only while it still stands at the head that read was of.
func (c conflictReplay) differs(pr record.PullRequest) []string {
	var differs []string
	if pr.ConflictingHead != c.conflicting {
		differs = append(differs, fmt.Sprintf("the record holds %q conflicting, the replay %q", pr.ConflictingHead, c.conflicting))
	}
	if (pr.ConflictRead == nil) != (c.first == nil) || pr.ConflictRead != nil &&
		(pr.ConflictRead.Head != c.first.Head || pr.ConflictRead.Base != c.first.Base || !pr.ConflictRead.At.Equal(c.first.At)) {
		differs = append(differs, fmt.Sprintf("the record holds the first read %+v, the replay %+v", pr.ConflictRead, c.first))
	}
	want := time.Time{}
	if c.head == pr.HeadSHA {
		want = c.stateReadAt.Truncate(time.Microsecond)
	}
	if !pr.StateReadAt.Equal(want) {
		differs = append(differs, fmt.Sprintf("the record holds the read time %s at %s, the replay %s", pr.StateReadAt, pr.HeadSHA, want))
	}
	return differs
}

// stateKeys adds the conflict state's keys of both lines, as the replay holds them for a record at
// head, to want: the head held conflicting, the first read that waits, and the time of the last
// read, each left out where the record holds none. stored says the line read the record from the
// store, which keeps the read time to the microsecond; a read's own line names the time it read.
func (c conflictReplay) stateKeys(want map[string]any, head string, stored bool) {
	if c.conflicting != "" {
		want["conflictingHead"] = c.conflicting
	}
	if c.first != nil {
		want["conflictRead"] = map[string]any{"head": c.first.Head, "base": c.first.Base, "at": c.first.At}
	}
	if c.head == head && !c.stateReadAt.IsZero() {
		at := c.stateReadAt
		if stored {
			at = at.Truncate(time.Microsecond)
		}
		want["stateReadAt"] = at
	}
}

// settledRecord reads the record (recordNow) and the daemon's log until the replay of every read
// the log holds agrees with the pull request's conflict state (conflictReplay.differs), and answers
// that record and that replay. The two are read apart, so a read whose fact commits between them
// is waited out, and a replay the store has not agreed with is never one a step takes a value from.
func (r *conflictLive) settledRecord() (issueAt, conflictReplay) {
	t := r.t
	t.Helper()
	var now issueAt
	var replay conflictReplay
	var differs []string
	if !testwait.Holds(testwait.Bounded(t, 15*time.Second, time.Second), 100*time.Millisecond, func() bool {
		now = r.recordNow()
		lines := r.issueLines()
		replay = r.replayed(lines, len(r.decisions.kept.read(t)))
		differs = replay.differs(now.pr)
		return len(differs) == 0
	}) {
		t.Fatalf("the record of #%d and the replay of the merge-state reads the daemon logged for %s differ: %s",
			now.pr.Number, r.key, strings.Join(differs, "; "))
	}
	return now, replay
}

// readRule is one evaluation of the conflict rule at a read of GitHub's merge state: the
// merge-state read line of that read, which the replay found deciding, and the ConflictRuleLine
// the daemon wrote for it.
type readRule struct{ read, rule decisionLine }

// oneRuleLinePerEvaluation holds that the daemon wrote exactly one ConflictRuleLine for each
// evaluation of the conflict rule the run has made so far: one at site merge-state-read for each
// read the replay finds deciding, in their order, each naming the time of that read, and entries
// at site phase-entry, the evaluations at a move the caller counts from its drive. A line written
// where no evaluation was made, a second line for one, and a missing line each fail. It answers
// each evaluation at a read, oldest first, and the lines at a phase entry, oldest first.
func (r *conflictLive) oneRuleLinePerEvaluation(entries int) ([]readRule, []decisionLine) {
	t := r.t
	t.Helper()
	var deciding, atReads, atEntries []decisionLine
	if !testwait.Holds(testwait.Bounded(t, 15*time.Second, time.Second), 100*time.Millisecond, func() bool {
		lines := r.issueLines()
		deciding = r.replayed(lines, len(r.decisions.kept.read(t))).deciding
		atReads, atEntries = nil, nil
		for _, line := range withMessage(lines, workflow.ConflictRuleLine) {
			if line.attrs["site"] == ruleAtEntry {
				atEntries = append(atEntries, line)
			} else {
				atReads = append(atReads, line)
			}
		}
		return len(atReads) == len(deciding) && len(atEntries) == entries
	}) {
		t.Fatalf("the daemon wrote %d conflict rule lines for %s other than at a phase entry and %d at one, want %d and %d: one for each read that evaluated the rule and one for each move that did. The reads: %s. The lines: %s",
			len(atReads), r.key, len(atEntries), len(deciding), entries, shownAll(deciding), shownAll(append(atReads, atEntries...)))
	}
	evaluations := make([]readRule, len(deciding))
	for i, read := range deciding {
		rule := atReads[i]
		answer, _ := rule.attrs["read"].(map[string]any)
		named, _ := answer["readAt"].(string)
		if at, err := time.Parse(time.RFC3339Nano, named); rule.attrs["site"] != ruleAtRead || err != nil || !at.Equal(read.instant(t, "readAt")) {
			t.Fatalf("the conflict rule line %s stands for the read %s, want one at site %s naming that read's time", rule.shown(), read.shown(), ruleAtRead)
		}
		if rule.at < read.at {
			t.Fatalf("the conflict rule line %s was written before its read %s", rule.shown(), read.shown())
		}
		evaluations[i] = readRule{read: read, rule: rule}
	}
	r.note("read back: %d conflict rule line(s) for %s, one for each of the %d read(s) that evaluated the rule and %d at a phase entry",
		len(atReads)+len(atEntries), r.key, len(deciding), len(atEntries))
	return evaluations, atEntries
}

// readRuleWant is what a driver expects of the ConflictRuleLine of one read beyond what that
// read's own line, the replay and the record give: the strictness of the base's rules as
// conflictRulesFor serves them, which require conflictRequiredCheck; the contexts green on the
// head, as the seed's check runs make them; the reviewer's row as the store held it at the
// evaluation, where the evaluation read one, in reviewing; the merge forward the record held
// before the evaluation; and the answer.
type readRuleWant struct {
	strict       bool
	green        []string
	reviewer     *record.PhaseRow
	mergeForward *record.MergeForward
	why          string
}

// wantReadRule holds the ConflictRuleLine of the evaluation at one read (eval) to its keys: the
// issue and its phase, the pull request and its checks as at, the record read back after the
// evaluation, holds them; the answer as the read's own line names it; the conflict state as the
// replay holds it once that read is applied, its read time the read's own; today's line; and what
// want says. Every key it does not name must be missing.
func (r *conflictLive) wantReadRule(what string, eval readRule, at issueAt, want readRuleWant) {
	t := r.t
	t.Helper()
	read := eval.read
	answer := map[string]any{"head": read.text(t, "head"), "base": read.text(t, "base"), "readAt": read.instant(t, "readAt")}
	if sha := read.text(t, "baseSha"); sha != "" {
		answer["baseSha"] = sha
	}
	fields := issueKeys(at.issue)
	fields["site"] = ruleAtRead
	pullRequestKeys(fields, at.pr)
	fields["read"] = answer
	fields["rules"] = map[string]any{"required": []string{conflictRequiredCheck}, "strict": want.strict}
	fields["headChecks"] = at.pr.HeadChecks
	if at.pr.CheckedHead != "" {
		fields["checkedHead"] = at.pr.CheckedHead
	}
	fields["checkRuns"], fields["statuses"], fields["green"] = emptyIfNone(at.pr.CheckRuns), emptyIfNone(at.pr.Statuses), emptyIfNone(want.green)
	r.replayed(r.issueLines(), read.at+1).stateKeys(fields, read.text(t, "recordedHead"), false)
	mergeForwardKey(fields, want.mergeForward)
	fields["line"], fields["treeLingers"] = phase.Order, at.issue.Lingers()
	if want.reviewer != nil {
		fields["reviewer"] = reviewerKey(*want.reviewer)
	}
	fields["why"] = want.why
	r.wantKeys(what, eval.rule, fields)
}

// wantEntryRule holds rule, the ConflictRuleLine of the evaluation at the move logged by move, to
// its keys: the issue and its phase, the pull request, its checks and its merge forward as at holds
// them at the move; the conflict state the record held at the move, as the replay of the reads
// before it holds it; today's line; and the answer why. A phase entry reads no answer, no rules and
// no reviewer's row, and computes no green contexts, so those keys must be missing.
func (r *conflictLive) wantEntryRule(what string, rule, move decisionLine, at issueAt, why string) {
	t := r.t
	t.Helper()
	if rule.at < move.at {
		t.Fatalf("%s: the line %s was written before the move %s it evaluates at", what, rule.shown(), move.shown())
	}
	fields := issueKeys(at.issue)
	fields["site"], fields["phase"] = ruleAtEntry, move.text(t, "to")
	pullRequestKeys(fields, at.pr)
	fields["headChecks"] = at.pr.HeadChecks
	if at.pr.CheckedHead != "" {
		fields["checkedHead"] = at.pr.CheckedHead
	}
	fields["checkRuns"], fields["statuses"] = emptyIfNone(at.pr.CheckRuns), emptyIfNone(at.pr.Statuses)
	r.replayed(r.issueLines(), move.at).stateKeys(fields, at.pr.HeadSHA, true)
	mergeForwardKey(fields, at.pr.MergeForward)
	fields["line"], fields["treeLingers"], fields["why"] = phase.Order, at.issue.Lingers(), why
	r.wantKeys(what, rule, fields)
}

// wantMoveEntry is wantPhaseEntry on the record as the store holds it right after the move, once
// it agrees with the replay of the reads logged (settledRecord), which it answers.
func (r *conflictLive) wantMoveEntry(from, to phase.Phase, entered claim.Role) issueAt {
	r.t.Helper()
	at, _ := r.settledRecord()
	r.wantPhaseEntry(from, to, entered, at)
	return at
}

// moved waits for the daemon's line of the issue's move from from to to (phaseChangedLine) and
// answers it, with the line of the move before it, a line with no time where it is the first. The
// issue moves from one phase to another once in these runs, so a second such line fails.
func (r *conflictLive) moved(from, to phase.Phase) (move, earlier decisionLine) {
	t := r.t
	t.Helper()
	var matched []decisionLine
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, time.Second), 100*time.Millisecond,
		fmt.Sprintf("the daemon's line of the move of %s from %s to %s", r.key, from, to), func() bool {
			matched = nil
			moves := r.decided(phaseChangedLine)
			for i, line := range moves {
				if line.attrs["from"] == string(from) && line.attrs["to"] == string(to) {
					matched = append(matched, line)
					move, earlier = line, decisionLine{}
					if i > 0 {
						earlier = moves[i-1]
					}
				}
			}
			return len(matched) > 0
		})
	if len(matched) != 1 {
		t.Fatalf("the daemon logged %d moves of %s from %s to %s, want one: %s", len(matched), r.key, from, to, shownAll(matched))
	}
	return move, earlier
}

// wantPhaseEntry holds the issue's move from from to to: the daemon logged it once
// (phaseChangedLine), and wrote one PhaseEntryConflictLine stamped with the time of that line,
// with its keys: the issue as at holds it, in the phase the move line says it entered, from the
// phase it says it left; the entry entered's start raised in the move's transaction, the entered
// role's phases row as at holds it, where entered names a role and none where it is ""; the pull
// request and its merge forward as at holds them; the conflict state the record held at the move,
// as the replay of the reads logged before the move line holds it; today's line; and whether the
// tree lingers as at holds it. It answers the move line.
func (r *conflictLive) wantPhaseEntry(from, to phase.Phase, entered claim.Role, at issueAt) decisionLine {
	t := r.t
	t.Helper()
	what := fmt.Sprintf("the conflict state at the move of %s from %s to %s", r.key, from, to)
	move, earlier := r.moved(from, to)
	var entries []decisionLine
	testwait.WithinPolling(t, testwait.Bounded(t, time.Minute, time.Second), 100*time.Millisecond, "the daemon's line of "+what, func() bool {
		entries = nil
		for _, line := range r.decided(workflow.PhaseEntryConflictLine) {
			if line.time.Equal(move.time) {
				entries = append(entries, line)
			}
		}
		return len(entries) > 0
	})
	if len(entries) != 1 {
		t.Fatalf("the daemon wrote %d lines %q stamped %s, the time of its move %s, want one: %s", len(entries), workflow.PhaseEntryConflictLine,
			move.time.Format(time.RFC3339Nano), move.shown(), shownAll(entries))
	}
	fields := issueKeys(at.issue)
	fields["phase"], fields["from"] = move.text(t, "to"), move.text(t, "from")
	if entered != "" {
		row := record.PhaseRowOf(at.phases, entered)
		// The store keeps the time an entry was raised to the microsecond, so an entry the move's
		// own start raised stands after the move before it and no later than the move's commit.
		if row.Entry == 0 || !row.EntryRaisedAt.After(earlier.time) || row.EntryRaisedAt.After(move.time) {
			t.Fatalf("%s: the %s's phases row holds entry %d raised at %s, want the entry the move's start raised, after %s and by %s",
				what, entered, row.Entry, row.EntryRaisedAt.Format(time.RFC3339Nano), earlier.time.Format(time.RFC3339Nano), move.time.Format(time.RFC3339Nano))
		}
		fields["entry"], fields["entryRaisedAt"] = row.Entry, storedTime(row.EntryRaisedAt)
	}
	pullRequestKeys(fields, at.pr)
	r.replayed(r.issueLines(), move.at).stateKeys(fields, at.pr.HeadSHA, true)
	mergeForwardKey(fields, at.pr.MergeForward)
	fields["line"], fields["treeLingers"] = phase.Order, at.issue.Lingers()
	r.wantKeys(what, entries[0], fields)
	return move
}

// wantOneEntryPerMove holds that the daemon wrote one PhaseEntryConflictLine for each move of the
// issue it logged (phaseChangedLine), stamped with that move's time and naming the phase it
// entered, and none beside them: every move of these runs is one of the issue's transition table,
// and the issue's task has had its pull request since the seed.
func (r *conflictLive) wantOneEntryPerMove() {
	t := r.t
	t.Helper()
	lines := r.issueLines()
	moves, entries := withMessage(lines, phaseChangedLine), withMessage(lines, workflow.PhaseEntryConflictLine)
	if len(moves) != len(entries) {
		t.Fatalf("the daemon logged %d moves of %s and wrote %d lines %q, want one for each move. The moves: %s. The lines: %s",
			len(moves), r.key, len(entries), workflow.PhaseEntryConflictLine, shownAll(moves), shownAll(entries))
	}
	for i, move := range moves {
		if !entries[i].time.Equal(move.time) || entries[i].attrs["phase"] != move.attrs["to"] {
			t.Fatalf("the line %s stands beside the move %s, want the move's time and the phase it entered", entries[i].shown(), move.shown())
		}
	}
	r.note("read back: the daemon wrote one line %q for each of the %d moves of %s it logged, each at the move's time", workflow.PhaseEntryConflictLine, len(moves), r.key)
}

// storedTime is a time the store keeps to the microsecond (a timestamptz column) where a line
// names it as the daemon held it before the write, to the nanosecond: the line's time, cut to the
// microsecond, is it.
type storedTime time.Time

// wantKeys holds that line carries exactly the keys of want beside its time, its level and its
// message, each with want's value as encoding/json writes it, so a key the line leaves out and one
// it names beyond want fail as a wrong value does. A time is compared as the instant it names, and
// a storedTime to the microsecond. It prints the line it read. It is every live proof's
// (liveProof), so the conflict proofs and the proof of the moves into held
// (phase_entry_holds_live_test.go) hold their lines alike.
func (r *liveProof) wantKeys(what string, line decisionLine, want map[string]any) {
	t := r.t
	t.Helper()
	var wrong []string
	for key, value := range line.attrs {
		if _, named := want[key]; !named {
			wrong = append(wrong, fmt.Sprintf("%s = %s, want no such key", key, compactJSON(value)))
		}
	}
	for key, value := range want {
		got, present := line.attrs[key]
		switch stored, isStored := value.(storedTime); {
		case !present:
			wrong = append(wrong, fmt.Sprintf("%s is missing, want %s", key, compactJSON(value)))
		case isStored:
			text, _ := got.(string)
			at, err := time.Parse(time.RFC3339Nano, text)
			if err != nil || !at.Truncate(time.Microsecond).Equal(time.Time(stored)) {
				wrong = append(wrong, fmt.Sprintf("%s = %s, want %s to the microsecond", key, compactJSON(got), time.Time(stored).Format(time.RFC3339Nano)))
			}
		case !reflect.DeepEqual(asJSON(t, got), asJSON(t, value)):
			wrong = append(wrong, fmt.Sprintf("%s = %s, want %s", key, compactJSON(got), compactJSON(value)))
		}
	}
	if len(wrong) > 0 {
		slices.Sort(wrong)
		t.Fatalf("%s: the daemon wrote %s, which differs from what the proof drove and read back:\n  %s", what, line.shown(), strings.Join(wrong, "\n  "))
	}
	r.note("read back: %s — %s", what, line.shown())
}

// issueKeys is the issue's keys of both lines as issue holds them: its project, key, tree and
// generation, the phase it stands in, and its hold, heldFrom left out where it has none. The
// conflict proofs' issue runs with no plan rows, so neither line names a task; a proof of an issue
// with plan rows adds its task itself (entryKeys).
func issueKeys(issue record.Issue) map[string]any {
	keys := map[string]any{"project": issue.Project, "issue": issue.Key, "tree": issue.Tree, "generation": issue.Generation,
		"phase": issue.Phase, "heldForChildren": issue.Hold != nil && issue.Hold.Reason == record.HoldForChildren}
	if issue.Hold != nil {
		keys["heldFrom"] = issue.Hold.From
	}
	return keys
}

// pullRequestKeys adds the pull request's keys of both lines to keys, as pr holds them: its
// repository, number, state and head, and its base, left out where pr keeps none.
func pullRequestKeys(keys map[string]any, pr record.PullRequest) {
	keys["repo"], keys["pullRequest"], keys["state"], keys["head"] = pr.Repo, pr.Number, pr.State, pr.HeadSHA
	if pr.Base != "" {
		keys["base"] = pr.Base
	}
}

// mergeForwardKey adds the merge forward m to keys, left out where it is nil: the ask's head,
// base, phase, answer, checks, earlier landings and whether it was withdrawn, each list [] where
// empty, and its role, the time it was asked and the head it landed at, each left out where it
// holds none. The launch its ask reached is no input of the rule, and is never named.
func mergeForwardKey(keys map[string]any, m *record.MergeForward) {
	if m == nil {
		return
	}
	view := map[string]any{"head": m.Head, "base": m.Base, "phase": m.Phase, "why": m.Why, "checks": emptyIfNone(m.Checks),
		"earlier": emptyIfNone(m.Earlier), "withdrawn": m.Withdrawn}
	if m.Role != "" {
		view["role"] = m.Role
	}
	if !m.AskedAt.IsZero() {
		view["askedAt"] = m.AskedAt
	}
	if m.Landed != "" {
		view["landed"] = m.Landed
	}
	keys["mergeForward"] = view
}

// reviewerKey is the reviewer's row as the conflict rule's line names it: the record and the commit
// of its handoff and its decision, each left out where the row holds none.
func reviewerKey(row record.PhaseRow) map[string]any {
	view := map[string]any{}
	if row.HandoffRecord != "" {
		view["handoffRecord"] = row.HandoffRecord
	}
	if row.HandoffCommit != "" {
		view["handoffCommit"] = row.HandoffCommit
	}
	if row.Decision != nil {
		view["decision"] = row.Decision
	}
	return view
}

// emptyIfNone is s, or an empty list where s is nil, as a line writes a list it names.
func emptyIfNone[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// asJSON is v as encoding/json writes it and a json.Decoder that keeps each number as written reads
// it back, with each time it holds written in UTC (inUTC), so a value the proof builds compares
// with one a line carries.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("encode %#v: %v", v, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatalf("decode %s: %v", encoded, err)
	}
	return inUTC(decoded)
}

// inUTC is v, a decoded JSON value, with each string that is an RFC 3339 time written as that
// instant in UTC, so two writings of one instant compare equal.
func inUTC(v any) any {
	switch v := v.(type) {
	case map[string]any:
		for key, value := range v {
			v[key] = inUTC(value)
		}
	case []any:
		for i, value := range v {
			v[i] = inUTC(value)
		}
	case string:
		if at, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return at.UTC().Format(time.RFC3339Nano)
		}
	}
	return v
}

// compactJSON is v as JSON on one line, a storedTime as the time it holds, or Go's own writing of
// v where it has no JSON.
func compactJSON(v any) string {
	if at, stored := v.(storedTime); stored {
		return time.Time(at).Format(time.RFC3339Nano)
	}
	encoded, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprintf("%#v", v)
	}
	return string(encoded)
}

// shownAll is each of lines as a note prints it, in their order.
func shownAll(lines []decisionLine) string {
	shown := make([]string, len(lines))
	for i, line := range lines {
		shown[i] = line.shown()
	}
	return "[" + strings.Join(shown, "; ") + "]"
}
