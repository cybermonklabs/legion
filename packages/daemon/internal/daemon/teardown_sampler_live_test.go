//go:build e2e

// DIAGNOSTIC, not for merge: samples the stack of the goroutine that runs a test's cleanups, so a
// run's log names which cleanup each second of its teardown went to.
package daemon

import (
	"bytes"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

// startTeardownSampler must run on the test's own goroutine (a deferred call of the test
// function): the cleanups run on that goroutine after the test function returns. It prints a
// TEARDOWN-SAMPLE line to stderr whenever the top frames of that goroutine change, and the
// returned stop ends the sampler.
func startTeardownSampler() (stop func()) {
	own := make([]byte, 64)
	own = own[:runtime.Stack(own, false)]
	id := strings.Fields(string(own))[1]
	header := []byte("goroutine " + id + " [")
	done, finished := make(chan struct{}), make(chan struct{})
	started := time.Now()
	go func() {
		defer close(finished)
		last, since, dumped := "", time.Now(), false
		buf := make([]byte, 64<<20)
		for {
			select {
			case <-done:
				fmt.Fprintf(os.Stderr, "TEARDOWN-SAMPLE +%.2fs end\n", time.Since(started).Seconds())
				return
			case <-time.After(100 * time.Millisecond):
			}
			all := buf[:runtime.Stack(buf, true)]
			at := bytes.Index(all, header)
			if at < 0 {
				continue
			}
			block := all[at:]
			if end := bytes.Index(block, []byte("\n\n")); end >= 0 {
				block = block[:end]
			}
			var frames []string
			for _, line := range strings.Split(string(block), "\n")[1:] {
				if line == "" || strings.HasPrefix(line, "\t") {
					continue
				}
				name := line
				if i := strings.LastIndex(name, "("); i > 0 {
					name = name[:i]
				}
				if strings.HasPrefix(name, "runtime.") || strings.HasPrefix(name, "internal/") ||
					strings.HasPrefix(name, "syscall.") || strings.HasPrefix(name, "os.") || strings.HasPrefix(name, "sync.") {
					continue
				}
				frames = append(frames, strings.TrimPrefix(name, "github.com/sjawhar/legion/daemon/internal/"))
				if len(frames) == 6 {
					break
				}
			}
			signature := strings.Join(frames, " < ")
			if signature != last {
				fmt.Fprintf(os.Stderr, "TEARDOWN-SAMPLE +%.2fs %s\n", time.Since(started).Seconds(), signature)
				last, since, dumped = signature, time.Now(), false
			}
			if !dumped && strings.HasPrefix(signature, "daemon.(*daemon).stop") && time.Since(since) > 3*time.Second {
				dumped = true
				dumpDaemonGoroutines(all, header)
			}
		}
	}()
	return func() {
		close(done)
		<-finished
		if path := os.Getenv("LEGION_E2E_DAEMON_LOG"); path != "" {
			if data, err := os.ReadFile(path); err == nil {
				for _, line := range strings.Split(string(data), "\n") {
					if strings.Contains(line, "stopped waiting") || strings.Contains(line, "legion daemon stop") {
						fmt.Fprintf(os.Stderr, "TEARDOWN-DAEMON-LOG %s\n", line)
					}
				}
			}
		}
	}
}

// dumpDaemonGoroutines prints every goroutine whose stack holds a frame of this module's own
// packages, but the cleanup goroutine (header) itself, one line per frame.
func dumpDaemonGoroutines(all, header []byte) {
	for _, block := range strings.Split(string(all), "\n\n") {
		if strings.HasPrefix(block, string(header)) || !strings.Contains(block, "github.com/sjawhar/legion/") ||
			strings.Contains(block, "startTeardownSampler") {
			continue
		}
		lines := strings.Split(block, "\n")
		fmt.Fprintf(os.Stderr, "TEARDOWN-GOROUTINE %s\n", lines[0])
		for _, line := range lines[1:] {
			if line != "" && !strings.HasPrefix(line, "\t") {
				fmt.Fprintf(os.Stderr, "TEARDOWN-GOROUTINE   %s\n", line)
			}
		}
	}
}
