package activityoverview

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// NotMergedReason is why one open pull request is not merged, in the order the Overview decides
// it: its one hold record, then draft, then, while a source is not ready, not known, then its
// review decision.
type NotMergedReason string

// MergedPull is one merged pull request of a row.
type MergedPull struct {
	Repository string    `json:"repository"`
	Number     int       `json:"number"`
	Title      *string   `json:"title"`
	Href       string    `json:"href"`
	MergedAt   time.Time `json:"mergedAt"`
}

// OpenPull is one open pull request of a Not merged group.
type OpenPull struct {
	Repository string          `json:"repository"`
	Number     int             `json:"number"`
	Title      *string         `json:"title"`
	Href       string          `json:"href"`
	Reason     NotMergedReason `json:"reason"`
	// Hold is the record that holds it, in the reader's words; nil when none is recorded.
	Hold *string `json:"hold"`
}

// ReasonCount is one Not merged reason and how many of an issue's own open pull requests have it.
type ReasonCount struct {
	Reason NotMergedReason `json:"reason"`
	Label  string          `json:"label"`
	Count  int             `json:"count"`
}

// NotMergedGroup is the open pull requests of one reason, the largest group first.
type NotMergedGroup struct {
	Reason  NotMergedReason `json:"reason"`
	Label   string          `json:"label"`
	Count   int             `json:"count"`
	Rows    []OpenPull      `json:"rows"`
	HasMore bool            `json:"hasMore"`
}

// IssueRow is one issue tree that moved since the checkpoint, with its own numbers alone: the
// totals stay in the cards.
type IssueRow struct {
	Key   string  `json:"key"`
	Title *string `json:"title"`
	Href  string  `json:"href"`
	// Done is nil when the issues done are unknown, Merges nil when the merges are.
	Done         *bool         `json:"done"`
	Merges       *int          `json:"merges"`
	NewestMerge  *time.Time    `json:"newestMerge"`
	Pulls        []MergedPull  `json:"pulls"`
	OpenByReason []ReasonCount `json:"openByReason"`
	// AgentMs is the agent time of this tree in the period, in whole milliseconds. It is nil
	// where the time is not measured, which is never a zero. Inside Dispatch it is always nil:
	// agent session times live in the transcript store, a different database, and Dispatch's
	// server has no reader of it. That is a decision, not unfinished work (INFRA-9398), so a
	// reader meets "no source in Dispatch", not a measurement that failed.
	AgentMs *int64 `json:"agentMs"`
}

// DoneIssue is one row of the Done list.
type DoneIssue struct {
	Key    string  `json:"key"`
	Title  *string `json:"title"`
	Href   string  `json:"href"`
	Done   bool    `json:"done"`
	Merges int     `json:"merges"`
}

// Claims is what each figure of the page may claim.
type Claims struct {
	Merged     Coverage `json:"merged"`
	Finished   Coverage `json:"finished"`
	Production Coverage `json:"production"`
	OpenPulls  Coverage `json:"openPulls"`
	Counts     Coverage `json:"counts"`
	ShouldMove Coverage `json:"shouldMove"`
	AgentHours Coverage `json:"agentHours"`
}

// Done is the Done card: what merged and what reached done since the checkpoint.
type Done struct {
	Merged   int `json:"merged"`
	Finished int `json:"finished"`
}

// Production is the In production card: of the merges since the checkpoint, how far each has
// reached the running builds. A merge that is not known is never counted as waiting.
type Production struct {
	InProduction int `json:"inProduction"`
	Partly       int `json:"partly"`
	Waiting      int `json:"waiting"`
	NotKnown     int `json:"notKnown"`
	// Reasons is each reason some merge is not known, the commonest first.
	Reasons        []ProductionReason `json:"reasons"`
	NewestDeployAt *time.Time         `json:"newestDeployAt"`
}

// ProductionReason is one reason and the merges it covers.
type ProductionReason struct {
	Reason string `json:"reason"`
	Merges int    `json:"merges"`
}

