package workflow

import (
	"bytes"
	"context"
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
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// wantKeys fails the test unless line's keys are exactly the handler's own three and then want, in
// that order, and no value is null (testlog.JSONLine.WantKeys): an absent value is a missing key.
func wantKeys(t *testing.T, line testlog.JSONLine, want ...string) {
	t.Helper()
	line.WantKeys(t, append([]string{"time", "level", "msg"}, want...)...)
}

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
// head's checks no read gave, the checked head, the conflict state and the place. The lists the
// rule reads are written [] where empty, the bools false, and an empty answer is "none".
func TestAConflictRuleLineAtAPhaseEntryLeavesOutWhatTheEntryDidNotRead(t *testing.T) {
	t.Parallel()
	line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSitePhaseEntry,
		issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Merging, Generation: 3},
		pr:    &record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne}}))
	wantKeys(t, line, "site", "project", "issue", "tree", "generation", "phase", "heldForChildren", "repo", "pullRequest", "state", "head",
		"checkRuns", "statuses", "line", "treeLingers", "why")
	line.WantValues(t, map[string]any{"msg": ConflictRuleLine, "level": "INFO", "site": "phase-entry", "project": "LEGION", "issue": "LEGION-208",
		"tree": "LEGION-1", "generation": float64(3), "phase": "merging", "heldForChildren": false, "repo": "sjawhar/legion",
		"pullRequest": float64(42), "state": "open", "head": headOne, "checkRuns": []any{}, "statuses": []any{},
		"line": []any{}, "treeLingers": false, "why": "none"})
}

// The conflict rule's line at a read of GitHub's merge state names every input the evaluation
// read, in the line's order: each nested value is a JSON object or a list of them, never a string,
// with each absent field left out (the answer's base commit and read time, the merge forward's
// role and landed head, the reviewer's handoff commit) and each empty list written [] (the rules'
// required checks, the green contexts, the merge forward's checks and earlier merges). Rules whose
// read answered name no unread reason, and a merge forward that was not withdrawn says so.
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
	line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSiteMergeStateRead, task: "a",
		issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Held, Generation: 2,
			Hold: &record.Hold{From: phase.Testing, Reason: record.HoldForChildren}},
		walk: Walk{Task: "a", Line: []phase.Phase{phase.Implementing, phase.Testing, phase.Reviewing},
			Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
		pr: &pr, read: &mergeStateAnswer{Head: headOne, Base: "main"}, rules: &record.BaseRules{},
		reviewer: &record.PhaseRow{HandoffRecord: "review-1", Decision: &record.ReviewDecision{State: "approved", Head: headOne}},
		lingers:  true, why: record.ConflictRequiresCurrent}))
	wantKeys(t, line, "site", "project", "issue", "tree", "generation", "task", "phase", "heldFrom", "heldForChildren", "repo", "pullRequest",
		"state", "head", "base", "read", "rules", "headChecks", "checkedHead", "checkRuns", "statuses", "green", "conflictingHead",
		"conflictRead", "mergeForward", "stateReadAt", "line", "place", "treeLingers", "reviewer", "why")
	line.WantValues(t, map[string]any{"site": "merge-state-read", "generation": float64(2), "task": "a", "phase": "held",
		"heldFrom": "testing", "heldForChildren": true, "base": "main",
		"read":       map[string]any{"head": headOne, "base": "main"},
		"rules":      map[string]any{"required": []any{}, "strict": false},
		"headChecks": "concluded", "checkedHead": headOne,
		"checkRuns": []any{map[string]any{"name": "ci", "id": float64(7), "head": headOne, "conclusion": "succeeded"}},
		"statuses":  []any{map[string]any{"context": "deploy", "state": "success", "created_at": testlog.JSONTime(read), "head": headOne}},
		"green":     []any{}, "conflictingHead": headOne,
		"conflictRead": map[string]any{"head": headOne, "base": "main", "at": testlog.JSONTime(read)},
		"mergeForward": map[string]any{"head": headOne, "base": "main", "phase": "reviewing", "why": "base-requires-current",
			"checks": []any{}, "askedAt": testlog.JSONTime(asked), "earlier": []any{}, "withdrawn": false},
		"stateReadAt": testlog.JSONTime(stated), "line": []any{"implementing", "testing", "reviewing"},
		"place": map[string]any{"kind": "step", "position": float64(2)}, "treeLingers": true,
		"reviewer": map[string]any{"handoffRecord": "review-1", "decision": map[string]any{"state": "approved", "head": headOne}},
		"why":      "base-requires-current"})
}

