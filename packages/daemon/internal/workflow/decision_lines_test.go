package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// decodedLine is one JSON line as the daemon logged it: its keys in the order written, and the JSON
// of each value as written.
type decodedLine struct {
	keys   []string
	values map[string]json.RawMessage
}

// decodeLine decodes one JSON line into its keys in order and the JSON of each value.
func decodeLine(t *testing.T, line []byte) decodedLine {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(line))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		t.Fatalf("the line %s opens with %v (%v), want a JSON object", line, open, err)
	}
	decoded := decodedLine{values: map[string]json.RawMessage{}}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			t.Fatalf("read a key of %s: %v", line, err)
		}
		key, _ := token.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			t.Fatalf("read the value of %s in %s: %v", key, line, err)
		}
		decoded.keys = append(decoded.keys, key)
		decoded.values[key] = value
	}
	return decoded
}

// renderedAs is msg with attrs as production writes it, through slog's JSON handler with the
// daemon's handler options (redact.HandlerOptions, cmd/legion's logger), decoded.
func renderedAs(t *testing.T, msg string, attrs []any) decodedLine {
	t.Helper()
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, redact.HandlerOptions(nil))).Info(msg, attrs...)
	return decodeLine(t, bytes.TrimSpace(buf.Bytes()))
}

// productionLog is a logger that writes to logged as the daemon's does (renderedAs).
func productionLog(logged *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(logged, redact.HandlerOptions(nil)))
}

// decisionLines is each line of logged whose message is one of msgs, decoded, in the order written.
func decisionLines(t *testing.T, logged *bytes.Buffer, msgs ...string) []decodedLine {
	t.Helper()
	var lines []decodedLine
	for _, text := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if text == "" {
			continue
		}
		line := decodeLine(t, []byte(text))
		if slices.Contains(msgs, line.msg(t)) {
			lines = append(lines, line)
		}
	}
	return lines
}

// msg is l's message.
func (l decodedLine) msg(t *testing.T) string {
	t.Helper()
	var msg string
	if err := json.Unmarshal(l.values["msg"], &msg); err != nil {
		t.Fatalf("read the message %s: %v", l.values["msg"], err)
	}
	return msg
}

// value is the value of key in l as encoding/json decodes it into an any (an object a map, a list
// a slice, a number a float64), and whether l has the key at all.
func (l decodedLine) value(t *testing.T, key string) (any, bool) {
	t.Helper()
	raw, ok := l.values[key]
	if !ok {
		return nil, false
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s = %s: %v", key, raw, err)
	}
	return v, true
}

// wantValues fails the test unless l holds each key of want with that value, compared as decoded
// JSON: an object written as a quoted string is a string, never the object it spells.
func (l decodedLine) wantValues(t *testing.T, want map[string]any) {
	t.Helper()
	for key, w := range want {
		got, ok := l.value(t, key)
		if !ok {
			t.Errorf("the line has no %s, want %v", key, w)
			continue
		}
		if !reflect.DeepEqual(got, w) {
			t.Errorf("%s = %s, want %#v", key, l.values[key], w)
		}
	}
}

// wantMissing fails the test for each of keys that l holds: an absent value is a missing key.
func (l decodedLine) wantMissing(t *testing.T, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if raw, ok := l.values[key]; ok {
			t.Errorf("the line names %s %s, want it left out", key, raw)
		}
	}
}

// wantKeys fails the test unless l's keys are exactly the handler's own three and then want, in
// that order, and no value is null: an absent value is a missing key.
func (l decodedLine) wantKeys(t *testing.T, want ...string) {
	t.Helper()
	if all := append([]string{"time", "level", "msg"}, want...); !slices.Equal(l.keys, all) {
		t.Errorf("the line's keys are %v, want %v", l.keys, all)
	}
	for key, raw := range l.values {
		if string(raw) == "null" {
			t.Errorf("%s is written null, want it left out", key)
		}
	}
}