// NotMerged is the Not merged card: the open pull requests by why each is not merged. The groups
// sum to the total.
type NotMerged struct {
	Total  int              `json:"total"`
	Groups []NotMergedGroup `json:"groups"`
}

// OpenWork is the Open work card.
type OpenWork struct {
	Open    int `json:"open"`
	Blocked int `json:"blocked"`
}

// ShouldMove is the Should move, does not card: the issues on it, and the wider unclaimed count.
type ShouldMove struct {
	Count     int `json:"count"`
	Unclaimed int `json:"unclaimed"`
}

// Overview is the whole page's read at one cut: every card, the issue rows and the lists the
// cards link into. One read answers one pass, so no two cards of one answer disagree. A figure
// whose sources say nothing is nil and its claim says why, which is never a count of zero.
type Overview struct {
	Checkpoint time.Time `json:"checkpoint"`
	AsOf       time.Time `json:"asOf"`
	Claims     Claims    `json:"claims"`

	Done *Done `json:"done"`
	// Production is always nil inside Dispatch. Answering it needs the ancestry of a merge
	// against each program's running build, which needs git, and Dispatch's server runs none:
	// every git call in this repository's server package is in a command-line tool or a test.
	// That is a decision, not unfinished work (INFRA-9398). A mirror this server kept would be a
	// new thing to own with its own staleness: a stale mirror answers "not an ancestor" for a
	// commit the branch holds, which is the fault class where a repository-level property
	// quietly changes what another tool reports. A compare call per merge and build was measured
	// and rejected by the design this read follows, and reversing that here would undo another
	// route's decision instead of revisiting it. The preview keeps this card, where the mirror
	// exists. If someone shows a decision that turns on this card inside Dispatch, it comes back
	// with that decision named and the dependency weighed against it.
	Production *Production `json:"production"`
	NotMerged  *NotMerged  `json:"notMerged"`
	OpenWork   *OpenWork   `json:"openWork"`
	ShouldMove *ShouldMove `json:"shouldMove"`

	// Rows, RowsTotal and DoneByIssue are null where nothing read them, and an empty list where
	// a source answered and named no row: an empty list says none exist, and absent data must
	// say that it was not read, which its claim then explains.
	Rows         *[]IssueRow  `json:"rows"`
	RowsTotal    *int         `json:"rowsTotal"`
	RowsHaveMore bool         `json:"rowsHaveMore"`
	DoneByIssue  *[]DoneIssue `json:"doneByIssue"`
	DoneHaveMore bool         `json:"doneHaveMore"`
}

// Selection is one read: the project the page shows, the checkpoint its lists start from, the cut
// they are true through, and the caller the figures are read for.
//
// Reads is the caller's own access, carried into the read boundary rather than left at the route:
// every statement of this package filters by it before it aggregates, because a count, a key or a
// rank of a project the caller cannot see is a leak whether or not its rows are returned.
type Selection struct {
	Project    string
	Checkpoint time.Time
	To         time.Time
	Reads      Access
}

// Access is the caller's visibility, as this server resolves it (model.Viewer): All is a caller
// that reads every project, and Sees names the projects of one that does not.
//
// It is applied inside every source selection of this package, before anything aggregates. That
// is the whole point of carrying it here rather than filtering what a read returns: a count, a
// rank, an ordering and a "newest" are computed over the rows a statement selects, so a filter
// applied to the returned rows leaves every one of those figures computed over rows the caller
// cannot see. The leak survives any amount of output filtering, and it survives it silently,
// because the number that leaks looks exactly like the number that does not.
//
// So: no selection of this package may widen to rows outside this value, and no repair may move
// the rule from the selection to the result. A simplification that turns these predicates into a
// filter over returned rows reintroduces the defect this comment exists to prevent.
type Access struct {
	All  bool
	Sees []string
}

