package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ClaimTaskRequest is the body of POST /legion/v1/claims/task: the claim the asking session holds,
// that session, and the secret the claim's registration issued it, the three fields claims/owed
// carries, each required (UnmarshalJSON). Forget, where set, is the delivery id of an earlier
// answer that the session's plugin could not put in front of its agent: the request asks for no
// task, and the daemon ends that ask's mark (supervise.Machine.ForgetAsk), so no turn of another
// origin is taken for the task and the task stays pending for the next ask. Carried, where set, is
// the delivery id of an earlier answer whose text the plugin saw start or join its agent's turn:
// the request asks for no task, and the daemon confirms that delivery by that turn
// (supervise.Machine.AskCarried), the only way a turn no prompt of the daemon's started is taken
// for an answered task.
// Read, where true, asks the new read-only form: the daemon answers what the claim's agent should
// be doing now (ClaimTaskReadResponse), for every claim and every kind of pending delivery, and
// changes nothing. Started, where set, is the delivery id of a task the plugin has seen its agent
// take: the daemon records that the task started, a repeat changes nothing, and an id that is not
// the claim's current task is refused.
//
// A body names at most one of Forget, Carried, Read and Started (UnmarshalJSON).
type ClaimTaskRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
	Forget     string      `json:"forget,omitempty"`
	Carried    string      `json:"carried,omitempty"`
	Read       bool        `json:"read,omitempty"`
	Started    string      `json:"started,omitempty"`
}

// ClaimTaskState is what the read-only form says the claim's agent should be doing: TaskStateTask,
// a task to start or continue; TaskStateNone, nothing to start; TaskStateHeld, a pause or a
// release of the project's pods holds whatever the claim has; TaskStateUnknown, the daemon cannot
// say, which the pending-delivery form of #13801 answers when Dispatch does not reply.
type ClaimTaskState string

const (
	TaskStateTask    ClaimTaskState = "task"
	TaskStateNone    ClaimTaskState = "none"
	TaskStateHeld    ClaimTaskState = "held"
	TaskStateUnknown ClaimTaskState = "unknown"
)

// ClaimTaskKind names which pending delivery the answer carries, so the plugin can tell a task it
// reports on from one that ends with an event of its own.
type ClaimTaskKind string

const (
	TaskKindPhase           ClaimTaskKind = "phase"
	TaskKindOperator        ClaimTaskKind = "operator"
	TaskKindRestart         ClaimTaskKind = "restart"
	TaskKindNews            ClaimTaskKind = "news"
	TaskKindControllerStart ClaimTaskKind = "controller-start"
)

// ClaimTaskHeld says what holds a claim whose state is TaskStateHeld.
type ClaimTaskHeld string

const (
	TaskHeldPause   ClaimTaskHeld = "pause"
	TaskHeldRelease ClaimTaskHeld = "release"
)

// UnmarshalJSON reads the body strictly, a member the request does not name refused, and refuses
// a body whose claimToken, sessionId or secret is absent or empty, by the field's name: the request
// schema requires the three, non-empty (LegionClaimTaskRequest in
// packages/contracts/src/legion-api.ts), so the route's own reading of its body (readBody) refuses
// such a body with the 400 every undecodable body gets (refuseBadBody), and the route's handler
// checks no field.
func (r *ClaimTaskRequest) UnmarshalJSON(data []byte) error {
	type wire ClaimTaskRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var body wire
	if err := decoder.Decode(&body); err != nil {
		return err
	}
	for _, f := range []field{{"claimToken", string(body.ClaimToken)}, {"sessionId", body.SessionID}, {"secret", body.Secret}} {
		if f.value == "" {
			return errors.New(f.name + " is required")
		}
	}
	named := []string{}
	for _, f := range []field{{"forget", body.Forget}, {"carried", body.Carried}, {"started", body.Started}} {
		if f.value != "" {
			named = append(named, f.name)
		}
	}
	if body.Read {
		named = append(named, "read")
	}
	if len(named) > 1 {
		return errors.New("a task request names at most one of forget, carried, read and started, and this one names " + strings.Join(named, " and "))
	}
	*r = ClaimTaskRequest(body)
	return nil
}

