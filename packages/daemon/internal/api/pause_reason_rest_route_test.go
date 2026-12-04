package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// An earlier release's project-paused notice carried the operator's reason whole
// (pause/pause.go:pausedNotice: `Pause: &record.ProjectPause{... Reason: pause.Reason}`).
// INFRA-3686's R1 bounds a person's words at 4,000 units: "Above that, it carries the first part,
// the count of the rest ... and the item's reference", and the change cuts the reason there
// (pause.PausedNotice, `words."pause.reason".rest`). `read_state` gives the cut reason whole, in
// `lastPause` once a resume has ended the pause (PauseStateTx).
//
// Here the operator pauses with a reason over the bound, so the notice cuts it; resumes, after
// which `lastPause` holds the whole reason; and pauses again, and the state names that pause in
// `paused`.
func TestTheRestOfACutPauseReasonIsWholeInTheStatesLastPauseOnceTheResumeHasEndedIt(t *testing.T) {
	h := newPauseHarness(t, pauseCapable())
	h.controllerSession()
	ctx := context.Background()
	stateOf := func() (*PausedView, *PauseView) {
		t.Helper()
		var paused *PausedView
		var last *PauseView
		if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			paused, last, err = PauseStateTx(ctx, tx, testDispatchProject, h.clock.Now())
			return err
		}); err != nil {
			t.Fatalf("read the pause state: %v", err)
		}
		return paused, last
	}

	reason := strings.Repeat("The model provider answers 529 to every call of every role. ", 80)
	first := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: reason}, bearer))
	rest := 0
	for _, notice := range h.pauseNotices() {
		if notice.Kind == record.ProjectPausedNotice && notice.Pause != nil && notice.Pause.ID == first.ID {
			rest = notice.Words["pause.reason"].Rest
		}
	}
	if rest == 0 {
		t.Fatalf("the project-paused notice of pause %d names no rest of its %d-unit reason; this test proves nothing", first.ID, len(reason))
	}

	h.clock.advance(time.Hour)
	h.pauseOK(operatorResumeRoute, nil, bearer)
	if _, last := stateOf(); last == nil || last.ID != first.ID || last.Reason != reason {
		t.Fatalf("after the resume the state's last pause is %+v, want pause %d with its whole reason", last, first.ID)
	}

	h.clock.advance(time.Hour)
	second := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "a second outage"}, bearer))
	open, _ := stateOf()
	if open == nil || open.ID != second.ID {
		t.Fatalf("while the second pause stands the state's pause is %+v, want pause %d", open, second.ID)
	}
}
