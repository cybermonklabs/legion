package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueTimeline struct {
	IssueKey                   string                        `json:"issue_key"`
	AsOf                       time.Time                     `json:"as_of"`
	DueDate                    *string                       `json:"due_date" format:"date"`
	ClosedAt                   *time.Time                    `json:"closed_at" required:"true"`
	Tasks                      []timelineTask                `json:"tasks" nullable:"false"`
	OmittedTasks               int                           `json:"omitted_tasks" required:"true"`
	ChildIssues                []timelineChildIssue          `json:"child_issues" nullable:"false"`
	OmittedChildIssues         int                           `json:"omitted_child_issues" required:"true"`
	EstimateRatio              *timelineEstimateRatio        `json:"estimate_ratio" required:"true"`
	SignsIncomplete            bool                          `json:"signs_incomplete,omitempty" description:"At least one estimate or early sign calculation failed or ran out of the shared read budget."`
	Outputs                    []timelineOutput              `json:"outputs" nullable:"false"`
	FoldedAgentSpans           []timelineAgentSpan           `json:"folded_agent_spans" nullable:"true" required:"true" description:"The runs of the children that are not started, done or closed, for counting agents at once: each span is one session's time in one role, its overlapping runs joined. At most 2000, the newest by from, in from order. null where the children's runs were not read."`
	OmittedAgentSpans          int                           `json:"omitted_folded_agent_spans" required:"true" description:"The older spans that the limit of folded_agent_spans left out, one for each run of those children past its child's newest 200, and one for each of their runs that has a result and no end, whose time is not known."`
	OutsideWrites              []timelineOutsideWrites       `json:"outside_writes" nullable:"true" required:"true" description:"When sessions that Legion did not launch wrote to Dispatch on the issue or its documents: one span per session while its writes come less than 2 hours apart. A session is told as Legion's by a run in this answer, a role of one of its issues or the form of its title, and the title only where the reader sees the session: for another reader, a session that only its title marks as Legion's has spans. At most 200, the newest by from, in from order. null where the writes were not read."`
	OmittedOutsideWrites       *int                          `json:"omitted_outside_writes" required:"true" description:"The older spans that the limit of outside_writes left out; null where outside_writes is null."`
	FoldedOutsideWrites        []timelineFoldedOutsideWrites `json:"folded_outside_writes" nullable:"true" required:"true" description:"The spans of outside writes of the children that are not started, done or closed, joined as outside_writes joins them. At most 2000, the newest by from, in from order. null where the writes were not read."`
	OmittedFoldedOutsideWrites *int                          `json:"omitted_folded_outside_writes" required:"true" description:"The older spans that the limit of folded_outside_writes left out; null where folded_outside_writes is null."`
	childPlans                 map[string]workflowstore.IssuePlans
	taskSigns                  timelineOwnTaskSigns
}

const issueTimelineOptionalBudget = time.Second

