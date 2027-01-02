package legion

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type workflowAskRead struct {
	workflowstore.WorkflowAsk
	QuestionTree displaymodel.DisplayTree            `json:"question_tree,omitempty"`
	Options      []displaymodel.AskOptionRead        `json:"options" nullable:"false"`
	Answer       *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution   *displaymodel.AskResolutionWithTree `json:"resolution"`
}

func (a *workflowAskRead) shape(ask workflowstore.WorkflowAsk, reader *texttrees.Reader) {
	a.WorkflowAsk = ask
	a.Options = texttrees.AskOptions(ask.Options)
	texttrees.RegisterAskTexts(reader, texttrees.AskContent{Question: ask.Question, Options: ask.Options}, func(text texttrees.AskText) *displaymodel.DisplayTree {
		return texttrees.AskWordingTreeField(&a.QuestionTree, a.Options, text)
	})
	a.Answer = texttrees.NewAskAnswer(ask.Answer, reader)
	a.Resolution = documentkit.NewAskResolutionWithTree(ask.Resolution, reader)
}

type workflowIssueAskRead struct {
	workflowAskRead
	Wait *workflowIssueWaitRead `json:"wait"`
}

type workflowIssueWaitRead struct {
	legionkit.WorkflowIssueWait `dispatch:"private"`
	Answer                      *displaymodel.AskAnswerWithTree `json:"answer"`
}

type workflowPeopleRead struct {
	workflowstore.WorkflowPeople
	Approvals []workflowApprovalRead `json:"approvals" nullable:"false"`
	Asks      []workflowAskRead      `json:"asks" nullable:"false"`
	Waits     []workflowWaitRead     `json:"waits" nullable:"false"`
}

type workflowApprovalRead struct {
	workflowstore.WorkflowApproval
	Review *documentkit.ArtifactReviewRead `json:"review"`
}

type workflowWaitRead struct {
	workflowstore.WorkflowWait
	Answer     *displaymodel.AskAnswerWithTree     `json:"answer"`
	Resolution *displaymodel.AskResolutionWithTree `json:"resolution"`
}

func newWorkflowPeopleRead(people workflowstore.WorkflowPeople, reader *texttrees.Reader) workflowPeopleRead {
	read := workflowPeopleRead{
		WorkflowPeople: people,
		Approvals:      make([]workflowApprovalRead, len(people.Approvals)),
		Asks:           make([]workflowAskRead, len(people.Asks)),
		Waits:          make([]workflowWaitRead, len(people.Waits)),
	}
	for index, approval := range people.Approvals {
		line := &read.Approvals[index]
		line.WorkflowApproval = approval
		if review := approval.Review; review != nil {
			line.Review = &documentkit.ArtifactReviewRead{ArtifactReview: *review}
			line.Review.Shape(reader)
		}
	}
	for index, ask := range people.Asks {
		read.Asks[index].shape(ask, reader)
	}
	for index, wait := range people.Waits {
		read.Waits[index] = workflowWaitRead{
			WorkflowWait: wait,
			Answer:       texttrees.NewAskAnswer(wait.Answer, reader),
			Resolution:   documentkit.NewAskResolutionWithTree(wait.Resolution, reader),
		}
	}
	return read
}

type workflowWaitAcknowledgement struct {
	AnswerEvent   int64               `json:"answer_event_id,omitempty" minimum:"1"`
	DeadlineEvent int64               `json:"deadline_event_id,omitempty" minimum:"1"`
	Disposition   string              `json:"disposition,omitempty" enum:"received,superseded"`
	TaskWait      *report.TaskWaitEnd `json:"task_wait,omitempty"`
}

var errWorkflowWaitAuthority = core.Errorf(apicode.RoleHolderForbidden, "writing this wait requires the issue's current architect with a proven session and a daemon-proven assignment")

type workflowWaitWriter struct {
	ctx    context.Context
	tx     pgx.Tx
	issue  string
	id     string
	status string
	actor  model.Actor
}