// jsonTime is the RFC 3339 text the JSON handler and time.Time's own JSON write for t.
func jsonTime(t time.Time) string { return t.Format(time.RFC3339Nano) }

// jsonLine is line as the JSON of a line of phases decodes: a list of their names.
func jsonLine(line []phase.Phase) []any {
	names := make([]any, len(line))
	for i, p := range line {
		names[i] = string(p)
	}
	return names
}

// The conflict rule's line at a phase entry, which reads no merge-state answer, no rules, no green
// contexts and no reviewer, leaves each of them out, and so does it every value the scope, the
// record and the walk hold none of: the task of a scope that names none, the hold, the base, the
// checked head, the conflict state and the place. The lists the rule reads are written [] where
// empty, the bools false, and an empty answer is "none".
func TestAConflictRuleLineAtAPhaseEntryLeavesOutWhatTheEntryDidNotRead(t *testing.T) {
	t.Parallel()
	line := renderedAs(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSitePhaseEntry,
		issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Merging, Generation: 3},
		pr:    &record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne}}))
	line.wantKeys(t, "site", "project", "issue", "tree", "generation", "phase", "heldForChildren", "repo", "pullRequest", "state", "head",
		"headChecks", "checkRuns", "statuses", "line", "treeLingers", "why")
	line.wantValues(t, map[string]any{"msg": ConflictRuleLine, "level": "INFO", "site": "phase-entry", "project": "LEGION", "issue": "LEGION-208",
		"tree": "LEGION-1", "generation": float64(3), "phase": "merging", "heldForChildren": false, "repo": "sjawhar/legion",
		"pullRequest": float64(42), "state": "open", "head": headOne, "headChecks": "", "checkRuns": []any{}, "statuses": []any{},
		"line": []any{}, "treeLingers": false, "why": "none"})
}

// The conflict rule's line at a read of GitHub's merge state names every input the evaluation
// read, in the line's order: each nested value is a JSON object or a list of them, never a string,
// with each absent field left out (the answer's base commit and read time, the rules' unread
// reason, the merge forward's role and landed head, the reviewer's handoff commit) and each empty
// list written [] (the rules' required checks, the green contexts, the merge forward's checks and
// earlier merges). A merge forward that was not withdrawn says so.
func TestAConflictRuleLineAtAMergeStateReadNamesEveryInputAsAnObject(t *testing.T) {
	t.Parallel()
	read, asked, stated := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 10, 5, 0, 0, time.UTC),
		time.Date(2026, 12, 1, 10, 7, 0, 0, time.UTC)
	pr := record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne, Base: "main",
		HeadChecks: record.HeadChecksConcluded, CheckedHead: headOne,
		CheckRuns:       []record.AttemptRun{{Name: "ci", ID: 7, Head: headOne, Conclusion: record.RunSucceeded}},
		Statuses:        []record.CommitStatus{{Context: "deploy", State: record.CommitStatusSuccess, CreatedAt: read, Head: headOne}},
		ConflictingHead: headOne, ConflictRead: &record.ConflictRead{Head: headOne, Base: "main", At: read},
		MergeForward: &record.MergeForward{Head: headOne, Base: "main", Phase: phase.Reviewing, Why: record.ConflictRequiresCurrent,
			AskedAt: asked, SentLaunch: 3},
		StateReadAt: stated}
	line := renderedAs(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSiteMergeStateRead, task: "a",
		issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Held, Generation: 2,
			Hold: &record.Hold{From: phase.Testing, Reason: record.HoldForChildren}},
		walk: Walk{Task: "a", Line: []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing},
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		pr: &pr, read: &mergeStateAnswer{Head: headOne, Base: "main"}, rules: &record.BaseRules{}, greenComputed: true,
		reviewer: &record.PhaseRow{HandoffRecord: "review-1", Decision: &record.ReviewDecision{State: "approved", Head: headOne}},
		lingers:  true, why: record.ConflictRequiresCurrent}))
	line.wantKeys(t, "site", "project", "issue", "tree", "generation", "task", "phase", "heldFrom", "heldForChildren", "repo", "pullRequest",
		"state", "head", "base", "read", "rules", "headChecks", "checkedHead", "checkRuns", "statuses", "green", "conflictingHead",
		"conflictRead", "mergeForward", "stateReadAt", "line", "place", "treeLingers", "reviewer", "why")
	line.wantValues(t, map[string]any{"site": "merge-state-read", "generation": float64(2), "task": "a", "phase": "held",
		"heldFrom": "testing", "heldForChildren": true, "base": "main",
		"read":       map[string]any{"head": headOne, "base": "main"},
		"rules":      map[string]any{"required": []any{}, "strict": false},
		"headChecks": "concluded", "checkedHead": headOne,
		"checkRuns": []any{map[string]any{"name": "ci", "id": float64(7), "head": headOne, "conclusion": "succeeded"}},
		"statuses":  []any{map[string]any{"context": "deploy", "state": "success", "created_at": jsonTime(read), "head": headOne}},
		"green":     []any{}, "conflictingHead": headOne,
		"conflictRead": map[string]any{"head": headOne, "base": "main", "at": jsonTime(read)},
		"mergeForward": map[string]any{"head": headOne, "base": "main", "phase": "reviewing", "why": "base-requires-current",
			"checks": []any{}, "askedAt": jsonTime(asked), "earlier": []any{}, "withdrawn": false},
		"stateReadAt": jsonTime(stated), "line": []any{"implementing", "testing", "reviewing"},
		"place": map[string]any{"kind": "step", "position": float64(2)}, "treeLingers": true,
		"reviewer": map[string]any{"handoffRecord": "review-1", "decision": map[string]any{"state": "approved", "head": headOne}},
		"why":      "base-requires-current"})
}

