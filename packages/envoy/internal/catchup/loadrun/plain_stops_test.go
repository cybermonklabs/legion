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

// plainOutstanding is every publish of a copy that has no answer yet, by when it was sent and to which
// stream.
type plainOutstanding struct {
	mu   sync.Mutex
	sent map[string]plainSent
}

type plainSent struct {
	at     time.Time
	stream string
}

// plainWaiting is how long the oldest of count publishes has waited.
type plainWaiting struct {
	oldest time.Duration
	count  int
}

func (o *plainOutstanding) begin(id, stream string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.sent == nil {
		o.sent = map[string]plainSent{}
	}
	o.sent[id] = plainSent{time.Now(), stream}
}

func (o *plainOutstanding) end(id string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.sent, id)
}

// waiting is what waits in all streams together, and in each.
func (o *plainOutstanding) waiting() (all plainWaiting, each map[string]plainWaiting) {
	o.mu.Lock()
	defer o.mu.Unlock()
	each = map[string]plainWaiting{}
	for _, sent := range o.sent {
		wait, in := time.Since(sent.at), each[sent.stream]
		each[sent.stream] = plainWaiting{max(in.oldest, wait), in.count + 1}
		all = plainWaiting{max(all.oldest, wait), all.count + 1}
	}
	return all, each
}

// catchStops writes what the servers do, but for the goroutines of idle connections, while a publish
// waits longer than plain.catch-stops. The first lines of a file say in which phase, and how long the
// oldest publish had waited, with several streams also in each. Each stream has stops of its own, so a
// long one of one stream leaves the next one of another its files.
func (r *plainRun) catchStops() {
	if *plainCatchStops == 0 {
		return
	}
	names := r.config.mail.names()
	dump := func(n int, i int, all plainWaiting, each map[string]plainWaiting) {
		file, err := os.Create(r.artifact(fmt.Sprintf("stop-%03d-%s-%s.txt", n, time.Now().UTC().Format("150405.000"), plainMember(i))))
		if err != nil {
			return
		}
		defer func() { _ = file.Close() }()
		_, _ = fmt.Fprintf(file, "phase %s\noldest publish %s, %d without an answer\n", *r.phase.Load(), all.oldest, all.count)
		if len(names) > 1 {
			for _, stream := range names {
				_, _ = fmt.Fprintf(file, "%s: oldest publish %s, %d without an answer\n", stream, each[stream].oldest, each[stream].count)
			}
		}
		_, _ = fmt.Fprintln(file)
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
		inStop := map[string]int{}
		for n := 0; n < 300 && r.ctx.Err() == nil; {
			time.Sleep(50 * time.Millisecond)
			all, each := r.outstanding.waiting()
			due := false
			for _, stream := range names {
				if each[stream].oldest < *plainCatchStops {
					inStop[stream] = 0
				} else if inStop[stream] < 3 {
					inStop[stream]++
					due = true
				}
			}
			if !due {
				continue
			}
			n++
			var dumps sync.WaitGroup
			for i := range r.cluster.profile {
				dumps.Go(func() { dump(n, i, all, each) })
			}
			dumps.Wait()
			r.event("a publish had waited %s, %d without an answer: the servers' goroutines are in stop-%03d", all.oldest.Round(time.Millisecond), all.count, n)
			time.Sleep(200 * time.Millisecond)
		}
	}()
}
