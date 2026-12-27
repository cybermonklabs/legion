package fake

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheFakeAnswersEveryBranchOfTheCheckedReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issue, pod = "LEGION-208", "uid-pod-1"
	refused := errors.New("the caller's transaction refused")

	t.Run("apply marks", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		applied := 0
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
			applied++
			return write()
		})
		if err != nil || mark != runtime.Marked {
			t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, runtime.Marked)
		}
		if applied != 1 {
			t.Fatalf("apply ran %d times, want once", applied)
		}
		if calls := r.CallsOf("ReplaceCheckedIssuePod"); len(calls) != 1 || calls[0].PodUID != pod {
			t.Fatalf("the fake recorded %v, want one call naming %s", calls, pod)
		}
	})

	t.Run("apply declines", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(context.Context, func() error, bool) error { return nil })
		if err != nil || mark != runtime.Declined {
			t.Fatalf("the checked replacement whose apply marked nothing = %s, %v; want %s", mark, err, runtime.Declined)
		}
	})

	t.Run("apply fails before its mark", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(context.Context, func() error, bool) error { return refused })
		if !errors.Is(err, refused) || mark != 0 {
			t.Fatalf("the checked replacement whose apply failed = %s, %v; want no mark with the apply's error", mark, err)
		}
	})

	t.Run("apply fails after its mark", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
			if err := write(); err != nil {
				return err
			}
			return refused
		})
		if !errors.Is(err, refused) || mark != runtime.Marked {
			t.Fatalf("the checked replacement whose apply failed after its mark = %s, %v; want %s with the apply's error", mark, err, runtime.Marked)
		}
	})

	t.Run("the mark writes at most once", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		var second error
		if _, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
			if err := write(); err != nil {
				return err
			}
			second = write()
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(second, runtime.ErrMarkSpent) {
			t.Fatalf("the second mark = %v, want %v", second, runtime.ErrMarkSpent)
		}
	})

	t.Run("the pod is gone", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, "uid-pod-of-another-round")
		applied := 0
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
			applied++
			return write()
		})
		if err != nil || mark != runtime.PodGone || applied != 0 {
			t.Fatalf("the checked replacement of a pod that is gone = %s, %v after %d applies; want %s and no apply", mark, err, applied, runtime.PodGone)
		}
	})

	t.Run("the pod is already marked", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		r.FindPodAlreadyMarked(true)
		applied := 0
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
			applied++
			return write()
		})
		if err != nil || mark != runtime.AlreadyMarked || applied != 0 {
			t.Fatalf("the checked replacement of a pod already marked = %s, %v after %d applies; want %s and no apply", mark, err, applied, runtime.AlreadyMarked)
		}
	})

	t.Run("the fake is told to fail", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		r.FailReplaceCheckedIssuePod(refused)
		mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error { return write() })
		if !errors.Is(err, refused) {
			t.Fatalf("the checked replacement the fake was told to fail = %s, %v; want %v", mark, err, refused)
		}
	})

	t.Run("the fake holds the call", func(t *testing.T) {
		r := NewRuntime()
		r.ScriptIssuePod(issue, pod)
		held := 0
		r.HoldReplaceCheckedIssuePod(func() { held++ })
		if _, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error { return write() }); err != nil {
			t.Fatal(err)
		}
		if held != 1 {
			t.Fatalf("the hold ran %d times, want once", held)
		}
	})
}

func TestTheFakesMarkAnswersThePodGoneWhileItsApplyRan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issue, pod = "LEGION-208", "uid-pod-1"
	r := NewRuntime()
	r.ScriptIssuePod(issue, pod)
	r.ScriptPodGoneAtTheMark(issue)
	var marked error
	mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, "", func(_ context.Context, write func() error, _ bool) error {
		marked = write()
		return marked
	})
	if !errors.Is(marked, runtime.ErrPodGone) {
		t.Fatalf("the mark over a pod that went while apply ran = %v, want it to answer that the pod of its sandbox is gone", marked)
	}
	if mark != 0 || err == nil {
		t.Fatalf("the checked replacement = %s, %v; want no mark with the error its apply returned", mark, err)
	}
	if held, read := r.IssuePod(issue); !read || held == pod {
		t.Fatalf("the fake holds pod %q, read %t; want another pod in place of %s", held, read, pod)
	}
	if state, err := r.actState(issue, runtime.PodAct(pod)); err != nil || state != runtime.ActMade {
		t.Fatalf("the act over the pod that went = %v, %v; want it made: another pod stands", state, err)
	}
}