// The base's rules whose read failed hold why it failed and nothing else, and the rule reads
// neither their required checks nor their strict policy, so the conflict rule's line writes them
// as the reason alone, under unread, with a URL's credentials in it redacted as
// redact.URLCredentials redacts a top-level string: the production handler's options do not reach
// a string inside an object. Rules whose read answered are written as their required checks, []
// where there are none, and whether they are strict, with no unread key.
func TestAConflictRuleLineWritesUnreadRulesAsTheirReasonAlone(t *testing.T) {
	t.Parallel()
	const failed = `Get "https://user:secret@example.com/x": dial tcp: lookup example.com: no such host`
	for _, tc := range []struct {
		name  string
		rules record.BaseRules
		keys  []string
		want  map[string]any
	}{
		{name: "a read that failed", rules: record.BaseRules{Unread: failed}, keys: []string{"unread"},
			want: map[string]any{"unread": redact.URLCredentials(failed)}},
		{name: "a read that answered no rules", rules: record.BaseRules{}, keys: []string{"required", "strict"},
			want: map[string]any{"required": []any{}, "strict": false}},
		{name: "a read that answered strict rules", rules: record.BaseRules{Required: []string{"ci", "lint"}, Strict: true},
			keys: []string{"required", "strict"}, want: map[string]any{"required": []any{"ci", "lint"}, "strict": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSiteMergeStateRead,
				issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Retro, Generation: 1},
				pr:    &record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne},
				rules: &tc.rules}))
			if written := string(line.Values["rules"]); strings.Contains(written, "secret") {
				t.Errorf("the line writes the rules %s, which hold the URL's credential", written)
			}
			rules := line.Object(t, "rules")
			rules.WantKeys(t, tc.keys...)
			rules.WantValues(t, tc.want)
		})
	}
}

