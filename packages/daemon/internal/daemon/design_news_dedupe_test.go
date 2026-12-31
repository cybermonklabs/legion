package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type shimConn struct {
	*fake.Conn
	dedupe shimwire.Dedupe
	lose   atomic.Bool
}

func (s *shimConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	forward, replies := s.dedupe.DaemonFrame(shimwire.Prompt{ID: send.ID, DeliveryID: send.Delivery, Message: message})
	if !forward {
		for _, reply := range replies {
			if answer, ok := reply.(shimwire.Response); ok && answer.Success {
				return nil
			}
		}
		return errors.New("the shim holds the send until the agent answers the first one")
	}
	err := s.Conn.Prompt(ctx, send, message)
	s.dedupe.AgentFrame(shimwire.Response{ID: send.ID, Command: shimwire.TypePrompt, Success: err == nil})
	if err == nil && s.lose.Load() {
		return errors.New("the connection closed before the agent's answer came back")
	}
	return err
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
