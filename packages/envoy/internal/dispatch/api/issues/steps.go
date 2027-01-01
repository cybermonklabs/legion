package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"cmp"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"strings"
)

type stepWriteInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepWrite
}

type stepRatingInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepRatingWrite
}

type stepExperimentInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepExperimentWrite
}

type stepCommitsInput struct {
	Actor *model.Actor `json:"actor"`
	report.StepCommitsWrite
}

func identityWrite(input report.StepIdentity) workflowstore.StepWrite {
	return workflowstore.StepWrite{
		Task: input.Task, Kind: input.Kind, Role: input.Role, Type: input.Type, Agent: input.Agent,
		Generation: input.Generation, Place: input.Step,
	}
}

func runWrite(input report.StepRun) workflowstore.StepWrite {
	write := identityWrite(input.StepIdentity)
	write.Session, write.Model, write.SetModel, write.Profile = input.Session, input.Model, input.SetModel, input.Profile
	write.Result, write.Report, write.ReturnedTo = input.Result, input.Report, input.ReturnedTo
	write.StartedAt, write.EndedAt = input.StartedAt, input.EndedAt
	if input.Answers != nil {
		answers := make([]workflowstore.StepAnswer, len(*input.Answers))
		for index, answer := range *input.Answers {
			answers[index] = workflowstore.StepAnswer(answer)
		}
		write.Answers = &answers
	}
	if repo := core.Deref(input.Repo); repo != "" || input.PullRequest != nil {
		pulled := workflowstore.StepPullRequest{Repo: repo}
		if input.PullRequest != nil {
			pulled.Number = *input.PullRequest
		}
		write.PullRequest = &pulled
	}
	return write
}

func (s *Server) putIssueStep(w http.ResponseWriter, r *http.Request) {
	var input stepWriteInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putIssueStepFrom(w, r, input, apicode.StepInput, nil)
}

func (s *Server) putIssueStepFrom(w http.ResponseWriter, r *http.Request, input stepWriteInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, assignee, ok := s.stepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	write := runWrite(input.StepRun)
	write.StartOrdinal = input.StartOrdinal
	if assignee {
		write.EndCommit = input.EndCommit
	}
	s.writeIssueStep(w, r, write, actor, r.PathValue("key"), assignee, unmade, unchanged)
}

func (s *Server) putIssueStepRating(w http.ResponseWriter, r *http.Request) {
	var input stepRatingInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putIssueStepRatingFrom(w, r, input, apicode.StepInput, nil)
}

func (s *Server) putIssueStepRatingFrom(w http.ResponseWriter, r *http.Request, input stepRatingInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if input.Rating == nil {
		core.WriteError(w, r, apicode.StepInput, fmt.Sprintf(
			"rating is required: the rating route writes a retro's rating, %d to %d, with its rating_reason", contracts.PlanRatingLeast, contracts.PlanRatingMost))
		return
	}
	write := runWrite(input.StepRun)
	write.Rating = &workflowstore.StepRating{Rating: *input.Rating}
	if input.RatingReason != nil {
		write.Rating.Reason = lineending.ToLF(*input.RatingReason)
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *Server) putIssueStepExperiment(w http.ResponseWriter, r *http.Request) {
	var input stepExperimentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putIssueStepExperimentFrom(w, r, input, apicode.StepInput, nil)
}

func (s *Server) putIssueStepExperimentFrom(w http.ResponseWriter, r *http.Request, input stepExperimentInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if input.Experiment == nil && input.Variant == nil {
		core.WriteError(w, r, apicode.StepInput,
			"experiment and variant are required: the experiment route writes the experiment and the variant of the run's issue")
		return
	}
	write := runWrite(input.StepRun)
	write.Experiment = &workflowstore.StepExperiment{}
	if input.Experiment != nil {
		write.Experiment.Experiment = *input.Experiment
	}
	if input.Variant != nil {
		write.Experiment.Variant = *input.Variant
	}
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged)
}

