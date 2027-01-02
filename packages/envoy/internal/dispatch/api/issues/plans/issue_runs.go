package plans

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const runConversationsMember = "conversation_sessions"

type issueRunsV2Query struct {
	core.AsOfQuery `dispatch:"private"`
	Include        []string `query:"include,comma" enum:"conversation_sessions"`
}

// IssueRunTask is one task of the newest plan of an issue, as model.StepTask gives it, without its runs.
type IssueRunTask struct {
	Task     string                  `json:"task"`
	Document *model.StepPlanDocument `json:"document"`
	Needs    *[]string               `json:"needs"`
	Planned  []model.PlannedStep     `json:"planned" nullable:"false"`
}

// IssueRuns is every run of the steps of an issue with the tasks of its newest plan and, for a full member, its
// attestations and the sessions that hold its roles.
type IssueRuns struct {
	Issue                string                               `json:"issue"`
	Tasks                []IssueRunTask                       `json:"tasks" nullable:"false"`
	ClaimTasks           []model.StepTask                     `json:"claim_tasks,omitempty" nullable:"false"`
	Runs                 []model.StepRecord                   `json:"runs" nullable:"false"`
	Attestations         []model.AttestationRecord            `json:"attestations,omitzero" nullable:"false"`
	Holders              []legionkit.IssueRoleHolderSetRecord `json:"holders,omitzero" nullable:"false"`
	HoldersRevision      *int64                               `json:"holders_revision,omitempty"`
	ConversationSessions *[]string                            `json:"conversation_sessions,omitempty"`
	Next                 *string                              `json:"next" description:"Always null: an answer holds every run of the issue, and no run is left out."`
}

const (
	roleHolderAtTheCut = "issue_role_session_holders and issue_role_holder_revisions keep only the present holders, " +
		"so no record gives the sessions that held the issue's roles at the cut."
	nativeRunAtTheCut = "No record gives the time at which a launch of a native run was confirmed, retired or given its execution model, " +
		"or at which its task was decided, and a report that an import stored can have no time of its own."
	requiredByStepRecord = "The writes of a step answer this same schema, and the web app and packages/envoy-client read a run from a type " +
		"that requires this member, and ask for no past time."
)

func issueRunsAbsentFields() []asof.AbsentField {
	fields := []asof.AbsentField{
		{Pointer: "/holders", Reason: roleHolderAtTheCut},
		{Pointer: "/holders_revision", Reason: roleHolderAtTheCut},
		{Pointer: "/claim_tasks", Reason: "Claim plan tasks are shown only in the current read."},
	}
	for _, member := range workflowstore.UndatedNativeMembers() {
		fields = append(fields, asof.AbsentField{Pointer: "/runs/*/" + member, Reason: nativeRunAtTheCut, StillRequired: requiredByStepRecord})
	}
	return fields
}

type madeRun struct {
	record  model.StepRecord
	made    time.Time
	undated []string
}

type issueRunsSnapshot struct {
	answer        IssueRuns
	viewing       context.Context
	conversations stepConversations
}

func (s *Server) getIssueRuns(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueRunsV2Query](r)
	conversations := slices.Contains(query.Include, runConversationsMember)
	if core.RefuseAtCut(w, r, apiform.RefuseFormAtCut(r.Context(), conversations, "include="+runConversationsMember,
		strings.TrimSuffix(asof.ReasonLiveness, "."))) {
		return
	}
	var shape core.ReadShape
	shape.List("include", query.Include)
	core.NoteReadShape(r.Context(), shape)
	caller, _, admitted := core.AdmittedCallerOf(r)
	forPerson := admitted && core.RouteScopeRefusal(caller.Credential, core.RouteScopeSet{model.ScopePerson}) == nil
	key := r.PathValue("key")
	read, err := s.readIssueRuns(r.Context(), key, conversations && forPerson)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return
	}
	if conversations {
		after, open, err := s.openStepConversations(read.viewing, w, read.conversations)
		if err == nil && after != read.viewing {
			if !(&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathIssue) {
				return
			}
			read, err = s.readIssueRuns(after, key, false)
		}
		if err != nil {
			s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
			return
		}
		open = append([]string{}, open...)
		read.answer.ConversationSessions = &open
	}
	core.WriteJSON(w, http.StatusOK, read.answer)
}

