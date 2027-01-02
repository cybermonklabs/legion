package issues

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	ops "github.com/sjawhar/envoy/dispatchops/issues"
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

// RunOperations binds the read of an issue's runs to a handler that runs on the server that server answers.
func RunOperations(server func() *core.Server) []routing.Binding {
	return []routing.Binding{routing.Bind(ops.Runs, func(ctx context.Context, in *ops.RunsInput) (*ops.RunsAnswer, error) {
		return (&Server{Server: server()}).issueRuns(ctx, in)
	}, routing.Hooks{})}
}

func (s *Server) issueRuns(ctx context.Context, in *ops.RunsInput) (*ops.RunsAnswer, error) {
	conversations := slices.Contains(in.Include, runConversationsMember)
	if err := apiform.RefuseFormAtCut(ctx, conversations, "include="+runConversationsMember,
		strings.TrimSuffix(asof.ReasonLiveness, ".")); err != nil {
		return nil, err
	}
	var shape core.ReadShape
	shape.List("include", in.Include)
	core.NoteReadShape(ctx, shape)
	caller, _, admitted := core.AdmittedCallerIn(ctx)
	forPerson := admitted && core.RouteScopeRefusal(caller.Credential, core.RouteScopeSet{model.ScopePerson}) == nil
	read, err := s.readIssueRuns(ctx, in.Key, conversations && forPerson)
	if err != nil {
		return nil, core.IssueNotFoundOf(err, in.Key)
	}
	if !conversations {
		return &ops.RunsAnswer{Body: read.answer}, nil
	}
	request, _ := routing.RequestOf(ctx)
	after, open, err := s.openStepConversations(read.viewing, request.Writer(), read.conversations)
	if err == nil && after != read.viewing {
		if err := (&apiaccess.Server{Server: s.Server}).SeenRow(after, routing.ProjectPathIssue, core.StepPath{"key": in.Key}); err != nil {
			return nil, err
		}
		read, err = s.readIssueRuns(after, in.Key, false)
	}
	if err != nil {
		return nil, core.IssueNotFoundOf(err, in.Key)
	}
	open = append([]string{}, open...)
	read.answer.ConversationSessions = &open
	return &ops.RunsAnswer{Body: read.answer}, nil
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
	if err := RedactVisiblePlanVersions(ctx, tx, versions); err != nil {
		return IssueRuns{}, err
	}
	native, err := workflowstore.IssueNativeRuns(ctx, tx, key, project, at, versions, core.ReferenceSeen(ctx))
	if err != nil {
		return IssueRuns{}, err
	}
	read := IssueRuns{Issue: key, Tasks: []IssueRunTask{}}
	steps, carried := workflowstore.WithNativeEnds(steps, nativeRecordsOf(native))
	tasks := IssueStepTasks(key, versions, steps).Tasks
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
		return read, nil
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