// IssueTimelineText says what include=timeline adds to the /api/v2 read of one issue, with every
// bound of the timeline and the member that counts or marks what a bound left out.
var IssueTimelineText = fmt.Sprintf(" include=timeline adds timeline: the issue's due date and current close time, its tasks and runs, "+
	"and the pull requests and documents the reader can see, read in one database snapshot whose time is its as_of, so an answer "+
	"that holds it carries an ETag of its own at each read. The current plan's tasks come first in plan order, followed by "+
	"historical work. The visible descendant issues contribute their plan tasks and issue statuses. Descendant tasks have "+
	"task_state_known=false. A need names a visible task in this response, with the issue key and a slash for a need across "+
	"issues. The list holds at most %d tasks, with omitted_tasks counting additional visible tasks. Open descendants precede "+
	"closed ones. The child_issues list holds at most %d visible descendants reached through visible parents, including issues "+
	"without plans. It lists open issues first and closed issues by newest close time, with key order within ties. "+
	"omitted_child_issues counts the remaining visible descendants. Each child's spans describe its own recorded in_progress, "+
	"testing and needs_review statuses. A started child, one that is not closed, not done and not in triage, icebox, backlog "+
	"or todo, carries its runs, its newest %d, and the runs of the other children come only as folded_agent_spans, at most %d, "+
	"with omitted_folded_agent_spans counting the older spans left out; each leaves out a run that the steps route leaves out "+
	"for this reader. Of each child the newest %[3]d runs are read: its omitted_runs counts the rest, which neither holds, and "+
	"omitted_folded_agent_spans also counts one for each such run of a child whose runs come as folded_agent_spans. "+
	"The runs of every child are read first in plan order, and then the newest of a child past %[3]d: where that second read "+
	"fails or runs out of the budget, such a child keeps its first %[3]d in plan order and signs_incomplete is true. "+
	"outside_writes tells when sessions that Legion did not launch wrote to Dispatch on the issue or its documents: one "+
	"session's writes on one issue join into one span while each comes less than %[7]g hours after the one before, and a "+
	"span tells that the session wrote, not how long it worked. The events that one request appends share its time and count "+
	"as one write. No span comes from a write of a person or any other actor that "+
	"is not a session, of Legion's daemon, or of a session that ran a run in this answer, holds a role of one of its issues or "+
	"has a title in Legion's form, nor from an event that Dispatch adds for a write after it or on another issue (an anchor "+
	"refresh, a check of an ask block, a child's change told on its parent, a stop told on a descendant, a deploy told on its "+
	"issues), a delivery receipt, a record that Legion writes of its own work, an event that the issue's event log hides "+
	"from this reader, or an event whose actor that log shows this reader as Dispatch. A span carries its session's title only where the reader "+
	"sees the session, and only there is a session left out by the form of its title: for another reader such a session has "+
	"spans with a null title. The issue and each started child carry at most %[8]d spans, the newest, with omitted_outside_writes "+
	"counting the older ones left out, and the other children's come only as folded_outside_writes, at most %[9]d, with "+
	"omitted_folded_outside_writes counting the older ones left out. "+
	"The estimate history, the children's spans, the children's runs, the outside writes and the issue's own early signs share one read budget of %[5]s: "+
	"signs_incomplete is true where the estimate history or the first read of the children's runs failed or ran out of it, the latter with null runs and "+
	"omitted_runs on every child and null folded_agent_spans, and a null span list means the child history could not be read in it. "+
	"The outside writes are read after the children's runs, and only where every read of those runs completed: otherwise, and where their "+
	"own read fails or runs out of the budget, outside_writes, folded_outside_writes, each child's outside_writes and the "+
	"counts of what their limits left out are null, and signs_incomplete is true. "+
	"An optional early sign read that fails or runs out of the budget sets signs_incomplete. The timeline keeps earlier results. "+
	"On the issue's own tasks, sent_back counts failed tests and reviews. A failed count read returns HTTP 500. "+
	"large_pull_request gives the repo, number and fitted merge time relative to the repository's median-sized pull request "+
	"for the largest qualifying visible open pull request. The model uses up to 200 visible merges from the last 90 days "+
	"with the current repository name and matching GitHub repository ID, including when both IDs are absent. "+
	"slow_first_run_hours gives the implement hours before the first test or review when that time is in the slowest third "+
	"of visible finished tasks in the project. Each comparison needs at least 50 usable samples. The three fields are null on descendant tasks. "+
	"Completion comes from Legion's recorded pass or completed planned steps with every "+
	"associated pull request settled and at least one merged when any are associated. Hidden pull requests affect the "+
	"completion decision but contribute no date or output. The issue's plan, spec and verification stay at issue level. "+
	"Current claim plan tasks are shown alongside tasks from the plan document and take precedence where an ID is shared. "+
	"Claim plan tasks keep their recorded step states and times in claim. A claim task's start is null until recorded. "+
	"Estimate history uses visible tasks of the project's newest finished issues. An open pull request awaits its first "+
	"review when Dispatch reads the repository's reviews and holds no review row or first review time for it. No other "+
	"member is read for timeline: with exclude=artifacts and include=timeline alone, the read adds the timeline's own "+
	"statements to the issue row and its links. The timeline is read after every other member, under a bound of its own "+
	"of %[6]s counted from its start: past it the read answers 503 REQUEST_TIMEOUT, whose error names that bound.",
	timelineTaskLimit, timelineChildIssueLimit, timelineChildRunLimit, timelineFoldedSpanLimit, issueTimelineOptionalBudget, IssueTimelineReadBound,
	timelineOutsideWriteGap.Hours(), timelineOutsideWriteLimit, timelineFoldedOutsideWriteLimit)

