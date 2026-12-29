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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	ClaimToken claim.Token       `json:"claimToken"`
	SessionID  string            `json:"sessionId"`
	Secret     string            `json:"secret"`
	Forget     string            `json:"forget,omitempty"`
	Carried    string            `json:"carried,omitempty"`
	BootToken  string            `json:"bootToken,omitempty"`
	Generation uint64            `json:"generation,omitempty"`
	DeliveryID string            `json:"deliveryId,omitempty"`
	TaskLaunch *claim.TaskLaunch `json:"taskLaunch,omitempty"`
}

// UnmarshalJSON rejects unknown fields. A worker plugin must identify its claim,
// session and registration secret. A launcher must identify the exact delivery,
// its task launch and the boot that requested authorization.
func (r *ClaimTaskRequest) UnmarshalJSON(data []byte) error {
	type wire ClaimTaskRequest
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var body wire
	if err := decoder.Decode(&body); err != nil {
		return err
	}
	if body.BootToken != "" || body.TaskLaunch != nil {
		if body.BootToken == "" || body.Generation == 0 || body.DeliveryID == "" || body.TaskLaunch == nil ||
			body.TaskLaunch.Issue == "" || body.TaskLaunch.Task == "" || body.TaskLaunch.Attempt == "" || body.TaskLaunch.Launch == 0 ||
			body.ClaimToken != "" || body.SessionID != "" || body.Secret != "" || body.Forget != "" || body.Carried != "" {
			return errors.New("an exact task delivery requires its launch, delivery and boot identity")
		}
		*r = ClaimTaskRequest(body)
		return nil
	}
	for _, f := range []field{{"claimToken", string(body.ClaimToken)}, {"sessionId", body.SessionID}, {"secret", body.Secret}} {
		if f.value == "" {
			return errors.New(f.name + " is required")
		}
	}
	*r = ClaimTaskRequest(body)
	return nil
}

