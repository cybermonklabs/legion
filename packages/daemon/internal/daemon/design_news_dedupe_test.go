package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type shimConn struct {
	*fake.Conn
	dedupe   shimwire.Dedupe
	requests atomic.Int64
	lose     atomic.Bool
}

func (s *shimConn) Prompt(ctx context.Context, deliveryID, message string) (string, error) {
	request := fmt.Sprintf("request-%d", s.requests.Add(1))
	forward, replies := s.dedupe.DaemonFrame(shimwire.Prompt{ID: request, DeliveryID: deliveryID, Message: message})
	if !forward {
		for _, reply := range replies {
			if answer, ok := reply.(shimwire.Response); ok && answer.Success {
				return request, nil
			}
		}
		return request, errors.New("the shim holds the send until the agent answers the first one")
	}
	_, err := s.Conn.Prompt(ctx, deliveryID, message)
	s.dedupe.AgentFrame(shimwire.Response{ID: request, Command: shimwire.TypePrompt, Success: err == nil})
	if err == nil && s.lose.Load() {
		return request, errors.New("the connection closed before the agent's answer came back")
	}
	return request, err
}

func (s *shimConn) sentToTheAgent() []fake.Prompt { return s.Prompts() }

func earlierPromptsTurn(t *testing.T, r *newsPathRig, machine *supervise.Machine, earlier string) {
	t.Helper()
	token := machine.Claim().Token
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the earlier prompt's turn starts: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: earlier, AgentInvoked: true}); err != nil {
		t.Fatalf("the earlier prompt's result: %v", err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
}

func theReopeningIsToldByTheNextNewsTask(t *testing.T, r *newsPathRig, machine *supervise.Machine, shim *shimConn) {
	t.Helper()
	shim.FailPrompt(nil)
	endTurn(r.ctx, t, machine, machine.Claim().Token)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if held := machine.Claim().Pending; held != nil {
		t.Fatalf("the reviewer holds %+v after the earlier prompt's turn, want the task that turn ran settled", held)
	}
	before := len(shim.sentToTheAgent())
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	told := r.delivered(machine)
	reached := shim.sentToTheAgent()[before:]
	if len(reached) != 1 || reached[0].DeliveryID != told.ID || !strings.Contains(reached[0].Message, carriedOpened) {
		t.Fatalf("the prompts that reached the agent after the sweep = %+v, want the news task %s leading with the opening", reached, told.ID)
	}
	r.startTurn(machine)
	r.wantTold("after the confirmation of the task that told the opening", pathRoot, record.AudienceHolder, 4, false)
}

// Path A: a restart. An earlier daemon's prompt X of the reviewer's news task, the change list of
// version 4 and no opening, reached the agent and was acknowledged, and Oh My Pi has admitted it and
// not started its turn when that daemon stops. The gate closes and opens again while the reviewer is
// still owed that news, so its row owes a new opening. The booted daemon renders the task again with
// the opening, asks the agent, which answers that it is not streaming, and sends the task. Under X
// the shim answers that send from its record and the agent never reads it, so the turn that starts
// is X's, with no opening. X and the resend carried different news to one process, which the
// delivery's row kept across the restart (supervise's Delivery.ShimRecord), so the daemon cannot
// say which the agent read and credits that turn with no news: the reviewer stays at version 3,
// owing the opening, and the next news task tells both.
func TestARestartsResendTheShimAnswersFromItsRecordRecordsNoNewsTheAgentNeverRead(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	shim := &shimConn{Conn: fake.NewConn()}
	r.conns.Register(token, shim)
	r.queueNewsTask(pathRoot)
	first := r.delivered(reviewer)
	if reached := shim.sentToTheAgent(); len(reached) != 1 || reached[0].DeliveryID != first.ID || strings.Contains(reached[0].Message, carriedOpened) {
		t.Fatalf("the prompts that reached the agent = %+v, want the news task %s, without an opening", reached, first.ID)
	}

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)
	r.restartDaemon()
	restored, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("the booted daemon restored no claim of %s", token)
	}
	shim.FailPrompt(keptBusy)
	r.conns.Register(token, shim)
	r.hello(restored)

	earlierPromptsTurn(t, r, restored, first.ID)
	r.wantTold("after the turn and the result of the prompt the earlier daemon sent", pathRoot, record.AudienceHolder, 3, true)
	theReopeningIsToldByTheNextNewsTask(t, r, restored, shim)
}

// Path B: one daemon. The reviewer's news task X, the change list of version 4 and no opening,
// reaches the agent, and the agent's answer is lost on the way back, so the task keeps its id for
// the next send (supervise's refused). The gate closes and opens again, so the reviewer's row owes a
// new opening. The reconnect's hello renders the task again with the opening and sends it. Under X
// the shim answers that send from its record, so the turn that starts is X's, with no opening; the
// daemon then records nothing of the opening for it. X's turn and its result serve the task and
// leave the reviewer owed the opening, which the next news task tells.
func TestAResendAfterALostAnswerTheShimAnswersFromItsRecordRecordsNoNewsTheAgentNeverRead(t *testing.T) {
	t.Parallel()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.told(pathRoot, record.AudienceArchitect, 4)
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	shim := &shimConn{Conn: fake.NewConn()}
	shim.lose.Store(true)
	r.conns.Register(token, shim)
	r.queueNewsTask(pathRoot)
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	first := reviewer.Claim().Pending
	if first == nil || !first.ConfirmedAt.IsZero() || !first.DeliveredAt.IsZero() {
		t.Fatalf("the reviewer holds %+v after the lost answer, want its news task waiting, unread", first)
	}
	if reached := shim.sentToTheAgent(); len(reached) != 1 || reached[0].DeliveryID != first.ID || strings.Contains(reached[0].Message, carriedOpened) {
		t.Fatalf("the prompts that reached the agent = %+v, want the news task %s, without an opening", reached, first.ID)
	}

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)
	shim.lose.Store(false)
	shim.FailPrompt(keptBusy)
	r.hello(reviewer)

	earlierPromptsTurn(t, r, reviewer, first.ID)
	r.wantTold("after the turn and the result of the prompt whose answer was lost", pathRoot, record.AudienceHolder, 3, true)
	theReopeningIsToldByTheNextNewsTask(t, r, reviewer, shim)
}
