package agentrun

import (
	"context"
	"errors"
	"fmt"
	"maps"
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
	case a.unsure(point.Message):
		return legionacp.RewindResult{Reason: reasonBusy}, nil
	}
	result, err := a.stopAndRewind(back.Cursor, point)
	switch {
	case err == nil && result.Rewound:
		var behind []string
		a.untilSaved(func() (err error) {
			behind, err = a.wentBehind()
			return err
		})
		messages := a.tookBack(back, point, behind)
		a.untilSaved(func() error { return a.takeBack(messages) })
	case err == nil || errors.As(err, new(*acp.RequestError)):
		a.untilSaved(func() error { return a.failure(a.journal.Take()) })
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
		r.findLate()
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

func (r *runner) unsure(message string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.unshown[message]
	return t != nil && !t.answered() && r.turn != nil && r.turn.message != message
}

func (r *runner) unwritten(message string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.unshown[message]
	last, _ := r.journal.LastEnd()
	return t != nil && last.Turn == t.id
}

func (r *runner) untilSaved(save func() error) {
	for failures := 1; ; failures++ {
		err := save()
		if err == nil {
			return
		}
		r.log.Error("no turn starts until the journal says how a take-back ended", "error", err)
		if backoff.Sleep(r.life, backoff.Wait(retryDelay, failures)) != nil {
			return
		}
	}
}

// findLate looks for each message that waits in the program's queue. The program gives it to the model right behind the
// next prompt, so it goes with that prompt, and its line in the hub is an earlier one.
func (r *runner) findLate() {
	if !r.program.Keeps() {
		return
	}
	var waiting []string
	r.mu.Lock()
	for id, m := range r.messages {
		if m.steered && !m.turn.runs() {
			waiting = append(waiting, id)
		}
	}
	r.mu.Unlock()
	for _, id := range waiting {
		r.find(id, nil)
	}
}

// wentBehind gives the messages of findLate that the program took out of the conversation.
func (r *runner) wentBehind() (messages []string, err error) {
	r.mu.Lock()
	late := slices.Collect(maps.Keys(r.late))
	r.mu.Unlock()
	for _, id := range late {
		message := r.journal.Message(id)
		_, there, read := r.shows(id, message.Conversation, message.Sent)
		if !read {
			return nil, fmt.Errorf("the conversation cannot be read, and the message %s can have left it", id)
		}
		if !there {
			messages = append(messages, id)
		}
	}
	return messages, nil
}

func (r *runner) tookBack(back acphub.Rewind, point acphub.Point, behind []string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	messages := r.hub.Rewound(back, point, behind...)
	for _, message := range messages {
		delete(r.late, message)
		delete(r.messages, message)
		if t := r.unshown[message]; t != nil {
			t.shown = true
			delete(r.unshown, message)
		}
	}
	unsaid := r.unsaidAfter(messages)
	for _, it := range slices.Clone(r.items) {
		if !slices.Contains(unsaid, it) && (slices.Contains(messages, it.id) || r.journal.Message(it.id).State != journal.MessageStarted) {
			r.forget(it)
		}
	}
	for _, it := range unsaid {
		if !slices.Contains(r.items, it) {
			r.items = append(r.items, it)
		}
	}
	return messages
}

// unsaidAfter gives what the launcher still has to tell the agent when these messages are out of the conversation: each
// note that was in them, and the end of each job that was in no message. Both wait for the next prompt, and no turn
// starts for them. The end of a job that came as a message of its own goes with the others.
func (r *runner) unsaidAfter(messages []string) (unsaid []*item) {
	gone := func(message string) bool { return slices.Contains(messages, message) }
	note := func(job journal.Held, waits *item) {
		for gone(job.ID) || r.journal.Message(job.ID).State == journal.MessageStarted {
			job.ID += ":again"
		}
		unsaid = append(unsaid, noteOf(job, waits))
	}
	for _, told := range r.journal.Told() {
		if told.In(messages) {
			for _, job := range told.Jobs {
				note(job, nil)
			}
		}
	}
	for _, job := range r.journal.Held() {
		var waits *item
		if i := slices.IndexFunc(r.items, func(it *item) bool { return it.names(job.ID) }); i >= 0 {
			waits = r.items[i]
		}
		quiet := job.State == journal.HeldStopped || job.State == journal.HeldWorkspace
		switch {
		case job.State == journal.HeldRuns, !gone(job.ID) && r.journal.Message(job.ID).State == journal.MessageStarted:
		case waits != nil && waits.tried != nil && waits.tried.message != "" && !gone(waits.tried.message):
			if !slices.Contains(unsaid, waits) { // It went into a turn that stays.
				unsaid = append(unsaid, waits)
			}
		case quiet || !gone(job.ID):
			note(job, waits)
		}
	}
	return unsaid
}

// noteOf gives the note on a job. While the launcher lives, a result that still waits goes into it whole. The journal has
// only the job's name.
func noteOf(job journal.Held, waits *item) *item {
	switch job.State {
	case journal.HeldCut:
		job.State, job.Name = journal.HeldWorkspace, "This background job of yours ran when your program ended, so its result is not known: "+job.Name
	case journal.HeldEnded, journal.HeldUntold:
		job.State, job.Name = journal.HeldWorkspace, "This background job of yours ended, and you may not have its result: "+job.Name
	}
	it := quietItem(job)
	if waits == nil || waits.lost || waits.untold != nil {
		return it
	}
	var said []string
	for _, block := range waits.blocks {
		if block.Text != nil {
			said = append(said, block.Text.Text)
		}
	}
	if len(said) > 0 {
		it.blocks = []acp.ContentBlock{acp.TextBlock(strings.Join(said, "\n"))}
	}
	return it
}

func (r *runner) takeBack(messages []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	turns := slices.Clone(messages)
	for _, message := range messages {
		turns = append(turns, r.journal.Message(message).Turn)
	}
	if err := r.unreadShells(turns); err != nil {
		return err
	}
	var unsaid []journal.Held
	for _, it := range r.items {
		unsaid = append(unsaid, it.jobs...)
	}
	return r.failure(r.journal.TakeBack(messages, unsaid...))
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