type timelineTask struct {
	Key             string           `json:"key"`
	IssueKey        string           `json:"issue_key,omitempty"`
	IssueStatus     string           `json:"issue_status,omitempty" closedset:"issue_status"`
	IssueClosedAt   *time.Time       `json:"issue_closed_at,omitempty"`
	TaskStateKnown  *bool            `json:"task_state_known,omitempty"`
	Label           string           `json:"label"`
	EstimateMinutes *int             `json:"estimate_minutes"`
	Needs           []string         `json:"needs" nullable:"false"`
	InPlan          bool             `json:"in_plan"`
	Done            *bool            `json:"done,omitempty" description:"Completion when task progress is known. A done task can have no visible completion time."`
	DoneAt          *time.Time       `json:"done_at"`
	UnderWay        bool             `json:"under_way" description:"Whether the task is under way: it is not done, and one of its runs past planning began. A check-in report gives each such task a line."`
	Runs            []timelineRun    `json:"runs" nullable:"false"`
	Outputs         []timelineOutput `json:"outputs" nullable:"false"`
	timelineTaskSigns
	Claim          *timelineClaimTask `json:"claim,omitempty"`
	documentRef    string
	planTaskKey    string
	qualifiedNeeds []workflowstore.TaskNeed
}

type timelineClaimTask struct {
	TaskID    string            `json:"task_id"`
	State     string            `json:"state" enum:"not_started,under_way,done,dropped"`
	StartedAt *time.Time        `json:"started_at"`
	Steps     []model.ClaimStep `json:"steps" nullable:"false"`
}

type timelineRun struct {
	Role          string     `json:"role" enum:"plan,implement,test,review,accept,merge"`
	Attempt       int        `json:"attempt"`
	StartedAt     *time.Time `json:"started_at"`
	EndedAt       *time.Time `json:"ended_at"`
	Result        *string    `json:"result" enum:"passed,failed,stopped"`
	SessionID     string     `json:"session_id"`
	Agent         string     `json:"agent"`
	Retrospective bool       `json:"retrospective,omitempty"`
	id            string
}

// ReadIssueTimeline sets into's timeline, the member that include=timeline asks for
// (IssueTimelineText). It answers an error only where it read none of the timeline's facts.
func (s *Server) ReadIssueTimeline(r *http.Request, into *IssueReadV2) error {
	key := into.Key
	tie, err := s.CallerProject(r)
	if err != nil {
		return err
	}
	answer := issueTimeline{IssueKey: key, Tasks: []timelineTask{}, ChildIssues: []timelineChildIssue{}, Outputs: []timelineOutput{},
		FoldedAgentSpans: []timelineAgentSpan{}}
	factsRead := false
	err = s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) (err error) {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		var project, title, status string
		if err := tx.QueryRow(ctx, `select project_key, title, status, to_char(due_date, 'YYYY-MM-DD'), closed_at, transaction_timestamp() from issues where key = $1`, key).
			Scan(&project, &title, &status, &answer.DueDate, &answer.ClosedAt, &answer.AsOf); err != nil {
			return err
		}
		if !core.ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		var issueDoneAt *time.Time
		if status == "done" {
			issueDoneAt = answer.ClosedAt
		}
		if err := answer.readFacts(legionkit.TaskDependencyContext(ctx, tie), tx, viewer, s.Deps.MergeWindowRepos, title, issueDoneAt); err != nil {
			return err
		}
		factsRead = true
		if len(answer.ChildIssues) != 0 {
			answer.FoldedAgentSpans = nil
		}
		deadline := time.Now().Add(s.Hooks.TimelineOptionalBudgetOf(issueTimelineOptionalBudget))
		defer answer.finishTaskSigns(ctx, tx, deadline, project, viewer, &err)
		var ratio *timelineEstimateRatio
		complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
			estimate, readErr := readEstimateRatio(ctx, q, project, viewer, answer.AsOf)
			ratio = estimate
			return readErr
		})
		answer.SignsIncomplete = !complete
		if err != nil {
			return err
		}
		if complete {
			answer.EstimateRatio = ratio
		}
		if len(answer.ChildIssues) == 0 {
			return answer.readOutsideWrites(ctx, tx, deadline, s, viewer, nil)
		}
		var spans [][]timelineChildStatusSpan
		if complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
			var err error
			spans, err = readTimelineChildSpans(ctx, q, answer.ChildIssues)
			return err
		}); err != nil {
			return err
		} else if complete {
			for i := range answer.ChildIssues {
				answer.ChildIssues[i].Spans = spans[i]
			}
		}
		var runs map[string]FirstStepRecords
		if complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
			var err error
			runs, err = readTimelineChildRuns(ctx, q, &answer)
			return err
		}); err != nil || !complete {
			return err
		}
		answer.setChildRuns(runs)
		if past := timelineChildrenPastTheLimit(runs); len(past) != 0 {
			before := answer.SignsIncomplete
			answer.SignsIncomplete = true
			var newest map[string]FirstStepRecords
			if complete, err := answer.readOptionalTimeline(ctx, tx, deadline, func(q store.Queryer) error {
				var err error
				newest, err = readTimelineNewestChildRuns(ctx, q, past, answer.childPlans, runs)
				return err
			}); err != nil || !complete {
				return err
			}
			maps.Copy(runs, newest)
			answer.setChildRuns(runs)
			answer.SignsIncomplete = before
		}
		return answer.readOutsideWrites(ctx, tx, deadline, s, viewer, runs)
	})
	if err != nil {
		if !factsRead {
			return core.IssueNotFoundOf(err, key)
		}
		slog.WarnContext(r.Context(), "dispatch: issue timeline optional snapshot failed", "issue", key, "error", err)
	}
	if answer.FoldedAgentSpans == nil || answer.OutsideWrites == nil {
		answer.SignsIncomplete = true
	}
	into.Timeline = &answer
	return nil
}