func (s *Server) putIssueStepCommits(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return
	}
	input := core.V2Body[stepCommitsInput](r)
	actor, assignee, ok := s.stepWriter(w, r, input.Actor)
	if !ok {
		return
	}
	if input.FixCheck != nil {
		apiform.WarnLoneCR(r.Context(), "fix_check", *input.FixCheck)
	}
	write := identityWrite(input.StepIdentity)
	write.StartCommit, write.EndCommit, write.FixCheck = input.StartCommit, input.EndCommit, input.FixCheck
	unchanged := func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(input, commitsHeld(input, stored), apiform.NoSetterRecorded, "")
	}
	s.writeIssueStep(w, r, write, actor, key, assignee, apicode.StepNotFound, unchanged)
}

func (s *Server) writeIssueStep(w http.ResponseWriter, r *http.Request, write workflowstore.StepWrite, actor model.Actor, key string, assignee bool, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool) {
	shown := func(steps []workflowstore.StepRead, record model.StepRecord) model.StepRecord {
		record.Attempt = workflowstore.AttemptSeen(steps, record.ID, core.RunSeen(r.Context()))
		return record
	}
	if unchanged != nil && !assignee {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			steps, err := workflowstore.IssueSteps(r.Context(), s.Deps.Store.Pool, key)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == id.String() })
			if index >= 0 && unchanged(steps[index]) {
				routing.WriteJSON(w, http.StatusOK, shown(steps, steps[index].Record()))
				return
			}
		}
	}

	tx, project, ok := s.beginRecordWrite(w, r, key)
	if !ok {
		return
	}
	defer tx.Rollback(r.Context())
	write.ID, write.Issue, write.Project = r.PathValue("id"), key, &project
	put := workflowstore.PutStep
	if assignee {
		if err := refuseAllButTheAssignee(r.Context(), tx, key, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		put = workflowstore.PutOwnAcceptance
	}
	written, set, err := put(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrStepUnmade):
		core.WriteError(w, r, unmade, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepInput):
		core.WriteError(w, r, apicode.StepInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrStepOtherIssue):
		core.WriteError(w, r, apicode.StepOtherIssue, otherIssueText(r.Context(), err))
		return
	case errors.Is(err, workflowstore.ErrStepOtherWriter):
		core.WriteError(w, r, apicode.StepWriter, err.Error()+"; otherwise "+core.IssueDaemonText("a step record", key))
		return
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	}
	steps, err := workflowstore.IssueSteps(r.Context(), tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == written.ID })
	if index < 0 {
		s.WriteHandlerError(w, r, fmt.Errorf("the read of %s does not list step %s, which this write holds", key, written.ID))
		return
	}
	record := steps[index].Record()
	s.commitRecordWrite(w, r, tx, set, func(changed []string) model.Event {
		return model.StepRecorded.New(model.Event{}, actor, model.StepRecordedEventPayload{StepRecord: record, Changed: changed})
	}, shown(steps, record))
}

func (s *Server) commitRecordWrite(w http.ResponseWriter, r *http.Request, tx pgx.Tx, set []string, eventOf func(changed []string) model.Event, record any, appended ...model.Event) {
	changed := workflowstore.RecordFields(set)
	if len(changed) > 0 {
		event, err := s.AppendEvent(r.Context(), tx, eventOf(changed))
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		appended = append(appended, event)
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), appended...)
	routing.WriteJSON(w, http.StatusOK, record)
}