// Reads reports whether this caller reads the project, which is the server's own rule
// (api.viewerReads). A selection of a project the caller does not read is answered as missing,
// as every other read of this server answers one, never as an empty figure.
func (a Access) Reads(project string) bool {
	return a.All || slices.Contains(a.Sees, project)
}

// sees are the two arguments every statement of this package carries: whether the caller reads
// every project, and the projects it reads otherwise.
func (s Selection) sees() (bool, []string) {
	if s.Reads.Sees == nil {
		return s.Reads.All, []string{}
	}
	return s.Reads.All, s.Reads.Sees
}

// Reader answers the Overview from the derived tables a pass fills, and from the event store for
// the figures the derived tables do not hold.
type Reader struct {
	Tables *Tables
	// Merges answers what merged in the period; nil where no source of it is configured, and
	// that figure is then unknown with that reason, never a zero. Each card has a source of its
	// own, so one that lands does not wait on the others.
	Merges MergeReader
	// Open answers the Not merged groups, and Deploys how far each merge has reached the running
	// builds; both nil until their source is built.
	Open    OpenReader
	Deploys DeployReader
	// Moves answers the Should move card; nil leaves it unknown with the reason that its rule is
	// not built here.
	Moves ShouldMoveSource
	// Completions answers what reached done in the period, from the status-change evidence; nil
	// leaves the Done card's finished half unknown with that reason, never an answered zero.
	Completions CompletionReader
	// Hours answers each tree's agent time; nil where none is configured.
	Hours HoursReader
}

// MergeReader answers what merged in the period, one row for each issue that merged something.
type MergeReader interface {
	Merged(ctx context.Context, selection Selection) (int, []IssueRow, error)
	// MergedGap is what the merge figure must state about itself, empty where it has nothing to
	// state: a limit of the source is a gap of the figure, not a silence.
	MergedGap() string
}

// OpenReader answers the Not merged groups, whose counts sum to the open total.
type OpenReader interface {
	Open(ctx context.Context, selection Selection) (NotMerged, error)
}

// ShouldMoveSource answers the Should move card: the counts and the gap they carry, or no card
// and the reason it shows no count, which is never a zero.
type ShouldMoveSource interface {
	ShouldMove(ctx context.Context, selection Selection) (card *ShouldMove, gap, unknown string, err error)
}

// CompletionReader answers what reached done between the checkpoint and the cut, and the rows
// the Done list shows.
type CompletionReader interface {
	InPeriod(ctx context.Context, selection Selection) (int, []DoneIssue, error)
}

// DeployReader answers how far each merge has reached the running builds.
type DeployReader interface {
	Production(ctx context.Context, selection Selection) (Production, error)
}

// HoursReader answers the agent time of each tree in the period.
type HoursReader interface {
	TreeHours(ctx context.Context, selection Selection, keys []string) (map[string]int64, error)
}

// Reasons a figure is unknown where this deployment has no source of it. Each names what is
// missing rather than leaving a zero that reads as a fact.
const (
	// pullsAbsent says why, not only that: the rows exist, in a store this server does not read.
	pullsAbsent = "no source in Dispatch: the pull requests credited to these issues, what holds each open one " +
		"and which running builds hold each merge are rows of the event store that this server does not read yet"
	// hoursAbsent says why, not only that: an unexplained unknown reads as a fault, and the next
	// reader goes looking for a reader of the transcript store that Dispatch does not have.
	hoursAbsent = "no source in Dispatch: agent session times are in the transcript store, " +
		"another database, which Dispatch's server does not read"
	// shouldMoveAbsent names the conditions the derived rows cannot apply. The card counts the
	// unclaimed issues of resolved priority 0 or 1, not done or closed, waiting on no open
	// prerequisite, that nothing has moved since the checkpoint; these rows carry an issue's
	// state and whether it waits on another issue, and none of the other three conditions.
	// completionsAbsent says why the Done card shows nothing where no source of the completion
	// evidence is configured: the figure is unknown, which an answered empty list is not.
	completionsAbsent = "no source in Dispatch yet: what reached done in the period is read from the " +
		"status-change events, and no reader of them is configured here"
	// cutBeforeThePass is why the figures of the derived rows cannot answer a cut earlier than
	// the pass that filled them. The rows carry one state for each issue, the state the last
	// pass read, and no history: there is nothing in them to answer "as the project stood at
	// noon" with. Answering the present under an earlier asOf would be the worse fault - a
	// reader would take current data for the state at their cut and could not tell - so the
	// figures of those rows read unknown and say this, and asOf reports the pass's own time.
	cutBeforeThePass = "this cut is before the pass that filled these rows, and the rows carry one state for " +
		"each issue rather than a history, so they cannot say how the project stood then"
	shouldMoveAbsent = "not built in this branch: the card counts the unclaimed issues of resolved priority 0 " +
		"or 1 that nothing has moved since the checkpoint, and the Overview's derived rows carry neither an " +
		"issue's resolved priority, nor its live claims, nor when it last changed"
)

