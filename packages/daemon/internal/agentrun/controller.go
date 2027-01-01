package agentrun

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

var (
	// ErrStale refuses an order for a conversation that is not open here. Nothing changed.
	ErrStale = errors.New("this agent does not have that conversation open")
	// ErrBusy refuses a compaction while a turn runs. Nothing changed.
	ErrBusy = errors.New("the agent is not idle")
	// ErrNotKnown says that the program did not confirm an order in time, and can still follow it.
	ErrNotKnown = errors.New("the agent program did not confirm it in time")
)

// Orders are the orders of the controller and the daemon to a running agent. Each names the conversation
// that it is for.
//
// CancelTurn stops this turn and no other, as a person's stop does. It returns false when the turn has
// ended already, and ErrNotKnown when the turn has not ended after cancelTimeout.
//
// CancelCall ends this turn because of an overdue call that State.Overdue named, with the ID of that call,
// which is empty for a call of the model. Order is the daemon's ID of the order. When Daemon.MayGoOn then
// allows it, a new turn starts that names the call. It returns false when the call or the turn has ended
// already or a person stopped the turn. After cancelTimeout it returns ErrNotKnown, and the runner ends the
// program, so that the next run goes on in the same way.
//
// Compact compacts the conversation of an idle agent, in a turn of its own. Instructions say what the
// summary must keep. It returns when that turn has ended. When ctx ends first, it returns ErrNotKnown,
// and the compaction goes on.
type Orders interface {
	CancelTurn(ctx context.Context, conversation, turn string) (cancelled bool, err error)
	CancelCall(ctx context.Context, conversation, turn, call, order string) (cancelled bool, err error)
	Compact(ctx context.Context, conversation, instructions string) (Compaction, error)
}

// Compaction is what became of a compaction. Done is true only when the program said that the
// compaction completed. Otherwise Reason says why not.
type Compaction struct {
	Done   bool
	Reason string
}

const cancelTimeout = 20 * time.Second

func (r *runner) CancelTurn(ctx context.Context, conversation, turn string) (bool, error) {
	r.mu.Lock()
	stale := r.closing || conversation != r.conversation
	r.mu.Unlock()
	if stale {
		return false, ErrStale
	}
	switch r.stop(ctx, launcherwire.StopRequest{Conversation: conversation, Turn: turn}, cancelTimeout) {
	case launcherwire.StopOutcomeStopped:
		return true, nil
	case launcherwire.StopOutcomeNothing:
		return false, nil
	default:
		return false, ErrNotKnown
	}
}

func (r *runner) Compact(ctx context.Context, conversation, instructions string) (Compaction, error) {
	t, err := r.beginCompaction(conversation, instructions)
	if err != nil {
		return Compaction{}, err
	}
	select {
	case <-t.done:
		return r.compaction(t), nil
	case <-ctx.Done():
	case <-r.life.Done():
	}
	return Compaction{}, ErrNotKnown
}

func (r *runner) beginCompaction(conversation, instructions string) (*turn, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.closing || conversation != r.conversation:
		return nil, ErrStale
	case r.turn != nil:
		return nil, fmt.Errorf("%w: turn %s runs", ErrBusy, r.turn.id)
	case !r.free() || r.owes():
		return nil, fmt.Errorf("%w: a turn is about to start", ErrBusy)
	}
	if err := r.begin(journal.KindCompact, "", compactPrompt(instructions)); err != nil {
		return nil, err
	}
	return r.turn, nil
}

func compactPrompt(instructions string) []acp.ContentBlock {
	return []acp.ContentBlock{acp.TextBlock(strings.TrimSpace("/compact " + instructions))}
}

type compacting struct {
	status  acp.CompactionStatus
	failure string
	said    string
}

func (c *compacting) read(update acpclient.Update) {
	if update.Typed == nil {
		return
	}
	switch kind := update.Typed.Update; {
	case kind.CompactionUpdate != nil:
		c.status = kind.CompactionUpdate.Status
		c.failure, _ = kind.CompactionUpdate.Error.Value()
	case kind.AgentMessageChunk != nil && kind.AgentMessageChunk.Content.Text != nil:
		c.said += kind.AgentMessageChunk.Content.Text.Text
	}
}

func (r *runner) compaction(t *turn) Compaction {
	r.mu.Lock()
	defer r.mu.Unlock()
	if t.compacting.status == acp.CompactionStatusCompleted {
		return Compaction{Done: true}
	}
	var reason string
	switch t.ending.Reason {
	case launcherwire.EndReasonStopped:
		reason = "the compaction was cancelled"
	case launcherwire.EndReasonInterrupted:
		reason = "the agent program ended during the compaction"
		if t.overdue != nil {
			reason = "the compaction did not end within " + t.overdue.Limit.String()
		}
	case launcherwire.EndReasonFailed:
		reason = strings.TrimSpace(t.ending.Error.Code + " " + t.ending.Error.Message)
	default:
		reason = strings.TrimSpace(t.compacting.said)
	}
	return Compaction{Reason: cmp.Or(reason, "the program did not say that it compacted the conversation")}
}
