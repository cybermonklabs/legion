package agentrun

import (
	"context"
	"slices"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
)

const (
	firstAsk   = 30 * time.Second
	slowestAsk = 5 * time.Minute
	reportLook = 5 * time.Second
)

const mayStartNote = "The task that you asked for can start now. Read it with `dispatch start-task`."

func (r *runner) askAgain(ctx context.Context) {
	for {
		r.mu.Lock()
		changed, past, wait, open := r.changed, r.past, time.Until(r.askAt), r.startsForTask()
		due := open && wait <= 0
		if due {
			r.askLater()
		}
		r.mu.Unlock()
		if due {
			r.askOnce(ctx, past)
			continue
		}
		var next <-chan time.Time
		if open {
			next = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-next:
		}
	}
}

func (r *runner) startsForTask() bool {
	return r.wantsTask && r.session != nil && !r.closing && r.free() && !r.owes() && !r.triesAgain() && !r.journal.Halted()
}

func (r *runner) freeSince(past int) bool {
	if r.past == past && r.startsForTask() {
		return true
	}
	r.askAt = time.Time{}
	return false
}

func (r *runner) askLater() {
	r.askGap = min(max(2*r.askGap, firstAsk), slowestAsk)
	r.askAt = time.Now().Add(r.askGap)
}

func (r *runner) lookLater() { r.askGap, r.askAt = 0, time.Now().Add(reportLook) }

func (r *runner) askSoon() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.askAt = time.Time{}
	if r.wantsTask {
		r.notify()
	}
}

func (r *runner) Connected() { r.askSoon() }

func (r *runner) heldByReport() bool {
	requests, all := r.savedRequests()
	held := !all || slices.ContainsFunc(requests, savedRequest.unsentReport)
	if !held {
		_, held = r.untold()
	}
	if !held {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.askAt.IsZero() {
		r.lookLater()
	}
	return true
}

func (r *runner) askOnce(ctx context.Context, past int) {
	if r.heldByReport() {
		return
	}
	r.mu.Lock()
	free := r.freeSince(past)
	r.mu.Unlock()
	if !free {
		return
	}
	ctx, done := context.WithTimeout(ctx, launcherwire.DaemonTimeout)
	defer done()
	answer, err := r.daemon.StartTask(ctx)
	if err != nil {
		r.log.Warn("the daemon did not say whether the agent may start", "error", err)
	}
	if err != nil || answer.Launch == (journal.Launch{}) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.freeSince(past) {
		return
	}
	if err := r.begin(journal.KindMayStart, "", []acp.ContentBlock{acp.TextBlock(mayStartNote)}); err != nil {
		r.log.Error("the turn for the task that can start did not start", "error", err)
	}
}