// The line of the conflict state at a write that changed an issue's phase names the phase the
// record held the issue in before only where it held the issue at all, the entry only where the
// write's start raised one, and the pull request's keys only where the entered task has one: the
// record of a new issue, whose task has none while another task has one, names the issue, its phase,
// its hold's bool written false, the walk's line written [] and its tree's linger. Where each is
// there the line names them in its order: a place at the retro names no position, and a merge
// forward names its role, its checks, the head that landed, its earlier merges, and that it was
// withdrawn.
func TestAPhaseEntryConflictLineNamesOnlyWhatTheWriteFound(t *testing.T) {
	t.Parallel()
	raised, asked, stated := time.Date(2026, 12, 2, 9, 0, 0, 5, time.UTC), time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 8, 30, 0, 0, time.UTC)
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Admitted, Generation: 1}

	t.Run("a new record whose task has no pull request, and no entry", func(t *testing.T) {
		line := renderedAs(t, PhaseEntryConflictLine, phaseEntryConflictAttrs(phaseEntryInputs{issue: issue}, enteredEntry{}))
		line.wantKeys(t, "project", "issue", "tree", "generation", "phase", "heldForChildren", "line", "treeLingers")
		line.wantValues(t, map[string]any{"msg": PhaseEntryConflictLine, "phase": "admitted", "heldForChildren": false, "line": []any{},
			"treeLingers": false})
	})

	t.Run("a held issue whose start raised an entry, with a pull request", func(t *testing.T) {
		held := issue
		held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldEscalated}
		pr := record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne, Base: "main",
			ConflictingHead: headOne, StateReadAt: stated, ConflictRead: &record.ConflictRead{Head: headTwo, Base: "main", At: asked},
			MergeForward: &record.MergeForward{Head: headOne, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
				Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}, AskedAt: asked, Landed: headTwo,
				Earlier: []record.LandedMergeForward{{Head: headThree, Landed: headOne}}, Withdrawn: true}}
		line := renderedAs(t, PhaseEntryConflictLine, phaseEntryConflictAttrs(phaseEntryInputs{issue: held, from: phase.Accepting, task: "a",
			walk: Walk{Task: "a", Line: []phase.Phase{phase.Implementing, phase.Retro, phase.Merging}, Place: record.TaskPlace{Kind: record.PlaceRetro}},
			pr:   &pr, lingers: true},
			enteredEntry{role: claim.RoleImplementer, entry: 4, raisedAt: raised}))
		line.wantKeys(t, "project", "issue", "tree", "generation", "task", "phase", "from", "heldFrom", "heldForChildren", "entry", "entryRaisedAt",
			"repo", "pullRequest", "state", "head", "base", "conflictingHead", "conflictRead", "mergeForward", "stateReadAt", "line", "place",
			"treeLingers")
		line.wantValues(t, map[string]any{"task": "a", "phase": "held", "from": "accepting", "heldFrom": "retro", "heldForChildren": false,
			"entry": float64(4), "entryRaisedAt": jsonTime(raised), "repo": "sjawhar/legion", "pullRequest": float64(42), "state": "open",
			"head": headOne, "base": "main", "conflictingHead": headOne,
			"conflictRead": map[string]any{"head": headTwo, "base": "main", "at": jsonTime(asked)},
			"mergeForward": map[string]any{"head": headOne, "base": "main", "role": "merger", "phase": "merging",
				"why": "required-check-not-green", "checks": []any{"ci"}, "askedAt": jsonTime(asked), "landed": headTwo,
				"earlier": []any{map[string]any{"head": headThree, "landed": headOne}}, "withdrawn": true},
			"stateReadAt": jsonTime(stated), "line": []any{"implementing", "retro", "merging"}, "place": map[string]any{"kind": "retro"},
			"treeLingers": true})
	})
}