// ClaimTaskResponse is the body POST /legion/v1/claims/task answers: Task, the text of the task
// the claim's agent should start now, as the Legion plugin hands it to the agent, empty where there
// is nothing to start; and DeliveryID, present only where Task is the claim's pending task
// delivery, the id of that delivery.
type ClaimTaskResponse struct {
	Task       string `json:"task"`
	DeliveryID string `json:"deliveryId,omitempty"`
}

// ClaimTaskReadResponse is the body the read-only form answers. State says what the agent should
// be doing. DeliveryID and Task are the claim's current task and its text, set only where State is
// TaskStateTask. Started says that this delivery was already reported started, so the agent
// continues it rather than beginning it again. More says that the claim has another task behind
// this message, so the plugin asks again when the message's turn ends. Kind names which pending
// delivery it is. Directory is the working copy the turn runs in, absent where the daemon knows
// none. Wait is the claim's declared wait, where one stands. Held says what holds a claim whose
// State is TaskStateHeld.
type ClaimTaskReadResponse struct {
	State      ClaimTaskState `json:"state"`
	DeliveryID string         `json:"deliveryId,omitempty"`
	Task       string         `json:"task"`
	Started    bool           `json:"started"`
	More       bool           `json:"more,omitempty"`
	Kind       ClaimTaskKind  `json:"kind,omitempty"`
	Directory  string         `json:"directory,omitempty"`
	Wait       *WaitView      `json:"wait,omitempty"`
	Held       ClaimTaskHeld  `json:"held,omitempty"`
}