// Read answers one Overview. It reads the derived tables once, so every figure of one answer
// reads one pass.
func (r *Reader) Read(ctx context.Context, selection Selection) (Overview, error) {
	var answer Overview
	// One snapshot over this module's tables, so the pass a figure claims from and the rows it
	// counts are the same pass: a worker commit between two statements would otherwise mix a
	// pass's metadata with the next pass's rows, and the claim would describe neither.
	err := r.Tables.Snapshot(ctx, func(tables *Tables) error {
		pass, err := tables.LastPass(ctx)
		if err != nil {
			return fmt.Errorf("read the overview's last pass: %w", err)
		}
		counts, err := tables.Counts(ctx, selection)
		if err != nil {
			return fmt.Errorf("read the overview's issue counts: %w", err)
		}
		within := *r
		within.Tables = tables
		// The readers that hold a Tables of their own read the snapshot's too, or two figures of
		// one answer would come from two views of the same rows.
		if moves, ok := r.Moves.(*ShouldMoveReader); ok && moves != nil {
			within.Moves = &ShouldMoveReader{Tables: tables}
		}
		if done, ok := r.Completions.(*Finished); ok && done != nil {
			within.Completions = &Finished{Tables: tables}
		}
		if open, ok := r.Open.(*Open); ok && open != nil {
			shared := *open
			shared.Tables = tables
			within.Open = &shared
		}
		if merges, ok := r.Merges.(*Merges); ok && merges != nil {
			shared := *merges
			shared.Tables = tables
			within.Merges = &shared
		}
		answer = within.assemble(ctx, selection, pass, counts)
		return nil
	})
	if err != nil {
		return Overview{}, err
	}
	return answer, nil
}

// assemble is the whole answer from one pass and its counts: every claim, every card and the
// lists. It holds the rules, so a test of a rule runs this and not a copy of it.
func (r *Reader) assemble(ctx context.Context, selection Selection, pass Source, counts counts) Overview {
	issueData := gap(pass, "The issue data", time.Time{}, selection.To)
	// The age of the rows is stated, never assumed. A pass publishes when it commits, and a
	// running pass holds the next wake, so there is no deadline by which a change has reached
	// these rows - and where passes keep failing there is none at all. So a figure whose rows
	// are older than the cut is partial and names the moment they are from, rather than reading
	// complete on the strength of the loop having succeeded recently.
	if !pass.Missing && pass.Observed.Before(selection.To) {
		age := fmt.Sprintf("The issue data is what the pass of %s read; a change since then reaches these rows "+
			"when the next pass commits, and no deadline makes that sooner.", moment(pass.Observed))
		if issueData == "" {
			issueData = age
		} else {
			issueData += " " + age
		}
	}
	// asOf is the moment the answer is true through, never the moment the caller asked for: a
	// cut earlier than the pass is answered by no row of these tables, so the answer says when
	// its data is from and the figures of those rows read unknown.
	asOf := selection.To
	if !pass.Missing && pass.Observed.After(asOf) {
		asOf = pass.Observed
	}
	answer := Overview{Checkpoint: selection.Checkpoint, AsOf: asOf}
	if !pass.Missing && selection.To.Before(pass.Observed) {
		pass = Source{Missing: true, Reason: cutBeforeThePass}
		issueData = gap(pass, "The issue data", time.Time{}, selection.To)
		counts.Total, counts.Open, counts.Done, counts.ClosedOther, counts.Unknown, counts.Blocked = 0, 0, 0, 0, 0, 0
	}
	answer.Claims.Counts = figure("Dispatch issues", selection.To, []Source{pass},
		missing(pass, issueData), []string{issueData})
	answer.Claims.Finished = answer.Claims.Counts
	if !pass.Missing {
		answer.OpenWork = &OpenWork{Open: counts.Open, Blocked: counts.Blocked}
	}
	// The Done card's finished half is the period's completions, read from the status-change
	// evidence, never the count of issues that are done now: that answers done at all.
	r.readFinished(ctx, selection, pass, &answer)
	r.readShouldMove(ctx, selection, pass, &answer)
	r.readPulls(ctx, selection, pass, &answer)
	r.readHours(ctx, selection, &answer)
	return answer
}

