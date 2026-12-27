//go:build catchupload

package loadrun

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"
)

var plainCatchStops = flag.Duration("plain.catch-stops", 0, "how long a publish of a copy waits before the goroutines of all three servers are written to a file each, again every 250 ms while it waits, at most 3 times for one stop and 300 in all; 0 writes none. A dump halts a server for a moment, so a run that is judged leaves it at 0")

// plainOutstanding is every publish of a copy that has no answer yet, by when it was sent.
type plainOutstanding struct {
	mu   sync.Mutex
	sent map[string]time.Time
}

func (o *plainOutstanding) begin(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sent == nil {
		o.sent = map[string]time.Time{}
	}
	o.sent[id] = time.Now()
}

func (o *plainOutstanding) end(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.sent, id)
}

func (o *plainOutstanding) oldest() (wait time.Duration, count int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, sent := range o.sent {
		wait = max(wait, time.Since(sent))
	}
	return wait, len(o.sent)
}

// catchStops writes what the servers do, but for the goroutines of idle connections, while a publish
// waits longer than plain.catch-stops. The first lines of a file say in which phase, and how long the
// oldest publish had waited.
func (r *plainRun) catchStops() {
	if *plainCatchStops == 0 {
		return
	}
	dump := func(n int, i int, wait time.Duration, count int) {
		file, err := os.Create(r.artifact(fmt.Sprintf("stop-%03d-%s-%s.txt", n, time.Now().UTC().Format("150405.000"), plainMember(i))))
		if err != nil {
			return
		}
		defer func() { _ = file.Close() }()
		_, _ = fmt.Fprintf(file, "phase %s\noldest publish %s, %d without an answer\n\n", *r.phase.Load(), wait, count)
		client := http.Client{Timeout: 10 * time.Second}
		response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/debug/pprof/goroutine?debug=2", r.cluster.profile[i]))
		if err != nil {
			_, _ = fmt.Fprintln(file, err)
			return
		}
		defer func() { _ = response.Body.Close() }()
		stacks, err := io.ReadAll(response.Body)
		out := bufio.NewWriter(file)
		idle := 0
		for stack := range bytes.SplitSeq(stacks, []byte("\n\n")) {
			if bytes.Contains(stack, []byte("internal/poll.(*FD).Read(")) || bytes.Contains(stack, []byte("sync.(*Cond).Wait(")) {
				idle++
				continue
			}
			_, _ = fmt.Fprintf(out, "%s\n\n", stack)
		}
		_, _ = fmt.Fprintf(out, "%d goroutines that wait for a client's bytes or for something to send are left out (%v)\n", idle, err)
		_ = out.Flush()
	}
	go func() {
		inStop := 0
		for n := 0; n < 300 && r.ctx.Err() == nil; {
			time.Sleep(50 * time.Millisecond)
			wait, count := r.outstanding.oldest()
			if wait < *plainCatchStops {
				inStop = 0
				continue
			}
			if inStop == 3 {
				continue
			}
			inStop++
			n++
			var dumps sync.WaitGroup
			for i := range r.cluster.profile {
				dumps.Go(func() { dump(n, i, wait, count) })
			}
			dumps.Wait()
			r.event("a publish had waited %s, %d without an answer: the servers' goroutines are in stop-%03d", wait.Round(time.Millisecond), count, n)
			time.Sleep(200 * time.Millisecond)
		}
	}()
}
