package issues

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueTimeline struct {
	IssueKey string           `json:"issue_key"`
	AsOf     time.Time        `json:"as_of"`
	DueDate  *string          `json:"due_date" format:"date"`
	Tasks    []timelineTask   `json:"tasks" nullable:"false"`
	Outputs  []timelineOutput `json:"outputs" nullable:"false"`
}

type timelineTask struct {
	Key             string           `json:"key"`
	Label           string           `json:"label"`
	EstimateMinutes *int             `json:"estimate_minutes"`
	Needs           []string         `json:"needs" nullable:"false"`
	InPlan          bool             `json:"in_plan"`
	DoneAt          *time.Time       `json:"done_at"`
	Runs            []timelineRun    `json:"runs" nullable:"false"`
	Outputs         []timelineOutput `json:"outputs" nullable:"false"`
}

type timelineRun struct {
	Role      string     `json:"role" enum:"plan,implement,test,review,accept,merge"`
	Attempt   int        `json:"attempt"`
	StartedAt *time.Time `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Result    *string    `json:"result" enum:"passed,failed,stopped"`
	SessionID string     `json:"session_id"`
	Agent     string     `json:"agent"`
}

func (s *Server) getIssueTimeline(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	answer := issueTimeline{IssueKey: key, Tasks: []timelineTask{}, Outputs: []timelineOutput{}}
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, viewer, err := core.SnapshotViewerOf(r.Context(), tx)
		if err != nil {
			return err
		}
		var project string
		if err := tx.QueryRow(ctx, `select project_key, to_char(due_date, 'YYYY-MM-DD'), transaction_timestamp() from issues where key = $1`, key).
			Scan(&project, &answer.DueDate, &answer.AsOf); err != nil {
			return err
		}
		if !core.ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		return answer.readFacts(ctx, tx, viewer)
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	core.WriteJSON(w, http.StatusOK, answer)
}

func (answer *issueTimeline) readFacts(ctx context.Context, q store.Queryer, viewer model.Viewer) error {
	key := answer.IssueKey
	steps, plans, native, err := issueStepFacts(ctx, q, key)
	if err != nil {
		return err
	}
	labels := make(map[string]string)
	for _, made := range plans {
		for _, task := range made.Plan.Tasks {
			if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
				labels[task.ID] = label
			}
		}
	}
	var selected workflowstore.Plan
	if len(plans) > 0 {
		selected = plans[len(plans)-1].Plan
	}
	if err := answer.readPlan(ctx, q, selected, labels); err != nil {
		return err
	}
	index := answer.addRuns(steps.Tasks, native, selected.Generation, labels)
	pulls := make(map[delivery.PullRequestKey]map[int]bool)
	for _, task := range selected.Tasks {
		if i, ok := index[task.ID]; ok {
			addTimelinePull(pulls, i, task.Repository, task.PullRequest)
		}
	}
	for _, task := range steps.Tasks {
		if i, ok := index[task.Task]; ok {
			for _, step := range task.Steps {
				if step.Repo != nil && step.PullRequest != nil {
					addTimelinePull(pulls, i, *step.Repo, *step.PullRequest)
				}
			}
		}
	}
	if err := answer.readPulls(ctx, q, viewer, pulls); err != nil {
		return err
	}
	return answer.readDocuments(ctx, q)
}

func (answer *issueTimeline) readPlan(ctx context.Context, q store.Queryer, selected workflowstore.Plan, labels map[string]string) error {
	var id, ref string
	err := q.QueryRow(ctx, `select artifacts.id::text, artifacts.ref_key`+documentkit.LiveIssueArtifactsWhere+
		` and kind = 'doc' and name = 'plan.md' order by created_at, artifacts.id limit 1`, answer.IssueKey).Scan(&id, &ref)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && access.HidesID(ctx, id) {
		keys := make(map[string]string, len(selected.Tasks))
		for _, task := range selected.Tasks {
			keys[task.TaskKey()] = task.ID
		}
		for _, task := range selected.Tasks {
			entry := newTimelineTask(task.ID, labels[task.ID], true)
			if task.Needs != nil {
				entry.Needs = append(entry.Needs, *task.Needs...)
			}
			for _, need := range task.QualifiedNeeds {
				if key := keys[need.TaskKey]; need.Issue == answer.IssueKey && key != "" && !slices.Contains(entry.Needs, key) {
					entry.Needs = append(entry.Needs, key)
				}
			}
			answer.Tasks = append(answer.Tasks, entry)
		}
		return nil
	}
	if err != nil {
		return err
	}
	_, stored, _, err := versions.Newest(ctx, q, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	markdown, blocks, err := docs.VersionBlocks(id, stored)
	if err != nil {
		return err
	}
	for _, block := range blocks {
		if block.Type != "plan_task" {
			continue
		}
		task := newTimelineTask(block.ID, contracts.FirstNonEmptyLine(planBlockBody(markdown, block)), true)
		for _, attr := range block.Attributes {
			switch attr.Name {
			case "size":
				if minutes, err := strconv.Atoi(attr.Value); err == nil {
					task.EstimateMinutes = &minutes
				}
			case "needs":
				for _, need := range strings.Fields(attr.Value) {
					if target, ok := text.CanonicalBlockRef(need); ok && target.IssueKey+"/"+target.ID == ref {
						task.Needs = append(task.Needs, target.Block)
					}
				}
			}
		}
		answer.Tasks = append(answer.Tasks, task)
	}
	return nil
}

func newTimelineTask(key, label string, inPlan bool) timelineTask {
	return timelineTask{Key: key, Label: cmp.Or(label, key), InPlan: inPlan,
		Needs: []string{}, Runs: []timelineRun{}, Outputs: []timelineOutput{}}
}

func timelineRole(step model.StepRecord) string {
	switch {
	case step.Kind == workflowstore.StepKindMerge || step.Role == "merger":
		return "merge"
	case step.Role == workflowstore.RoleAcceptance:
		return "accept"
	default:
		return report.HandoffPhase(step.Role)
	}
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

func (answer *issueTimeline) addRuns(steps []model.StepTask, native []model.StepRecord, generation int64, labels map[string]string) map[string]int {
	inPlan := make(map[string]int, len(answer.Tasks))
	for i := range answer.Tasks {
		inPlan[answer.Tasks[i].Key] = i
	}
	for i := range answer.Tasks {
		task := &answer.Tasks[i]
		task.Needs = slices.DeleteFunc(task.Needs, func(key string) bool { _, ok := inPlan[key]; return !ok })
	}
	var historical []timelineTask
	for _, records := range steps {
		i, planned := inPlan[records.Task]
		var runs []timelineRun
		for _, step := range records.Steps {
			if role := timelineRole(step); role != "" {
				run := timelineRun{Role: role, Attempt: step.Attempt, StartedAt: step.StartedAt, EndedAt: step.EndedAt, SessionID: step.Session, Agent: step.Agent}
				if step.Result != "" {
					run.Result = &step.Result
				}
				runs = append(runs, run)
			}
		}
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
	for _, run := range native {
		if i, ok := index[run.Task]; ok && run.Result == workflowstore.ResultPassed && run.EndedAt != nil {
			task := &answer.Tasks[i]
			if (!task.InPlan || run.Generation == generation) && (task.DoneAt == nil || run.EndedAt.After(*task.DoneAt)) {
				task.DoneAt = run.EndedAt
			}
		}
	}
	return index
}
