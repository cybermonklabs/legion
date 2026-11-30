package daemon

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// failsFirstResume is a handler whose first apply of intake.ProjectResumed fails, as an apply
// fails while the database does not answer for a moment, and which leaves every other fact, and
// every later resume, to the handlers after it.
type failsFirstResume struct {
	mu     sync.Mutex
	failed bool
}

func (h *failsFirstResume) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, resume := fact.(intake.ProjectResumed); !resume {
		return intake.Result{}, nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failed {
		return intake.Result{}, nil
	}
	h.failed = true
	return intake.Result{}, errors.New("the database did not answer the resume's admission pass")
}

// S5 and decision 22 of dispatch://INFRA-3759: the resume's one admission pass lands though its
// first apply fails. While admission by signals is on, the tick starts no issue below P0 that
// takes a slot, and a firing of the signal deadline during the pause was spent with no start, so a
// resume's pass that never landed would leave a crossing that came during the pause to the next
// event's pass, and no event is sure to come (admit's commitDeadline). The daemon applies it
// again, on the daemon's context, until it lands: the pass of an event commits once, and the same
// pause's resume applies nothing a second time.
func TestAResumesPassWhoseFirstApplyFailedIsAppliedAgain(t *testing.T) {
	t.Parallel()
	r := newSignalRig(t, map[string]float64{signals.Kills: 1})
	r.boot(time.Now().Add(-7*time.Hour), time.Now())
	r.w.handlers = append([]intake.Handler{&failsFirstResume{}}, r.w.handlers...)
	daemon, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	p := &projectPause{ctx: daemon, project: killsProject, log: quietLogger(), workflow: r.w}
	from := r.passCount()
	p.applyResumePass(context.Background(), store.Pause{ID: 7})
	resumed := func() []signals.PassKind {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(r.passes[from:])
	}
	testwait.WithinPolling(t, 30*time.Second, 50*time.Millisecond, "the resume's admission pass, applied again after its first apply failed",
		func() bool { return len(resumed()) > 0 })
	p.applyResumePass(context.Background(), store.Pause{ID: 7})
	if got := resumed(); !slices.Equal(got, []signals.PassKind{signals.PassEvent}) {
		t.Errorf("the resume of pause 7, whose first apply failed, and then its resume again ran the passes %v, want one event's", got)
	}
}
