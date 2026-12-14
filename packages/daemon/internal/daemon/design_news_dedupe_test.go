package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The cases here put the shim's own delivery dedupe (shimwire.Dedupe) between the daemon and the
// agent, as every real worker connection has it: a send under a delivery id the shim already
// carried is answered from the shim's record and never reaches Oh My Pi. So what a turn's
// confirmation records as told must be the news of the send under that id that reached the agent,
// never a rendering the daemon made later and sent under the same id. The daemon gives every new
// rendering of a task's news a new id (supervise's currentNews), so the shim forwards it, and Oh My
// Pi takes it or answers it busy.

// shimConn is a worker connection through the shim's delivery dedupe: a send reaches the agent —
// the embedded fake connection, which stands for Oh My Pi — only where the dedupe forwards it, and
// the agent's answer to it advances the dedupe's record, as the shim's pump does
// (shimwire.Dedupe.AgentFrame). A send the dedupe answers itself returns that answer and reaches
// nobody. The dedupe is the shim's and outlives a daemon restart, as the shim process does. Where
// lose is set, the agent takes the prompt and its answer is lost on the way back to the daemon.
type shimConn struct {
	*fake.Conn
	dedupe   shimwire.Dedupe
	requests atomic.Int64
	lose     atomic.Bool
}

func (s *shimConn) Prompt(ctx context.Context, deliveryID, message string) error {
	request := fmt.Sprintf("request-%d", s.requests.Add(1))
	forward, replies := s.dedupe.DaemonFrame(shimwire.Prompt{ID: request, DeliveryID: deliveryID, Message: message})
	if !forward {
		for _, reply := range replies {
			if answer, ok := reply.(shimwire.Response); ok && answer.Success {
				return nil
			}
		}
		return errors.New("the shim holds the send until the agent answers the first one")
	}
	err := s.Conn.Prompt(ctx, deliveryID, message)
	s.dedupe.AgentFrame(shimwire.Response{ID: request, Command: shimwire.TypePrompt, Success: err == nil})
	if err == nil && s.lose.Load() {
		return errors.New("the connection closed before the agent's answer came back")
	}
	return err
}

// sentToTheAgent is each prompt the shim forwarded to the agent, in order.
func (s *shimConn) sentToTheAgent() []fake.Prompt { return s.Prompts() }

// The earlier prompt's turn, which Oh My Pi starts with no delivery id, and that prompt's result,
// which says the turn ran: what each of the two paths below ends on.
func earlierPromptsTurn(t *testing.T, r *newsPathRig, machine *supervise.Machine, earlier string) {
	t.Helper()
	token := machine.Claim().Token
	if err := machine.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("the earlier prompt's turn starts: %v", err)
	}
	if err := machine.Handle(r.ctx, supervise.StreamPromptResult{Claim: token, DeliveryID: earlier, AgentInvoked: true}); err != nil {
		t.Fatalf("the earlier prompt's result: %v", err)
	}
	machine.Wait()
}

// unreadHistoryReviewer is the rig of the two paths below, up to the reviewer's news task: the root
// moves from testing into reviewing with its holder's record knowing no version of the spec, and
// Dispatch holds no review history of it, so the news task the move hands the reviewer tells
// version 4 since a version the daemon could not read. shim is registered as the reviewer's
// connection before that task is sent.
func unreadHistoryReviewer(t *testing.T, shim *shimConn) (*newsPathRig, *supervise.Machine, claim.Token) {
	t.Helper()
	r := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Testing})
	r.told(pathRoot, record.AudienceHolder, 3)
	r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(r.ctx, `update design_news_told set versions = '{}'::jsonb where issue = $1 and audience = 'holder'`, pathRoot)
		return err
	})
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.client.before = func(string, int) (int, error) {
		return 0, fmt.Errorf("%w: ARTIFACT_NOT_FOUND: artifact not found", dispatch.ErrDocumentNotFound)
	}
	reviewer, _, token := r.reviewerBetweenTurns(pathRoot)
	r.conns.Register(token, shim)
	r.queueNewsTask(pathRoot)
	return r, reviewer, token
}

// wantUnreadTold fails the test unless the one prompt that reached the agent is first's, telling
// version 4 with its history unread.
func wantUnreadTold(t *testing.T, shim *shimConn, first *supervise.Delivery) {
	t.Helper()
	if reached := shim.sentToTheAgent(); len(reached) != 1 || reached[0].DeliveryID != first.ID ||
		!strings.Contains(reached[0].Message, "version 4, since a version the daemon could not read") {
		t.Fatalf("the prompts that reached the agent = %+v, want the news task %s, telling version 4 with its history unread", reached, first.ID)
	}
}

// historyRead is the review history read at last: the reviewer's record takes version 3, and what
// changed from 3 to 4 is recorded, a block the reviewer's task serves among it. The task the
// reviewer holds now tells version 4 since version 3, news the daemon renders under a new id.
func historyRead(t *testing.T, r *newsPathRig) {
	t.Helper()
	agent := r.holderAgent(pathRoot)
	r.inTx(func(tx pgx.Tx) error {
		if err := r.records.FillTold(r.ctx, tx, pathRoot, record.AudienceHolder, agent,
			map[record.DesignStep]int{record.DesignStepSpec: 3}, time.Now()); err != nil {
			return err
		}
		return r.records.PutDesignChanges(r.ctx, tx, record.DesignChanges{
			VersionPair: record.VersionPair{ArtifactID: pathDoc, From: 3, To: 4}, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}},
			Blocks:   []record.BlockChange{{ID: servedBlock, Type: "requirement", Change: "changed"}}, ReadAt: time.Now()})
	})
	r.wantTold("once the review history is read", pathRoot, record.AudienceHolder, 3)
}