func (answer *issueTimeline) readOptionalTimeline(ctx context.Context, q pgx.Tx, deadline time.Time, read func(store.Queryer) error) (bool, error) {
	if time.Until(deadline) < time.Millisecond {
		return false, nil
	}
	readErr, restoreErr := documentkit.ReadOnSavepoint(ctx, q, func(tx pgx.Tx) error {
		err := read(timelineSignsQueryer{tx: tx, deadline: deadline})
		if err == nil && time.Until(deadline) <= 0 {
			return context.DeadlineExceeded
		}
		return err
	})
	if restoreErr != nil {
		return false, errors.Join(readErr, restoreErr)
	}
	if readErr != nil {
		slog.WarnContext(ctx, "dispatch: issue timeline optional read failed", "issue", answer.IssueKey, "error", readErr)
	}
	return readErr == nil, nil
}

type timelineSignsQueryer struct {
	tx       pgx.Tx
	deadline time.Time
}

func (q timelineSignsQueryer) setTimeout(ctx context.Context) error {
	remaining := time.Until(q.deadline)
	if remaining < time.Millisecond {
		return context.DeadlineExceeded
	}
	_, err := q.tx.Exec(ctx, store.StatementTimeoutSetting(remaining))
	return err
}

func (q timelineSignsQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := q.setTimeout(ctx); err != nil {
		return nil, err
	}
	return q.tx.Query(ctx, sql, args...)
}

func (q timelineSignsQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := q.setTimeout(ctx); err != nil {
		return core.RefusedRow{Err: err}
	}
	return q.tx.QueryRow(ctx, sql, args...)
}

// WithOwnerReads gives a read that needs the tables' owner, as the read of which sessions the
// reader sees does, the same budget.
func (q timelineSignsQueryer) WithOwnerReads(ctx context.Context, rule ownerrule.Rule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, q.tx, rule, func(owner store.Queryer) error {
		return read(timelineOwnerQueryer{owner: owner, budget: q})
	})
}

type timelineOwnerQueryer struct {
	owner  store.Queryer
	budget timelineSignsQueryer
}

func (q timelineOwnerQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := q.budget.setTimeout(ctx); err != nil {
		return nil, err
	}
	return q.owner.Query(ctx, sql, args...)
}

func (q timelineOwnerQueryer) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := q.budget.setTimeout(ctx); err != nil {
		return core.RefusedRow{Err: err}
	}
	return q.owner.QueryRow(ctx, sql, args...)
}