// The engine writes the conflict rule's line at the read that confirms a conflict, and at a move
// into merging the line of the conflict state the move's write found, with the moment of the move's
// own line, and then the rule's line of the phase entry.
//
// In retro the confirming read evaluates the rule on what it read: the base's rules, the green
// contexts the head's settlement gives, and the answer's head and base, with no base commit and no
// read time, since the fact carries neither. Outside reviewing the rule reads no reviewer's row, so
// the line names none. Retro's completion then moves the issue into merging (putStanding): its line
// names the phase it left, the merger's entry the move's start raised, at the moment the move took,
// and the conflict the record holds, while the merge forward is asked only after it, by the entry's
// own evaluation (site phase-entry), which reads no answer, no rules, no green and no reviewer. The
// run has no plan rows, so neither line names a task, and the phase entry's names no place.
func TestAMoveIntoMergingLogsItsConflictStateAtTheMoveLinesMoment(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Retro, "retro", settledGreen("lint"))
	var logged bytes.Buffer
	logging := func(after time.Duration) *Engine {
		engine := readsAfter(after)
		engine.log = productionLog(&logged)
		return engine
	}
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	applyRefusingNothing(t, pool, logging(0), conflictingRead(requiresCI))
	if lines := decisionLines(t, &logged, ConflictRuleLine); len(lines) != 0 {
		t.Fatalf("the first CONFLICTING read logged %d conflict rule lines, want none: one read decides nothing", len(lines))
	}
	applyRefusingNothing(t, pool, logging(conflictConfirmWait), conflictingRead(requiresCI))
	rules := decisionLines(t, &logged, ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the confirming read logged %d conflict rule lines, want one", len(rules))
	}
	confirmed := rules[0]
	confirmed.wantValues(t, map[string]any{"site": "merge-state-read", "phase": "retro", "head": conflictHead, "base": "main",
		"read":  map[string]any{"head": conflictHead, "base": "main"},
		"rules": map[string]any{"required": []any{"ci"}, "strict": false}, "green": []any{"lint"}, "conflictingHead": conflictHead,
		"headChecks": "concluded", "checkedHead": conflictHead, "treeLingers": false, "why": "none"})
	confirmed.wantMissing(t, "reviewer", "task")

	logged.Reset()
	completing := logging(2 * time.Minute)
	applyRefusingNothing(t, pool, completing, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "retro done", Commit: conflictHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after retro's completion the issue is in %s, want merging", got)
	}
	changes, entries := decisionLines(t, &logged, "workflow: phase changed"), decisionLines(t, &logged, PhaseEntryConflictLine)
	if len(changes) != 1 || len(entries) != 1 {
		t.Fatalf("the move logged %d phase changes and %d conflict states at an entry, want one of each", len(changes), len(entries))
	}
	changed, entry := changes[0], entries[0]
	changed.wantValues(t, map[string]any{"from": "retro", "to": "merging"})
	entry.wantValues(t, map[string]any{"issue": "LEGION-208", "phase": "merging", "from": "retro", "entryRaisedAt": jsonTime(completing.now()),
		"repo": "sjawhar/legion", "pullRequest": float64(42), "head": conflictHead, "base": "main", "conflictingHead": conflictHead,
		"heldForChildren": false, "line": jsonLine(phase.Order), "treeLingers": false})
	entry.wantMissing(t, "task", "place", "mergeForward", "issuePhase", "movedAt")
	raisedEntry, _ := entry.value(t, "entry")
	if number, ok := raisedEntry.(float64); !ok || number < 1 {
		t.Errorf("the move's line names the entry %s, want the merger's entry the move's start raised", entry.values["entry"])
	}
	if string(changed.values["time"]) != string(entry.values["time"]) {
		t.Errorf("the phase change is stamped %s and the conflict state at its entry %s, want the one moment of their commit",
			changed.values["time"], entry.values["time"])
	}
	rules = decisionLines(t, &logged, ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the move logged %d conflict rule lines, want the entry's one", len(rules))
	}
	rules[0].wantValues(t, map[string]any{"site": "phase-entry", "phase": "merging", "head": conflictHead, "base": "main",
		"conflictingHead": conflictHead, "why": "merge-next"})
	rules[0].wantMissing(t, "read", "rules", "green", "reviewer", "task")
}

