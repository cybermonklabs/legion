package agentrun

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

func refusalMessage(key string) string { return "saved-report-refused/" + key }

func (s savedRequest) counting() bool {
	return s.report() && s.receipt != "" && s.receipt != lateReceipt
}

func corrected(requests []savedRequest, i int) bool {
	others := requests
	if requests[i].report() {
		others = requests[i+1:]
	}
	return slices.ContainsFunc(others, func(other savedRequest) bool {
		return other.counting() && other.attempt == requests[i].attempt
	})
}

// refusals gives the refused requests of which the agent hears, each in a turn of its own.
func refusals(requests []savedRequest) (told []savedRequest) {
	for i, request := range requests {
		if request.refused && request.over == "" && !corrected(requests, i) {
			told = append(told, request)
		}
	}
	return told
}

// tells says that the launcher owes this refusal to the agent. It owes none that the agent's own command got.
func (r *runner) tells(request savedRequest) bool {
	at, own := r.gotAt[request.key]
	state := r.journal.Message(refusalMessage(request.key)).State
	return (!own || at.Equal(request.answer.At)) && (state == journal.MessageOwed || state == journal.MessageStopped)
}

// untold gives a refused request of which the agent is still to hear. all is false when a file is out of reach now.
func (r *runner) untold() (untold savedRequest, found, all bool) {
	// dropSaved holds the lock while it removes the files of a refused report and of the corrected one that counts.
	r.mu.Lock()
	defer r.mu.Unlock()
	requests, all := r.savedRequests()
	for _, request := range refusals(requests) {
		if (r.turn == nil || r.turn.message != refusalMessage(request.key)) && r.tells(request) {
			return request, true, all
		}
	}
	return savedRequest{}, false, all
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
			request, found, all := r.untold()
			if !all {
				again = time.After(retryDelay)
			}
			if found && !r.refusalsWait() {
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