const stepAssigneeText = "A credential that acts for a person, a sign-in, a personal agent token or a broker token " +
	"that holds person, writes only a run of role acceptance and kind step, and only as the issue's assignee, on " +
	"any issue, Legion's included: the run records that person as its maker, with the session the credential " +
	"acted through, and the person writes only a run it made. Its id is a random (version 4) uuid, or its " +
	"acceptance id: the version 5 uuid, in the namespace defc261e-1c99-5eb3-8b55-0df00d117e45, of the name " +
	"<issue>/<repo>/<pull_request>/<end_commit> of the record's own values, so the write that makes it names its " +
	"repo, pull_request and end_commit; any other id is 400 STEP_INPUT. It states only its task, step, kind, " +
	"role, generation, started_at, ended_at, result, repo, pull_request, start_commit and end_commit. The " +
	"issue's claim confers nothing. The merge bot's gate can count such a run only on a non-Legion pull " +
	"request. A pull request is Legion if it uses its issue's Legion branch or a record from a proven " +
	"Legion daemon session for the issue names it. Another person, an issue with no assignee, a run " +
	"another writer made, a run of another role or kind, any other field and any other route of the " +
	"run are 403 STEP_WRITER, even where the body changes nothing the run holds. "

func (s *Server) stepWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (actor model.Actor, assignee, ok bool) {
	if s.CallerHoldsScope(r, model.ScopePerson) {
		person, ok := s.ActingPerson(w, r)
		if ok {
			person, ok = s.ActSessionFromBody(w, r, person, supplied)
		}
		return person, true, ok
	}
	actor, ok = s.RequireActor(w, r, supplied)
	return actor, false, ok
}

const assigneeQuery = `select assignee from issues where key = $1`

func refuseAllButTheAssignee(ctx context.Context, tx pgx.Tx, key string, actor model.Actor) error {
	var assignee *string
	if err := tx.QueryRow(ctx, assigneeQuery, key).Scan(&assignee); err != nil {
		return fmt.Errorf("read the assignee of %s: %w", key, err)
	}
	if assignee == nil || model.CanonicalLogin(*assignee) != actor.ID {
		held := "no assignee"
		if assignee != nil {
			held = "the assignee " + *assignee
		}
		return core.Errorf(apicode.StepWriter,
			"a person records an acceptance only of an issue it is the assignee of, and %s has %s; %s is not that person; otherwise %s",
			key, held, actor.ID, core.IssueDaemonText("a step record", key))
	}
	return nil
}

// lockRecordedIssue takes the lock that the writes of key's plan, steps and attestations share, so
// they do not wait for each other, and answers the issue's project.
func lockRecordedIssue(ctx context.Context, tx pgx.Tx, key string) (project string, err error) {
	if err := core.RefuseMissingIssue(ctx, tx, key); err != nil {
		return "", err
	}
	if err := store.LockOwnersShared(ctx, tx, store.IssueOwner(key)); err != nil {
		return "", err
	}
	return issues.ProjectOf(ctx, tx, key)
}

// beginRecordWrite opens the transaction of a write of key's steps or attestations once the write
// has its turn, and answers the issue's project. It answers a refusal itself.
func (s *Server) beginRecordWrite(w http.ResponseWriter, r *http.Request, key string) (pgx.Tx, string, bool) {
	var project string
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		project, err = lockRecordedIssue(ctx, tx, key)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return nil, "", false
	}
	return tx, project, true
}

