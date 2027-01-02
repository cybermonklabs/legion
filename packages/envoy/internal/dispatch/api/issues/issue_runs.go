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
	run     ops.IssueRun
	made    time.Time
	undated []string
}

type issueRunsSnapshot struct {
	answer        ops.IssueRuns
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
		if viewer, _ := core.ViewerFrom(ctx); viewer.Restricted {
			return nil
		}
		return s.readFullMemberParts(ctx, tx, &read, at, conversations)
	})
	return read, err
}

func (s *Server) readFullMemberParts(ctx context.Context, tx pgx.Tx, read *issueRunsSnapshot, at *time.Time, conversations bool) error {
	key := read.answer.Issue
	attestations, err := workflowstore.IssueAttestations(ctx, tx, key)
	if err != nil {
		return err
	}
	read.answer.Attestations = make([]model.AttestationRecord, len(attestations))
	for index, attestation := range attestations {
		read.answer.Attestations[index] = shownAttestation(ctx, attestation)
	}
	if at == nil {
		holders, revision, _, err := legionkit.ReadIssueRoleHolderSetRevised(ctx, tx, key)
		if err != nil {
			return err
		}
		if read.answer.Holders, err = issuekit.SeenRoleHolders(ctx, s.Server, tx, holders.Holders); err != nil {
			return err
		}
		read.answer.HoldersRevision = &revision
	}
	if !conversations {
		return nil
	}
	handoffs, err := handoffSummariesIn(ctx, tx, key)
	if err != nil {
		return err
	}
	records := make([]model.StepRecord, len(read.answer.Runs))
	for index, run := range read.answer.Runs {
		records[index] = run.StepRecord
	}
	read.conversations, err = s.recordedStepConversations(ctx, tx, stepSessions(records, handoffs))
	return err
}

func issueRunsInSnapshot(ctx context.Context, tx pgx.Tx, key, project string, at *time.Time) (ops.IssueRuns, error) {
	steps, err := workflowstore.IssueStepsByWriter(ctx, tx, key, core.RunSeen(ctx), nil)
	if err != nil {
		return ops.IssueRuns{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, tx, []string{key})
	if err != nil {
		return ops.IssueRuns{}, err
	}
	versions := plans[key].Versions
	if err := RedactVisiblePlanVersions(ctx, tx, versions); err != nil {
		return ops.IssueRuns{}, err
	}
	native, err := workflowstore.IssueNativeRuns(ctx, tx, key, project, at, versions, core.ReferenceSeen(ctx))
	if err != nil {
		return ops.IssueRuns{}, err
	}
	read := ops.IssueRuns{Issue: key, Tasks: []ops.IssueRunTask{}}
	steps, carried := workflowstore.WithNativeEnds(steps, nativeRecordsOf(native))
	tasks := IssueStepTasks(key, versions, steps).Tasks
	for _, task := range tasks {
		if task.Planned != nil {
			read.Tasks = append(read.Tasks, ops.IssueRunTask{Task: task.Task, Document: task.Document, Needs: task.Needs, Planned: task.Planned})
		}
	}
	ends := map[string]workflowstore.NativeRun{}
	for _, run := range native {
		if carried[run.ID] {
			ends[run.ID] = run
		}
	}
	read.Runs = orderedIssueRuns(ctx, steps, StepRecordsOf(tasks), ends, native)
	if at != nil {
		asof.LeaveOut(ctx, "/holders", "/holders_revision")
	}
	return read, nil
}

func nativeRecordsOf(native []workflowstore.NativeRun) []model.StepRecord {
	records := make([]model.StepRecord, len(native))
	for index, run := range native {
		records[index] = run.StepRecord
	}
	return records
}

func orderedIssueRuns(ctx context.Context, steps []workflowstore.StepRead, positional []model.StepRecord, ends map[string]workflowstore.NativeRun, native []workflowstore.NativeRun) []ops.IssueRun {
	made := make(map[string]time.Time, len(steps))
	for _, step := range steps {
		made[step.ID] = step.MadeAt
	}
	runs := make([]madeRun, 0, len(positional)+len(native))
	for _, record := range positional {
		end := ends[record.ID]
		runs = append(runs, madeRun{run: ops.IssueRun{StepRecord: record, Summary: end.Summary}, made: made[record.ID], undated: end.Undated})
	}
	for _, run := range native {
		if _, recorded := made[run.ID]; !recorded && !run.OfItsStep {
			runs = append(runs, madeRun{run: ops.IssueRun{StepRecord: run.StepRecord, Summary: run.Summary}, made: *run.StartedAt, undated: run.Undated})
		}
	}
	slices.SortFunc(runs, func(left, right madeRun) int {
		return cmp.Or(left.made.Compare(right.made), strings.Compare(left.run.ID, right.run.ID))
	})
	ordered := make([]ops.IssueRun, len(runs))
	place := asof.ElementsOf("/runs")
	for index, made := range runs {
		ordered[index] = made.run
		for _, member := range made.undated {
			asof.LeaveOut(ctx, place(index)+"/"+member)
		}
	}
	return ordered
}