func (s *Server) readIssueRuns(ctx context.Context, key string, conversations bool) (issueRunsSnapshot, error) {
	var read issueRunsSnapshot
	var at *time.Time
	if cut, past := asof.CutFrom(ctx); past {
		ctx, at = asof.WithCut(ctx, cut.WithWorkflowRecords()), new(cut.Time())
	}
	err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {
		ctx, _, err := core.SnapshotViewerOf(ctx, tx)
		if err != nil {
			return err
		}
		project, _, err := core.IssueProject(ctx, tx, key)
		if err != nil {
			return err
		}
		if project == "" || !core.ProjectSeen(ctx)(project) {
			return pgx.ErrNoRows
		}
		if at != nil {
			if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
				return err
			}
		}
		read.viewing = ctx
		if read.answer, err = issueRunsInSnapshot(ctx, tx, key, project, at); err != nil {
			return err
		}
		if read.answer.Holders, err = issuekit.SeenRoleHolders(ctx, s.Server, tx, read.answer.Holders); err != nil {
			return err
		}
		viewer, _ := core.ViewerFrom(ctx)
		if !conversations || viewer.Restricted {
			return nil
		}
		handoffs, err := handoffSummariesIn(ctx, tx, key)
		if err != nil {
			return err
		}
		read.conversations, err = s.recordedStepConversations(ctx, tx, stepSessions(read.answer.Runs, handoffs))
		return err
	})
	return read, err
}

func issueRunsInSnapshot(ctx context.Context, tx pgx.Tx, key, project string, at *time.Time) (IssueRuns, error) {
	steps, err := workflowstore.IssueStepsByWriter(ctx, tx, key, core.RunSeen(ctx), nil)
	if err != nil {
		return IssueRuns{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, tx, []string{key})
	if err != nil {
		return IssueRuns{}, err
	}
	versions := plans[key].Versions
	if err := issuekit.RedactVisiblePlanVersions(ctx, tx, versions); err != nil {
		return IssueRuns{}, err
	}
	native, err := workflowstore.IssueNativeRuns(ctx, tx, key, project, at, versions, core.ReferenceSeen(ctx))
	if err != nil {
		return IssueRuns{}, err
	}
	read := IssueRuns{Issue: key, Tasks: []IssueRunTask{}}
	steps, carried := workflowstore.WithNativeEnds(steps, nativeRecordsOf(native))
	tasks := issuekit.IssueStepTasks(key, versions, steps).Tasks
	for _, task := range tasks {
		if task.Planned != nil {
			read.Tasks = append(read.Tasks, IssueRunTask{Task: task.Task, Document: task.Document, Needs: task.Needs, Planned: task.Planned})
		}
	}
	undated := map[string][]string{}
	for _, run := range native {
		if carried[run.ID] {
			undated[run.ID] = run.Undated
		}
	}
	read.Runs = orderedIssueRuns(ctx, steps, StepRecordsOf(tasks), undated, native)
	viewer, _ := core.ViewerFrom(ctx)
	if !viewer.Restricted {
		attestations, err := workflowstore.IssueAttestations(ctx, tx, key)
		if err != nil {
			return IssueRuns{}, err
		}
		read.Attestations = make([]model.AttestationRecord, len(attestations))
		for index, attestation := range attestations {
			read.Attestations[index] = shownAttestation(ctx, attestation)
		}
	}
	if at != nil {
		asof.LeaveOut(ctx, "/holders", "/holders_revision")
		if len(versions) == 0 {
			asof.LeaveOut(ctx, "/claim_tasks")
		}
		return read, nil
	}
	if len(versions) == 0 {
		read.ClaimTasks, err = readClaimPlanStepTasks(ctx, tx, key)
		if err != nil {
			return IssueRuns{}, err
		}
	}
	if viewer.Restricted {
		return read, nil
	}
	holders, revision, _, err := legionkit.ReadIssueRoleHolderSetRevised(ctx, tx, key)
	if err != nil {
		return IssueRuns{}, err
	}
	read.Holders, read.HoldersRevision = holders.Holders, &revision
	return read, nil
}

func nativeRecordsOf(native []workflowstore.NativeRun) []model.StepRecord {
	records := make([]model.StepRecord, len(native))
	for index, run := range native {
		records[index] = run.StepRecord
	}
	return records
}

func orderedIssueRuns(ctx context.Context, steps []workflowstore.StepRead, positional []model.StepRecord, undated map[string][]string, native []workflowstore.NativeRun) []model.StepRecord {
	made := make(map[string]time.Time, len(steps))
	for _, step := range steps {
		made[step.ID] = step.MadeAt
	}
	runs := make([]madeRun, 0, len(positional)+len(native))
	for _, record := range positional {
		runs = append(runs, madeRun{record: record, made: made[record.ID], undated: undated[record.ID]})
	}
	for _, run := range native {
		if _, recorded := made[run.ID]; !recorded && !run.OfItsStep {
			runs = append(runs, madeRun{record: run.StepRecord, made: *run.StartedAt, undated: run.Undated})
		}
	}
	slices.SortFunc(runs, func(left, right madeRun) int {
		return cmp.Or(left.made.Compare(right.made), strings.Compare(left.record.ID, right.record.ID))
	})
	records := make([]model.StepRecord, len(runs))
	place := asof.ElementsOf("/runs")
	for index, run := range runs {
		records[index] = run.record
		for _, member := range run.undated {
			asof.LeaveOut(ctx, place(index)+"/"+member)
		}
	}
	return records
}
