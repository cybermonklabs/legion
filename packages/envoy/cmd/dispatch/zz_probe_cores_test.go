package main

// PROBE ONLY (INFRA-9347 twobuild probe branch; never merged).

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const probeClockTicks = 100

func init() {
	if os.Getenv("TEST_SRCDIR") == "" || os.Getenv("DISPATCH_PROBE_CORES_OFF") != "" {
		return
	}
	go probeCores()
}

type probeProc struct {
	ppid  int
	comm  string
	ticks int64
}

func probeReadProcs() map[int]probeProc {
	out := map[int]probeProc{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return out
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + entry.Name() + "/stat")
		if err != nil {
			continue
		}
		text := string(raw)
		open, closing := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
		if open < 0 || closing < open || closing+2 > len(text) {
			continue
		}
		fields := strings.Fields(text[closing+2:])
		if len(fields) < 15 {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		var ticks int64
		for _, k := range []int{11, 12, 13, 14} {
			v, _ := strconv.ParseInt(fields[k], 10, 64)
			ticks += v
		}
		out[pid] = probeProc{ppid: ppid, comm: text[open+1 : closing], ticks: ticks}
	}
	return out
}

func probeTree(procs map[int]probeProc, root int) (int64, int) {
	children := map[int][]int{}
	for pid, p := range procs {
		children[p.ppid] = append(children[p.ppid], pid)
	}
	var sum int64
	n := 0
	stack := []int{root}
	for len(stack) > 0 {
		pid := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if p, ok := procs[pid]; ok {
			sum += p.ticks
			n++
		}
		stack = append(stack, children[pid]...)
	}
	return sum, n
}

func probeMachineBusy() int64 {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return 0
	}
	line, _, _ := strings.Cut(string(raw), "\n")
	fields := strings.Fields(line)
	var busy int64
	for k, f := range fields {
		if k == 0 || k == 4 || k == 5 {
			continue
		}
		if k > 8 {
			break
		}
		v, _ := strconv.ParseInt(f, 10, 64)
		busy += v
	}
	return busy
}

func probeCores() {
	parent := os.Getppid()
	procs := probeReadProcs()
	grand := procs[parent].ppid
	cpuMax, _ := os.ReadFile("/sys/fs/cgroup/cpu.max")
	_, _ = fmt.Fprintf(os.Stderr, "PROBE %s coresinfo 0 sampler | self=%d parent=%d(%s) grand=%d(%s) ncpu=%d cpu.max=%q shard=%s visible=%d\n",
		time.Now().UTC().Format("15:04:05.000"), os.Getpid(), parent, procs[parent].comm, grand, procs[grand].comm,
		runtime.NumCPU(), strings.TrimSpace(string(cpuMax)), os.Getenv("TEST_SHARD_INDEX"), len(procs))
	prevAt := time.Now()
	prev1, _ := probeTree(procs, parent)
	prev2, _ := probeTree(procs, grand)
	prevM := probeMachineBusy()
	for {
		time.Sleep(time.Second)
		procs = probeReadProcs()
		at := time.Now()
		t1, n1 := probeTree(procs, parent)
		t2, n2 := probeTree(procs, grand)
		m := probeMachineBusy()
		secs := at.Sub(prevAt).Seconds()
		c1 := float64(t1-prev1) / probeClockTicks / secs
		c2 := float64(t2-prev2) / probeClockTicks / secs
		cm := float64(m-prevM) / probeClockTicks / secs
		_, _ = fmt.Fprintf(os.Stderr, "PROBE %s cores %.3f sampler | t1=%.3f n1=%d t2=%.3f n2=%d m=%.3f dt=%.3f\n",
			at.UTC().Format("15:04:05.000"), max(c1, 0), c1, n1, c2, n2, cm, secs)
		prevAt, prev1, prev2, prevM = at, t1, t2, m
	}
}

func probeShutdownLog(t *testing.T, p *dispatchProcess) {
	out := p.Output.String()
	i := strings.LastIndex(out, `msg="dispatch: shutting down"`)
	now := time.Now().UTC().Format("15:04:05.000")
	if i < 0 {
		tail := out
		if len(tail) > 300 {
			tail = tail[len(tail)-300:]
		}
		_, _ = fmt.Fprintf(os.Stderr, "PROBE %s shutlog 0 %s | NO shutting-down line; tail %q\n", now, t.Name(), tail)
		return
	}
	start := strings.LastIndexByte(out[:i], '\n') + 1
	for k, line := range strings.Split(strings.TrimRight(out[start:], "\n"), "\n") {
		if k >= 80 {
			break
		}
		if len(line) > 260 {
			line = line[:260]
		}
		_, _ = fmt.Fprintf(os.Stderr, "PROBE %s shutlog 0 %s | %s\n", now, t.Name(), line)
	}
}
