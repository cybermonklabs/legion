package workflow

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ConflictRuleLine is the line written for each evaluation of the conflict rule
// (classify.ConflictNeedsMerge) whose fact committed: at the read of GitHub's merge state that
// decides a confirmed conflict (mergeability, site merge-state-read) and at the phase entry that
// reconsiders a recorded one (mergeForwardOnEntry, site phase-entry). It names every input the
// rule read and the answer it gave (conflictRuleAttrs), so a replay of a recorded window can
// evaluate the rule again on the same inputs. Beside what the call site holds it names one read
// of its own, whether the issue's tree lingers, made in the evaluation's transaction; nothing the
// rule decides reads it.
const ConflictRuleLine = "workflow: the conflict rule was evaluated"

// PhaseEntryConflictLine is the line written at each write of an issue that changes its phase
// (WriteIssue, putStanding, logPhaseEntry), where a task of the issue has a pull request: where the
// write left the issue, the phase entry the start that follows the write in its transaction raised,
// and the conflict state the entered task's pull request holds (phaseEntryConflictAttrs). It
// carries the moment of its commit (store.OnCommitAt, logPhaseEntry), as the line of the move does
// (`workflow: phase changed`, phaseHeldLine, `workflow: a task is stopped`, `workflow: a parent is
// held before its retro`, each written with logOnCommitAt), so a reader joins the two by the issue
// and that moment.
const PhaseEntryConflictLine = "workflow: the conflict state at a phase entry"

// The sites of ConflictRuleLine: the read of GitHub's merge state that decides a confirmed
// conflict (mergeability) and the phase entry that reconsiders a recorded one
// (mergeForwardOnEntry).
const (
	conflictSiteMergeStateRead = "merge-state-read"
	conflictSitePhaseEntry     = "phase-entry"
)

// Every value below is written by slog's JSON handler as a JSON object, and none of these types
// may have a String or an Error method: the production handler's options (redact.HandlerOptions)
// write a value that has one as a quoted string. A field that is absent carries omitempty (or
// omitzero for a time), and a list that is present carries neither and is never nil (orEmpty), so
// an absent value is a missing key and an empty list is [].

// mergeStateAnswer is the merge-state answer an evaluation of the conflict rule read
// (intake.PullRequestMergeability): the head GitHub answered for, the base branch and the base
// commit it named and when the answer was read, each left out where the answer carries none ("" or
// a zero time). The pull request's stored base, which the line names beside it, never stands in for
// a base the answer did not carry.
type mergeStateAnswer struct {
	Head    string    `json:"head,omitempty"`
	Base    string    `json:"base,omitempty"`
	BaseSHA string    `json:"baseSha,omitempty"`
	ReadAt  time.Time `json:"readAt,omitzero"`
}

// baseRulesView is the base's rules an evaluation passed the conflict rule (record.BaseRules) where
// their read answered: the required contexts, written [] where there are none, and whether the
// rules are strict.
type baseRulesView struct {
	Required []string `json:"required"`
	Strict   bool     `json:"strict"`
}

// unreadRulesView is the base's rules an evaluation passed the conflict rule where their read
// failed (record.BaseRules.Unread): why it failed, alone, since a failed read holds no required
// context and no strict policy, and the rule reads neither once the read failed.
type unreadRulesView struct {
	Unread string `json:"unread"`
}

// rulesViewOf is rules as ConflictRuleLine writes them: unreadRulesView where their read failed,
// else baseRulesView. The reason a read failed is free text that can hold a URL, and the production
// handler's options (redact.HandlerOptions) redact only a top-level string, so it is written with
// each URL's credentials redacted (redact.URLCredentials).
func rulesViewOf(rules record.BaseRules) any {
	if rules.Unread != "" {
		return unreadRulesView{Unread: redact.URLCredentials(rules.Unread)}
	}
	return baseRulesView{Required: orEmpty(rules.Required), Strict: rules.Strict}
}

// mergeForwardView is the merge forward a pull request's record holds (record.MergeForward),
// less the launch its ask reached, which the conflict rule does not read.
type mergeForwardView struct {
	Head      string                      `json:"head"`
	Base      string                      `json:"base"`
	Role      claim.Role                  `json:"role,omitempty"`
	Phase     phase.Phase                 `json:"phase"`
	Why       record.ConflictWhy          `json:"why"`
	Checks    []string                    `json:"checks"`
	AskedAt   time.Time                   `json:"askedAt,omitzero"`
	Landed    string                      `json:"landed,omitempty"`
	Earlier   []record.LandedMergeForward `json:"earlier"`
	Withdrawn bool                        `json:"withdrawn"`
}