// wantRenderedAgain fails the test unless machine holds its task rendered again under an id that is
// not first's.
func wantRenderedAgain(t *testing.T, machine *supervise.Machine, first string) {
	t.Helper()
	if resent := machine.Claim().Pending; resent == nil || resent.ID == first {
		t.Fatalf("the reviewer holds %+v, want its task rendered again under an id of its own, not %s", resent, first)
	}
}

// thePairIsToldByTheTaskSentAgain ends the earlier prompt's turn, sends the task again at its end,
// where the agent takes it, and has its turn confirm it: that task tells version 4 since version 3,
// which the agent was never told, and its confirmation raises the record to 4.
func thePairIsToldByTheTaskSentAgain(t *testing.T, r *newsPathRig, machine *supervise.Machine, shim *shimConn) {
	t.Helper()
	shim.FailPrompt(nil)
	before := len(shim.sentToTheAgent())
	endTurn(r.ctx, t, machine, machine.Claim().Token)
	// The task can hold an earlier prompt's read mark, so the send's own outcome is waited for
	// rather than the mark.
	machine.Wait()
	sent := machine.Claim().Pending
	if sent == nil || sent.MarkedBy != sent.ID {
		t.Fatalf("the reviewer holds %+v after its turn's end, want the task sent again and acknowledged under its id", sent)
	}
	reached := shim.sentToTheAgent()[before:]
	if len(reached) != 1 || reached[0].DeliveryID != sent.ID || !strings.Contains(reached[0].Message, "version 4, since version 3") ||
		strings.Contains(reached[0].Message, "could not read") {
		t.Fatalf("the prompts that reached the agent at the turn's end = %+v, want the task under %s telling version 4 since version 3", reached, sent.ID)
	}
	r.startTurn(machine)
	r.wantTold("after the confirmation of the task the agent took, telling version 4 since version 3", pathRoot, record.AudienceHolder, 4)
}

// Path A: a restart. An earlier daemon's prompt X of the reviewer's news task, version 4 since a
// version the daemon could not read, reached the agent and was acknowledged, and Oh My Pi has
// admitted it and not started its turn when that daemon stops. The review history is then read,
// so the reviewer is owed version 4 since version 3. The booted daemon renders the task again
// under a new id, asks the agent, which answers that it is not streaming, and sends the task. The
// shim holds that send behind X and the agent never reads it, so the turn that starts is X's; the
// daemon then records nothing of the new rendering for it. X's turn and its result leave the
// reviewer's record at 3, and the task the agent does take tells version 4 since version 3.
func TestARestartsResendTheShimAnswersFromItsRecordRecordsNoNewsTheAgentNeverRead(t *testing.T) {
	t.Parallel()
	shim := &shimConn{Conn: fake.NewConn()}
	r, reviewer, token := unreadHistoryReviewer(t, shim)
	first := r.delivered(reviewer)
	wantUnreadTold(t, shim, &first)

	historyRead(t, r)
	r.restartDaemon()
	restored, found := r.sup.Machine(token)
	if !found {
		t.Fatalf("the booted daemon restored no claim of %s", token)
	}
	// Oh My Pi is preparing X's turn: it answers the question that it is not streaming, and answers
	// any prompt that reaches it now busy.
	shim.FailPrompt(keptBusy)
	r.conns.Register(token, shim)
	r.hello(restored)
	wantRenderedAgain(t, restored, first.ID)

	earlierPromptsTurn(t, r, restored, first.ID)
	r.wantTold("after the turn and the result of the prompt the earlier daemon sent", pathRoot, record.AudienceHolder, 3)
	thePairIsToldByTheTaskSentAgain(t, r, restored, shim)
}

// Path B: one daemon. The reviewer's news task X, version 4 since a version the daemon could not
// read, reaches the agent, and the agent's answer is lost on the way back, so the task keeps its id
// for the next send (supervise's refused). The review history is then read, so the reviewer is
// owed version 4 since version 3. The reconnect's hello renders the task again under a new id and
// sends it. The shim holds that send behind X, so the turn that starts is X's; the daemon then
// records nothing of the new rendering for it. X's turn and its result leave the reviewer's record
// at 3, and the task the agent does take tells version 4 since version 3.
func TestAResendAfterALostAnswerTheShimAnswersFromItsRecordRecordsNoNewsTheAgentNeverRead(t *testing.T) {
	t.Parallel()
	shim := &shimConn{Conn: fake.NewConn()}
	shim.lose.Store(true)
	r, reviewer, _ := unreadHistoryReviewer(t, shim)
	reviewer.Wait()
	first := reviewer.Claim().Pending
	if first == nil || !first.ConfirmedAt.IsZero() || !first.DeliveredAt.IsZero() {
		t.Fatalf("the reviewer holds %+v after the lost answer, want its news task waiting, unread", first)
	}
	wantUnreadTold(t, shim, first)

	historyRead(t, r)
	// Oh My Pi is preparing X's turn, and answers any prompt that reaches it now busy.
	shim.lose.Store(false)
	shim.FailPrompt(keptBusy)
	r.hello(reviewer)
	wantRenderedAgain(t, reviewer, first.ID)

	earlierPromptsTurn(t, r, reviewer, first.ID)
	r.wantTold("after the turn and the result of the prompt whose answer was lost", pathRoot, record.AudienceHolder, 3)
	thePairIsToldByTheTaskSentAgain(t, r, reviewer, shim)
}