// In reviewing the rule reads the reviewer's row, so the confirming read's line names it, an
// object even where the row holds no handoff yet.
func TestAConflictRuleLineInReviewingNamesTheReviewer(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("ci"))
	var logged bytes.Buffer
	for _, after := range []time.Duration{0, conflictConfirmWait} {
		engine := readsAfter(after)
		engine.log = productionLog(&logged)
		applyRefusingNothing(t, pool, engine, conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
	}
	rules := decisionLines(t, &logged, ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the two reads logged %d conflict rule lines, want the confirming read's one", len(rules))
	}
	reviewer, ok := rules[0].value(t, "reviewer")
	if _, object := reviewer.(map[string]any); !ok || !object {
		t.Fatalf("the confirming read in reviewing names the reviewer %s, want the reviewer's row as an object", rules[0].values["reviewer"])
	}
}

// writesIssue applies one write of LEGION-208 through engine's WriteIssue, as a fact's transaction
// makes it (factTx): the issue as the record holds it, changed by change.
func writesIssue(t *testing.T, pool *pgxpool.Pool, engine *Engine, change func(*record.Issue)) {
	t.Helper()
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		change(issue)
		return engine.WriteIssue(ctx, tx, *issue)
	})
}

// A write of the issue itself (WriteIssue) logs the conflict state once for each write that
// changes its phase, and none for one that does not: a move from testing into implementing, of a
// run with no plan rows, names the phase it left, the pull request and the line of today's phases,
// and no entry, since no start followed it; a write of its status alone in implementing logs
// nothing; a hold from implementing changes its phase, and so does the same hold from testing, a
// hold from another phase, which names the phase the record held it in before, held.
func TestAWriteOfTheIssueLogsItsConflictStateWhereItChangesThePhase(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	var logged bytes.Buffer
	engine := readsAfter(0)
	engine.log = productionLog(&logged)

	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Implementing, "in_progress" })
	entries := decisionLines(t, &logged, PhaseEntryConflictLine)
	if len(entries) != 1 {
		t.Fatalf("the write into implementing logged %d conflict states, want one", len(entries))
	}
	entries[0].wantKeys(t, "project", "issue", "tree", "generation", "phase", "from", "heldForChildren", "repo", "pullRequest", "state", "head",
		"base", "line", "treeLingers")
	entries[0].wantValues(t, map[string]any{"issue": "LEGION-208", "phase": "implementing", "from": "testing", "pullRequest": float64(42),
		"head": conflictHead, "base": "main", "line": jsonLine(phase.Order)})

	logged.Reset()
	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Status = "todo" })
	if entries := decisionLines(t, &logged, PhaseEntryConflictLine); len(entries) != 0 {
		t.Fatalf("a write of the status alone logged %d conflict states, want none: it changes no phase", len(entries))
	}

	for _, from := range []phase.Phase{phase.Implementing, phase.Testing} {
		logged.Reset()
		writesIssue(t, pool, engine, func(issue *record.Issue) {
			issue.Phase, issue.Hold = phase.Held, &record.Hold{From: from, Reason: record.HoldEscalated}
		})
		entries := decisionLines(t, &logged, PhaseEntryConflictLine)
		if len(entries) != 1 {
			t.Fatalf("the write of a hold from %s logged %d conflict states, want one", from, len(entries))
		}
		entries[0].wantValues(t, map[string]any{"phase": "held", "heldFrom": string(from)})
	}
}

