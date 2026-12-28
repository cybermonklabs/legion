package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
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
type ClaimTaskRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
	Forget     string      `json:"forget,omitempty"`
	Carried    string      `json:"carried,omitempty"`
}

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

// ClaimTaskReader is the workflow's half of POST /legion/v1/claims/task (workflow.Engine): the
// resume task the worker of role's step of issue key at run generation, token's claim, is answered
// while it is level with its entry, owes its phase, is between turns and holds no task
// (PhaseWorkerTask), and the owner step token's claim, the issue's own architect, is answered while
// it owes the open acceptance of issue key (OwnersStepTask), each read-only and answering "" for no
// task, else the task and the head it names. PhaseWorkerOwedEntry and ArchitectOwedEntry queue that
// worker, or a tree root's own architect, behind its entry the start of that entry, raising a root
// architect's first entry where its row names none.
type ClaimTaskReader interface {
	PhaseWorkerTask(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (task, head string, err error)
	OwnersStepTask(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (task, head string, err error)
	PhaseWorkerOwedEntry(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (sent bool, err error)
	ArchitectOwedEntry(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (sent bool, err error)
}

const (
	taskRuleWait      = "D2"
	taskRulePending   = "D3"
	taskRuleResume    = "D4"
	taskRuleOwner     = "D5"
	taskRuleNoTask    = "D6"
	taskRuleOwedEntry = "D7"
	claimTaskLogLine  = "api: answered a claim's ask for its task"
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
	m, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, AnswerClaimTask, ClaimTaskResponse{},
		"a task request", "the task request")
	if !ok {
		return
	}
	if req.Forget != "" {
		m.ForgetAsk(c, req.Forget)
		s.writeAnswer(w, r, AnswerClaimTask, http.StatusOK, ClaimTaskResponse{})
		return
	}
	if req.Carried != "" {
		deciding, decided := s.decision(r, c.Token)
		err := m.AskCarried(deciding, c, req.Carried)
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
	if s.claimTasks != nil {
		var sent bool
		scope := treelock.ForTrees(issue.Tree)
		if architect && claim.IsTreeRoot(issue.Key, issue.Tree) {
			scope = treelock.Exclusive()
		}
		err = store.TransactScoped(r.Context(), s.pool, "queue the start of a claim's owed entry", scope, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if architect {
				sent, err = s.claimTasks.ArchitectOwedEntry(ctx, tx, c.Issue, c.Token)
			} else {
				sent, err = s.claimTasks.PhaseWorkerOwedEntry(ctx, tx, c.Issue, issue.Generation, position.stepRole(c.Role), c.Token)
			}
			return err
		})
		if err != nil {
			if ended() {
				return
			}
			s.logRequestFailure(r, err, "api: the workflow could not queue the start of a claim's owed entry", "claim", req.ClaimToken)
			s.refuse(w, r, http.StatusInternalServerError, "queue the start of the claim's owed entry: "+err.Error())
			return
		}
		if sent {
			answer(taskRuleOwedEntry, run, "", ClaimTaskResponse{})
			return
		}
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
	if err == nil && task != "" && s.claimTaskWorkingCopy != nil {
		task, err = s.claimTaskWorkingCopy(r.Context(), c, task)
	}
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