func (answer *issueTimeline) readFacts(ctx context.Context, q pgx.Tx, viewer model.Viewer, reviewRepos []string, title string, issueDoneAt *time.Time) error {
	key := answer.IssueKey
	facts, err := issueStepFacts(ctx, q, key, true)
	if err != nil {
		return err
	}
	labels := make(map[string]string)
	for _, made := range facts.Versions {
		for _, task := range made.Plan.Tasks {
			if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
				labels[task.ID] = label
			}
		}
	}
	var selected workflowstore.MadePlan
	var claim *workflowstore.ClaimPlan
	if facts.SelectedPlan != nil {
		selected = *facts.SelectedPlan
	} else {
		claim, err = readCurrentClaimPlan(ctx, q, key)
		if err != nil {
			return err
		}
	}
	planDocument, overtaken, err := answer.readPlan(ctx, q, selected, labels, title)
	if err != nil {
		return err
	}
	index := answer.addRuns(facts.Steps.Tasks, labels)
	for _, task := range selected.Plan.Tasks {
		if _, present := index[task.ID]; !present && overtaken[task.ID] && task.PullRequest > 0 && task.Repository != "" {
			index[task.ID] = len(answer.Tasks)
			answer.Tasks = append(answer.Tasks, newTimelineTask(task.ID, labels[task.ID], false))
		}
	}
	pulls := make(map[delivery.PullRequestKey]map[int]bool)
	for _, task := range selected.Plan.Tasks {
		if i, ok := index[task.ID]; ok {
			addTimelinePull(pulls, i, task.Repository, task.PullRequest, true)
		}
	}
	visibleRuns := make(map[string][]model.StepRecord, len(facts.Steps.Tasks))
	for _, task := range facts.Steps.Tasks {
		if i, ok := index[task.Task]; ok {
			visibleRuns[task.Task] = task.Steps
			for _, step := range task.Steps {
				if step.Repo != nil && step.PullRequest != nil {
					addTimelinePull(pulls, i, *step.Repo, *step.PullRequest, true)
				}
			}
		}
	}
	for task, hiddenPulls := range facts.PrivatePulls {
		if i, ok := index[task]; ok {
			for _, pull := range hiddenPulls {
				addTimelinePull(pulls, i, pull.Repo, pull.Number, false)
			}
		}
	}
	completion, err := answer.readPulls(ctx, q, viewer, pulls, reviewRepos)
	if err != nil {
		return err
	}
	plannedTasks := retainedTimelinePlanTasks(selected.Plan, facts.Versions)
	for i := range answer.Tasks {
		task := &answer.Tasks[i]
		done, at := timelineCompletion(facts.Passes[task.Key], facts.VisiblePositionalPasses[task.Key], plannedTasks[task.Key],
			facts.AllRuns[task.Key], visibleRuns[task.Key], completion[i], issueDoneAt)
		task.Done, task.DoneAt = new(done), at
	}
	if err := answer.readDocuments(ctx, q, planDocument); err != nil {
		return err
	}
	answer.Tasks = slices.DeleteFunc(answer.Tasks, func(task timelineTask) bool {
		return overtaken[task.Key] && len(task.Runs) == 0 && len(task.Outputs) == 0
	})
	answer.Tasks = timelineTasksWithClaim(answer.Tasks, claim)
	if err := answer.readDescendantTasks(ctx, q, viewer); err != nil {
		return err
	}
	answer.finishTaskRoster()
	return answer.readTaskSignFacts(ctx, q, facts.FailedTargets)
}

