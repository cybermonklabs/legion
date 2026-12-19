//go:build linux || darwin

package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/testwait/stallwait"
)

// A reader of the spec files reads one tree: the files as they were before a run of print or as
// the run leaves them, never a mix of the two, since it opens the
// directory one time and reads each file through it. The test reads a directory of 40 spec files
// again and again while another goroutine exchanges it with a directory of the same names and
// other texts, as print does, and requires each read to hold the texts of one of the two. Each of
// eight parallel subtests makes at least 250 ordinary reads over two directories and an independent
// exchanger of its own, passing only after both content states have been observed. A read that holds
// neither tree fails at once. The writer is stopped and joined before its directories are removed,
// and each subtest reports its actual counts, including on failure. The group then logs their sum.
func TestAReaderReadsTheTreeBeforeAnExchangeOrAfterIt(t *testing.T) {
	t.Parallel()
	const files, trees, reads = 40, 8, 250
	var mu sync.Mutex
	var allExchanges int64
	var allSamples int
	allReads := map[string]int{}
	t.Run("trees", func(t *testing.T) {
		for tree := range trees {
			t.Run(fmt.Sprintf("tree %d", tree+1), func(t *testing.T) {
				t.Parallel()
				root := t.TempDir()
				dir, other := filepath.Join(root, "spec"), filepath.Join(root, "other")
				for _, d := range []struct{ path, text string }{{dir, "old"}, {other, "new"}} {
					if err := os.MkdirAll(d.path, 0o755); err != nil {
						t.Fatal(err)
					}
					for i := range files {
						writeFile(t, filepath.Join(d.path, fmt.Sprintf("x-%02d.yaml", i)), []byte(d.text+"\n"))
					}
				}
				ctx := testwait.Context(t)
				var stop atomic.Bool
				done := make(chan struct{})
				writerErrors := make(chan error, 1)
				var exchanges atomic.Int64
				seen := map[string]int{}
				sampleCount := 0
				launched, reported := false, false
				finish := func() {
					stop.Store(true)
					joined := !launched
					defer func() {
						if reported {
							return
						}
						reported = true
						mu.Lock()
						allExchanges += exchanges.Load()
						allSamples += sampleCount
						for read, n := range seen {
							allReads[read] += n
						}
						mu.Unlock()
						t.Logf("%d exchanges; the reads: %v; %d reads; writer joined: %t", exchanges.Load(), seen, sampleCount, joined)
					}()
					if launched {
						if t.Failed() {
							_, joined = testwait.Within(done, testwait.CleanupShare)
							if !joined {
								t.Errorf("the exchange writer did not stop after its release")
							}
						} else {
							testwait.Receive(t, "the exchange writer to stop", done)
							joined = true
						}
					}
					select {
					case err := <-writerErrors:
						t.Errorf("exchange: %v", err)
					default:
					}
				}
				t.Cleanup(finish)
				go func() {
					defer close(done)
					for !stop.Load() {
						if err := (osFileSystem{}).exchange(other, dir); err != nil {
							writerErrors <- err
							return
						}
						exchanges.Add(1)
					}
				}()
				launched = true
				gaveUp := false
				for {
					set, err := readSet(io.Discard, dir)
					sampleCount++
					if err != nil {
						seen["an error: "+err.Error()]++
						t.Fatalf("a read held a tree that never was: %v", seen)
					}
					texts := map[string]int{}
					for _, content := range set.Files {
						texts[string(content)]++
					}
					switch {
					case len(set.Files) != files:
						seen[fmt.Sprintf("%d files", len(set.Files))]++
						t.Fatalf("a read held a tree that never was: %v", seen)
					case texts["old\n"] == files:
						seen["the tree before"]++
					case texts["new\n"] == files:
						seen["the tree after"]++
					default:
						seen["a mix of the two trees"]++
						t.Fatalf("a read held a tree that never was: %v", seen)
					}
					select {
					case err := <-writerErrors:
						t.Fatalf("exchange: %v", err)
					default:
					}
					if ctx.Err() != nil {
						stallwait.NoteGaveUp(t)
						t.Fail()
						gaveUp = true
						break
					}
					if sampleCount >= reads && seen["the tree before"] > 0 && seen["the tree after"] > 0 {
						break
					}
				}
				finish()
				if seen["the tree before"] == 0 || seen["the tree after"] == 0 {
					t.Fatalf("the reads saw no exchange, so the test cannot see a mix: %v", seen)
				}
				if gaveUp {
					t.Fatalf("the reads did not finish before the test's give-up: %d reads (minimum %d); the reads: %v", sampleCount, reads, seen)
				}
				if len(seen) != 2 {
					t.Errorf("a read held a tree that never was: %v", seen)
				}
			})
		}
	})
	t.Logf("%d trees of %d reads in all: %d exchanges; the reads: %v", trees, allSamples, allExchanges, allReads)
}
