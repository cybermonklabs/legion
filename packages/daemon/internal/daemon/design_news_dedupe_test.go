package daemon

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type shimConn struct {
	*fake.Conn
	dedupe shimwire.Dedupe
	lose   atomic.Bool
	sends  atomic.Int64
}

func (s *shimConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	s.sends.Add(1)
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

func (s *shimConn) wantResendFromRecord(t *testing.T, original string) {
	t.Helper()
	reached := s.sentToTheAgent()
	if s.sends.Load() != 2 || len(reached) != 1 || reached[0].DeliveryID != original {
		t.Fatalf("the shim saw %d sends and forwarded %+v, want two sends and only the first prompt of %s forwarded",
			s.sends.Load(), reached, original)
	}
}

func theReopeningIsToldByTheNextNewsTask(t *testing.T, r *newsPathRig, machine *supervise.Machine, shim *shimConn, original string) {
	t.Helper()
	shim.FailPrompt(nil)
	endTurn(r.ctx, t, machine, machine.Claim().Token)
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if held := machine.Claim().Pending; held != nil {
		t.Fatalf("the reviewer holds %+v after the earlier prompt's turn, want the task that turn ran settled", held)
	}
	before := len(shim.sentToTheAgent())
	opening := r.toldOf(pathRoot, record.AudienceHolder).Opening
	r.sweepNews()
	r.run(ofKind(record.OutboxKindDesignChanges))
	if got := r.run(startOf(pathRoot, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after the sweep = %d, want the one that tells the reopening", len(got))
	}
	told := r.delivered(machine)
	wantNewsPrompt(t, shim.sentToTheAgent()[before:], told, "r2")
	if told.ID == original {
		t.Fatalf("the sweep reused delivery %s, want a new delivery to reach the agent after the shim answered the resend", original)
	}
	wantHolderOpening(t, wantHolderSpecNews(t, told, pathRoot, 3, 4), pathRoot, opening, false)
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
	wantNewsPrompt(t, shim.sentToTheAgent(), first, "r2")
	if news := wantHolderSpecNews(t, first, pathRoot, 3, 4); len(news.Openings) != 0 {
		t.Fatalf("the original delivery has openings %+v, want none before the gate reopened", news.Openings)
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
	shim.wantResendFromRecord(t, first.ID)

	earlierPromptsTurn(t, r, restored, first.ID)
	r.wantTold("after the turn and the result of the prompt the earlier daemon sent", pathRoot, record.AudienceHolder, 3, true)
	theReopeningIsToldByTheNextNewsTask(t, r, restored, shim, first.ID)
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
	if reached := shim.sentToTheAgent(); len(reached) != 1 || reached[0].DeliveryID != first.ID || reached[0].SendID == "" ||
		!strings.Contains(reached[0].Message, "r2") {
		t.Fatalf("the prompts that reached the agent = %+v, want the news task %s", reached, first.ID)
	}
	if news := wantHolderSpecNews(t, *first, pathRoot, 3, 4); len(news.Openings) != 0 {
		t.Fatalf("the original delivery has openings %+v, want none before the gate reopened", news.Openings)
	}

	r.closeAndReopen()
	r.wantTold("at the reopening", pathRoot, record.AudienceHolder, 3, true)
	shim.lose.Store(false)
	shim.FailPrompt(keptBusy)
	r.hello(reviewer)
	shim.wantResendFromRecord(t, first.ID)

	earlierPromptsTurn(t, r, reviewer, first.ID)
	r.wantTold("after the turn and the result of the prompt whose answer was lost", pathRoot, record.AudienceHolder, 3, true)
	theReopeningIsToldByTheNextNewsTask(t, r, reviewer, shim, first.ID)
}