// The reviewer's decision holds free text, the review's body and the daemon's refusal, which the
// production handler's options do not reach inside an object: the conflict rule's line writes each
// with a URL's credentials redacted as redact.URLCredentials redacts a top-level string, and every
// other value of the decision as the record holds it. The record's decision is left as it was.
func TestAConflictRuleLineRedactsTheReviewersDecisionText(t *testing.T) {
	t.Parallel()
	const body, refused = "see https://user:secret@example.com/x", "the review of https://user:secret@example.com/x names no round"
	decision := &record.ReviewDecision{Body: body, Head: headOne, Refused: refused}
	reviewer := record.PhaseRow{HandoffRecord: "review-1", Decision: decision}
	line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: conflictSiteMergeStateRead,
		issue:    record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Reviewing, Generation: 1},
		pr:       &record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne},
		reviewer: &reviewer}))
	if written := string(line.Values["reviewer"]); strings.Contains(written, "secret") {
		t.Errorf("the line writes the reviewer %s, which holds the URL's credential", written)
	}
	written := line.Object(t, "reviewer")
	written.WantValues(t, map[string]any{"handoffRecord": "review-1"})
	written.Object(t, "decision").WantValues(t, map[string]any{"state": "", "head": headOne,
		"body": redact.URLCredentials(body), "refused": redact.URLCredentials(refused)})
	if reviewer.Decision != decision || decision.Body != body || decision.Refused != refused {
		t.Errorf("after the line the reviewer's row holds the decision %+v, want the record's own, body %q and refusal %q", reviewer.Decision, body, refused)
	}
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

	t.Run("a re-admission whose task has no pull request, and no entry", func(t *testing.T) {
		line := testlog.RenderedLine(t, PhaseEntryConflictLine, phaseEntryConflictAttrs(phaseEntryInputs{issue: issue, from: phase.Done}, enteredEntry{}))
		wantKeys(t, line, "project", "issue", "tree", "generation", "phase", "from", "heldForChildren", "line", "treeLingers")
		line.WantValues(t, map[string]any{"msg": PhaseEntryConflictLine, "phase": "admitted", "from": "done", "heldForChildren": false,
			"line": []any{}, "treeLingers": false})
	})

	t.Run("a held issue whose start raised an entry, with a pull request", func(t *testing.T) {
		held := issue
		held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldEscalated}
		pr := record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne, Base: "main",
			ConflictingHead: headOne, StateReadAt: stated, ConflictRead: &record.ConflictRead{Head: headTwo, Base: "main", At: asked},
			MergeForward: &record.MergeForward{Head: headOne, Base: "main", Role: claim.RoleMerger, Phase: phase.Merging,
				Why: record.ConflictCheckNotGreen, Checks: []string{"ci"}, AskedAt: asked, Landed: headTwo,
				Earlier: []record.LandedMergeForward{{Head: headThree, Landed: headOne}}, Withdrawn: true}}
		line := testlog.RenderedLine(t, PhaseEntryConflictLine, phaseEntryConflictAttrs(phaseEntryInputs{issue: held, from: phase.Accepting, task: "a",
			walk: Walk{Task: "a", Line: []phase.Phase{phase.Implementing, phase.Retro, phase.Merging}, Place: record.TaskPlace{Kind: record.PlaceRetro}},
			pr:   &pr, lingers: true},
			enteredEntry{role: claim.RoleImplementer, entry: 4, raisedAt: raised}))
		wantKeys(t, line, "project", "issue", "tree", "generation", "task", "phase", "from", "heldFrom", "heldForChildren", "entry", "entryRaisedAt",
			"repo", "pullRequest", "state", "head", "base", "conflictingHead", "conflictRead", "mergeForward", "stateReadAt", "line", "place",
			"treeLingers")
		line.WantValues(t, map[string]any{"task": "a", "phase": "held", "from": "accepting", "heldFrom": "retro", "heldForChildren": false,
			"entry": float64(4), "entryRaisedAt": testlog.JSONTime(raised), "repo": "sjawhar/legion", "pullRequest": float64(42), "state": "open",
			"head": headOne, "base": "main", "conflictingHead": headOne,
			"conflictRead": map[string]any{"head": headTwo, "base": "main", "at": testlog.JSONTime(asked)},
			"mergeForward": map[string]any{"head": headOne, "base": "main", "role": "merger", "phase": "merging",
				"why": "required-check-not-green", "checks": []any{"ci"}, "askedAt": testlog.JSONTime(asked), "landed": headTwo,
				"earlier": []any{map[string]any{"head": headThree, "landed": headOne}}, "withdrawn": true},
			"stateReadAt": testlog.JSONTime(stated), "line": []any{"implementing", "retro", "merging"}, "place": map[string]any{"kind": "retro"},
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
		engine.log = testlog.ProductionLogger(&logged)
		return engine
	}
	requiresCI := &record.BaseRules{Required: []string{"ci"}}
	applyRefusingNothing(t, pool, logging(0), conflictingRead(requiresCI))
	if lines := testlog.LoggedLines(t, logged.String(), ConflictRuleLine); len(lines) != 0 {
		t.Fatalf("the first CONFLICTING read logged %d conflict rule lines, want none: one read decides nothing", len(lines))
	}
	applyRefusingNothing(t, pool, logging(conflictConfirmWait), conflictingRead(requiresCI))
	rules := testlog.LoggedLines(t, logged.String(), ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the confirming read logged %d conflict rule lines, want one", len(rules))
	}
	confirmed := rules[0]
	confirmed.WantValues(t, map[string]any{"site": "merge-state-read", "phase": "retro", "head": conflictHead, "base": "main",
		"read":  map[string]any{"head": conflictHead, "base": "main"},
		"rules": map[string]any{"required": []any{"ci"}, "strict": false}, "green": []any{"lint"}, "conflictingHead": conflictHead,
		"headChecks": "concluded", "checkedHead": conflictHead, "treeLingers": false, "why": "none"})
	confirmed.WantMissing(t, "reviewer", "task")

	logged.Reset()
	completing := logging(2 * time.Minute)
	applyRefusingNothing(t, pool, completing, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "retro done", Commit: conflictHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after retro's completion the issue is in %s, want merging", got)
	}
	changes, entries := testlog.LoggedLines(t, logged.String(), "workflow: phase changed"), testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine)
	if len(changes) != 1 || len(entries) != 1 {
		t.Fatalf("the move logged %d phase changes and %d conflict states at an entry, want one of each", len(changes), len(entries))
	}
	changed, entry := changes[0], entries[0]
	changed.WantValues(t, map[string]any{"from": "retro", "to": "merging"})
	entry.WantValues(t, map[string]any{"issue": "LEGION-208", "phase": "merging", "from": "retro", "entryRaisedAt": testlog.JSONTime(completing.now()),
		"repo": "sjawhar/legion", "pullRequest": float64(42), "head": conflictHead, "base": "main", "conflictingHead": conflictHead,
		"heldForChildren": false, "line": jsonLine(phase.Order), "treeLingers": false})
	entry.WantMissing(t, "task", "place", "mergeForward", "issuePhase", "movedAt")
	raisedEntry, _ := entry.Value(t, "entry")
	if number, ok := raisedEntry.(float64); !ok || number < 1 {
		t.Errorf("the move's line names the entry %s, want the merger's entry the move's start raised", entry.Values["entry"])
	}
	if string(changed.Values["time"]) != string(entry.Values["time"]) {
		t.Errorf("the phase change is stamped %s and the conflict state at its entry %s, want the one moment of their commit",
			changed.Values["time"], entry.Values["time"])
	}
	rules = testlog.LoggedLines(t, logged.String(), ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the move logged %d conflict rule lines, want the entry's one", len(rules))
	}
	rules[0].WantValues(t, map[string]any{"site": "phase-entry", "phase": "merging", "head": conflictHead, "base": "main",
		"conflictingHead": conflictHead, "why": "merge-next"})
	rules[0].WantMissing(t, "read", "rules", "green", "reviewer", "task")
}