func TestTheFakeAnswersEveryBranchOfARoundsOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issue, pod = "LEGION-208", "uid-pod-1"
	const own, another runtime.RoundOperation = "op-start-1", "op-start-2"
	for name, tc := range map[string]struct {
		mark    func(*Runtime)
		op      runtime.RoundOperation
		want    runtime.RoundMark
		applied bool
		replay  bool
	}{
		"its own operation replays":                      {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, own) }, op: own, want: runtime.Marked, applied: true, replay: true},
		"another operation is foreign":                   {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, another) }, op: own, want: runtime.AlreadyMarked},
		"a mark that names no operation is foreign":      {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, "") }, op: own, want: runtime.AlreadyMarked},
		"a launch's own decision is foreign to an op":    {mark: func(r *Runtime) { r.ScriptRoundMarkedByALaunch(pod) }, op: own, want: runtime.AlreadyMarked},
		"a launch's own decision reaches an empty op":    {mark: func(r *Runtime) { r.ScriptRoundMarkedByALaunch(pod) }, want: runtime.Marked, applied: true},
		"a round's own mark stops a caller with no op":   {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, own) }, want: runtime.AlreadyMarked},
		"no mark at all runs the apply of any operation": {mark: func(*Runtime) {}, op: own, want: runtime.Marked, applied: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewRuntime()
			r.ScriptIssuePod(issue, pod)
			tc.mark(r)
			applied, replayed := false, false
			mark, err := r.ReplaceCheckedIssuePod(ctx, issue, pod, tc.op, func(_ context.Context, write func() error, replay bool) error {
				applied, replayed = true, replay
				return write()
			})
			if err != nil || mark != tc.want {
				t.Fatalf("the checked replacement = %s, %v; want %s", mark, err, tc.want)
			}
			if applied != tc.applied || replayed != tc.replay {
				t.Fatalf("apply ran %t with replay %t, want %t and %t", applied, replayed, tc.applied, tc.replay)
			}
		})
	}
}

func TestTheFakeHoldsALaunchToItsRoundFence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const issue, pod = "LEGION-208", "uid-pod-1"
	const own, another runtime.RoundOperation = "op-start-1", "op-start-2"
	for name, tc := range map[string]struct {
		mark    func(*Runtime)
		fence   *runtime.RoundFence
		refused bool
		caller  bool
	}{
		"its own mark":            {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, own) }, fence: &runtime.RoundFence{PodUID: pod, Operation: own}},
		"another operation":       {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, another) }, fence: &runtime.RoundFence{PodUID: pod, Operation: own}, refused: true},
		"a launch's own decision": {mark: func(r *Runtime) { r.ScriptRoundMarkedByALaunch(pod) }, fence: &runtime.RoundFence{PodUID: pod, Operation: own}, refused: true},
		"no mark seen, none made": {mark: func(*Runtime) {}, fence: &runtime.RoundFence{}},
		"no mark seen, one made":  {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, own) }, fence: &runtime.RoundFence{}, refused: true},
		"no fence":                {mark: func(r *Runtime) { r.ScriptRoundMarkedWith(pod, another) }},
		"half set":                {mark: func(*Runtime) {}, fence: &runtime.RoundFence{PodUID: pod}, caller: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := NewRuntime()
			r.ScriptIssuePod(issue, pod)
			tc.mark(r)
			_, err := r.Spawn(ctx, runtime.SpawnSpec{Claim: "legion-legion-legion-208-tester", Issue: issue, RoundFence: tc.fence})
			var awaiting *runtime.AwaitingPodRound
			switch {
			case tc.caller:
				if err == nil || errors.As(err, &awaiting) {
					t.Fatalf("the launch under a half-set fence = %v, want a caller's error at once", err)
				}
			case tc.refused:
				if !errors.As(err, &awaiting) {
					t.Fatalf("the launch under a fence that does not hold = %v, want it refused with a wait", err)
				}
			case err != nil:
				t.Fatalf("the launch under a fence that holds = %v, want it carried out", err)
			}
		})
	}
}
