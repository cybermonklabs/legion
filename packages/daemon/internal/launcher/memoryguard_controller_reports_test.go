//go:build linux

package launcher

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/memoryguard"
)

func TestControllerPodMemoryGuardReportsTheReadingAndFieldsOfEachKill(t *testing.T) {
	t.Parallel()
	sizes := map[int]uint64{ctlOmp: 2 * guardGiB, ctlEval: 900 * guardMiB, ctlKernel: 700 * guardMiB, ctlCommand: 500 * guardMiB}
	t.Run("two kills", func(t *testing.T) {
		pod := controllerTree(t, sizes)
		rig := useGuardPod(t, pod, nil)
		reported := recordControllerMemoryKills(t)
		m, log := controllerManager()
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		for _, step := range []struct {
			reading uint64
			want    []int
		}{
			{3400 * guardMiB, nil},
			{guardHigh, []int{ctlEval}},
			{3550 * guardMiB, []int{ctlEval, ctlKernel}},
		} {
			pod.setAnon(step.reading)
			rig.tick()
			if kills := rig.signal.kills(); !slices.Equal(kills, step.want) {
				t.Fatalf("at a reading of %d MiB the guard killed %v, want %v; its log:\n%s", step.reading>>20, kills, step.want, rig.log())
			}
		}
		kills, ended := reported(), guardLines(log, "ended ")
		if len(kills) != 2 || len(ended) != 2 {
			t.Fatalf("the guard reported %d kills and wrote %d ended lines, want 2 of each; its log:\n%s", len(kills), len(ended), log.String())
		}
		for i, want := range []struct {
			pid     int
			reading uint64
		}{{ctlEval, guardHigh}, {ctlKernel, 3550 * guardMiB}} {
			k := kills[i]
			if k.PID != want.pid || k.ReadingBytes != want.reading {
				t.Errorf("kill %d reported pid=%d reading=%d, want pid=%d reading=%d", i+1, k.PID, k.ReadingBytes, want.pid, want.reading)
			}
			if k.Rule == "" || k.Sizes == "" || k.WarmUp == "" || k.First == "" {
				t.Errorf("kill %d has unset rule, sizes, warm_up or first: %+v", i+1, k)
			}
			fields, _, hasExecutable := strings.Cut(ended[i], ` executable="`)
			if !hasExecutable {
				t.Errorf("the guard's ended line %q is missing the quoted executable field", ended[i])
			}
			for _, want := range []string{fmt.Sprintf("pid=%d", k.PID), fmt.Sprintf("reading=%d", k.ReadingBytes),
				"rule=" + k.Rule, "sizes=" + k.Sizes, "warm_up=" + k.WarmUp, "first=" + k.First} {
				if !slices.Contains(strings.Fields(fields), want) {
					t.Errorf("the guard's ended line %q is missing %q", ended[i], want)
				}
			}
		}
		if started, off := guardLines(log, "started "), guardLines(log, "off "); len(started) != 1 || len(off) != 0 {
			t.Errorf("the controller logged %q and %q, want one started line and no off line", started, off)
		}
	})
	t.Run("the first reading is above the mark", func(t *testing.T) {
		pod := controllerTree(t, sizes)
		rig := useGuardPod(t, pod, nil)
		m, log := controllerManager()
		serveControllerGuard(t, m, &pidGuard{})
		rig.started()
		pod.setAnon(3700 * guardMiB)
		rig.tick()
		if kills := rig.signal.kills(); !slices.Equal(kills, []int{ctlEval}) {
			t.Fatalf("the guard killed %v, want [%d]; its log:\n%s", kills, ctlEval, rig.log())
		}
		ended := guardLines(log, "ended ")
		if len(ended) != 1 || !strings.Contains(ended[0], fmt.Sprintf("ended pid=%d ", ctlEval)) ||
			!strings.Contains(ended[0], fmt.Sprintf(" reading=%d ", 3700*guardMiB)) {
			t.Errorf("the guard wrote %q, want one ended line for pid %d at 3700 MiB", ended, ctlEval)
		}
	})
	t.Run("off outside the container's first process", func(t *testing.T) {
		useContainerInit(t, false)
		m, log := controllerManager()
		serveControllerGuard(t, m, &pidGuard{})
		if off := guardLines(log, "off "); len(off) != 1 || !strings.Contains(off[0], "not the container's first process") {
			t.Errorf("the controller logged %q, want one off line for a non-first process", off)
		}
	})
}

func recordControllerMemoryKills(t *testing.T) func() []memoryguard.Kill {
	t.Helper()
	var mu sync.Mutex
	var kills []memoryguard.Kill
	wrapMemoryGuard(t, func(built func(memoryguard.Config) *memoryguard.Guard) func(memoryguard.Config) *memoryguard.Guard {
		return func(cfg memoryguard.Config) *memoryguard.Guard {
			sink := cfg.Sink
			cfg.Sink = func(k memoryguard.Kill) {
				mu.Lock()
				kills = append(kills, k)
				mu.Unlock()
				if sink != nil {
					sink(k)
				}
			}
			return built(cfg)
		}
	})
	return func() []memoryguard.Kill {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(kills)
	}
}