// confirmingRuleLine applies read to pool twice, as the first CONFLICTING read and as the read that
// confirms it one conflictConfirmWait later, each through an engine that writes the production log,
// and is the one conflict-rule line the two logged, the confirming read's.
func confirmingRuleLine(t *testing.T, pool *pgxpool.Pool, read intake.PullRequestMergeability) testlog.JSONLine {
	t.Helper()
	var logged bytes.Buffer
	for _, after := range []time.Duration{0, conflictConfirmWait} {
		engine := readsAfter(after)
		engine.log = testlog.ProductionLogger(&logged)
		applyRefusingNothing(t, pool, engine, read)
	}
	rules := testlog.LoggedLines(t, logged.String(), ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the two reads logged %d conflict rule lines, want the confirming read's one", len(rules))
	}
	return rules[0]
}

// In reviewing the rule reads the reviewer's row, so the confirming read's line names the row the
// record holds, as an object: here its handoff record.
func TestAConflictRuleLineInReviewingNamesTheReviewer(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("ci"))
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: seededClaim(t, claim.RoleReviewer), Entry: 1,
		HandoffRecord: "review-1"})
	line := confirmingRuleLine(t, pool, conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
	line.Object(t, "reviewer").WantValues(t, map[string]any{"handoffRecord": "review-1"})
}

// In reviewing where the record holds no reviewer's row, the rule reads the zero row, which is no
// row, and the confirming read's line names no reviewer: the line names a reviewer only where its
// row stands.
func TestAConflictRuleLineInReviewingNamesNoReviewerWhereTheRecordHoldsNone(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", settledGreen("ci"))
	if _, err := pool.Exec(t.Context(), "delete from phases where issue = $1 and role = $2", "LEGION-208", string(claim.RoleReviewer)); err != nil {
		t.Fatalf("delete the reviewer's row: %v", err)
	}
	line := confirmingRuleLine(t, pool, conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
	line.WantValues(t, map[string]any{"site": "merge-state-read", "phase": "reviewing"})
	line.WantMissing(t, "reviewer")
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
	engine.log = testlog.ProductionLogger(&logged)

	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Implementing, "in_progress" })
	entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine)
	if len(entries) != 1 {
		t.Fatalf("the write into implementing logged %d conflict states, want one", len(entries))
	}
	wantKeys(t, entries[0], "project", "issue", "tree", "generation", "phase", "from", "heldForChildren", "repo", "pullRequest", "state", "head",
		"base", "line", "treeLingers")
	entries[0].WantValues(t, map[string]any{"issue": "LEGION-208", "phase": "implementing", "from": "testing", "pullRequest": float64(42),
		"head": conflictHead, "base": "main", "line": jsonLine(phase.Order)})

	logged.Reset()
	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Status = "todo" })
	if entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine); len(entries) != 0 {
		t.Fatalf("a write of the status alone logged %d conflict states, want none: it changes no phase", len(entries))
	}

	for _, from := range []phase.Phase{phase.Implementing, phase.Testing} {
		logged.Reset()
		writesIssue(t, pool, engine, func(issue *record.Issue) {
			issue.Phase, issue.Hold = phase.Held, &record.Hold{From: from, Reason: record.HoldEscalated}
		})
		entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine)
		if len(entries) != 1 {
			t.Fatalf("the write of a hold from %s logged %d conflict states, want one", from, len(entries))
		}
		entries[0].WantValues(t, map[string]any{"phase": "held", "heldFrom": string(from)})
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
	engine := testEngine(config.DesignGateRootIssues, testlog.ProductionLogger(&logged))

	writesIssue(t, pool, engine, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Testing, "testing" })
	entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine)
	if len(entries) != 1 {
		t.Fatalf("the write into testing logged %d conflict states, want one", len(entries))
	}
	entries[0].WantValues(t, map[string]any{"task": "a", "phase": "testing", "from": "reviewing",
		"place": map[string]any{"kind": "step", "position": float64(1)}})
	entries[0].WantMissing(t, "repo", "pullRequest", "state", "head", "base", "conflictingHead", "conflictRead", "mergeForward", "stateReadAt",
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
	engine := testEngine(config.DesignGateOff, testlog.ProductionLogger(&logged))
	if _, err := intake.ApplyFact(context.Background(), pool, "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1},
		engine, admissionStub{}); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	startUnblockedChildren(t, pool, engine)
	if changed := testlog.LoggedLines(t, logged.String(), "workflow: phase changed"); len(changed) != 1 {
		t.Fatalf("the move logged %d phase changes, want one", len(changed))
	}
	if entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine); len(entries) != 0 {
		t.Fatalf("the move of an issue with no pull request logged %d lines %q, want none", len(entries), PhaseEntryConflictLine)
	}
}