func (s *Server) listIssueSteps(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	read, err := s.ReadIssueSteps(r.Context(), key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, _, admitted := core.AdmittedCallerOf(r)
	if admitted && core.RouteScopeRefusal(caller.Credential, routing.Scopes{model.ScopePerson}) == nil {
		if err := s.nameConversationSessions(w, r, &read); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) nameConversationSessions(w http.ResponseWriter, r *http.Request, read *model.IssueSteps) error {
	ctx := r.Context()
	sessions, err := s.stepSessions(r, read.Tasks)
	if err != nil || len(sessions) == 0 {
		return err
	}
	historical, recorded, err := s.recordedConversations(ctx, sessions)
	if err != nil {
		return err
	}
	if len(recorded) == 0 {
		slices.Sort(historical)
		read.ConversationSessions = historical
		return nil
	}

	after, roster := ctx, s.RouteRosterOrUnknown(ctx)
	if roster.Waited {
		if after, err = s.CallerAfterWait(ctx); err != nil {
			return err
		}
	}
	var listed []string
	if roster.Answered {
		for _, session := range roster.Sessions {
			if _, matches := recorded[session.SessionID]; matches {
				listed = append(listed, session.SessionID)
			}
		}
	}
	after, visible, err := s.AgentRosterVisibility(after, w, listed, nil)
	if err != nil {
		return err
	}
	var readable []string
	if after == ctx {
		readable, err = s.sessionsWithReadableContent(ctx, slices.Collect(maps.Keys(visible.Seen)))
	} else {
		historical, readable, err = s.conversationsAfterWait(r.WithContext(after), read, visible.Seen)
	}
	if err != nil {
		return err
	}
	live, waited := s.sessionsWithLiveReplay(after, readable)
	if waited {
		after, seen, err := s.SeesAgentsAfterWait(after, w, live...)
		if err == nil {
			historical, live, err = s.conversationsAfterWait(r.WithContext(after), read, seen)
		}
		if err != nil {
			return err
		}
	}
	historical = append(historical, live...)
	slices.Sort(historical)
	read.ConversationSessions = slices.Compact(historical)
	return nil
}

func (s *Server) conversationsAfterWait(r *http.Request, read *model.IssueSteps, seen map[string]bool) (historical, readable []string, err error) {
	ctx := r.Context()
	if err := (&apiaccess.Server{Server: s.Server}).SeenRowRefusal(r, routing.ProjectPathIssue); err != nil {
		return nil, nil, err
	}
	if *read, err = s.ReadIssueSteps(ctx, r.PathValue("key")); err != nil {
		return nil, nil, err
	}
	sessions, err := s.stepSessions(r, read.Tasks)
	if err != nil || len(sessions) == 0 {
		return nil, nil, err
	}
	if historical, _, err = s.recordedConversations(ctx, sessions); err != nil {
		return nil, nil, err
	}
	named := slices.DeleteFunc(sessions, func(session string) bool { return !seen[session] })
	readable, err = s.sessionsWithReadableContent(ctx, named)
	return historical, readable, err
}

func (s *Server) stepSessions(r *http.Request, tasks []model.StepTask) ([]string, error) {
	viewer, err := s.RequestViewer(r.Context())
	if err != nil || viewer.Restricted {
		return nil, err
	}
	var sessions []string
	for _, task := range tasks {
		for _, run := range task.Steps {
			if run.Session != "" {
				sessions = append(sessions, run.Session)
			}
		}
	}
	handoffs, err := s.readHandoffSummaries(r.Context(), r.PathValue("key"))
	if err != nil {
		return nil, err
	}
	for _, handoff := range handoffs {
		if handoff.StepSession != nil {
			sessions = append(sessions, *handoff.StepSession)
		}
	}
	slices.Sort(sessions)
	return slices.Compact(sessions), nil
}

// recordedConversations parts sessions into those with a conversation that the caller of ctx may read, and the others.
func (s *Server) recordedConversations(ctx context.Context, sessions []string) (historical []string, recorded map[string]struct{}, err error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, nil, err
	}
	roots := seenStepConversationRoots
	if access.SeesEveryRow(viewer) {
		roots = everyStepConversationRoots
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, roots, sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, nil, fmt.Errorf("read recorded conversations: %w", err)
	}
	recorded = make(map[string]struct{})
	var id string
	var hasRoot bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &hasRoot}, func() error {
		if text.IsSessionID(id) && id != "." && id != ".." {
			if hasRoot {
				historical = append(historical, id)
			} else {
				recorded[id] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return nil, nil, fmt.Errorf("collect recorded conversations: %w", err)
	}
	return historical, recorded, nil
}

func (s *Server) sessionsWithLiveReplay(ctx context.Context, ids []string) (live []string, waited bool) {
	source := s.Deps.AgentStream
	if source == nil || len(ids) == 0 {
		return nil, false
	}
	ctx, cancel := s.Clock().WithTimeout(ctx, 2*time.Second)
	defer cancel()
	answers := make([]bool, len(ids))
	var probes sync.WaitGroup
	for i, id := range ids {
		if _, invalid := core.AgentStreamSessionID(id); invalid != "" {
			continue
		}
		waited = true
		probes.Go(func() {
			_, err := source.Replay(ctx, id)
			answers[i] = err == nil
		})
	}
	probes.Wait()
	for i, id := range ids {
		if answers[i] {
			live = append(live, id)
		}
	}
	return live, waited
}

// sessionsWithReadableContent keeps the sessions whose live view the viewer may open, by the rule
// readsSessionContent applies, so Steps links no session whose page would show nothing.
func (s *Server) sessionsWithReadableContent(ctx context.Context, ids []string) ([]string, error) {
	viewer, err := s.RequestViewer(ctx)
	if err != nil || len(ids) == 0 || access.SeesEveryRow(viewer) {
		return ids, err
	}
	rows, err := s.Deps.Store.Pool.Query(ctx,
		`select listed.id from unnest($1::text[]) as listed (id) where `+access.SessionContentClause("listed.id", "$2"),
		ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which recorded sessions the reader may open: %w", err)
	}
	readable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("collect the recorded sessions the reader may open: %w", err)
	}
	return readable, nil
}

// The roots that Steps counts are the roots that the conversation page lists
// (agentConversationRoots in api/conversations): the same two sources, the roots targeted at the
// session and the roots that one of its deliveries names, each passed by
// core.AgentConversationRootClause for the same kind of viewer. So a session with a root is named
// with no further check, and the page shows the reader that root.
var (
	everyStepConversationRoots = stepConversationRoots(true)
	seenStepConversationRoots  = stepConversationRoots(false)
)

func stepConversationRoots(seesEveryRow bool) string {
	readable := core.AgentConversationRootClause(seesEveryRow, "m", "session.id", "$2")
	return `
	select session.id, exists (
		select from messages m
		where m.in_reply_to is null and m.target = 'session:' || session.id
		  and ` + readable + `
	) or exists (
		select from message_deliveries d join messages m on m.id = d.message_id
		where d.session_id = session.id and m.in_reply_to is null
		  and ` + readable + `
	)
	from (select distinct id from unnest($1::text[]) session(id)) session`
}

// ReadIssueSteps reads an issue's historical and native steps from one snapshot.
func (s *Server) ReadIssueSteps(ctx context.Context, key string) (model.IssueSteps, error) {
	var read model.IssueSteps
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
		read, err = issueStepsInSnapshot(ctx, tx, key)
		return err
	})
	return read, err
}

