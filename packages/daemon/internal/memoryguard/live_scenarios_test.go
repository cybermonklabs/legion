//go:build linux

package memoryguard

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestMemoryGuardEndsTheGrowerAtTheMarkAndNamesItsProcesses(t *testing.T) {
	pod := newFakePod(t)
	const spared = 512 * mib
	const growerPID, mark, firstBand = 500, 3500 * mib, 3100 * mib
	const smallCount = 20
	sizes := map[int]uint64{fakeSelf: spared, 300: 200 * mib, 301: 400 * mib, 302: 800 * mib}
	pod.addSelf(fakeProcess{args: []string{"memoryguard.test"}, anon: spared})
	for _, pid := range []int{300, 301, 302} {
		pod.add(fakeProcess{pid: pid, ppid: 1, args: []string{"python3", "-c", "hold"}, anon: sizes[pid]})
	}
	for pid := 400; pid < 400+smallCount; pid++ {
		pod.add(fakeProcess{pid: pid, ppid: 1, args: []string{"python3", "-c", "small"}, anon: liveSmallBytes})
	}
	grower := fakeProcess{pid: growerPID, ppid: 1, args: []string{"memoryguard.test", "-test.run=^TestMemoryGuardLiveSandbox$"}, anon: liveGrowStep}
	pod.add(grower)
	pod.setAnon(2000 * mib)
	h := newHarness(t, pod, func(table *Table) map[int]Class {
		classes := make(map[int]Class)
		for _, p := range table.Processes() {
			classes[p.PID] = Class{Role: liveRole, Protected: p.PID == fakeSelf}
		}
		return classes
	})
	h.signal.onKill = exitFreeing(pod, 0)
	h.run()
	if started := h.log.with("started "); len(started) != 1 || !strings.Contains(started[0], fmt.Sprintf(" act_percent=%d ", harnessStart.ActPercent)) {
		t.Fatalf("the guard wrote %q, want one started line at %d percent", started, harnessStart.ActPercent)
	}
	pod.resize(&grower, grower.anon+liveGrowStep)
	readAndTick(h, 2200*mib)
	pod.resize(&grower, grower.anon+liveGrowStep)
	readAndTick(h, firstBand)
	bandAt, bandGrowerSize := stamp(h.clock.Now()), grower.anon
	pod.resize(&grower, grower.anon+liveGrowStep)
	readAndTick(h, 3300*mib)
	h.requireKilled()
	pod.resize(&grower, grower.anon+liveGrowStep)
	markAt := h.clock.Now().Add(h.pending.d)
	readAndTick(h, mark)
	h.requireKilled(growerPID)
	kill := h.killed()[0]
	if took := kill.At.Sub(markAt); kill.ReadingBytes != mark || took < 0 || took > harnessStart.Interval {
		t.Errorf("the first kill reported reading=%d at %s, want reading=%d within %s after the reading at %s", kill.ReadingBytes, kill.At, mark, harnessStart.Interval, markAt)
	}
	readAndTick(h, 2800*mib)

	lines := processesLines(t, h)
	for _, line := range lines {
		if line.named != len(line.processes) {
			t.Errorf("the %s scan reports named=%d but lists %d processes", line.trigger, line.named, len(line.processes))
		}
	}
	band, afterKill := withTrigger(lines, triggerBand), withTrigger(lines, triggerKill)
	if len(band) != 1 || band[0].reading != firstBand || band[0].at != bandAt {
		t.Fatalf("the band's process reports are %+v, want the single scan at reading %d at %s", band, firstBand, bandAt)
	}
	if len(afterKill) != 1 || afterKill[0].reading != mark {
		t.Fatalf("the kill's process reports are %+v, want one at reading %d", afterKill, mark)
	}
	ended, all := h.log.with("ended "), h.log.all()
	if len(ended) != 1 || !strings.Contains(ended[0], fmt.Sprintf("ended pid=%d ", growerPID)) ||
		slices.Index(all, ended[0]) >= slices.Index(all, afterKill[0].line) {
		t.Errorf("the guard did not log grower %d ending before its kill scan: %q", growerPID, all)
	}

	bandSizes := maps.Clone(sizes)
	bandSizes[growerPID] = bandGrowerSize
	for _, sample := range []struct {
		line processesRead
		want map[int]uint64
	}{{band[0], bandSizes}, {afterKill[0], sizes}} {
		seen := make(map[int]uint64)
		var namedBytes uint64
		for _, p := range sample.line.processes {
			if p.PID >= 400 && p.PID < 400+smallCount {
				t.Errorf("the %s scan named small pid %d", sample.line.trigger, p.PID)
			}
			if p.Role == nil || *p.Role != liveRole {
				t.Errorf("the %s scan's pid %d has role %v, want %q", sample.line.trigger, p.PID, p.Role, liveRole)
			}
			seen[p.PID] = p.Size
			namedBytes += p.Size
		}
		for pid, size := range sample.want {
			if got, ok := seen[pid]; !ok || got != size {
				t.Errorf("the %s scan reported size %d for pid %d (named=%t), want %d", sample.line.trigger, got, pid, ok, size)
			}
		}
		if sample.line.restCount < smallCount || sample.line.restBytes < smallCount*liveSmallBytes {
			t.Errorf("the %s scan's rest has %d processes of %d bytes, want at least %d processes of %d bytes", sample.line.trigger, sample.line.restCount, sample.line.restBytes, smallCount, smallCount*liveSmallBytes)
		}
		wantTotal := roleSum{Count: len(sample.line.processes) + sample.line.restCount, Bytes: namedBytes + sample.line.restBytes}
		if count := len(sample.want) + smallCount; wantTotal.Count != count {
			t.Errorf("the %s scan counted %d processes, want %d", sample.line.trigger, wantTotal.Count, count)
		}
		if total := sample.line.roles[liveRole]; total != wantTotal || len(sample.line.roles) != 1 || sample.line.noRole != (roleSum{}) {
			t.Errorf("the %s scan reported role sums %v and no-role %+v, want %q = %+v alone", sample.line.trigger, sample.line.roles, sample.line.noRole, liveRole, wantTotal)
		}
	}
}

func TestMemoryGuardStopsThenEndsTheGrowerAtTheSinceStopMark(t *testing.T) {
	pod := newFakePod(t)
	grower := stepCommand(300, 100*mib)
	pod.add(agent(3*gib), grower)
	h := afterGiveUp(t, pod, protect("tester", 100), nil)
	h.requireKilled()
	pod.resize(&grower, 100*mib+oneStep)
	readAndTick(h, 3500*mib+oneStep)
	h.requireKilled(grower.pid)
	requireSinceStopKill(h, 0, grower.pid, 100*mib+oneStep, 3500*mib+oneStep)
}
