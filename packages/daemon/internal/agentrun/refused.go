package agentrun

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func refusalMessage(key string) string { return "saved-report-refused/" + key }

func counted(requests []savedRequest) map[string]bool {
	counts := map[string]bool{}
	for _, request := range requests {
		if request.report() && request.receipt != "" && request.receipt != lateReceipt {
			counts[request.attempt] = true
		}
	}
	return counts
}

func (r *runner) refusals() []savedRequest {
	requests, _ := r.savedRequests()
	counts := counted(requests)
	return slices.DeleteFunc(requests, func(request savedRequest) bool {
		return !request.refused || request.over != "" || counts[request.attempt]
	})
}

func (r *runner) untold() (savedRequest, bool) {
	r.mu.Lock()
	var telling string
	if r.turn != nil {
		telling = r.turn.message
	}
	gotAt := maps.Clone(r.gotAt)
	// dropSaved holds the lock while it removes the files of a refused report and of the corrected one that counts.
	refusals := r.refusals()
	r.mu.Unlock()
	for _, request := range refusals {
		if at, own := gotAt[request.key]; own && !at.Equal(request.answer.At) {
			continue
		}
		message := refusalMessage(request.key)
		state := r.journal.Message(message).State
		if message != telling && (state == journal.MessageOwed || state == journal.MessageStopped) {
			return request, true
		}
	}
	return savedRequest{}, false
}

func (r *runner) refusalsWait() bool {
	tried, _ := r.journal.LastTry()
	_, failing := r.journal.Retry()
	// After a person's stop nothing starts by itself until the next turn of a prompt that asks the model, also after a
	// compaction or a command. tryAgain has the new tries of a failed turn. A turn that saved a report or a wait gets
	// none. A turn that asked the model nothing between two tries, such as /usage, does not end them.
	return r.journal.Halted() || failing && len(tried.Saved) == 0
}

func (r *runner) tellRefusals(ctx context.Context) {
	for {
		r.mu.Lock()
		changed, conversation := r.changed, r.conversation
		ready := r.session != nil && !r.closing && r.free()
		r.mu.Unlock()
		var again <-chan time.Time
		if ready {
			if request, found := r.untold(); found && !r.refusalsWait() {
				answer, _ := r.take(ctx, launcherwire.TurnRequest{
					Conversation: conversation, Message: refusalMessage(request.key), Blocks: refusedPrompt(request),
				})
				if _, started := answer.(launcherwire.TurnStarted); !started {
					again = time.After(retryDelay)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-again:
		}
	}
}