// ClaimTaskResponse carries pending task text for a worker plugin. A launcher
// authorization answers with the authorized delivery ID and no task text.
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
	if req.TaskLaunch != nil {
		s.authorizeTaskDelivery(w, r, req)
		return
	}
	m, c, ok := s.askingClaim(w, r, req.ClaimToken, req.SessionID, req.Secret, AnswerClaimTask, ClaimTaskResponse{},
		"a task request", "the task request")
	if !ok {
		return
	}
	if req.Forget != "" {
		deciding, decided := s.decision(r, c.Token)
		err := m.ForgetAsk(deciding, c, req.Forget)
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
	answerTask := func(chosen supervise.Claim) bool {
		if chosen.Pending == nil || chosen.Pending.TaskLaunch == nil {
			return false
		}
		if chosen.Token != c.Token || chosen.Generation != c.Generation || chosen.Session != c.Session ||
			!bytes.Equal(chosen.CapabilityHash, c.CapabilityHash) || chosen.Locator == nil || c.Locator == nil ||
			chosen.Locator.Incarnation != c.Locator.Incarnation {
			answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
			return true
		}
		launch := *chosen.Pending.TaskLaunch
		if err := s.currentTaskDelivery(r.Context(), chosen, launch); err != nil {
			answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
			return true
		}
		current := m.View().Claim
		if !matchesTaskDelivery(current, chosen.Generation, chosen.Pending.ID, launch) || !sameWorkerProof(chosen, current) {
			answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
			return true
		}
		guard := func(ctx context.Context, worker supervise.Claim, delivery supervise.Delivery, writeEvents bool, save func(context.Context) error) (bool, error) {
			return store.GuardNativeTaskPull(ctx, s.pool, s.dispatchProject, worker, delivery, writeEvents, save)
		}
		deciding, decided := s.decision(r, c.Token)
		asked, err := m.AskExactTask(deciding, chosen, chosen.Pending.ID, launch, ended, guard)
		decided()
		if err != nil {
			if !ended() {
				s.claimFailure(w, r, "a task request", current.Token, err)
			}
			return true
		}
		if asked.DeliveryID == "" {
			answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
			return true
		}
		answer(taskRulePending, nil, "", ClaimTaskResponse{Task: asked.Task, DeliveryID: asked.DeliveryID})
		return true
	}
	if answerTask(c) {
		return
	}
	if s.pool != nil {
		exact, err := store.TaskClaimHeld(r.Context(), s.pool, c.Token)
		if exact || err != nil {
			answer(taskRuleNoTask, nil, "", ClaimTaskResponse{})
			return
		}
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
	if answerTask(m.View().Claim) {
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

func (s *server) authorizeTaskDelivery(w http.ResponseWriter, r *http.Request, req ClaimTaskRequest) {
	_, machine, ok := s.claimByBootToken(w, r, claim.BootCaller{BootToken: req.BootToken}, req.Generation, bootTaskDelivery)
	if !ok {
		return
	}
	c := machine.View().Claim
	if !matchesTaskDelivery(c, req.Generation, req.DeliveryID, *req.TaskLaunch) {
		s.writeFailure(w, r, http.StatusConflict, "TASK_DELIVERY_STALE", "the claim no longer holds that task delivery")
		return
	}
	if err := s.currentTaskDelivery(r.Context(), c, *req.TaskLaunch); err != nil {
		s.writeFailure(w, r, http.StatusConflict, "TASK_DELIVERY_STALE", err.Error())
		return
	}
	current := machine.View().Claim
	if !matchesTaskDelivery(current, req.Generation, req.DeliveryID, *req.TaskLaunch) || !sameWorkerProof(c, current) {
		s.writeFailure(w, r, http.StatusConflict, "TASK_DELIVERY_STALE", "the claim changed while the daemon checked the delivery")
		return
	}
	s.writeAnswer(w, r, AnswerClaimTask, http.StatusOK, ClaimTaskResponse{DeliveryID: req.DeliveryID})
}

func matchesTaskDelivery(c supervise.Claim, generation uint64, delivery string, launch claim.TaskLaunch) bool {
	return c.Generation == generation && c.Session != "" && !supervise.ClaimOver(&c) &&
		c.Pending != nil && c.Pending.ID == delivery && c.Pending.TaskLaunch != nil && *c.Pending.TaskLaunch == launch
}

func sameWorkerProof(before, after supervise.Claim) bool {
	return before.Session == after.Session && before.Pending.TaskLaunchProof == after.Pending.TaskLaunchProof
}

func (s *server) currentTaskDelivery(ctx context.Context, c supervise.Claim, launch claim.TaskLaunch) error {
	client, ok := s.dispatch.(dispatch.TaskWorkflowClient)
	if !ok || s.pause == nil {
		return errors.New("the daemon has no current task delivery authority")
	}
	if c.Pending == nil || c.Pending.TaskLaunch == nil || *c.Pending.TaskLaunch != launch {
		return errors.New("the claim no longer holds that task delivery")
	}
	if err := CheckTaskDeliveryCustody(ctx, client, s.pool, c, *c.Pending); err != nil {
		return err
	}
	if s.projectRelease != nil {
		release, found, err := s.projectRelease.Read(ctx)
		if err != nil || found && release.EndedAt == nil {
			return errors.New("the project's release does not permit task delivery")
		}
	}
	if _, paused, err := s.pause.OpenPause(ctx); paused || err != nil {
		return errors.New("the project's pause does not permit task delivery")
	}
	stoppedBy, err := store.ReadIssueStopSource(ctx, s.pool, c.Issue)
	if err != nil {
		return errors.New("the daemon cannot read the task issue's stop")
	}
	if stoppedBy != "" {
		return errors.New("the issue's stop does not permit task delivery")
	}
	return nil
}

// CheckTaskDeliveryCustody confirms the exact launch both in Dispatch and in the claim store.
func CheckTaskDeliveryCustody(ctx context.Context, client dispatch.TaskWorkflowClient, pool *store.Pool, c supervise.Claim, delivery supervise.Delivery) error {
	if delivery.TaskLaunch == nil {
		return errors.New("the claim holds no task launch")
	}
	launch := *delivery.TaskLaunch
	eligible, err := client.TaskLaunchEligible(ctx, launch, c.Session, delivery.TaskLaunchProof)
	if err != nil || !eligible {
		return errors.New("Dispatch could not confirm this task delivery for the claim's session")
	}
	if pool == nil {
		return errors.New("the daemon cannot read the task delivery's custody")
	}
	held, err := store.TaskDeliveryHeld(ctx, pool, launch, delivery.TaskLaunchProof, c.Token, c.Generation, c.Session)
	if err != nil || !held {
		return errors.New("the daemon has no current process and session for this task delivery")
	}
	return nil
}

func taskAttempt(run *record.Run) string {
	if run == nil {
		return ""
	}
	ref := run.Ref
	return fmt.Sprintf("%s/%d/%s/%s/%d/%d", ref.Issue(), ref.Generation(), ref.Task(), ref.Kind(), ref.Position(), ref.Starts())
}