// placeView is where a task stands on its line (record.TaskPlace): the position only for a step,
// since the retro and the merge stand at none.
type placeView struct {
	Kind     string `json:"kind"`
	Position *int   `json:"position,omitempty"`
}

// reviewerView is what the conflict rule reads of the reviewer's row (record.PhaseRow): the record
// and the commit of its handoff, and its decision.
type reviewerView struct {
	HandoffRecord string                 `json:"handoffRecord,omitempty"`
	HandoffCommit string                 `json:"handoffCommit,omitempty"`
	Decision      *record.ReviewDecision `json:"decision,omitempty"`
}

// reviewerViewOf is row as ConflictRuleLine writes it. The decision's body and refusal are free
// text that can hold a URL, and the production handler's options (redact.HandlerOptions) redact
// only a top-level string, so the view holds a copy of the decision with each URL's credentials
// redacted in both (redact.URLCredentials), and the record's decision is left as it is.
func reviewerViewOf(row record.PhaseRow) reviewerView {
	view := reviewerView{HandoffRecord: row.HandoffRecord, HandoffCommit: row.HandoffCommit}
	if d := row.Decision; d != nil {
		decision := *d
		decision.Body, decision.Refused = redact.URLCredentials(d.Body), redact.URLCredentials(d.Refused)
		view.Decision = &decision
	}
	return view
}

// conflictRuleInputs is what one evaluation of the conflict rule read, as its call site holds it,
// and the answer it gave, for ConflictRuleLine.
type conflictRuleInputs struct {
	site  string
	issue record.Issue
	// task is the task whose pull request the evaluation read, as its scope names it
	// (TaskScope.pullRequestTask): "" for a run with no plan rows, whose walk is today's line with
	// no task of a plan, so the line names no task, as PhaseEntryConflictLine names none there.
	task string
	walk Walk
	pr   *record.PullRequest
	// read is the merge-state answer the evaluation read, nil at a phase entry, which reads none.
	read *mergeStateAnswer
	// rules is the base's rules passed to the rule, nil where none were.
	rules *record.BaseRules
	// green is the green contexts the call site computed, which only the merge-state read computes:
	// the line names them at that site alone.
	green []string
	// reviewer is the reviewer's row the call site read where the record holds one, nil where it
	// read none or the record holds none.
	reviewer *record.PhaseRow
	lingers  bool
	why      record.ConflictWhy
}

// conflictRuleAttrs is the attributes of ConflictRuleLine for in, in the line's order. The groups
// it shares with PhaseEntryConflictLine (phaseEntryConflictAttrs) are written by one function
// each, so the two lines name those values alike, and the task is the scope's task of the pull
// request (in.task), not the walk's id, which names the task default for a run with no plan rows.
func conflictRuleAttrs(in conflictRuleInputs) []any {
	pr := in.pr
	attrs := make([]any, 0, 30)
	attrs = append(attrs, slog.String("site", in.site))
	attrs = issueAttrs(attrs, in.issue, in.task)
	attrs = append(attrs, slog.String("phase", string(in.issue.Phase)))
	attrs = holdAttrs(attrs, in.issue)
	attrs = pullRequestAttrs(attrs, pr)
	if in.read != nil {
		attrs = append(attrs, slog.Any("read", in.read))
	}
	if in.rules != nil {
		attrs = append(attrs, slog.Any("rules", rulesViewOf(*in.rules)))
	}
	if pr.HeadChecks != record.HeadChecksUnread {
		attrs = append(attrs, slog.String("headChecks", string(pr.HeadChecks)))
	}
	if pr.CheckedHead != "" {
		attrs = append(attrs, slog.String("checkedHead", pr.CheckedHead))
	}
	attrs = append(attrs, slog.Any("checkRuns", orEmpty(pr.CheckRuns)), slog.Any("statuses", orEmpty(pr.Statuses)))
	if in.site == conflictSiteMergeStateRead {
		attrs = append(attrs, slog.Any("green", orEmpty(in.green)))
	}
	attrs = conflictStateAttrs(attrs, pr)
	attrs = walkAttrs(attrs, in.walk)
	attrs = append(attrs, slog.Bool("treeLingers", in.lingers))
	if r := in.reviewer; r != nil {
		attrs = append(attrs, slog.Any("reviewer", reviewerViewOf(*r)))
	}
	why := string(in.why)
	if why == "" {
		why = "none"
	}
	return append(attrs, slog.String("why", why))
}