// ProjectKeptRun is a kept answer that is a run of a step, with the attempt that the request's viewer counts now.
func ProjectKeptRun(ctx context.Context, q store.Queryer, stored []byte) ([]byte, error) {
	var run model.StepRecord
	var members map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal(stored, &run), json.Unmarshal(stored, &members)); err != nil {
		return nil, fmt.Errorf("decode a kept run: %w", err)
	}
	steps, err := workflowstore.IssueSteps(ctx, q, run.Issue)
	if err != nil {
		return nil, err
	}
	attempt := workflowstore.AttemptSeen(steps, run.ID, core.RunSeen(ctx))
	if attempt == run.Attempt {
		return stored, nil
	}
	members["attempt"] = strconv.AppendInt(nil, int64(attempt), 10)
	return contracts.EncodeInStoredOrder(stored, members)
}

func issueStepsInSnapshot(ctx context.Context, q store.Queryer, key string) (model.IssueSteps, error) {
	steps, err := workflowstore.IssueStepsByWriter(ctx, q, key, core.RunSeen(ctx))
	if err != nil {
		return model.IssueSteps{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{key})
	if err != nil {
		return model.IssueSteps{}, err
	}
	versions := plans[key].Versions
	if err := RedactVisiblePlanVersions(ctx, q, versions); err != nil {
		return model.IssueSteps{}, err
	}
	native, err := workflowstore.IssueNativeSteps(ctx, q, key, versions, core.ReferenceSeen(ctx))
	if err != nil {
		return model.IssueSteps{}, err
	}
	read := IssueStepTasks(key, versions, steps)
	if len(native) != 0 {
		recorded := make(map[string]bool, len(steps))
		for _, step := range steps {
			recorded[step.ID] = true
		}
		native = slices.DeleteFunc(native, func(step model.StepRecord) bool { return recorded[step.ID] })
		read.Tasks = appendNativeStepTasks(read.Tasks, native)
	}
	return read, nil
}

func appendNativeStepTasks(tasks []model.StepTask, native []model.StepRecord) []model.StepTask {
	indexes := make(map[string]int, len(tasks))
	for index, task := range tasks {
		indexes[task.Task] = index
	}
	for _, step := range native {
		index, known := indexes[step.Task]
		if !known {
			index = len(tasks)
			indexes[step.Task] = index
			tasks = append(tasks, model.StepTask{Task: step.Task, Document: step.PlanDocument})
		}
		tasks[index].Steps = append(tasks[index].Steps, step)
	}
	return tasks
}

type firstStepRecords struct {
	records []model.StepRecord
	runs    int
}

func issuesFirstStepRecords(ctx context.Context, q store.Queryer, keys []string, limit int, visibleProjects []string) (map[string]firstStepRecords, error) {
	plans, err := workflowstore.IssuesPlans(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	planned := make(map[string][]string, len(plans))
	for key, held := range plans {
		if len(held.Versions) == 0 {
			continue
		}
		tasks := held.Versions[len(held.Versions)-1].Plan.Tasks
		planned[key] = make([]string, len(tasks))
		for index, task := range tasks {
			planned[key][index] = task.ID
		}
	}
	nativeReader := workflowstore.NewListedNativeStepRead(plans, visibleProjects)
	nativeCounts, err := nativeReader.Counts(ctx, q, keys)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]map[string]int, len(nativeCounts))
	for key, taskCounts := range nativeCounts {
		counts[key] = taskCounts.ByTask
	}
	runs, err := workflowstore.IssuesFirstStepReads(ctx, q, keys, planned, limit, counts, visibleProjects)
	if err != nil {
		return nil, err
	}
	tasksByIssue := make(map[string][]model.StepTask, len(keys))
	budgets := make(map[string]map[string]int, len(nativeCounts))
	for _, key := range keys {
		tasks := IssueStepTasks(key, plans[key].Versions, runs[key].Steps).Tasks
		tasksByIssue[key] = tasks
		if budget := listedNativeStepBudget(tasks, nativeCounts[key], limit); len(budget) != 0 {
			budgets[key] = budget
		}
	}
	native, err := nativeReader.Steps(ctx, q, budgets)
	if err != nil {
		return nil, err
	}
	read := make(map[string]firstStepRecords, len(keys))
	for _, key := range keys {
		tasks := tasksByIssue[key]
		if len(native[key]) != 0 {
			tasks = appendNativeStepTasks(tasks, native[key])
		}
		total := runs[key].Runs + nativeCounts[key].Total
		records := make([]model.StepRecord, 0, min(total, limit))
		for _, task := range tasks {
			records = append(records, task.Steps[:min(limit-len(records), len(task.Steps))]...)
			if len(records) == limit {
				break
			}
		}
		read[key] = firstStepRecords{records: records, runs: total}
	}
	return read, nil
}