// readFinished fills the Done card's finished half and the Done list from the completion
// evidence, or leaves both unknown with the reason.
func (r *Reader) readFinished(ctx context.Context, selection Selection, pass Source, answer *Overview) {
	if r.Completions == nil {
		answer.Claims.Finished = figure("Dispatch issue events", selection.To, nil, completionsAbsent, nil)
		return
	}
	finished, rows, err := r.Completions.InPeriod(ctx, selection)
	if err != nil {
		answer.Claims.Finished = figure("Dispatch issue events", selection.To, nil, err.Error(), nil)
		return
	}
	answer.Claims.Finished = figure("Dispatch issue events", selection.To, []Source{pass}, "", nil)
	answer.Done = &Done{Finished: finished}
	answer.DoneByIssue = &rows
}

// readPulls fills the pull request figures, or leaves each unknown with the reason it is.
func (r *Reader) readPulls(ctx context.Context, selection Selection, pass Source, answer *Overview) {
	if r.Open == nil {
		answer.Claims.OpenPulls = figure("GitHub pull requests", selection.To, nil, pullsAbsent, nil)
	}
	if r.Deploys == nil {
		answer.Claims.Production = figure("deploy records", selection.To, nil, pullsAbsent, nil)
	}
	if r.Merges == nil {
		answer.Claims.Merged = figure("GitHub pull requests", selection.To, nil, pullsAbsent, nil)
		answer.dropDone(selection.To, pullsAbsent)
		r.readOpen(ctx, selection, pass, answer)
		return
	}
	merged, rows, err := r.Merges.Merged(ctx, selection)
	if err != nil {
		answer.Claims.Merged = figure("GitHub pull requests", selection.To, nil, err.Error(), nil)
		answer.dropDone(selection.To, err.Error())
	} else {
		answer.Claims.Merged = figure("Dispatch pull request attribution", selection.To, []Source{pass}, "",
			[]string{r.Merges.MergedGap()})
		if answer.Done != nil {
			answer.Done.Merged = merged
		}
		// The source answered, so the lists are what it names, empty where it names nothing.
		if rows == nil {
			rows = []IssueRow{}
		}
		total := len(rows)
		answer.Rows, answer.RowsTotal = &rows, &total
		// The Done list belongs to the completion evidence, which readFinished has already
		// answered: a merge read that wrote an empty list here hid what reached done.
	}
	r.readOpen(ctx, selection, pass, answer)
}