func (answer *issueTimeline) readPlan(ctx context.Context, q pgx.Tx, selected workflowstore.MadePlan, labels map[string]string, title string) (string, map[string]bool, error) {
	var selectedID string
	var selectedVersion int
	plan := selected.Plan
	if plan.Document != nil {
		selectedID, selectedVersion = plan.Document.ArtifactID, plan.Document.Version
	}
	doc, err := documentkit.ReadIssuePlanDocument(ctx, q, answer.IssueKey, selectedID)
	if err != nil {
		return "", nil, err
	}
	var overtaken map[string]bool
	var documentID string
	var unmarked map[string]bool
	if doc != nil {
		documentID = doc.ID
		overtaken, err = timelineOvertakenTasks(ctx, q, doc)
		if err != nil {
			return "", nil, err
		}
		current := answer.addDocumentTasks(doc, labels, overtaken)
		missing := make(map[string]bool)
		for _, task := range plan.Tasks {
			if task.BlockID == "" && !current[task.ID] {
				missing[task.ID] = true
			}
		}
		unmarked, err = docs.UnmarkedPlanTaskIDs(ctx, q, doc.ID, selectedVersion, selected.Made, missing)
		if err != nil {
			return "", nil, err
		}
	} else {
		unmarked = make(map[string]bool)
		for _, task := range plan.Tasks {
			if task.BlockID == "" {
				unmarked[task.ID] = true
			}
		}
	}
	blockKeys := make(map[string]string, len(plan.Tasks))
	for _, task := range plan.Tasks {
		blockKeys[cmp.Or(task.BlockID, task.ID)] = task.TaskKey()
	}
	for _, task := range plan.Tasks {
		if doc != nil && !unmarked[task.ID] {
			continue
		}
		label := timelineGeneratedTaskLabel(task, labels[task.ID], title, unmarked[task.ID] && len(unmarked) == 1)
		answer.Tasks = append(answer.Tasks, timelineStoredPlanTask(task, label))
	}
	for i := range answer.Tasks {
		if task := &answer.Tasks[i]; task.documentRef != "" {
			task.planTaskKey = blockKeys[task.Key]
		}
	}
	return documentID, overtaken, nil
}

func timelineOvertakenTasks(ctx context.Context, q pgx.Tx, doc *documentkit.IssuePlanDocument) (map[string]bool, error) {
	addresses := make(map[string]string)
	for _, block := range doc.Blocks {
		if block.Type == "plan_task" {
			addresses[refs.BlockAddress(doc.RefKey, block.ID)] = block.ID
		}
	}
	if len(addresses) == 0 {
		return nil, nil
	}
	caller, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	blocks, err := readTimelineSuppressedBlocks(ctx, q, refs.VisibilityArg(caller), slices.Collect(maps.Keys(addresses)), false)
	overtaken := make(map[string]bool)
	for address := range blocks {
		overtaken[addresses[address]] = true
	}
	return overtaken, err
}

func readTimelineSuppressedBlocks(ctx context.Context, q pgx.Tx, actor any, addresses []string, hideUnreadable bool) (map[string]bool, error) {
	if len(addresses) == 0 {
		return nil, nil
	}
	sight := refs.VisibleKindRow(refs.BlockNodeKind, "n", "$4")
	rows, err := q.Query(ctx, `
		select n.id from graph_nodes n where n.kind = $1 and n.id = any($3)
		and (n.state = $2 and `+sight+` or $5 and not `+sight+`)`,
		refs.BlockNodeKind, graphstore.StateOvertaken, addresses, actor, hideUnreadable)
	if err != nil {
		return nil, fmt.Errorf("read suppressed timeline tasks: %w", err)
	}
	suppressed := make(map[string]bool)
	var address string
	_, err = pgx.ForEachRow(rows, []any{&address}, func() error {
		suppressed[address] = true
		return nil
	})
	return suppressed, err
}

func (answer *issueTimeline) addDocumentTasks(doc *documentkit.IssuePlanDocument, labels map[string]string, overtaken map[string]bool) map[string]bool {
	authored := make(map[string]bool)
	for _, block := range doc.Blocks {
		if block.Type != "plan_task" {
			continue
		}
		authored[block.ID] = true
		label := contracts.FirstNonEmptyLine(planBlockBody(doc.Markdown, block))
		if overtaken[block.ID] {
			labels[block.ID] = cmp.Or(label, labels[block.ID])
			continue
		}
		task := newTimelineTask(block.ID, label, true)
		task.documentRef = doc.RefKey
		for _, attr := range block.Attributes {
			switch attr.Name {
			case "size":
				if minutes, err := strconv.Atoi(attr.Minutes); err == nil && minutes >= 1 && minutes <= contracts.MinutesAttributeMax {
					task.EstimateMinutes = &minutes
				}
			case "needs":
				for _, need := range strings.Fields(attr.Value) {
					if target, ok := text.CanonicalBlockRef(need); ok && (target.IssueKey != answer.IssueKey || target.IssueKey+"/"+target.ID == doc.RefKey) {
						task.Needs = append(task.Needs, need)
					}
				}
			}
		}
		answer.Tasks = append(answer.Tasks, task)
	}
	return authored
}