// enteredEntry is the phase entry the start after a write that changed an issue's phase raised in
// that write's transaction, kept on the transaction under the issue's enteredKey (store.Keep) for
// the write's PhaseEntryConflictLine: role is the worker role that works the phase entered, none
// where no worker does, and entry and raisedAt are the entry that role's start raised (enter), 0
// while none was.
type enteredEntry struct {
	role     claim.Role
	entry    int64
	raisedAt time.Time
}

// enteredKey is the key an issue's enteredEntry is kept under on its transaction.
type enteredKey struct{ issue string }

// phaseEntryInputs is what PhaseEntryConflictLine names of one write that changed an issue's
// phase: the issue as written, the phase the record held it in before (from), the task entered as
// its pull request names it (record.PullRequest.Task) and that task's walk, the task's pull request
// (nil where it has none while another task of the issue has one), and whether the issue's tree
// lingers.
type phaseEntryInputs struct {
	issue   record.Issue
	from    phase.Phase
	task    string
	walk    Walk
	pr      *record.PullRequest
	lingers bool
}

// phaseEntryConflictAttrs is the attributes of PhaseEntryConflictLine for in and the entry the
// write's start raised, in the line's order: the entry only where one was raised, and the pull
// request's keys only where the entered task has one.
func phaseEntryConflictAttrs(in phaseEntryInputs, entered enteredEntry) []any {
	attrs := make([]any, 0, 24)
	attrs = issueAttrs(attrs, in.issue, in.task)
	attrs = append(attrs, slog.String("phase", string(in.issue.Phase)))
	attrs = append(attrs, slog.String("from", string(in.from)))
	attrs = holdAttrs(attrs, in.issue)
	if entered.entry != 0 {
		attrs = append(attrs, slog.Int64("entry", entered.entry), slog.Time("entryRaisedAt", entered.raisedAt))
	}
	if in.pr != nil {
		attrs = pullRequestAttrs(attrs, in.pr)
		attrs = conflictStateAttrs(attrs, in.pr)
	}
	attrs = walkAttrs(attrs, in.walk)
	return append(attrs, slog.Bool("treeLingers", in.lingers))
}

// issueAttrs appends the issue's group of both lines: its project, key, tree and generation, and
// the task, left out where task is "", as it is for a run with no plan rows.
func issueAttrs(attrs []any, issue record.Issue, task string) []any {
	attrs = append(attrs, slog.String("project", issue.Project), slog.String("issue", issue.Key), slog.String("tree", issue.Tree),
		slog.Uint64("generation", issue.Generation))
	if task != "" {
		attrs = append(attrs, slog.String("task", task))
	}
	return attrs
}

// holdAttrs appends the hold's group of both lines: the phase the issue's hold is from, left out
// where it stands in none, and whether it is held for its children, written either way.
func holdAttrs(attrs []any, issue record.Issue) []any {
	if issue.Hold != nil {
		attrs = append(attrs, slog.String("heldFrom", string(issue.Hold.From)))
	}
	return append(attrs, slog.Bool("heldForChildren", issue.Hold != nil && issue.Hold.Reason == record.HoldForChildren))
}

// pullRequestAttrs appends the pull request's group of both lines: its repository, number, state
// and head, and its base, left out while the record keeps none.
func pullRequestAttrs(attrs []any, pr *record.PullRequest) []any {
	attrs = append(attrs, slog.String("repo", pr.Repo), slog.Int("pullRequest", pr.Number), slog.String("state", string(pr.State)),
		slog.String("head", pr.HeadSHA))
	if pr.Base != "" {
		attrs = append(attrs, slog.String("base", pr.Base))
	}
	return attrs
}

