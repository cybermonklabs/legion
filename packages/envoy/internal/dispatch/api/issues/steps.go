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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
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
	s.putIssueStepFrom(w, r, input, apicode.StepInput, nil, false)
}

// putIssueStepFrom writes input as the step route does (writeIssueStep), or with check judges it
// alone, and says whether the route takes it.
func (s *Server) putIssueStepFrom(w http.ResponseWriter, r *http.Request, input stepWriteInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool, check bool) bool {
	actor, assignee, ok := s.provenStepWriter(w, r, input.Actor)
	if !ok {
		return false
	}
	write := runWrite(input.StepRun)
	write.StartOrdinal = input.StartOrdinal
	if assignee {
		write.EndCommit = input.EndCommit
	}
	return s.writeIssueStep(w, r, write, actor, r.PathValue("key"), assignee, unmade, unchanged, check)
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
	s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged, false)
}

func (s *Server) putIssueStepExperiment(w http.ResponseWriter, r *http.Request) {
	var input stepExperimentInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putIssueStepExperimentFrom(w, r, input, apicode.StepInput, nil, false)
}

// putIssueStepExperimentFrom writes input as the experiment route does (writeIssueStep), or with
// check judges it alone, and says whether the route takes it.
func (s *Server) putIssueStepExperimentFrom(w http.ResponseWriter, r *http.Request, input stepExperimentInput, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool, check bool) bool {
	actor, ok := s.provenRecordWriter(w, r, input.Actor, stepRecordProof)
	if !ok {
		return false
	}
	key := r.PathValue("key")
	if input.Experiment == nil && input.Variant == nil {
		core.WriteError(w, r, apicode.StepInput,
			"experiment and variant are required: the experiment route writes the experiment and the variant of the run's issue")
		return false
	}
	write := runWrite(input.StepRun)
	write.Experiment = &workflowstore.StepExperiment{}
	if input.Experiment != nil {
		write.Experiment.Experiment = *input.Experiment
	}
	if input.Variant != nil {
		write.Experiment.Variant = *input.Variant
	}
	return s.writeIssueStep(w, r, write, actor, key, false, unmade, unchanged, check)
}

func (s *Server) putIssueStepCommits(w http.ResponseWriter, r *http.Request) {
	s.putIssueStepCommitsAs(w, r, false)
}

// putIssueStepCommitsAs writes the commit-set route's body (writeIssueStep), or with check judges
// it alone, and says whether the route takes it.
func (s *Server) putIssueStepCommitsAs(w http.ResponseWriter, r *http.Request, check bool) bool {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return false
	}
	input := core.V2Body[stepCommitsInput](r)
	actor, assignee, ok := s.provenStepWriter(w, r, input.Actor)
	if !ok {
		return false
	}
	if input.FixCheck != nil && !check {
		apiform.WarnLoneCR(r.Context(), "fix_check", *input.FixCheck)
	}
	write := identityWrite(input.StepIdentity)
	write.StartCommit, write.EndCommit, write.FixCheck = input.StartCommit, input.EndCommit, input.FixCheck
	unchanged := func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(input, commitsHeld(input, stored), apiform.NoSetterRecorded, "")
	}
	return s.writeIssueStep(w, r, write, actor, key, assignee, apicode.StepNotFound, unchanged, check)
}