func newTimelineTask(key, label string, inPlan bool) timelineTask {
	return timelineTask{Key: key, Label: cmp.Or(label, key), InPlan: inPlan,
		Needs: []string{}, Runs: []timelineRun{}, Outputs: []timelineOutput{}}
}

func timelineTasksWithClaim(tasks []timelineTask, plan *workflowstore.ClaimPlan) []timelineTask {
	if plan == nil {
		return tasks
	}
	claims := timelineClaimPlanTasks(*plan)
	byID := make(map[string]int, len(claims))
	for i, task := range claims {
		byID[task.Claim.TaskID] = i
	}
	var earlier []timelineTask
	kept := tasks[:0]
	for _, task := range tasks {
		i, shared := byID[task.Key]
		if !shared || !task.InPlan {
			kept = append(kept, task)
			continue
		}
		claims[i].documentRef = task.documentRef
		claims[i].planTaskKey = task.planTaskKey
		claims[i].EstimateMinutes = task.EstimateMinutes
		claims[i].Needs = append(claims[i].Needs, task.Needs...)
		claims[i].qualifiedNeeds = task.qualifiedNeeds
		if len(task.Runs) != 0 || len(task.Outputs) != 0 {
			task.InPlan = false
			task.EstimateMinutes = nil
			task.Needs = []string{}
			task.qualifiedNeeds = nil
			earlier = append(earlier, task)
		}
	}
	return append(append(claims, kept...), earlier...)
}

func timelineClaimPlanTasks(plan workflowstore.ClaimPlan) []timelineTask {
	tasks := make([]timelineTask, 0, len(plan.Tasks))
	for _, task := range plan.Tasks {
		row := newTimelineTask("claim/"+task.ID, task.ID, true)
		steps := plan.StepsOf(task)
		timing := model.ClaimTaskTimingOf(steps)
		row.Claim = &timelineClaimTask{TaskID: task.ID, State: timing.State, StartedAt: timing.StartedAt, Steps: steps}
		row.TaskStateKnown = new(true)
		row.Done, row.DoneAt = new(timing.State == model.ClaimTaskDone), timing.DoneAt
		if task.Needs != nil {
			for _, need := range *task.Needs {
				row.Needs = append(row.Needs, "claim/"+need)
			}
		}
		tasks = append(tasks, row)
	}
	return tasks
}

func timelineStarts(a, b timelineRun) int {
	switch {
	case a.StartedAt != nil && b.StartedAt != nil:
		return a.StartedAt.Compare(*b.StartedAt)
	case a.StartedAt != nil:
		return -1
	case b.StartedAt != nil:
		return 1
	default:
		return 0
	}
}

func (answer *issueTimeline) addRuns(steps []model.StepTask, labels map[string]string) map[string]int {
	inPlan := make(map[string]int, len(answer.Tasks))
	for i := range answer.Tasks {
		inPlan[answer.Tasks[i].Key] = i
	}
	var historical []timelineTask
	for _, records := range steps {
		i, planned := inPlan[records.Task]
		runs := timelineRunsOf(records.Steps)
		if len(runs) == 0 {
			continue
		}
		slices.SortStableFunc(runs, timelineStarts)
		if planned {
			answer.Tasks[i].Runs = runs
		} else {
			task := newTimelineTask(records.Task, labels[records.Task], false)
			task.Runs = runs
			historical = append(historical, task)
		}
	}
	slices.SortStableFunc(historical, func(a, b timelineTask) int { return timelineStarts(a.Runs[0], b.Runs[0]) })
	index := maps.Clone(inPlan)
	for _, task := range historical {
		index[task.Key] = len(answer.Tasks)
		answer.Tasks = append(answer.Tasks, task)
	}
	return index
}

func timelineRunsOf(steps []model.StepRecord) []timelineRun {
	var runs []timelineRun
	for _, step := range steps {
		if role := workflowstore.StepPhase(step.Kind, step.Role, step.Type); role != "" {
			run := timelineRun{Role: role, Attempt: step.Attempt, StartedAt: step.StartedAt, EndedAt: step.EndedAt,
				SessionID: step.Session, Agent: step.Agent, Retrospective: step.Kind == workflowstore.StepKindRetro, id: step.ID}
			if step.Result != "" {
				run.Result = &step.Result
			}
			runs = append(runs, run)
		}
	}
	return runs
}