// History comes first within a task. Tasks that have only native records and
// are absent from the latest plan follow every task already in the history.
func listedNativeStepBudget(tasks []model.StepTask, native workflowstore.ListedNativeStepCounts, limit int) map[string]int {
	if native.Total == 0 {
		return nil
	}
	last := make(map[string]int, len(tasks))
	for index, task := range tasks {
		last[task.Task] = index
	}
	budget := map[string]int{}
	remaining := limit
	take := func(task string) {
		if slots := min(remaining, native.ByTask[task]); slots > 0 {
			budget[task] = slots
			remaining -= slots
		}
	}
	for index, task := range tasks {
		remaining -= len(task.Steps)
		if remaining <= 0 {
			return budget
		}
		if last[task.Task] == index {
			take(task.Task)
		}
	}
	for _, task := range native.Order {
		if remaining == 0 {
			break
		}
		if _, known := last[task]; !known {
			take(task)
		}
	}
	return budget
}

func StepRecordsOf(tasks []model.StepTask) []model.StepRecord {
	runs := 0
	for _, task := range tasks {
		runs += len(task.Steps)
	}
	records := make([]model.StepRecord, 0, runs)
	for _, task := range tasks {
		records = append(records, task.Steps...)
	}
	return records
}

func IssueStepTasks(issue string, plans []workflowstore.MadePlan, steps []workflowstore.StepRead) model.IssueSteps {
	read := model.IssueSteps{Issue: issue, Tasks: []model.StepTask{}}
	tasks := map[string]int{}
	var plan *workflowstore.Plan
	if len(plans) > 0 {
		plan = &plans[len(plans)-1].Plan
	}
	if plan != nil {
		type stepOf struct {
			task string
			step int
			role string
		}
		newest := map[stepOf]string{}
		for _, step := range steps {
			if step.Generation == plan.Generation && step.Kind == workflowstore.StepKindStep {
				newest[stepOf{step.Task, step.Place, step.Role}] = step.Result
			}
		}
		document := stepPlanDocument(plan.Document)
		for _, task := range plan.Tasks {
			tasks[task.ID] = len(read.Tasks)
			planned := model.StepTask{Task: task.ID, Document: document, Planned: make([]model.PlannedStep, 0, len(task.Steps)), Steps: []model.StepRecord{}}
			for _, word := range task.Steps {
				for _, name := range workflowstore.JoinedSteps(word) {
					place := len(planned.Planned) + 1
					role, _, _ := strings.Cut(name, ":")
					state := contracts.PlannedStepNotStarted
					if result, ran := newest[stepOf{task.ID, place, role}]; ran {
						state = cmp.Or(result, contracts.PlannedStepRunning)
					}
					planned.Planned = append(planned.Planned, model.PlannedStep{Step: place, Name: name, State: state})
				}
			}
			if task.Needs != nil {
				needs := append([]string{}, (*task.Needs)...)
				planned.Needs = &needs
			}
			read.Tasks = append(read.Tasks, planned)
		}
	}
	for _, step := range steps {
		index, known := tasks[step.Task]
		if !known {
			index = len(read.Tasks)
			tasks[step.Task] = index
			read.Tasks = append(read.Tasks, model.StepTask{Task: step.Task})
		}
		record := step.Record()
		record.PlanDocument = stepPlanDocument(planInForce(plans, step))
		read.Tasks[index].Steps = append(read.Tasks[index].Steps, record)
	}
	return read
}

func planInForce(plans []workflowstore.MadePlan, step workflowstore.StepRead) *workflowstore.PlanDocument {
	for index := len(plans) - 1; index >= 0; index-- {
		plan := &plans[index]
		if plan.Plan.Generation == step.Generation && (step.StartedAt == nil || !plan.Made.After(*step.StartedAt)) {
			document := plan.Plan.Document
			if document == nil || document.Version == 0 {
				return nil
			}
			return document
		}
	}
	return nil
}

func stepPlanDocument(document *workflowstore.PlanDocument) *model.StepPlanDocument {
	if document == nil {
		return nil
	}
	return &model.StepPlanDocument{ArtifactID: document.ArtifactID, Version: document.Version}
}
