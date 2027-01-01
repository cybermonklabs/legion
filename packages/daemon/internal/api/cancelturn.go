package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const (
	cancelTurnPath            = "/legion/v1/claims/cancel-turn"
	AnswerCancelTurn AnswerID = "cancel-turn"
)

// AgentOrders gives an order to the agent of a claim whose program the pod's launcher runs. An order is
// for one generation of the claim, and never reaches a later one.
type AgentOrders interface {
	OpenTurn(token claim.Token) string
	CancelTurn(ctx context.Context, token claim.Token, generation uint64, turn string) (cancelled bool, err error)
	Compact(ctx context.Context, token claim.Token, generation uint64, instructions string) (compacted bool, reason string, err error)
}

// CancelTurnRequest names the agent as every action of the controller does, and the turn to cancel. A
// request without a turn is refused, and the refusal names the turn that runs.
type CancelTurnRequest struct {
	ClaimRequest
	Turn string `json:"turn,omitempty"`
}

// CancelTurnResponse says whether the turn was cancelled. False means that this turn does not run.
type CancelTurnResponse struct {
	Cancelled bool `json:"cancelled"`
}

const (
	orderNotTaken        = "ORDER_NOT_TAKEN"
	orderOutcomeNotKnown = "ORDER_OUTCOME_NOT_KNOWN"
	turnRequired         = "TURN_REQUIRED"
)

var cancelTurnOp = agentAction{
	name:        "a cancel of a turn",
	invalidRole: "the controller does not cancel its own turn",
	reaches:     "A cancel reaches an agent whose program the launcher of its pod runs, while the turn that it names runs",
}

func (s *server) claimCancelTurn(w http.ResponseWriter, r *http.Request) {
	var req CancelTurnRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) {
		return
	}
	target, ok := s.agentTarget(w, r, cancelTurnOp, req.ClaimRequest)
	if !ok {
		return
	}
	defer target.release()
	token, generation := target.token, target.machine.Claim().Generation
	if s.agentRun == nil || !s.agentRun(token, generation) {
		s.refuseOrder(w, r, target.machine, token, cancelTurnOp, runtime.ErrOrderNotTaken)
		return
	}
	if req.Turn == "" {
		running := "no turn runs now"
		if turn := s.agentOrders.OpenTurn(token); turn != "" {
			running = "turn " + turn + " runs now"
		}
		s.writeFailure(w, r, http.StatusBadRequest, turnRequired, fmt.Sprintf("name the turn of %s to cancel: %s", token, running))
		return
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "cancel-turn") {
		return
	}
	cancelled, err := s.agentOrders.CancelTurn(ctx, token, generation, req.Turn)
	if err != nil {
		s.refuseOrder(w, r, target.machine, token, cancelTurnOp, err)
		return
	}
	s.log.Info("api: "+callerName(target.by)+" cancelled a turn of an agent", "claim", token, "issue", target.issue,
		"role", target.role, "turn", req.Turn, "cancelled", cancelled)
	s.writeAnswer(w, r, AnswerCancelTurn, http.StatusOK, CancelTurnResponse{Cancelled: cancelled})
}

// refuseOrder says why an agent did not follow an order, and what its sender can do.
func (s *server) refuseOrder(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token, op agentAction, err error) {
	code, message := claimUnsettled, ""
	var refused *shimwire.LauncherOrderError
	switch {
	case errors.Is(err, runtime.ErrAgentNotOpen):
		message = fmt.Sprintf("%s is %s, and has no open conversation. If it is starting, wait until `read_state` "+
			"(`legion claims list`) shows it ready or idle, and ask again", token, m.View().State)
	case errors.Is(err, runtime.ErrOrderNotTaken):
		code, message = orderNotTaken, fmt.Sprintf("the launcher of %s does not take this order, and nothing of the agent changed. %s", token, op.reaches)
	case errors.As(err, &refused) && refused.Code == shimwire.OrderBusy:
		code, message = claimInATurn, fmt.Sprintf("%s: %s. %s", token, refused.Message, s.waysOutOfTheTurn(token))
	case errors.As(err, &refused) && refused.Code == shimwire.OrderStale:
		message = fmt.Sprintf("%s moved while the request was made, and nothing of it changed. %s. %s", token, op.reaches, askAgainLater)
	default:
		code, message = orderOutcomeNotKnown, fmt.Sprintf("whether %s followed the order is not known: %v. %s", token, err, askAgainLater)
	}
	s.log.Warn("api: an agent did not follow an order of the controller", "claim", token, "order", op.name, "code", code, "error", err)
	s.writeFailure(w, r, http.StatusConflict, code, message)
}

func (s *server) waysOutOfTheTurn(token claim.Token) string {
	turn := s.agentOrders.OpenTurn(token)
	if turn == "" {
		return "Wait until that turn has ended, and ask again"
	}
	return fmt.Sprintf("Turn %s runs. Wait until it has ended, or cancel it with `legion controller cancel-turn --claim %s --turn %s`, and ask again",
		turn, token, turn)
}