// writeIssueStep makes write as actor, as the step routes write a run, and answers the record, or
// answers the refusal it meets. With check it answers only a refusal: it makes the write in a
// transaction it rolls back, and answers nothing where the route takes the write. That is how the
// AuthorizeStoredSuccess hooks ask a repeat under an Idempotency-Key what the route asks the write.
// It says whether the route takes the write.
func (s *Server) writeIssueStep(w http.ResponseWriter, r *http.Request, write workflowstore.StepWrite, actor model.Actor, key string, assignee bool, unmade apicode.Code, unchanged func(workflowstore.StepRead) bool, check bool) bool {
	shown := func(steps []workflowstore.StepRead, record model.StepRecord) model.StepRecord {
		record.Attempt = workflowstore.AttemptSeen(steps, record.ID, core.RunSeen(r.Context()))
		return record
	}
	if unchanged != nil && !assignee {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			steps, err := workflowstore.IssueSteps(r.Context(), s.Deps.Store.Pool, key)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return false
			}
			index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == id.String() })
			if index >= 0 && unchanged(steps[index]) {
				if !check {
					routing.WriteJSON(w, http.StatusOK, shown(steps, steps[index].Record()))
				}
				return true
			}
		}
	}

	tx, project, ok := s.beginRecordWrite(w, r, key)
	if !ok {
		return false
	}
	defer tx.Rollback(r.Context())
	written, set, ok := s.putIssueRun(w, r, tx, write, actor, key, project, assignee, unmade)
	if !ok || check {
		return ok
	}
	steps, err := workflowstore.IssueSteps(r.Context(), tx, key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	index := slices.IndexFunc(steps, func(step workflowstore.StepRead) bool { return step.ID == written.ID })
	if index < 0 {
		s.WriteHandlerError(w, r, fmt.Errorf("the read of %s does not list step %s, which this write holds", key, written.ID))
		return false
	}
	record := steps[index].Record()
	s.commitRecordWrite(w, r, tx, set, func(changed []string) model.Event {
		return model.StepRecorded.New(model.Event{}, actor, model.StepRecordedEventPayload{StepRecord: record, Changed: changed})
	}, shown(steps, record))
	return true
}

// putIssueRun makes write in tx as actor, as the step routes write a run: a person's write as the
// issue's assignee and only its own acceptance (refuseAllButTheAssignee, PutOwnAcceptance), every
// other writer's with PutStep. It answers the refusal it meets, and ok is false after one.
func (s *Server) putIssueRun(w http.ResponseWriter, r *http.Request, tx pgx.Tx, write workflowstore.StepWrite, actor model.Actor, key, project string, assignee bool, unmade apicode.Code) (workflowstore.Step, []string, bool) {
	write.ID, write.Issue, write.Project = r.PathValue("id"), key, &project
	put := workflowstore.PutStep
	if assignee {
		if err := refuseAllButTheAssignee(r.Context(), tx, key, actor); err != nil {
			s.WriteHandlerError(w, r, err)
			return workflowstore.Step{}, nil, false
		}
		put = workflowstore.PutOwnAcceptance
	}
	written, set, err := put(r.Context(), tx, write, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrStepUnmade):
		core.WriteError(w, r, unmade, err.Error())
	case errors.Is(err, workflowstore.ErrStepInput):
		core.WriteError(w, r, apicode.StepInput, err.Error())
	case errors.Is(err, workflowstore.ErrStepOtherIssue):
		core.WriteError(w, r, apicode.StepOtherIssue, otherIssueText(r.Context(), err))
	case errors.Is(err, workflowstore.ErrStepOtherWriter):
		reason := err.Error()
		if assignee {
			reason += fmt.Sprintf(". The daemon session for %s is %s.", key, core.LegionDaemonSessionOf(key))
		}
		core.WriteError(w, r, apicode.StepWriter, reason)
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		return written, set, true
	}
	return workflowstore.Step{}, nil, false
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

// The records requireDaemonRecordProof names, so a hook and its handler refuse a writer in one text.
const (
	stepRecordProof        = "this step record"
	attestationRecordProof = "an attestation record"
	planRecordProof        = "a plan record"
)

func requireDaemonStepProof(w http.ResponseWriter, r *http.Request, actor model.Actor) bool {
	return requireDaemonRecordProof(w, r, actor, stepRecordProof)
}

func requireDaemonRecordProof(w http.ResponseWriter, r *http.Request, actor model.Actor, record string) bool {
	if actor.Proven {
		return true
	}
	core.WriteError(w, r, apicode.StepWriter, fmt.Sprintf("the credential must prove the daemon session %s to write %s", actor.ID, record))
	return false
}

