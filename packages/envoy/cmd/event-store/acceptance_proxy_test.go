//go:build eventstorelive

package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// acceptanceProxy stands in front of both replicas with one fault mode: it refuses bus inserts,
// holds one before forwarding it, or holds the answer of one ClickHouse took.
type acceptanceProxy struct {
	mu      sync.Mutex
	targets [2]*url.URL
	mode    string
	reached chan struct{}
	release chan struct{}
	last    int
	served  [2]int
}

func (p *acceptanceProxy) set(mode string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.release != nil {
		close(p.release)
	}
	p.mode = mode
	p.reached = make(chan struct{}, 1)
	p.release = make(chan struct{})
	return p.reached
}

func (p *acceptanceProxy) retarget(replica int, target *url.URL) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.targets[replica] = target
}

func (p *acceptanceProxy) targetOf(replica int) *url.URL {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.targets[replica]
}

// lastReplica is the replica the writer sent its latest insert to: the one it writes. Setup also
// reads the other replica's checkpoint.
func (p *acceptanceProxy) lastReplica() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// servedBy is how many requests the writer has sent to replica.
func (p *acceptanceProxy) servedBy(replica int) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.served[replica]
}

func (p *acceptanceProxy) replica(index int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(index, w, r) })
}

// caseOutput copies the writer processes' output to the test's own and to the file of the case
// that runs, so a process that outlives its case logs into the next one. Write never fails, so no
// process blocks on a full pipe.
type caseOutput struct {
	mu   sync.Mutex
	file *os.File
}

func (o *caseOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = os.Stdout.Write(data)
	if o.file != nil {
		_, _ = o.file.Write(data)
	}
	return len(data), nil
}

// begin makes path the current case's file. The file must not exist: no run writes over a log.
func (o *caseOutput) begin(path string) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_ = o.file.Close()
	}
	o.file = file
	return nil
}

// note writes line to the current case's file alone.
func (o *caseOutput) note(line string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_, _ = fmt.Fprintln(o.file, line)
	}
}

func (o *caseOutput) close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.file != nil {
		_ = o.file.Close()
		o.file = nil
	}
}

func (p *acceptanceProxy) serve(index int, w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("query")
	isBus := strings.HasPrefix(query, "INSERT INTO events.bus ")
	p.mu.Lock()
	mode, ch, release, endpoint := p.mode, p.reached, p.release, *p.targets[index]
	if strings.HasPrefix(query, "INSERT ") {
		p.last = index
	}
	p.served[index]++
	p.mu.Unlock()
	if mode == "refuse-bus" && isBus {
		http.Error(w, "insert refused", http.StatusServiceUnavailable)
		return
	}
	if (mode == "before" || mode == "before-refuse") && isBus {
		select {
		case ch <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		if mode == "before-refuse" {
			http.Error(w, "held insert refused", http.StatusServiceUnavailable)
		}
		return
	}
	endpoint.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint.String(), r.Body)
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	req.Header = r.Header.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	if mode == "after" && isBus && resp.StatusCode == http.StatusOK {
		select {
		case ch <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
		return
	}
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}