// readOpen fills the Not merged groups and the production card from their own sources.
func (r *Reader) readOpen(ctx context.Context, selection Selection, pass Source, answer *Overview) {
	if r.Open == nil {
		answer.Claims.OpenPulls = figure("GitHub pull requests", selection.To, nil, pullsAbsent, nil)
	} else if open, err := r.Open.Open(ctx, selection); err != nil {
		answer.Claims.OpenPulls = figure("GitHub pull requests", selection.To, nil, err.Error(), nil)
	} else {
		answer.Claims.OpenPulls = figure("GitHub pull requests", selection.To, []Source{pass}, "", nil)
		answer.NotMerged = &open
	}
	if r.Deploys == nil {
		answer.Claims.Production = figure("deploy records", selection.To, nil, pullsAbsent, nil)
		return
	}
	production, err := r.Deploys.Production(ctx, selection)
	switch {
	case err != nil:
		answer.Claims.Production = figure("deploy records", selection.To, nil, err.Error(), nil)
	case production.InProduction+production.Partly+production.Waiting == 0 && production.NotKnown > 0:
		// Nothing placed and something not known is no zero to show.
		answer.Claims.Production = figure("deploy records", selection.To, nil,
			"none of this selection's merges could be placed in a running build", nil)
	default:
		answer.Claims.Production = figure("deploy records", selection.To, []Source{pass}, "", nil)
		answer.Production = &production
	}
}

// readShouldMove fills the Should move card, or leaves it with no count and the reason. A
// checkpoint older than the rows refuses both counts rather than showing a zero where the rows
// can see least.
func (r *Reader) readShouldMove(ctx context.Context, selection Selection, pass Source, answer *Overview) {
	if r.Moves == nil {
		answer.Claims.ShouldMove = figure("Dispatch issues", selection.To, nil, shouldMoveAbsent, nil)
		return
	}
	card, gap, unknown, err := r.Moves.ShouldMove(ctx, selection)
	switch {
	case err != nil:
		answer.Claims.ShouldMove = figure("Dispatch issues", selection.To, nil, err.Error(), nil)
	case unknown != "":
		answer.Claims.ShouldMove = figure("Dispatch issues", selection.To, nil, unknown, nil)
	default:
		answer.ShouldMove = card
		answer.Claims.ShouldMove = figure("Dispatch issues", selection.To, []Source{pass}, "", []string{gap})
	}
}

// dropDone takes the Done card away and makes both its claims unknown with `reason`. The card
// carries one payload for two halves, the merges and the issues done, so a claim is computed from
// that payload and never alongside it: with no payload neither half may read finished, which
// would tell a reader the figure is answered while the card shows nothing.
func (o *Overview) dropDone(to time.Time, reason string) {
	o.Done = nil
	o.Claims.Merged = figure("GitHub pull requests", to, nil, reason, nil)
	o.Claims.Finished = figure("GitHub pull requests and Dispatch issues", to, nil,
		"the Done card counts the merges and the issues done together, and "+reason, nil)
}

// readHours fills each row's agent time, or leaves the figure unknown with its reason. A row
// whose time is not measured keeps a nil time, never a zero.
func (r *Reader) readHours(ctx context.Context, selection Selection, answer *Overview) {
	if r.Hours == nil {
		answer.Claims.AgentHours = figure("session hours", selection.To, nil, hoursAbsent, nil)
		return
	}
	if answer.Rows == nil {
		// Nothing read the rows, so there is no tree to measure and the figure says why.
		answer.Claims.AgentHours = figure("session hours", selection.To, nil,
			"no row was read to measure: "+pullsAbsent, nil)
		return
	}
	rows := *answer.Rows
	keys := make([]string, 0, len(rows))
	for _, row := range rows {
		keys = append(keys, row.Key)
	}
	hours, err := r.Hours.TreeHours(ctx, selection, keys)
	if err != nil {
		answer.Claims.AgentHours = figure("session hours", selection.To, nil, err.Error(), nil)
		return
	}
	answer.Claims.AgentHours = figure("session hours", selection.To, nil, "", nil)
	for i := range rows {
		if ms, ok := hours[rows[i].Key]; ok {
			rows[i].AgentMs = &ms
		}
	}
}