func (s *Server) writeWorkflowWait(r *http.Request, write func(workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error)) (workflowstore.WorkflowWait, error) {
	issue := r.PathValue("key")
	if err := s.RefuseUnseenIssueV2(r.Context(), issue); err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || id == uuid.Nil {
		return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "wait id must be a nonzero UUID")
	}
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if session := core.WorkflowPeopleSession(writer.Caller); session == "" || session != writer.Actor.ID {
		return workflowstore.WorkflowWait{}, errWorkflowWaitAuthority
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	defer tx.Rollback(ctx)
	status, err := s.LockIssue(ctx, tx, issue)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	role, err := legionkit.ReadIssueActorRole(ctx, tx, issue, writer.Actor)
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if !role.DaemonProven || role.Role != core.SpecWriterArchitectRole {
		return workflowstore.WorkflowWait{}, errWorkflowWaitAuthority
	}
	answer, event, err := write(workflowWaitWriter{ctx: ctx, tx: tx, issue: issue, id: id.String(), status: status, actor: writer.Actor})
	if err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return workflowstore.WorkflowWait{}, err
	}
	if event != nil {
		s.Publish(ctx, *event)
	}
	return answer, nil
}

func (s *Server) answerWorkflowWait(w http.ResponseWriter, r *http.Request, answer workflowstore.WorkflowWait, err error) {
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, answer)
}

func (s *Server) putWorkflowWait(w http.ResponseWriter, r *http.Request) {
	request := core.V2Body[workflowWaitRequest](r)
	if request.TaskWait != nil {
		s.putTaskWait(w, r, request)
		return
	}
	answer, err := s.declareWait(r, request)
	s.answerWorkflowWait(w, r, answer, err)
}

func (s *Server) declareWait(r *http.Request, request workflowWaitRequest) (workflowstore.WorkflowWait, error) {
	input := workflowstore.WorkflowWaitDeclaration{AskID: request.AskID, AskRevision: request.AskRevision}
	ask, err := uuid.Parse(input.AskID)
	if err != nil || ask == uuid.Nil || input.AskRevision <= 0 {
		return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "the wait needs a nonzero ask UUID and a positive ask revision from this issue's workflow")
	}
	input.AskID = ask.String()
	if request.Deadline != nil {
		if request.Deadline.IsZero() {
			return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "the deadline must name a time")
		}
		request.Deadline = new(request.Deadline.UTC().Truncate(time.Microsecond))
	}
	return s.writeWorkflowWait(r, func(writer workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error) {
		return s.declareWorkflowWait(writer, input, request.Deadline)
	})
}

func (s *Server) declareWorkflowWait(writer workflowWaitWriter, input workflowstore.WorkflowWaitDeclaration, deadline *time.Time) (workflowstore.WorkflowWait, *model.Event, error) {
	ctx, tx := writer.ctx, writer.tx
	held, err := workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if err == nil {
		sameTime := held.Deadline == nil && deadline == nil || held.Deadline != nil && deadline != nil && held.Deadline.Equal(*deadline)
		if held.AskID == input.AskID && held.AskRevision == input.AskRevision && sameTime {
			return held, nil, nil
		}
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "the wait id already declares another ask revision or deadline")
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if writer.status == "done" {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueClosed, "a closed issue takes no new wait")
	}
	if err := requireUnstoppedWaitSession(ctx, tx, writer.issue, core.SessionOf(writer.actor)); err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	ask, err := readWorkflowAsk(ctx, tx, writer.issue, input.AskID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = askroutes.NoAsk(input.AskID)
	}
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if ask.Revision != input.AskRevision {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.AskEdited, "the ask is at another revision")
	}
	if ask.State == "resolved" {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.AskNotOpen, "the ask was closed before the declaration")
	}
	event, err := s.AppendEvent(ctx, tx, model.WorkflowWaitDeclared.New(core.IssueOwner(writer.issue).Event(writer.actor), writer.actor,
		model.WorkflowWaitDeclaredEventPayload{WaitID: writer.id, AskID: input.AskID, AskRevision: input.AskRevision, Deadline: deadline}))
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	created, err := workflowstore.InsertWorkflowWait(ctx, tx, writer.issue, writer.id, input, event.ID)
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if !created {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "another wait already declares this ask revision")
	}
	held, err = workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if held.Answered == nil && (ask.State != "open" || ask.WaitingOn != "human") {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.AskNotOpen, "this ask is neither with a person nor answered by a person at the declared revision")
	}
	return held, &event, nil
}

