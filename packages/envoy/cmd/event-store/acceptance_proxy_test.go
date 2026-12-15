//go:build eventstorelive

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

// acceptanceProxy stands in front of both replicas with one fault mode: it refuses bus inserts,
// holds one and drops it ("before") or refuses it ("before-refuse"), holds one and then forwards
// it ("hold"), or holds the answer of one ClickHouse took ("after"). It forwards every other
// request and copies every header of ClickHouse's answer, X-ClickHouse-Server-Display-Name among
// them. An answer the proxy makes itself names no server, so the writer takes even an empty 200
// from it as a failed request.
type acceptanceProxy struct {
	mu      sync.Mutex
	targets [2]*url.URL
	mode    string
	reached chan struct{}
	release chan struct{}
	last    int
	refused int
	events  []proxyEvent
}

// proxyEvent is a SYSTEM SYNC REPLICA the proxy forwarded, with whether ClickHouse answered it
// with success, or a writer_coverage insert ClickHouse took, with its rows.
type proxyEvent struct {
	replica int
	sync    string
	ok      bool
	rows    []insertedCoverage
}

// insertedCoverage is a writer_coverage row as the writer inserts it.
type insertedCoverage struct {
	Stream  string `json:"stream"`
	Replica string `json:"replica"`
	Covered uint64 `json:"covered_through"`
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

// lastReplica is the replica the writer sent its latest insert to: the one it writes, since it
// inserts every coverage row, another replica's too, through the replica it writes.
func (p *acceptanceProxy) lastReplica() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.last
}

// refusals is how many requests the proxy has refused itself.
func (p *acceptanceProxy) refusals() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refused
}

// mark is the number of events recorded so far; the readers below count those recorded after it.
func (p *acceptanceProxy) mark() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.events)
}

// syncs counts the SYNCs of table ("" for any) that the writer sent to replica since mark and
// ClickHouse answered with success (ok) or with a failure.
func (p *acceptanceProxy) syncs(mark, replica int, table string, ok bool) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, event := range p.events[mark:] {
		if event.sync != "" && event.replica == replica && (table == "" || event.sync == table) && event.ok == ok {
			n++
		}
	}
	return n
}

// wroteFor is the last coverage row under key that the writer inserted since mark, if any.
func (p *acceptanceProxy) wroteFor(mark int, key string) (insertedCoverage, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var last insertedCoverage
	found := false
	for _, event := range p.events[mark:] {
		for _, row := range event.rows {
			if row.Replica == key {
				last, found = row, true
			}
		}
	}
	return last, found
}

func (p *acceptanceProxy) replica(index int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { p.serve(index, w, r) })
}

// caseOutput copies the writer processes' output to the test's own and to the file of the case
// that runs, so a process that outlives its case logs into the next one, and keeps the current
// case's copy for contains. Write never fails, so no process blocks on a full pipe.
type caseOutput struct {
	mu   sync.Mutex
	file *os.File
	text bytes.Buffer
}

func (o *caseOutput) Write(data []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, _ = os.Stdout.Write(data)
	o.text.Write(data)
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
	o.text.Reset()
	return nil
}

// contains reports whether the writer processes wrote text since the current case began.
func (o *caseOutput) contains(text string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return bytes.Contains(o.text.Bytes(), []byte(text))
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

func (p *acceptanceProxy) refuse(w http.ResponseWriter, why string) {
	p.mu.Lock()
	p.refused++
	p.mu.Unlock()
	http.Error(w, why, http.StatusServiceUnavailable)
}

// record keeps a forwarded SYNC with its answer, and the rows of a writer_coverage insert
// ClickHouse took.
func (p *acceptanceProxy) record(index int, query string, body []byte, ok bool) {
	event := proxyEvent{replica: index, ok: ok}
	switch {
	case query == "":
		match := syncQuery.FindSubmatch(bytes.TrimSpace(body))
		if match == nil {
			return
		}
		event.sync = string(match[1])
	case strings.HasPrefix(query, "INSERT INTO events.writer_coverage ") && ok:
		for line := range bytes.SplitSeq(body, []byte("\n")) {
			var row insertedCoverage
			if json.Unmarshal(line, &row) == nil {
				event.rows = append(event.rows, row)
			}
		}
	default:
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
}

func (p *acceptanceProxy) serve(index int, w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	query := r.URL.Query().Get("query")
	isBus := strings.HasPrefix(query, "INSERT INTO events.bus ")
	p.mu.Lock()
	mode, ch, release, endpoint := p.mode, p.reached, p.release, *p.targets[index]
	if strings.HasPrefix(query, "INSERT ") {
		p.last = index
	}
	p.mu.Unlock()
	if mode == "refuse-bus" && isBus {
		p.refuse(w, "insert refused")
		return
	}
	if (mode == "before" || mode == "before-refuse" || mode == "hold") && isBus {
		select {
		case ch <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		switch mode {
		case "before-refuse":
			p.refuse(w, "held insert refused")
			return
		case "before":
			return
		}
	}
	endpoint.RawQuery = r.URL.RawQuery
	req, err := http.NewRequestWithContext(r.Context(), r.Method, endpoint.String(), bytes.NewReader(body))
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
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	p.record(index, query, body, resp.StatusCode == http.StatusOK)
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
	_, _ = w.Write(answer)
}
