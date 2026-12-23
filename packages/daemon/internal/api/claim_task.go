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

// The rule of claimTask that answered a request, as its log entry names it, and that entry's
// message (claimTaskLogLine): each rule is the one of that name in the route's doc.
const (
	taskRuleWait     = "D2"
	taskRulePending  = "D3"
	taskRuleResume   = "D4"
	taskRuleOwner    = "D5"
	taskRuleNoTask   = "D6"
	claimTaskLogLine = "api: answered a claim's ask for its task"
)

// claimTask is a live role's session asking, between its agent's turns while the agent holds no
// task, what task the agent should start (the Legion plugin's phase reminder,
// packages/pi-shared/src/phase-reminder.ts). The daemon keeps the record of each open step and
// its task, and answers from it: the plugin, not the daemon, hands the agent its task again, so a
// missed delivery is recovered without a new attempt and nothing is sent because an agent is
// silent (dispatch://INFRA-3570, R42 of its spec). It answers, in this order:
//
//   - D1. The refusals and the answers to a retired or failed claim claims/owed gives
//     (askingClaim): an unknown claim, a wrong secret and a session the claim does not record
//     claim.InvalidSecret, a stale plugin the stale-contract 409, and no task to a retired or
//     failed claim's recorded session. A body with no claim, session or secret, or a blank one,
//     is undecodable (ClaimTaskRequest.UnmarshalJSON) and gets the 400 every such body gets.
//   - D2. No task while a wait the claim declared on its run stands (claimRun), before the time it
//     named: the agent that declared a wait is told nothing again before that time.
//   - D3. The claim's pending task of its issue's current run and phase that no turn has
//     confirmed, as the daemon's next send of it would carry it, with its delivery id, only where
//     the daemon would send it now (supervise.Machine.AskTask, which says which): a task the
//     daemon holds back is answered by the rules after this one. The phase is where the task of
//     the claim's own open run stands (completionPosition.ownPhase), the run the delivery's start
//     opened, not the run of the entry the claim serves: a keyed claim whose next task's
//     delivery no turn has confirmed still serves the entry before it. The answer is the
//     same attempt as the daemon's prompt of that task: the turn whose input is the answered
//     text, as the plugin names it (ClaimTaskRequest.Carried), is taken as that task's turn, the
//     task is retired at that turn's end, its completion is taken at its run and entry, and the
//     daemon sends no prompt of it while the answer stands.
//   - D4. For a phase worker that owes the phase the issue stands in (owedBy's reading, whose
//     kind owedOf answers owedPhase: not a look and not a retro), the resume task of the step it
//     works, while it is level with its entry, between turns and holding no task
//     (ClaimTaskReader.PhaseWorkerTask), with no start row, no delivery and no run. It is the
//     resume the daemon's silence sweep sends such a worker (workflow's repairSilence) with no
//     `legion working-copy` start line: the daemon decides nothing about where a task starts or
//     on which base (INFRA-3570's owner, Dispatch ask 2bc37ed4), which the sweep's send still does.
//   - D5. For the issue's own architect owing the owner step of an open acceptance, the text of
//     that step (ClaimTaskReader.OwnersStepTask), as the sweep's re-tell of a silent owner tells
//     it.
//   - D6. Otherwise no task: the controller, which works no phase; an architect on a daemon that
//     reads no issue record (a phase worker is answered 500 there, as claims/owed answers it); a
//     claim whose issue the record does not hold; and every claim no rule above answers. A daemon
//     with no workflow (Options.ClaimTasks nil) answers D6 in place of D4 and D5.
//
// Each request D2 to D5 answers writes one Info entry, "api: answered a claim's ask for its task"
// (claimTaskLogLine), the receipt a staging check of the plugin's asks reads; a D6 answer, nothing
// to start, which every idle claim's plugin is given every reminder interval, writes the same
// entry at Debug. Its fields:
// claim, the asking claim; session, the asking session, the one the claim was held to;
// task_attempt, the claim's run at its issue's generation as the route reads it (claimRun,
// taskAttempt), "" where it runs none; head, the head the answered task names, "" where it names
// none; delivery, the delivery id of a D3 answer, "" for every other rule; rule, D2 to D6; and at,
// the daemon's clock when the answer is written (Options.Now). The head of a D3 answer is the one
// its delivery records: the merged head the `legion working-copy` line its task opens with names
// (supervise.AskedTask.Head); a delivery that starts nothing records no head, so its answer names
// none. The head of a D4 or D5 answer is the commit of the report of the step before, which the
// resume task carries (ClaimTaskReader); a first step, a default step and a report with no commit
// name none, and D2 and D6 answer no task, so they name none. The D1 refusals write their own
// lines, as on every claim route, and the answers to a retired or failed claim write none.
//
// The D3 mark binds only the turn whose input is the answered text, and only on the plugin's word
// naming the delivery: a request that names it as carried (ClaimTaskRequest.Carried), which the
// plugin sends when it sees the answered text start or join a turn, confirms the delivery by that
// turn and is answered no task, with no entry (supervise.Machine.AskCarried, which logs it). A
// turn that names nothing and that the plugin says nothing of is another input's: it confirms
// nothing, and the mark ends at its end, so the daemon's own sends of the task go on. A request
// that ended while the daemon decided (its decision runs on past it, server.decision) leaves no
// mark: AskTask reads the request's end in the locked section that would leave one
// (supervise.Machine.AskTask's askerGone), and the request goes on to the rules after D3. A
// request that names a delivery to forget (ClaimTaskRequest.Forget), sent by a plugin that could
// not put that answer in front of its agent, ends the ask's mark of it and is answered no task,
// with no entry (supervise.Machine.ForgetAsk, which logs it). Either way the task stays pending
// and unconfirmed, for the next ask and for the daemon's own sends.
func (s *server) claimTask(w http.ResponseWriter, r *http.Request) {
	// A request its asker has already ended is written nothing; one that ends while the route
	// reads or decides is written nothing, logs no failure for a read that failed with that end
	// (no fault of the daemon's), and leaves no mark (AskTask's askerGone). The body's reading and
	// askingClaim's refusals are written as on every claim route.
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
	// c is the claim as askingClaim authenticated this request; AskTask answers nothing where the
	// live claim has moved since (a relaunch, another session, a rotated secret), and leaves no mark
	// where this request has ended by the time it would.
	asked, err := m.AskTask(deciding, c, issue.Generation, position.ownPhase, func() bool { return r.Context().Err() != nil })
	decided()
	if err != nil {
		if !ended() {
			s.claimFailure(w, r, "a task request", c.Token, err)
		}
		return
	}
	// The rules after D3 run on the request's context, so one its asker ended stops here.
	if ended() {
		return
	}
	if asked.DeliveryID != "" {
		answer(taskRulePending, run, asked.Head, ClaimTaskResponse{Task: asked.Task, DeliveryID: asked.DeliveryID})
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

// taskAttempt is run's identity as claimTask's log entry names it (task_attempt): its issue, the
// issue's generation, its task, the kind of its step (step, retro or merge), the step's position in
// the task and the count of starts of that place that began the run (record.StepRef), joined by
// slashes, "LEGION-208/1/default/step/3/1"; "" for no run.
func taskAttempt(run *record.Run) string {
	if run == nil {
		return ""
	}
	ref := run.Ref
	return fmt.Sprintf("%s/%d/%s/%s/%d/%d", ref.Issue(), ref.Generation(), ref.Task(), ref.Kind(), ref.Position(), ref.Starts())
}
