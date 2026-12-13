package mergebot_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestModeOffWindowPassAllocatesNoBotJudgement(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModeOff)
	var before, after int64
	var beforeCalled, afterCalled bool
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select last_value,is_called from merge_window_judgements`).Scan(&before, &beforeCalled); err != nil {
		t.Fatal(err)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	if len(w.h.Posted()) == 0 {
		t.Fatal("control: mode-off pass posted no window verdict")
	}
	if err := w.h.Store.Pool.QueryRow(t.Context(), `select last_value,is_called from merge_window_judgements`).Scan(&after, &afterCalled); err != nil {
		t.Fatal(err)
	}
	if before != after || beforeCalled != afterCalled {
		t.Fatalf("mode-off repository allocated a bot judgement: before=%d/%t after=%d/%t", before, beforeCalled, after, afterCalled)
	}
	if groups := w.groups(t); len(groups) != 0 {
		t.Fatalf("off-mode bot recorded groups: %+v", groups)
	}
}

func TestFailedBotAllocationStillPostsTheWindowVerdict(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	var logs logtest.Buffer
	w.h.Evaluator.Log = slog.New(slog.NewTextHandler(&logs, nil))
	forward := w.h.Evaluator.OnEvaluation
	called := 0
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		called++
		if e.Judgement != 0 || !e.PassAt.IsZero() {
			t.Errorf("failed allocation was presented as valid: judgement=%d passAt=%v", e.Judgement, e.PassAt)
		}
		forward(ctx, repo, s, e)
	}
	// This sequence belongs only to this test's cloned database.
	if _, err := w.h.Store.Pool.Exec(t.Context(), `drop sequence merge_window_judgements`); err != nil {
		t.Fatal(err)
	}
	w.h.Pass()
	w.bot.Step(t.Context())
	if len(w.h.Posted()) == 0 {
		t.Fatal("the print-only bot's failed allocation suppressed the window's verdict")
	}
	if called != 1 {
		t.Fatalf("allocation failure delivered %d unnumbered evaluations; want 1", called)
	}
	if groups := w.groups(t); len(groups) != 0 {
		t.Fatalf("unnumbered evaluation recorded a group: %+v", groups)
	}
	if text := logs.String(); !strings.Contains(text, "judgement") {
		t.Fatalf("allocation failure was not logged: %s", text)
	}
}

func TestUnnumberedPassCannotReuseAnOlderLocalJudgement(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Pass()
	w.bot.Step(t.Context())
	if groups := w.groups(t); len(groups) != 1 {
		t.Fatalf("control: numbered pass recorded %+v", groups)
	}
	w.mu.Lock()
	w.failing = true
	w.mu.Unlock()
	if _, err := w.h.Store.Pool.Exec(t.Context(), `drop sequence merge_window_judgements`); err != nil {
		t.Fatal(err)
	}
	w.h.Evaluator.Build = "new pass without a bot judgement"
	w.h.Pass()
	w.bot.Step(t.Context())
	w.bot.Step(t.Context())
	if groups := w.groups(t); len(groups) != 1 {
		t.Fatalf("unnumbered pass or its recheck reused an old judgement: %+v", groups)
	}
}