func requireUnstoppedWaitSession(ctx context.Context, tx pgx.Tx, issue, session string) error {
	type sessionLaunch struct {
		run    string
		launch int64
		team   string
	}
	rows, err := tx.Query(ctx, `
		select l.run_id::text, l.launch, coalesce(nullif(a.task->>'team_issue', ''), l.issue_key)
		from workflow_run_launches l
		left join workflow_task_attempts a on a.issue_key = l.issue_key and a.id = l.run_id
		where l.issue_key = $1 and l.session = $2`, issue, session)
	if err != nil {
		return err
	}
	launches, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sessionLaunch, error) {
		var launch sessionLaunch
		return launch, row.Scan(&launch.run, &launch.launch, &launch.team)
	})
	if err != nil {
		return err
	}
	if len(launches) == 0 {
		launches = []sessionLaunch{{run: uuid.Nil.String(), team: issue}}
	}
	for _, launch := range launches {
		if err := legionkit.RequireUnstoppedTaskLaunch(ctx, tx, core.RunReportTarget{Issue: issue, Run: launch.run}, launch.launch, launch.team); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) putWorkflowWaitAcknowledgement(w http.ResponseWriter, r *http.Request) {
	answer, err := s.endWait(r, core.V2Body[workflowWaitAcknowledgement](r))
	s.answerWorkflowWait(w, r, answer, err)
}

func (s *Server) endWait(r *http.Request, input workflowWaitAcknowledgement) (workflowstore.WorkflowWait, error) {
	if input.TaskWait != nil {
		if input.AnswerEvent != 0 || input.DeadlineEvent != 0 || input.Disposition != "" {
			return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "settle a task wait or acknowledge an ask answer")
		}
		if !input.TaskWait.EndReason.Known() {
			return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "end_reason %q is not deadline, matched, interrupted or agent_ended; leave it out when you do not know how the wait ended", input.TaskWait.EndReason)
		}
		id, writer, err := s.taskWaitWriter(r)
		if err != nil {
			return workflowstore.WorkflowWait{}, err
		}
		return s.writeTaskWorkflowWait(r, id, writer, *input.TaskWait, nil)
	}
	if (input.AnswerEvent > 0) == (input.DeadlineEvent > 0) || (input.Disposition != "received" && input.Disposition != "superseded") {
		return workflowstore.WorkflowWait{}, core.Errorf(apicode.InvalidAsk, "name either the answer event or the deadline declaration and a received or superseded disposition")
	}
	return s.writeWorkflowWait(r, func(writer workflowWaitWriter) (workflowstore.WorkflowWait, *model.Event, error) {
		return s.acknowledgeWorkflowWait(writer, input)
	})
}

func (s *Server) acknowledgeWorkflowWait(writer workflowWaitWriter, input workflowWaitAcknowledgement) (workflowstore.WorkflowWait, *model.Event, error) {
	ctx, tx := writer.ctx, writer.tx
	held, err := workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	if errors.Is(err, pgx.ErrNoRows) {
		err = core.Errorf(apicode.WorkflowWaitMissing, "the issue has no wait with that id")
	}
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	payload := model.WorkflowWaitAcknowledgedEventPayload{WaitID: writer.id, Disposition: input.Disposition}
	if input.DeadlineEvent > 0 {
		if held.Declared == nil || held.Declared.ID != input.DeadlineEvent || held.Deadline == nil || held.Answered != nil || s.Clock().Now().Before(*held.Deadline) {
			return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "the declaration does not match a due deadline for this wait")
		}
		payload.DeadlineEventID = input.DeadlineEvent
	} else {
		if held.Answered == nil || held.Answered.ID != input.AnswerEvent {
			return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "the answer event does not match the event owed by this wait")
		}
		payload.AnswerEventID = input.AnswerEvent
	}
	if held.AcknowledgedEventID != nil {
		if held.Disposition == input.Disposition {
			return held, nil, nil
		}
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "the wait answer already has another disposition")
	}
	if !held.Current && input.Disposition != "superseded" {
		return workflowstore.WorkflowWait{}, nil, core.Errorf(apicode.IssueChanged, "the declaration is no longer current")
	}
	event, err := s.AppendEvent(ctx, tx, model.WorkflowWaitAcknowledged.New(core.IssueOwner(writer.issue).Event(writer.actor), writer.actor, payload))
	if err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	if err := workflowstore.AcknowledgeWorkflowWait(ctx, tx, writer.issue, writer.id, event.ID); err != nil {
		return workflowstore.WorkflowWait{}, nil, err
	}
	held, err = workflowstore.ReadWorkflowWait(ctx, tx, writer.issue, writer.id)
	return held, &event, err
}