// provenRecordWriter is the writer of a daemon record: a credential that proves the daemon session
// it names, and no other (requireDaemonRecordProof).
func (s *Server) provenRecordWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor, record string) (model.Actor, bool) {
	actor, ok := s.RequireActor(w, r, supplied)
	return actor, ok && requireDaemonRecordProof(w, r, actor, record)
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

// provenStepWriter is the writer of the step and commit-set routes: a credential that holds person
// writes as that person, an assignee's acceptance alone (stepWriter), and every other writer must
// prove the daemon session it names (requireDaemonStepProof).
func (s *Server) provenStepWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (actor model.Actor, assignee, ok bool) {
	actor, assignee, ok = s.stepWriter(w, r, supplied)
	if ok && !assignee {
		ok = requireDaemonStepProof(w, r, actor)
	}
	return actor, assignee, ok
}

// The AuthorizeStoredSuccess hooks of the v2 step, commit-set, experiment, attestation and
// pull-request attestation rows. A key's answers are kept per person (requestKeyLogin), so two
// credentials of one person reach the stored answer of one key: a daemon's broker token and its
// owner's personal token, or the broker tokens of two of that person's daemons. The keyed layer
// replays that answer before the handler runs. Each hook asks the credential that repeats the
// request what its handler asks a writer, so a stored 200 reaches only a credential the write would
// be taken from now. The step, commit-set and experiment hooks run the route's own handler in check
// mode (writeIssueStep): the writer's proof, the assignee check of a person, the store's checks of
// the run's maker and its fields, in a transaction they roll back.
func (s *Server) authorizeStoredStep(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	return keptIf(stored, s.putIssueStepV2As(w, r, true))
}

func (s *Server) authorizeStoredStepCommits(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	return keptIf(stored, s.putIssueStepCommitsAs(w, r, true))
}

func (s *Server) authorizeStoredStepExperiment(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	return keptIf(stored, s.putIssueStepExperimentV2As(w, r, true))
}

func (s *Server) authorizeStoredAttestation(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	_, ok := s.provenRecordWriter(w, r, core.V2Body[attestationInput](r).Actor, attestationRecordProof)
	return keptIf(stored, ok)
}

// keptIf is the answer of an AuthorizeStoredSuccess hook that changes no kept answer: the kept
// answer to a caller the hook admits, and nothing after the refusal it wrote.
func keptIf(stored []byte, ok bool) ([]byte, bool) {
	if !ok {
		return nil, false
	}
	return stored, true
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
			"a person records an acceptance only of an issue it is the assignee of, and %s has %s; %s is not that person",
			key, held, actor.ID)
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
		after, sessions, err := s.stepConversationSessions(r.Context(), w, key, read.Tasks)
		if err == nil && after != r.Context() {
			if !(&apiaccess.Server{Server: s.Server}).RequireSeenRow(w, r.WithContext(after), routing.ProjectPathIssue) {
				return
			}
			read, err = s.ReadIssueSteps(after, key)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		read.ConversationSessions = sessions
	}
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) stepConversationSessions(ctx context.Context, w http.ResponseWriter, key string, tasks []model.StepTask) (after context.Context, open []string, err error) {
	if named, err := s.namesConversations(ctx); err != nil || !named {
		return ctx, nil, err
	}
	handoffs, err := s.readHandoffSummaries(ctx, key)
	if err != nil {
		return ctx, nil, err
	}
	recorded, err := s.recordedStepConversations(ctx, s.Deps.Store.Pool, stepSessions(StepRecordsOf(tasks), handoffs))
	if err != nil {
		return ctx, nil, err
	}
	return s.openStepConversations(ctx, w, recorded)
}

type stepConversations struct {
	sessions []string
	rooted   []string
	rootless map[string]struct{}
}

func stepSessions(runs []model.StepRecord, handoffs []model.HandoffSummary) []string {
	var sessions []string
	for _, run := range runs {
		if run.Session != "" {
			sessions = append(sessions, run.Session)
		}
	}
	for _, handoff := range handoffs {
		if handoff.StepSession != nil {
			sessions = append(sessions, *handoff.StepSession)
		}
	}
	return sessions
}

func (s *Server) namesConversations(ctx context.Context) (bool, error) {
	viewer, err := s.RequestViewer(ctx)
	return err == nil && !viewer.Restricted, err
}

func (s *Server) recordedStepConversations(ctx context.Context, q store.Queryer, sessions []string) (stepConversations, error) {
	recorded := stepConversations{sessions: sessions, rootless: make(map[string]struct{})}
	if len(sessions) == 0 {
		return recorded, nil
	}
	viewer, err := s.RequestViewer(ctx)
	if err != nil {
		return stepConversations{}, err
	}
	rows, err := q.Query(ctx, stepConversationRootsFor[sightkit.ConversationReaderOf(viewer)], sessions, access.VisibilityArgument(viewer))
	if err != nil {
		return stepConversations{}, fmt.Errorf("read recorded conversations: %w", err)
	}
	var id string
	var hasRoot bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &hasRoot}, func() error {
		if text.IsSessionID(id) && id != "." && id != ".." {
			if hasRoot {
				recorded.rooted = append(recorded.rooted, id)
			} else {
				recorded.rootless[id] = struct{}{}
			}
		}
		return nil
	}); err != nil {
		return stepConversations{}, fmt.Errorf("collect recorded conversations: %w", err)
	}
	return recorded, nil
}