// ClaimTaskReader is the workflow's half of POST /legion/v1/claims/task (workflow.Engine), each
// read in the route's read-only transaction: the resume task the worker of role's step of issue
// key at run generation, token's claim, is answered while it is level with its entry, owes its
// phase, is between turns and holds no task (PhaseWorkerTask), and the owner step token's claim,
// the issue's own architect, is answered while it owes the open acceptance of issue key
// (OwnersStepTask). Each answers "" where it answers no task, and with the task the head the
// task names, "" where it names none.
type ClaimTaskReader interface {
	PhaseWorkerTask(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (task, head string, err error)
	OwnersStepTask(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (task, head string, err error)
}

const (
	taskRuleWait     = "D2"
	taskRulePending  = "D3"
	taskRuleResume   = "D4"
	taskRuleOwner    = "D5"
	taskRuleNoTask   = "D6"
	claimTaskLogLine = "api: answered a claim's ask for its task"
)

func (s *server) claimTask(w http.ResponseWriter, r *http.Request) {
	ended := func() bool { return r.Context().Err() != nil }
	if ended() {
		return
	}
	var req ClaimTaskRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) {
		return
	}
	id, nothing := AnswerClaimTask, any(ClaimTaskResponse{})
	if req.Read {
		id, nothing = AnswerClaimTaskRead, ClaimTaskReadResponse{State: TaskStateNone}
	}
	m, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, id, nothing,
		"a task request", "the task request")
	if !ok {
		return
	}
	switch {
	case req.Read:
		s.readClaimTask(w, r, m, c)
		return
	case req.Started != "":
		s.startClaimTask(w, r, m, c, req.Started)
		return
	}
	if req.Forget != "" || req.Carried != "" {
		deciding, decided := s.decision(r, c.Token)
		var err error
		if req.Forget != "" {
			err = m.ForgetAsk(deciding, c, req.Forget)
		} else {
			err = m.AskCarried(deciding, c, req.Carried)
		}
		decided()
		if err != nil {
			if !ended() {
				s.claimFailure(w, r, "a task request", c.Token, err)
			}
			return
		}
		s.writeAnswer(w, r, AnswerClaimTask, http.StatusOK, ClaimTaskResponse{})
		return
	}
	answer := func(rule string, run *record.Run, head string, body ClaimTaskResponse) {
		if ended() {
			return
		}
		level := slog.LevelInfo
		if rule == taskRuleNoTask {
			level = slog.LevelDebug
		}
		s.log.Log(context.Background(), level, claimTaskLogLine, "claim", c.Token, "session", req.SessionID,
			"task_attempt", taskAttempt(run), "head", head, "delivery", body.DeliveryID, "rule", rule, "at", s.now().UTC())
		s.writeAnswer(w, r, AnswerClaimTask, http.StatusOK, body)
	}
	architect := c.Role == claim.RoleArchitect
	if (!isPhaseWorker(c.Role) && !architect) || (architect && s.pool == nil) {
		answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
		return
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no issue record, so it cannot say what task this claim has")
		return
	}
	position, err := s.claimPosition(r.Context(), c)
	if err != nil {
		if ended() {
			return
		}
		s.logRequestFailure(r, err, "api: the record of a claim's issue could not be read for its task", "claim", req.ClaimToken)
		s.refuse(w, r, http.StatusInternalServerError, "read the issue record: "+err.Error())
		return
	}
	if position.issue == nil {
		answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
		return
	}
	issue := *position.issue
	run, standing, err := s.claimRun(r.Context(), c, issue)
	if err != nil {
		if ended() {
			return
		}
		s.logRequestFailure(r, err, "api: a claim's wait could not be read for its task", "claim", req.ClaimToken)
		s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's wait")
		return
	}
	if standing && s.now().Before(run.Wait.WakeAt) {
		answer(taskRuleWait, run, "", ClaimTaskResponse{})
		return
	}
	if c.NeedsPluginContract(TaskPluginFloor()) {
		answer(taskRuleNoTask, run, "", ClaimTaskResponse{})
		return
	}
	deciding, decided := s.decision(r, c.Token)
	asked, err := m.AskTask(deciding, c, issue.Generation, position.ownPhase, func() bool { return r.Context().Err() != nil })
	decided()
	if err != nil {
		if !ended() {
			s.claimFailure(w, r, "a task request", c.Token, err)
		}
		return
	}
	if ended() {
		return
	}
	if asked.DeliveryID != "" {
		answer(taskRulePending, run, asked.Head, ClaimTaskResponse{Task: asked.Task, DeliveryID: asked.DeliveryID})
		return
	}
	if c.Pending != nil || m.Claim().Pending != nil {
		answer(taskRuleNoTask, run, "", ClaimTaskResponse{})
		return
	}
	if _, owed := owedOf(c, position, ""); s.claimTasks == nil || (!architect && owed != owedPhase) {
		answer(taskRuleNoTask, run, "", ClaimTaskResponse{})
		return
	}
	var task, head string
	rule := taskRuleResume
	if architect {
		rule = taskRuleOwner
	}
	err = store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if architect {
			task, head, err = s.claimTasks.OwnersStepTask(ctx, tx, c.Issue, c.Token)
		} else {
			task, head, err = s.claimTasks.PhaseWorkerTask(ctx, tx, c.Issue, issue.Generation, position.stepRole(c.Role), c.Token)
		}
		return err
	})
	if err != nil {
		if ended() {
			return
		}
		s.logRequestFailure(r, err, "api: the workflow could not say what task a claim has", "claim", req.ClaimToken)
		s.refuse(w, r, http.StatusInternalServerError, "read the claim's task from the record: "+err.Error())
		return
	}
	if task == "" {
		rule = taskRuleNoTask
	}
	answer(rule, run, head, ClaimTaskResponse{Task: task})
}

func taskAttempt(run *record.Run) string {
	if run == nil {
		return ""
	}
	ref := run.Ref
	return fmt.Sprintf("%s/%d/%s/%s/%d/%d", ref.Issue(), ref.Generation(), ref.Task(), ref.Kind(), ref.Position(), ref.Starts())
}
