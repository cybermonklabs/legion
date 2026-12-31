package agentrun

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/acphub"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/backoff"
)

const (
	rewindAgain   = 100 * time.Millisecond
	rewindTimeout = 10 * time.Second
	rewindAnswer  = time.Minute
	latestWrite   = 5 * time.Second
	reasonBusy    = "busy"
)

func (a asked) Rewind(ctx context.Context, back acphub.Rewind) (legionacp.RewindResult, *acp.RequestError) {
	if refusal := a.holdTurns(ctx); refusal != nil {
		return legionacp.RewindResult{}, refusal
	}
	defer a.releaseTurns()
	point, found := a.hub.Before(back)
	switch {
	case !found:
		return legionacp.RewindResult{}, acp.NewInvalidParams(map[string]string{"error": "no message can be taken back with this cursor"})
	case point.Newer:
		return legionacp.RewindResult{Reason: legionacp.ReasonNewerMessage}, nil
	}
	result, err := a.stopAndRewind(back.Cursor, point)
	switch {
	case err == nil && result.Rewound:
		a.tookBack(back, point)
	case err == nil || errors.As(err, new(*acp.RequestError)):
		if err := a.failure(a.journal.Take()); err != nil {
			a.log.Error("after a new start messages count as taken back that are still there", "cursor", back.Cursor, "error", err)
		}
	}
	if err != nil {
		return result, refusalOf(err)
	}
	result.Reason = snakeCase(result.Reason)
	return result, nil
}

func (r *runner) holdTurns(ctx context.Context) *acp.RequestError {
	for {
		r.mu.Lock()
		changed, t := r.changed, r.turn
		ended := r.closing || r.session == nil
		if !ended && !r.rewinding && r.steering == 0 && (t == nil || t.sent || t.stopped || t.kind == journal.KindProgram) {
			r.rewinding = true
			r.mu.Unlock()
			return nil
		}
		r.mu.Unlock()
		if ended {
			return acp.NewInternalError(map[string]string{"reason": legionacp.ErrSessionEnded})
		}
		if refusal := await(ctx, changed); refusal != nil {
			return refusal
		}
	}
}

func (r *runner) releaseTurns() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rewinding = false
	r.notify()
}

func (r *runner) stopAndRewind(cursor string, point acphub.Point) (legionacp.RewindResult, error) {
	var refused time.Time
	for last := time.Now().Add(rewindTimeout); ; {
		if !r.stopTurns() {
			return legionacp.RewindResult{Reason: reasonBusy}, nil
		}
		if err := r.failure(r.journal.Take(r.hub.After(point)...)); err != nil {
			return legionacp.RewindResult{}, err
		}
		unwritten := r.unwritten(point.Message)
		result, err := r.askRewind(cursor)
		var refusal *acp.RequestError
		switch {
		case unwritten && errors.As(err, &refusal) && refusal.Code == acp.NewInvalidParams(nil).Code:
			if refused.IsZero() {
				refused = time.Now()
			}
			if time.Since(refused) >= latestWrite {
				return legionacp.RewindResult{Rewound: true}, nil
			}
		case err != nil || result.Reason != reasonBusy || time.Now().After(last):
			return result, err
		}
		_ = backoff.Sleep(r.life, rewindAgain)
	}
}

func (r *runner) askRewind(cursor string) (legionacp.RewindResult, error) {
	ctx, done := context.WithTimeout(r.life, rewindAnswer)
	defer done()
	result, err := r.openSession().Rewind(ctx, cursor)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		r.gone(errors.New("it did not answer whether it took a message back"))
	}
	return result, err
}

func (r *runner) stopTurns() bool {
	for {
		r.mu.Lock()
		changed, t, queued := r.changed, r.turn, len(r.queue)
		r.mu.Unlock()
		switch {
		case t == nil && queued == 0:
			return true
		case t == nil:
			if await(r.life, changed) != nil {
				return false
			}
		case r.stop(r.life, launcherwire.StopRequest{Conversation: t.conversation, Turn: t.id}, cancelTimeout) == launcherwire.StopOutcomeNotKnown:
			return false
		}
	}
}

func (r *runner) unwritten(message string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.unshown[message]
	last, _ := r.journal.LastEnd()
	return t != nil && last.Turn == t.id
}

func (r *runner) tookBack(back acphub.Rewind, point acphub.Point) {
	r.mu.Lock()
	defer r.mu.Unlock()
	messages := r.hub.Rewound(back, point)
	if err := r.takeBack(messages); err != nil {
		r.log.Error("until a new start a message that was taken back counts as saved", "messages", messages, "error", err)
	}
	for _, message := range messages {
		delete(r.messages, message)
		if t := r.unshown[message]; t != nil {
			t.shown = true
			delete(r.unshown, message)
		}
	}
	for _, it := range slices.Clone(r.items) {
		r.forget(it)
	}
}

func (r *runner) takeBack(messages []string) error {
	turns := slices.Clone(messages)
	for _, message := range messages {
		turns = append(turns, r.journal.Message(message).Turn)
	}
	r.unreadShells(turns)
	return r.failure(r.journal.TakeBack(messages...))
}

func snakeCase(name string) string {
	var words strings.Builder
	for _, letter := range name {
		if unicode.IsUpper(letter) {
			words.WriteByte('_')
		}
		words.WriteRune(unicode.ToLower(letter))
	}
	return words.String()
}