func (s *Server) openStepConversations(ctx context.Context, w http.ResponseWriter, recorded stepConversations) (after context.Context, open []string, err error) {
	if len(recorded.rootless) == 0 {
		slices.Sort(recorded.rooted)
		return ctx, recorded.rooted, nil
	}

	roster := s.RouteRosterOrUnknown(ctx, nil)
	var listed []string
	if roster.Answered {
		for _, session := range roster.Sessions {
			if _, matches := recorded.rootless[session.SessionID]; matches {
				listed = append(listed, session.SessionID)
			}
		}
	}
	after, visible, err := s.AgentRosterVisibility(ctx, w, listed, nil)
	if err != nil {
		return after, nil, err
	}
	if after != ctx {
		if named, err := s.namesConversations(after); err != nil || !named {
			return after, nil, err
		}
		if recorded, err = s.recordedStepConversations(after, s.Deps.Store.Pool, recorded.sessions); err != nil {
			return after, nil, err
		}
	}
	readable, err := s.sessionsWithReadableContent(after, slices.Collect(maps.Keys(visible.Seen)))
	if err != nil {
		return after, nil, err
	}
	live, waited := s.sessionsWithLiveReplay(after, readable)
	if waited {
		if after, err = s.CallerAfterWait(after); err != nil {
			return after, nil, err
		}
		if named, err := s.namesConversations(after); err != nil || !named {
			return after, nil, err
		}
	}
	open = append(recorded.rooted, live...)
	slices.Sort(open)
	return after, slices.Compact(open), nil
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
// sightkit.AgentConversationRootClause for the same kind of viewer. So a session with a root is named
// with no further check, and the page shows the reader that root.
var stepConversationRootsFor = [...]string{
	sightkit.EveryRowReader: stepConversationRoots(sightkit.EveryRowReader),
	sightkit.OpenReader:     stepConversationRoots(sightkit.OpenReader),
	sightkit.LimitedReader:  stepConversationRoots(sightkit.LimitedReader),
}

func stepConversationRoots(reader sightkit.ConversationReader) string {
	readable := sightkit.AgentConversationRootClause(reader, "m", "session.id", "$2")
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
	facts, err := issueStepFacts(ctx, q, key, false)
	return facts.steps, err
}

type issueStepsFacts struct {
	steps                   model.IssueSteps
	versions                []workflowstore.MadePlan
	selectedPlan            *workflowstore.MadePlan
	passes                  map[string]workflowstore.RecordedStepPass
	visiblePositionalPasses map[string]*time.Time
	allRuns                 map[string][]model.StepRecord
	privatePulls            map[string][]workflowstore.StepPullRequest
}

func issueStepFacts(ctx context.Context, q store.Queryer, key string, includeDoneAt bool) (issueStepsFacts, error) {
	var facts issueStepsFacts
	var observePositional func(workflowstore.StepRead, bool)
	var observeNative func(model.StepRecord)
	var hiddenPull func(string, workflowstore.StepPullRequest)
	nativeTasks := make(map[string]bool)
	if includeDoneAt {
		facts.allRuns = make(map[string][]model.StepRecord)
		facts.privatePulls = make(map[string][]workflowstore.StepPullRequest)
		positionalIDs := make(map[string]bool)
		hiddenPull = func(task string, pull workflowstore.StepPullRequest) {
			facts.privatePulls[task] = append(facts.privatePulls[task], pull)
		}
		observePositional = func(step workflowstore.StepRead, visible bool) {
			facts.allRuns[step.Task] = append(facts.allRuns[step.Task], step.Record())
			positionalIDs[step.ID] = true
			if !visible && step.PullRequest != nil {
				hiddenPull(step.Task, *step.PullRequest)
			}
		}
		observeNative = func(step model.StepRecord) {
			nativeTasks[step.Task] = true
			if !positionalIDs[step.ID] {
				facts.allRuns[step.Task] = append(facts.allRuns[step.Task], step)
			}
		}
	}
	steps, err := workflowstore.IssueStepsByWriter(ctx, q, key, core.RunSeen(ctx), observePositional)
	if err != nil {
		return issueStepsFacts{}, err
	}
	plans, err := workflowstore.IssuesPlans(ctx, q, []string{key})
	if err != nil {
		return issueStepsFacts{}, err
	}
	held := plans[key]
	versions := held.Versions
	facts.versions = versions
	toRedact := versions
	if includeDoneAt {
		facts.selectedPlan = held.SelectedPlan()
		if facts.selectedPlan != nil {
			toRedact = append(toRedact, *facts.selectedPlan)
		}
	}
	if err := RedactVisiblePlanVersions(ctx, q, toRedact); err != nil {
		return issueStepsFacts{}, err
	}
	native, nativePasses, err := workflowstore.IssueNativeSteps(ctx, q, key, versions, core.ReferenceSeen(ctx), observeNative, hiddenPull)
	if err != nil {
		return issueStepsFacts{}, err
	}
	steps, _ = workflowstore.WithNativeEnds(steps, native)
	read := IssueStepTasks(key, versions, steps)
	if includeDoneAt {
		facts.passes = make(map[string]workflowstore.RecordedStepPass)
		for task, steps := range facts.allRuns {
			if pass := positionalTaskPass(steps); pass != nil && !nativeTasks[task] {
				facts.passes[task] = workflowstore.RecordedStepPass{RunID: pass.ID, At: pass.EndedAt}
			}
		}
		facts.visiblePositionalPasses = make(map[string]*time.Time)
		for _, task := range read.Tasks {
			if pass := positionalTaskPass(task.Steps); pass != nil && !nativeTasks[task.Task] {
				facts.visiblePositionalPasses[task.Task] = pass.EndedAt
			}
		}
		if selected := facts.selectedPlan; selected != nil && selected.Plan.TaskForm() {
			for _, task := range selected.Plan.Tasks {
				delete(facts.passes, task.ID)
				delete(facts.visiblePositionalPasses, task.ID)
			}
		}
		maps.Copy(facts.passes, nativePasses)
	}
	if len(native) != 0 {
		recorded := make(map[string]bool, len(steps))
		for _, step := range steps {
			recorded[step.ID] = true
		}
		native = slices.DeleteFunc(native, func(step model.StepRecord) bool { return recorded[step.ID] })
		read.Tasks = AppendNativeStepTasks(read.Tasks, native)
	}
	facts.steps = read
	return facts, nil
}

func positionalTaskPass(steps []model.StepRecord) *model.StepRecord {
	var merged *model.StepRecord
	for i := range steps {
		step := &steps[i]
		if step.Kind == workflowstore.StepKindMerge && step.Result == workflowstore.ResultPassed && step.EndedAt != nil &&
			(merged == nil || step.EndedAt.After(*merged.EndedAt)) {
			merged = step
		}
	}
	if merged != nil && slices.ContainsFunc(steps, func(step model.StepRecord) bool {
		return step.Kind == workflowstore.StepKindStep && step.StartedAt != nil && step.StartedAt.After(*merged.EndedAt)
	}) {
		return nil
	}
	return merged
}

func AppendNativeStepTasks(tasks []model.StepTask, native []model.StepRecord) []model.StepTask {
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

// FirstStepRecords holds the runs of an issue that fit in its first steps and its total of runs.
type FirstStepRecords struct {
	Records []model.StepRecord
	Runs    int
}

// FirstStepRecordsOf reads, for each issue of keys, the runs that fit in its first limit steps.
func FirstStepRecordsOf(ctx context.Context, q store.Queryer, keys []string, plans map[string]workflowstore.IssuePlans, limit int, visibleProjects []string) (map[string]FirstStepRecords, error) {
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
	if err := nativeReader.WithEnds(ctx, q, runs); err != nil {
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
	read := make(map[string]FirstStepRecords, len(keys))
	for _, key := range keys {
		tasks := tasksByIssue[key]
		if len(native[key]) != 0 {
			tasks = AppendNativeStepTasks(tasks, native[key])
		}
		total := runs[key].Runs + nativeCounts[key].Total
		records := make([]model.StepRecord, 0, min(total, limit))
		for _, task := range tasks {
			records = append(records, task.Steps[:min(limit-len(records), len(task.Steps))]...)
			if len(records) == limit {
				break
			}
		}
		read[key] = FirstStepRecords{Records: records, Runs: total}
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
