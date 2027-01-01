package daemon

import (
	"encoding/base64"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func probeLap(t *testing.T, what string, since time.Time) {
	t.Logf("PROBE %s | %s | %.3fs | %s", t.Name(), what, time.Since(since).Seconds(), time.Now().UTC().Format("15:04:05.000"))
}

func probeProcesses() map[string]float64 {
	out := map[string]float64{}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat"))
		if err != nil {
			continue
		}
		s := string(raw)
		open, end := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
		if open < 0 || end < 0 || end+2 > len(s) {
			continue
		}
		fields := strings.Fields(s[end+2:])
		if len(fields) < 15 {
			continue
		}
		var sum float64
		for _, i := range []int{11, 12, 13, 14} {
			v, _ := strconv.ParseFloat(fields[i], 64)
			sum += v
		}
		out[s[open+1:end]+"#"+e.Name()] = sum / 100
	}
	return out
}

func probeFile(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	return strings.ReplaceAll(strings.TrimSpace(string(raw)), "\n", "; ")
}

func probeStart(t *testing.T) {
	began := time.Now()
	procs := probeProcesses()
	stat, pressure := probeFile("/sys/fs/cgroup/cpu.stat"), probeFile("/sys/fs/cgroup/cpu.pressure")
	var self, children syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &self)
	_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children)
	f, err := os.Create(filepath.Join(t.TempDir(), "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		t.Fatal(err)
	}
	parallel := flag.Lookup("test.parallel")
	t.Logf("PROBE start %s GOMAXPROCS %d NumCPU %d test.parallel %v cpu.max %s", time.Now().UTC().Format("15:04:05.000"),
		runtime.GOMAXPROCS(0), runtime.NumCPU(), parallel.Value, probeFile("/sys/fs/cgroup/cpu.max"))
	t.Cleanup(func() {
		pprof.StopCPUProfile()
		_ = f.Close()
		wall := time.Since(began).Seconds()
		var self2, children2 syscall.Rusage
		_ = syscall.Getrusage(syscall.RUSAGE_SELF, &self2)
		_ = syscall.Getrusage(syscall.RUSAGE_CHILDREN, &children2)
		secs := func(a, b syscall.Timeval) float64 {
			return float64(b.Sec-a.Sec) + float64(b.Usec-a.Usec)/1e6
		}
		t.Logf("PROBE end wall %.2fs; test process user %.2fs sys %.2fs; reaped children user %.2fs sys %.2fs", wall,
			secs(self.Utime, self2.Utime), secs(self.Stime, self2.Stime), secs(children.Utime, children2.Utime), secs(children.Stime, children2.Stime))
		t.Logf("PROBE cgroup cpu.stat before: %s", stat)
		t.Logf("PROBE cgroup cpu.stat after: %s", probeFile("/sys/fs/cgroup/cpu.stat"))
		t.Logf("PROBE cgroup cpu.pressure before: %s", pressure)
		t.Logf("PROBE cgroup cpu.pressure after: %s", probeFile("/sys/fs/cgroup/cpu.pressure"))
		after := probeProcesses()
		byComm := map[string]float64{}
		for key, v := range after {
			comm, _, _ := strings.Cut(key, "#")
			byComm[comm] += v - procs[key]
		}
		comms := make([]string, 0, len(byComm))
		for comm := range byComm {
			comms = append(comms, comm)
		}
		slices.SortFunc(comms, func(a, b string) int {
			switch {
			case byComm[a] > byComm[b]:
				return -1
			case byComm[a] < byComm[b]:
				return 1
			}
			return strings.Compare(a, b)
		})
		var lines []string
		for _, comm := range comms {
			if byComm[comm] >= 0.05 {
				lines = append(lines, fmt.Sprintf("%s=%.2fs", comm, byComm[comm]))
			}
		}
		t.Logf("PROBE process CPU during the test (utime+stime+cutime+cstime deltas): %s", strings.Join(lines, " "))
		raw, err := os.ReadFile(f.Name())
		if err != nil {
			t.Logf("PROBE read the profile: %v", err)
			return
		}
		encoded := base64.StdEncoding.EncodeToString(raw)
		var b strings.Builder
		b.WriteString("PPROF-BEGIN\n")
		for len(encoded) > 0 {
			n := min(len(encoded), 120)
			b.WriteString(encoded[:n])
			b.WriteByte('\n')
			encoded = encoded[n:]
		}
		b.WriteString("PPROF-END\n")
		_, _ = os.Stdout.WriteString(b.String())
	})
}
