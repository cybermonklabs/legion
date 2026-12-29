package main

// PROBE ONLY (INFRA-9347 twobuild profile probe; never merged).

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/pprof"
	"strings"
	"testing"
	"time"
)

var probePprofListening = regexp.MustCompile(`msg="dispatch: pprof listening" addr=(127\.0\.0\.1:[0-9]+)`)

func probeStamp() string { return time.Now().UTC().Format("15:04:05.000") }

// probeProfiles saves back-to-back 6 s CPU profiles of each process, and one CPU profile of the
// test binary, from now until the test ends, into the test's undeclared outputs.
func probeProfiles(t *testing.T, names []string, processes ...*dispatchProcess) {
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		fmt.Fprintf(os.Stderr, "PROBE %s pprof: no TEST_UNDECLARED_OUTPUTS_DIR\n", probeStamp())
		return
	}
	test := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{}, len(processes))
	started := 0
	for i, p := range processes {
		m := probePprofListening.FindStringSubmatch(p.Output.String())
		if m == nil {
			fmt.Fprintf(os.Stderr, "PROBE %s pprof %s %s: no pprof listener in its output\n", probeStamp(), test, names[i])
			continue
		}
		started++
		go func(name, addr string) {
			defer func() { done <- struct{}{} }()
			for k := 0; ctx.Err() == nil; k++ {
				began := probeStamp()
				request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/debug/pprof/profile?seconds=6", nil)
				if err != nil {
					return
				}
				response, err := http.DefaultClient.Do(request)
				if err != nil {
					fmt.Fprintf(os.Stderr, "PROBE %s pprof %s %s %02d: %v\n", probeStamp(), test, name, k, err)
					return
				}
				body, err := io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil || response.StatusCode != http.StatusOK {
					fmt.Fprintf(os.Stderr, "PROBE %s pprof %s %s %02d: status %d, %v\n", probeStamp(), test, name, k, response.StatusCode, err)
					return
				}
				file := filepath.Join(dir, fmt.Sprintf("pprof-%s-%s-%02d.pb.gz", test, name, k))
				if err := os.WriteFile(file, body, 0o644); err != nil {
					fmt.Fprintf(os.Stderr, "PROBE %s pprof %s %s %02d: write: %v\n", probeStamp(), test, name, k, err)
					return
				}
				fmt.Fprintf(os.Stderr, "PROBE %s pprof %s %s %02d %s..%s %d bytes\n", probeStamp(), test, name, k, began, probeStamp(), len(body))
			}
		}(names[i], m[1])
	}
	self, err := os.Create(filepath.Join(dir, "pprof-"+test+"-testbinary.pb.gz"))
	selfOn := err == nil && pprof.StartCPUProfile(self) == nil
	fmt.Fprintf(os.Stderr, "PROBE %s pprof %s testbinary from here: %v\n", probeStamp(), test, selfOn)
	t.Cleanup(func() {
		if selfOn {
			pprof.StopCPUProfile()
			_ = self.Close()
			fmt.Fprintf(os.Stderr, "PROBE %s pprof %s testbinary to here\n", probeStamp(), test)
		}
		cancel()
		for range started {
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				return
			}
		}
	})
}