// The conflict state at a write of an issue whose entered task has no pull request, while another
// task of the issue has one, names no pull request: task a stands at its tester's step, on no branch
// that has a pull request, and b at its reviewer's, with its own pull request #44. Written from
// reviewing into testing, a's phase and so the issue's (standingOfTasks), the line names task a, its
// place, and none of the pull request's keys.
func TestAnEnteredTaskWithNoPullRequestNamesNoneWhileAnotherTaskHasOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U",
		LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedTasks(t, pool, "LEGION-208", 1,
		planTask{id: "a", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskPRs(t, pool, "LEGION-208", "b")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateRootIssues, productionLog(&logged))

	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Testing, "testing" })
	entries := decisionLines(t, &logged, PhaseEntryConflictLine)
	if len(entries) != 1 {
		t.Fatalf("the write into testing logged %d conflict states, want one", len(entries))
	}
	entries[0].wantValues(t, map[string]any{"task": "a", "phase": "testing", "from": "reviewing",
		"place": map[string]any{"kind": "step", "position": float64(1)}})
	entries[0].wantMissing(t, "repo", "pullRequest", "state", "head", "base", "conflictingHead", "conflictRead", "mergeForward", "stateReadAt",
		"entry", "entryRaisedAt")
}

// A move of an issue no task of which has a pull request writes the phase change alone.
func TestAMoveWithNoPullRequestWritesNoPhaseEntryConflictLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1",
		Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, "LEGION-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateOff, productionLog(&logged))
	if _, err := intake.ApplyFact(context.Background(), pool, "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1},
		engine, admissionStub{}); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	startUnblockedChildren(t, pool, engine)
	if changed := decisionLines(t, &logged, "workflow: phase changed"); len(changed) != 1 {
		t.Fatalf("the move logged %d phase changes, want one", len(changed))
	}
	if entries := decisionLines(t, &logged, PhaseEntryConflictLine); len(entries) != 0 {
		t.Fatalf("the move of an issue with no pull request logged %d lines %q, want none", len(entries), PhaseEntryConflictLine)
	}
}
