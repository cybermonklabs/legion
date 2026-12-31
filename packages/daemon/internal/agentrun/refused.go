package agentrun

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func refusalMessage(key string) string { return "saved-report-refused/" + key }

func counted(requests []savedRequest) map[string]bool {
	counts := map[string]bool{}
	for _, request := range requests {
		if report, is := request.request.(launcherwire.SavedReport); is && request.receipt != "" && request.receipt != lateReceipt {
			counts[report.Attempt] = true
		}
	}
	return counts
}

func (r *runner) refusals() []savedRequest {
	requests, _ := r.savedRequests()
	counts, held := counted(requests), heldRefusals(requests)
	return slices.DeleteFunc(requests, func(request savedRequest) bool {
		report, _ := request.request.(launcherwire.SavedReport)
		return !request.refused || counts[report.Attempt] || held[request.key]
	})
}

func heldRefusals(requests []savedRequest) map[string]bool {
	type launch struct {
		attempt string
		number  uint64
	}
	unanswered := map[launch]bool{}
	for _, request := range requests {
		if report, is := request.request.(launcherwire.SavedReport); is && !request.answered {
			unanswered[launch{report.Attempt, report.Launch}] = true
		}
	}
	held := map[string]bool{}
	for _, request := range requests {
		report, is := request.request.(launcherwire.SavedReport)
		if is && request.refused && unanswered[launch{report.Attempt, report.Launch}] &&
			shimwire.LostToACorrection(request.answer.Status, request.answer.Body) {
			held[request.key] = true
		}
	}
	return held
}

func (r *runner) untold() (savedRequest, bool) {
	r.mu.Lock()
	var telling string
	if r.turn != nil {
		telling = r.turn.message
	}
	gotAt := maps.Clone(r.gotAt)
	r.mu.Unlock()
	for _, request := range r.refusals() {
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

func (r *runner) tellRefusals(ctx context.Context) {
	for {
		r.mu.Lock()
		changed, conversation := r.changed, r.conversation
		ready := r.session != nil && !r.closing && r.free()
		r.mu.Unlock()
		var again <-chan time.Time
		if ready {
			if request, found := r.untold(); found {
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

func (r *runner) unheard(request savedRequest) bool {
	return request.refused && !r.passed[request.key] && r.journal.Message(refusalMessage(request.key)).State == journal.MessageUnknown
}

func (r *runner) passRefusalsOn(ctx context.Context) bool {
	ctx, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	requests, all := r.savedRequests()
	for _, request := range requests {
		if !r.unheard(request) {
			continue
		}
		content, err := request.content, error(nil)
		if report, is := request.request.(launcherwire.SavedReport); is {
			report.Body = ""
			content, err = json.Marshal(shimwire.RefusedReport{Report: report, Status: request.answer.Status, Answer: request.answer.Body})
		}
		if err == nil {
			_, _, err = r.daemon.SendReport(ctx, content)
		}
		if err != nil {
			r.log.Warn("the daemon has not heard of a refused report", "key", request.key, "error", err)
			all = false
			continue
		}
		r.passed[request.key] = true
	}
	return all
}