// A head's checks that no read gave (record.HeadChecksUnread, "") are an input the evaluation did
// not have, so the conflict rule's line leaves headChecks out at either site, as the record's own
// JSON does (headChecks,omitempty): a reader tells them from a read that gave running or concluded
// by the missing key, and no value is filled from the zero value.
func TestAConflictRuleLineLeavesOutTheHeadChecksNoReadGave(t *testing.T) {
	t.Parallel()
	for _, site := range []string{conflictSitePhaseEntry, conflictSiteMergeStateRead} {
		t.Run(site, func(t *testing.T) {
			line := testlog.RenderedLine(t, ConflictRuleLine, conflictRuleAttrs(conflictRuleInputs{site: site,
				issue: record.Issue{Key: "LEGION-208", Tree: "LEGION-1", Project: "LEGION", Phase: phase.Testing, Generation: 1},
				pr: &record.PullRequest{Repo: "sjawhar/legion", Number: 42, State: record.PullRequestOpen, HeadSHA: headOne,
					HeadChecks: record.HeadChecksUnread}}))
			line.WantMissing(t, "headChecks")
		})
	}
}

// GitHub's answer that carries no base branch gives the conflict rule's line no base under read:
// read names what the answer carried, and the pull request's stored base, which the line names
// beside it as base, is not written in its place.
func TestAConflictRuleLineLeavesOutTheBaseTheAnswerDidNotCarry(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Retro, "retro", settledGreen("lint"))
	var logged bytes.Buffer
	read := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
	read.Base = ""
	for _, after := range []time.Duration{0, conflictConfirmWait} {
		engine := readsAfter(after)
		engine.log = testlog.ProductionLogger(&logged)
		applyRefusingNothing(t, pool, engine, read)
	}
	rules := testlog.LoggedLines(t, logged.String(), ConflictRuleLine)
	if len(rules) != 1 {
		t.Fatalf("the two reads logged %d conflict rule lines, want the confirming read's one", len(rules))
	}
	rules[0].WantValues(t, map[string]any{"site": "merge-state-read", "base": "main"})
	rules[0].Object(t, "read").WantMissing(t, "base")
}

// The conflict state at a move names the entry the move's start raised by the number and the time
// the record holds for it. The store keeps a time to the microsecond, so on a clock that reads
// finer the line names the time as the phases row holds it, and a reader joins the line to that row
// and to every line that names the stored time.
func TestAPhaseEntryConflictLineNamesTheEntryTimeTheRecordHolds(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Retro, "retro", settledGreen("lint"))
	var logged bytes.Buffer
	engine := mergingEngineAt(firstConflictRead.Add(2*time.Minute + 123456789*time.Nanosecond))
	engine.log = testlog.ProductionLogger(&logged)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "retro done", Commit: conflictHead})
	entries := testlog.LoggedLines(t, logged.String(), PhaseEntryConflictLine)
	if len(entries) != 1 {
		t.Fatalf("retro's completion logged %d conflict states at an entry, want the move into merging's one", len(entries))
	}
	merger := phaseRowOf(t, pool, claim.RoleMerger)
	if merger.Entry == 0 {
		t.Fatalf("the merger's phases row is %+v, want the entry the move into merging raised", merger)
	}
	entries[0].WantValues(t, map[string]any{"phase": "merging", "entry": float64(merger.Entry),
		"entryRaisedAt": testlog.JSONTime(merger.EntryRaisedAt)})
}