// conflictStateAttrs appends the conflict state's group of both lines, each value left out while
// the record holds none: the head held conflicting, the first read of a conflict, the merge
// forward asked, and when GitHub's merge state was last read.
func conflictStateAttrs(attrs []any, pr *record.PullRequest) []any {
	if pr.ConflictingHead != "" {
		attrs = append(attrs, slog.String("conflictingHead", pr.ConflictingHead))
	}
	if pr.ConflictRead != nil {
		attrs = append(attrs, slog.Any("conflictRead", pr.ConflictRead))
	}
	if m := pr.MergeForward; m != nil {
		attrs = append(attrs, slog.Any("mergeForward", mergeForwardView{Head: m.Head, Base: m.Base, Role: m.Role, Phase: m.Phase,
			Why: m.Why, Checks: orEmpty(m.Checks), AskedAt: m.AskedAt, Landed: m.Landed, Earlier: orEmpty(m.Earlier), Withdrawn: m.Withdrawn}))
	}
	if !pr.StateReadAt.IsZero() {
		attrs = append(attrs, slog.Time("stateReadAt", pr.StateReadAt))
	}
	return attrs
}

// walkAttrs appends the walk's group of both lines: the line of phases the task walks, and where
// it stands on it, left out where the task stands at no act (record.TaskPlace.Started), as a run
// with no plan rows does.
func walkAttrs(attrs []any, w Walk) []any {
	attrs = append(attrs, slog.Any("line", orEmpty(w.Line)))
	if !w.Place.Started() {
		return attrs
	}
	place := placeView{Kind: w.Place.Kind}
	if w.Place.Kind == record.PlaceStep {
		position := w.Place.Position
		place.Position = &position
	}
	return append(attrs, slog.Any("place", place))
}

// orEmpty is s, or an empty list where s is nil, so a list a line names is written [] and never
// null.
func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// logConflictRule writes ConflictRuleLine for one evaluation of the conflict rule once its fact
// commits (logOnCommit), with whether the issue's tree lingers read in the evaluation's
// transaction. A failed read fails the transaction, since the line never names a value it did not
// read. The attributes are taken now, so a write the transaction makes after the evaluation
// changes nothing the line names.
func (e *Engine) logConflictRule(ctx context.Context, tx pgx.Tx, in conflictRuleInputs) error {
	lingers, err := record.TreeLingers(ctx, e.store, tx, in.issue.Tree)
	if err != nil {
		return err
	}
	in.lingers = lingers
	e.logOnCommit(ctx, ConflictRuleLine, conflictRuleAttrs(in)...)
	return nil
}

// phaseChanged says whether a write of written over prior, the issue as the record held it before
// the write, changes the issue's phase: another phase, or a hold from another phase
// (record.PlacedAt).
func phaseChanged(prior, written record.Issue) bool {
	return prior.Phase != written.Phase || record.PlacedAt(prior) != record.PlacedAt(written)
}

// logPhaseEntry writes PhaseEntryConflictLine, once the fact commits and with the moment of its
// commit (store.OnCommitAt), for a write of written over prior, the issue as the record held it
// before the write, that changes its phase (phaseChanged): on task, the task entered as its pull
// request names it, and w, that task's walk. It keeps the write's entry on the transaction
// (enteredKey), which the start of the role that works the phase entered fills in (enter), and the
// line reads it when it runs, so it names the entry the record holds for the write once it
// committed. Where no task of the issue has a pull request it writes no line, and where task has
// none while another task has one the line names no pull request. The record of a new issue (prior
// nil) writes none: no pull request row can name an issue the record did not hold, since each
// names its issue's row. Each read is a row read in tx that nothing decides on, and a failed read
// fails the transaction. A write outside a transaction's commit scope, a test's seed, has no commit
// to log, and reads and keeps nothing.
func (e *Engine) logPhaseEntry(ctx context.Context, tx pgx.Tx, prior *record.Issue, written record.Issue, task string, w Walk) error {
	if prior == nil || !phaseChanged(*prior, written) || !store.CommitScoped(ctx) {
		return nil
	}
	entered := &enteredEntry{}
	if role := w.endingRole(written.Phase); role != claim.RoleArchitect {
		entered.role = role
	}
	store.Keep(ctx, enteredKey{issue: written.Key}, entered)
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, written.Key, task)
	if err != nil {
		return err
	}
	if pr == nil {
		rows, err := e.store.TaskPullRequestRows(ctx, tx, written.Key)
		if err != nil || len(rows) == 0 {
			return err
		}
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, written.Tree)
	if err != nil {
		return err
	}
	in := phaseEntryInputs{issue: written, from: prior.Phase, task: task, walk: w, pr: pr, lingers: lingers}
	store.OnCommitAt(ctx, func(at time.Time) { e.infoAt(at, PhaseEntryConflictLine, phaseEntryConflictAttrs(in, *entered)) })
	return nil
}
