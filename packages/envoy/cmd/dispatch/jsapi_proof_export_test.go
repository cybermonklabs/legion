package main

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/jsapitap"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The export of TestJetStreamRequestObservationsKeepTheirSourcesAndCuts (loadtest/envoyload/COUNTERS.md,
// "The own-head proof"): with ENVOY_API_PROOF_DIR set, the test writes its native evidence into that
// directory as it runs, one JSON record a line in apiProofStream and each raw body in a file of its
// own beside it; the line shapes are $defs.export_line of
// loadtest/envoyload/testdata/api-proof-v1.schema.json. The setting belongs to the test process alone:
// no program reads it, and with it unset every sink call below does nothing, so the test runs as it
// does without them. The sinks only record: no sink changes a request, a wait, an expected count or an
// assertion, and none derives a count from the metrics it records.
//
// Each case's record opens at its first sink call and closes when its test ends, whatever ended it,
// with the test's own verdict. Between them each assertion of the case is a named step: a step closes
// passed when the next one opens or the code settles it, and failed when its test failed while it was
// open, a fatal failure among them, since the test then ends with the step still open. A failure
// outside every step is recorded as one of its own. The record of a step names it and its result;
// the failure's text is the one go test -v prints under the test's name.
//
// Each /metrics answer the test reads, from a listener or Dispatch, is kept whole with the times its
// request started and its answer ended: the export puts a recording transport in front of
// http.DefaultClient's, through which listenertest.Listener.Call and dispatchProcess.call read, for
// the test's life. A cut record then names the answer an assertion read, with the recorder samples
// taken around it, and each step's record keeps what the cuts read while it was open served (the
// last few of them): each family's A, R, F and B, cut_valid, the times and the lifetime parts, as
// written, so a step that failed on a cut names the values it failed on and a passing copy of the
// same step names its own. The binaries are hashed as they are built, before cmdtest removes them.
const (
	apiProofDirEnv = "ENVOY_API_PROOF_DIR"
	apiProofStream = "api-proof.jsonl"
)

// apiProofExports holds the export of each running test that started one, by the test's name.
var apiProofExports sync.Map

// apiProofExport is one test's export: the directory, the stream of records, and what the records
// so far name.
type apiProofExport struct {
	root *testing.T
	dir  string

	mu        sync.Mutex
	stream    *os.File
	objects   int
	failures  []string
	cases     map[string]*apiProofCase
	active    *apiProofCase
	responses int
	latest    map[string]apiProofResponse
	recorder  *jsapitap.Recorder
	rig       *liveAPIRig
}

// apiProofCase is the record of one test of the export: the root test's setup, a case's subtest,
// or a subtest nested in a case, which writes into its case. open is the step now open, with
// whether the test had failed when it opened.
type apiProofCase struct {
	export   *apiProofExport
	t        testing.TB
	id       string
	nested   bool
	started  time.Time
	open     string
	openedAt time.Time
	failedAt bool
	failed   bool
	entry    bool

	hookListener *listenertest.Listener
	hookSeq      uint64

	// stepCuts are the cuts read while the step open was open, the last apiProofStepCuts of them,
	// each with the values it served, and stepCutsRead how many it read; the export holds them
	// under its mutex.
	stepCuts     []map[string]any
	stepCutsRead int
}

// apiProofObject is a file of the export: its path under the export's directory, its size and its
// SHA-256. The run's executor adds the object's storage generation when it stores the file.
type apiProofObject struct {
	Object string `json:"object"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
}

// apiProofResponse is a /metrics answer the recording transport kept.
type apiProofResponse struct {
	Index     int
	Object    *apiProofObject
	Served    map[string]any
	Started   time.Time
	Completed time.Time
}

// apiProofStepCuts is how many of the cuts a step read its assertion record keeps, the last ones:
// a step that polls the metrics reads many, and the last is the one its check read.
const apiProofStepCuts = 4

// startAPIProofExport starts t's export when ENVOY_API_PROOF_DIR is set, and does nothing
// otherwise: it makes the directory, opens the stream, names the two source files of the export by
// their git blob and SHA-256, puts the recording transport in front of http.DefaultClient's, and
// closes it all, with the export's own verdict, when t ends.
func startAPIProofExport(t *testing.T) {
	t.Helper()
	dir := os.Getenv(apiProofDirEnv)
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("make the API proof export %s: %v", dir, err)
	}
	stream, err := os.Create(filepath.Join(dir, apiProofStream))
	if err != nil {
		t.Fatalf("open the API proof export: %v", err)
	}
	export := &apiProofExport{root: t, dir: dir, stream: stream, cases: map[string]*apiProofCase{}, latest: map[string]apiProofResponse{}}
	if _, loaded := apiProofExports.LoadOrStore(t.Name(), export); loaded {
		t.Fatalf("%s started its API proof export twice", t.Name())
	}
	export.write(map[string]any{
		"record":    "export_started",
		"schema":    1,
		"test":      t.Name(),
		"at":        apiProofTime(time.Now()),
		"sources":   apiProofSources(t),
		"catalogue": map[string]any{"series": listenertest.APIMetricNames},
	})
	previous := http.DefaultClient.Transport
	next := previous
	if next == nil {
		next = http.DefaultTransport
	}
	http.DefaultClient.Transport = apiProofTransport{export: export, next: next}
	t.Cleanup(func() {
		http.DefaultClient.Transport = previous
		export.mu.Lock()
		failures := slices.Clone(export.failures)
		objects := export.objects
		export.mu.Unlock()
		export.write(map[string]any{
			"record":      "export_finished",
			"at":          apiProofTime(time.Now()),
			"test_failed": t.Failed(),
			"complete":    len(failures) == 0,
			"failures":    failures,
			"objects":     objects,
		})
		if err := stream.Close(); err != nil {
			t.Errorf("close the API proof export: %v", err)
		}
		apiProofExports.Delete(t.Name())
	})
}

// apiProofSources are the two files the export reads its sink calls from, each by its path, its git
// blob hash and its SHA-256, as they stand on disk beside this file.
func apiProofSources(t *testing.T) []map[string]string {
	t.Helper()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("this test binary carries no path for jsapi_proof_export_test.go")
	}
	var sources []map[string]string
	for _, name := range []string{"jsapi_live_test.go", "jsapi_proof_export_test.go"} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(self), name))
		if err != nil {
			t.Fatalf("read %s for the API proof export: %v", name, err)
		}
		blob := sha1.New()
		fmt.Fprintf(blob, "blob %d\x00", len(data))
		blob.Write(data)
		digest := sha256.Sum256(data)
		sources = append(sources, map[string]string{"path": "cmd/dispatch/" + name, "blob": hex.EncodeToString(blob.Sum(nil)), "sha256": hex.EncodeToString(digest[:])})
	}
	return sources
}

// apiProofOf is the record of t in its test's export, made at its first call; nil, whose every
// method does nothing, when the test started no export.
func apiProofOf(t testing.TB) *apiProofCase {
	root, rest, _ := strings.Cut(t.Name(), "/")
	value, ok := apiProofExports.Load(root)
	if !ok {
		return nil
	}
	export := value.(*apiProofExport)
	export.mu.Lock()
	if c, ok := export.cases[t.Name()]; ok {
		export.mu.Unlock()
		return c
	}
	c := &apiProofCase{export: export, t: t, id: "setup", started: time.Now()}
	if rest != "" {
		parts := strings.Split(rest, "/")
		c.id, c.nested = parts[0], len(parts) > 2
		if c.id == "J5_J6" {
			c.id = "counts_off"
		}
	}
	export.cases[t.Name()] = c
	export.active = c
	export.mu.Unlock()
	record := map[string]any{"record": "case_started", "case": c.id, "test": t.Name(), "nested": c.nested, "started_at": apiProofTime(c.started)}
	if !c.nested && rest != "" {
		_, subtest, _ := strings.Cut(rest, "/")
		record["subtest"] = subtest
	}
	export.write(record)
	t.Cleanup(c.finish)
	return c
}

// write appends record to the stream as one line, and fails the test when it cannot.
func (e *apiProofExport) write(record map[string]any) {
	line, err := json.Marshal(record)
	if err == nil {
		e.mu.Lock()
		_, err = e.stream.Write(append(line, '\n'))
		e.mu.Unlock()
	}
	if err != nil {
		e.fail(fmt.Sprintf("write the %v record: %v", record["record"], err))
	}
}

// object writes data to the file name under the export's directory, and is that file.
func (e *apiProofExport) object(name string, data []byte) *apiProofObject {
	path := filepath.Join(e.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.fail(fmt.Sprintf("make the directory of %s: %v", name, err))
		return nil
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		e.fail(fmt.Sprintf("write %s: %v", name, err))
		return nil
	}
	digest := sha256.Sum256(data)
	e.mu.Lock()
	e.objects++
	e.mu.Unlock()
	return &apiProofObject{Object: name, Bytes: len(data), SHA256: hex.EncodeToString(digest[:])}
}

// fail records why the export is incomplete and fails the test: an export failure fails the proof.
func (e *apiProofExport) fail(why string) {
	e.mu.Lock()
	e.failures = append(e.failures, why)
	e.mu.Unlock()
	e.root.Errorf("API proof export: %s", why)
}

// entered opens the case's first step, its setup, at the case's first entry: a helper that two
// cases run enters again and opens nothing. It notes where the rig's listener's event stream stands
// then, so the case's hook reports start there.
func (c *apiProofCase) entered() {
	if c == nil || c.entry {
		return
	}
	c.entry = true
	if c.id == "setup" {
		c.assertion("setup")
	} else {
		c.assertion(strings.TrimPrefix(c.t.Name(), c.export.root.Name()+"/") + ": setup")
	}
	c.export.mu.Lock()
	rig := c.export.rig
	c.export.mu.Unlock()
	if c.nested || rig == nil {
		return
	}
	c.hookListener, c.hookSeq = rig.listener, rig.listener.Control.Seq(c.t)
}

// assertion closes the step open, and opens the step id.
func (c *apiProofCase) assertion(id string) {
	if c == nil {
		return
	}
	c.settled()
	c.open, c.openedAt, c.failedAt = id, time.Now(), c.t.Failed()
}

// settled closes the step open, passed unless the test failed while it was open.
func (c *apiProofCase) settled() {
	if c == nil || c.open == "" {
		return
	}
	c.close(c.t.Failed() && !c.failedAt)
}

// close writes the step open as failed or passed, and leaves no step open.
func (c *apiProofCase) close(failed bool) {
	result := "passed"
	if failed {
		result, c.failed = "failed", true
	}
	c.export.mu.Lock()
	cuts, read := c.stepCuts, c.stepCutsRead
	c.stepCuts, c.stepCutsRead = nil, 0
	c.export.mu.Unlock()
	c.export.write(map[string]any{
		"record":    "assertion",
		"case":      c.id,
		"test":      c.t.Name(),
		"id":        c.open,
		"result":    result,
		"message":   "",
		"opened_at": apiProofTime(c.openedAt),
		"closed_at": apiProofTime(time.Now()),
		"cuts":      cuts,
		"cuts_read": read,
	})
	c.open = ""
}

// noteCut keeps a cut the case read, with the values it served, for the step open now; the
// export's mutex is held.
func (c *apiProofCase) noteCut(cut map[string]any) {
	c.stepCutsRead++
	c.stepCuts = append(c.stepCuts, cut)
	if len(c.stepCuts) > apiProofStepCuts {
		c.stepCuts = slices.Delete(c.stepCuts, 0, 1)
	}
}

// finish closes the case's record when its test ends: a step still open failed, since the test
// ended inside it; a failed test with no failed step, of its own or of a subtest under it, failed
// outside every step.
func (c *apiProofCase) finish() {
	if c.open != "" {
		c.close(true)
	}
	c.export.mu.Lock()
	below := false
	for name, other := range c.export.cases {
		below = below || strings.HasPrefix(name, c.t.Name()+"/") && other.failed
	}
	c.export.mu.Unlock()
	if c.t.Failed() && !c.failed && !below {
		c.open, c.openedAt = "outside every step", c.started
		c.close(true)
	}
	if c.export.recorder != nil && !c.nested && c.id != "setup" {
		c.keepRecorder(c.export.recorder)
	}
	verdict := "passed"
	if c.t.Failed() {
		verdict = "failed"
	}
	c.export.mu.Lock()
	if c.export.active == c {
		c.export.active = nil
		for name := c.t.Name(); c.export.active == nil && strings.Contains(name, "/"); {
			name = name[:strings.LastIndex(name, "/")]
			c.export.active = c.export.cases[name]
		}
	}
	c.export.mu.Unlock()
	c.export.write(map[string]any{
		"record":      "case_finished",
		"case":        c.id,
		"test":        c.t.Name(),
		"nested":      c.nested,
		"finished_at": apiProofTime(time.Now()),
		"verdict":     verdict,
		"skipped":     c.t.Skipped(),
	})
}

// binary hashes the binary at path, a build of program, as it stands before cmdtest removes it.
func (c *apiProofCase) binary(program, build, path string) {
	if c == nil {
		return
	}
	file, err := os.Open(path)
	if err != nil {
		c.export.fail(fmt.Sprintf("open the %s binary %s: %v", program, build, err))
		return
	}
	defer file.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, file)
	if err != nil {
		c.export.fail(fmt.Sprintf("hash the %s binary %s: %v", program, build, err))
		return
	}
	c.export.write(map[string]any{
		"record":                "binary",
		"case":                  c.id,
		"program":               program,
		"build":                 build,
		"bytes":                 size,
		"sha256":                hex.EncodeToString(digest.Sum(nil)),
		"hashed_before_cleanup": true,
		"at":                    apiProofTime(time.Now()),
	})
}

// rig names the test's rig, whose listener each case reads its hook reports from.
func (c *apiProofCase) rig(r *liveAPIRig) {
	if c == nil {
		return
	}
	c.export.mu.Lock()
	c.export.rig = r
	c.export.mu.Unlock()
}

// recorder keeps the requests recorder has seen: the test's own recorder at the end of each case,
// and a subtest's own recorder when that subtest ends, before the recorder closes.
func (c *apiProofCase) recorder(recorder *jsapitap.Recorder) {
	if c == nil {
		return
	}
	if c.id == "setup" {
		c.export.mu.Lock()
		c.export.recorder = recorder
		c.export.mu.Unlock()
		return
	}
	c.t.Cleanup(func() { c.keepRecorder(recorder) })
}

// keepRecorder writes what recorder holds now, each prefix's requests in receive order, as an
// object of the case.
func (c *apiProofCase) keepRecorder(recorder *jsapitap.Recorder) {
	requests := recorder.Requests()
	data, err := json.Marshal(requests)
	if err != nil {
		c.export.fail(fmt.Sprintf("encode the recorder's requests: %v", err))
		return
	}
	counts := make(map[string]int, len(requests))
	for prefix, recorded := range requests {
		counts[prefix] = len(recorded)
	}
	c.export.write(map[string]any{
		"record":   "recorder",
		"case":     c.id,
		"test":     c.t.Name(),
		"at":       apiProofTime(time.Now()),
		"requests": counts,
		"object":   c.export.object(fmt.Sprintf("recorder/%s-%d.json", apiProofFileName(c.t.Name()), time.Now().UnixNano()), data),
	})
}

// cut records the cut an assertion of the case read from the last /metrics answer of base, a
// listener's or Dispatch's URL, with the recorder samples the test took before and after its
// request, by family, and those of the listener's own prefix; a sample the test took none of is nil.
func (c *apiProofCase) cut(base string, before, after, backgroundBefore, backgroundAfter map[string]uint64) {
	if c == nil {
		return
	}
	host := apiProofHost(base)
	c.export.mu.Lock()
	response, ok := c.export.latest[host]
	c.export.mu.Unlock()
	if !ok {
		c.export.fail(fmt.Sprintf("%s read a cut from %s, whose /metrics answer the export never saw", c.t.Name(), host))
		return
	}
	c.export.write(map[string]any{
		"record":                "cut",
		"case":                  c.id,
		"test":                  c.t.Name(),
		"label":                 c.open,
		"source":                "metrics_response",
		"host":                  host,
		"response_index":        response.Index,
		"response":              response.Object,
		"request_started_at":    apiProofTime(response.Started),
		"response_completed_at": apiProofTime(response.Completed),
		"recorder_before":       before,
		"recorder_after":        after,
		"background_before":     backgroundBefore,
		"background_after":      backgroundAfter,
		"served":                response.Served,
	})
}

// cutText records the cuts an in-process registry served as texts, by name, with the independent
// clock readings the test took before and after each of its events.
func (c *apiProofCase) cutText(texts map[string]string, before, after [4]float64) {
	if c == nil {
		return
	}
	objects := make(map[string]*apiProofObject, len(texts))
	served := make(map[string]map[string]any, len(texts))
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		objects[name] = c.export.object(fmt.Sprintf("cuts/%s-%s.prom", apiProofFileName(c.t.Name()), name), []byte(texts[name]))
		served[name] = apiProofServed([]byte(texts[name]))
		c.export.mu.Lock()
		c.noteCut(map[string]any{"text": name, "served": served[name]})
		c.export.mu.Unlock()
	}
	c.export.write(map[string]any{
		"record":        "cut",
		"case":          c.id,
		"test":          c.t.Name(),
		"label":         c.open,
		"source":        "registry_text",
		"texts":         objects,
		"events_before": apiProofSeconds(before[:]),
		"events_after":  apiProofSeconds(after[:]),
		"served":        served,
	})
}

// hostTime records a host clock reading the test took, in Unix seconds.
func (c *apiProofCase) hostTime(label string, seconds float64) {
	if c == nil {
		return
	}
	c.export.write(map[string]any{"record": "host_time", "case": c.id, "test": c.t.Name(), "label": label, "seconds": seconds, "at": apiProofTime(apiProofFromSeconds(seconds))})
}

// native records the native result of a fixture call the listener ran.
func (c *apiProofCase) native(command listenertest.APICommand, result listenertest.APIResult) {
	if c == nil {
		return
	}
	c.export.write(map[string]any{"record": "native_result", "case": c.id, "test": c.t.Name(), "label": c.open, "at": apiProofTime(time.Now()), "command": command, "result": result})
}

// sEvidence retains the independent S input of an assertion: fixture_accepted_publish names the
// scripted fixture map, never an observed server outcome; recorder_requests holds actual reads.
func (c *apiProofCase) sEvidence(source, label string, accepted map[string]uint64) {
	if c == nil {
		return
	}
	var total uint64
	for _, n := range accepted {
		total += n
	}
	c.export.write(map[string]any{"record": "s_evidence", "case": c.id, "test": c.t.Name(), "label": label, "source": source, "accepted": accepted, "accepted_publishes": total})
}

// countsOff records each native row both builds ran, with its native error and the requests the
// recorder saw, counts on and counts off: J5's by cause and client, and the validation, and J6's by
// client and end.
func (c *apiProofCase) countsOff(on, off map[string]liveAPINativeEvidence) {
	if c == nil {
		return
	}
	for _, key := range slices.Sorted(maps.Keys(on)) {
		row, client := "J5", "raw"
		switch {
		case strings.HasPrefix(key, "unclear-"):
			row, client = "J6", strings.Split(key, "-")[1]
		case strings.Contains(key, "/"):
			_, client, _ = strings.Cut(key, "/")
		}
		counted, plain := on[key], off[key]
		effect := func(evidence liveAPINativeEvidence) map[string]any {
			var returned any
			if evidence.Error != "" {
				returned = evidence.Error
			}
			return map[string]any{"returned_error": returned, "wire": fmt.Sprintf("recorded_requests=%d", evidence.Requests)}
		}
		_, inOff := off[key]
		c.export.write(map[string]any{
			"record":             "counts_off_row",
			"case":               row,
			"test":               c.t.Name(),
			"key":                key,
			"client":             client,
			"counts_on":          effect(counted),
			"counts_off":         effect(plain),
			"in_both":            inOff,
			"errors_equal":       inOff && counted.Error == plain.Error,
			"wire_effects_equal": inOff && counted.Requests == plain.Requests,
		})
	}
}

// hookReports records the events listener's control stream holds past the case's last read of it,
// and from its start for a listener the case has not read: each barrier the case reached, released
// or passed, and each native call and API report. The listener must still run.
func (c *apiProofCase) hookReports(listener *listenertest.Listener) {
	if c == nil {
		return
	}
	var after uint64
	if listener == c.hookListener {
		after = c.hookSeq
	}
	host := apiProofHost(listener.URL)
	for _, event := range listener.Control.Events(c.t, after) {
		c.export.write(map[string]any{
			"record":   "hook_report",
			"case":     c.id,
			"test":     c.t.Name(),
			"listener": host,
			"seq":      event.Seq,
			"hook":     cmp.Or(event.Barrier, event.Kind),
			"state":    event.Kind,
			"at":       apiProofTime(time.Now()),
			"event":    event,
		})
		after = max(after, event.Seq)
	}
	c.hookListener, c.hookSeq = listener, after
}

// apiProofTransport is the recording transport: it passes each request to next unchanged, and keeps
// each /metrics answer's body whole, as its reader reads it, with the time the request started and
// the time the reader ended the body.
type apiProofTransport struct {
	export *apiProofExport
	next   http.RoundTripper
}

func (p apiProofTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.Method != http.MethodGet || request.URL.Path != "/metrics" {
		return p.next.RoundTrip(request)
	}
	started := time.Now()
	response, err := p.next.RoundTrip(request)
	p.export.mu.Lock()
	p.export.responses++
	index := p.export.responses
	active := p.export.active
	p.export.mu.Unlock()
	record := map[string]any{"record": "metrics_response", "index": index, "host": request.URL.Host, "request_started_at": apiProofTime(started)}
	if active != nil {
		record["case"], record["test"] = active.id, active.t.Name()
	}
	if err != nil {
		record["error"] = err.Error()
		p.export.write(record)
		return response, err
	}
	record["status"] = response.StatusCode
	response.Body = &apiProofBody{ReadCloser: response.Body, done: func(body []byte, complete bool) {
		completed := time.Now()
		object := p.export.object(fmt.Sprintf("metrics/%06d.prom", index), body)
		served := apiProofServed(body)
		record["response_completed_at"], record["complete"], record["response"], record["served"] = apiProofTime(completed), complete, object, served
		p.export.write(record)
		p.export.mu.Lock()
		p.export.latest[request.URL.Host] = apiProofResponse{Index: index, Object: object, Served: served, Started: started, Completed: completed}
		if active != nil {
			active.noteCut(map[string]any{"response_index": index, "host": request.URL.Host, "served": served})
		}
		p.export.mu.Unlock()
	}}
	return response, nil
}

// apiProofServed is what a /metrics answer serves of the JetStream API bank, as served, for the
// record of a step that read it: by family, the sums of its attempt, answer and raw-refusal samples
// (A, R and F) and its balance B as written, each family with a count or a balance other than 0;
// the cut's timestamp, cut_valid, the lifetime start and each lifetime part as written; and each
// sample whose count is no unsigned integer. It decides nothing about the cut.
func apiProofServed(body []byte) map[string]any {
	type family struct {
		A, R, F uint64
		B       string
	}
	families := map[string]*family{}
	of := func(name string) *family {
		if families[name] == nil {
			families[name] = &family{}
		}
		return families[name]
	}
	served := map[string]any{}
	parts := map[string]string{}
	var unreadable []string
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) != 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		name, labels, _ := strings.Cut(fields[0], "{")
		label := func(key string) string {
			_, rest, ok := strings.Cut(labels, key+`="`)
			if !ok {
				return ""
			}
			value, _, _ := strings.Cut(rest, `"`)
			return value
		}
		count := func() uint64 {
			n, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				unreadable = append(unreadable, strings.TrimSpace(line))
			}
			return n
		}
		switch name {
		case bus.JetStreamAPIAttemptsMetric:
			of(label("family")).A += count()
		case bus.JetStreamAPIAnswersMetric:
			of(label("family")).R += count()
		case bus.JetStreamAPIRawRefusalsMetric:
			of(label("family")).F += count()
		case bus.JetStreamAPIBalanceMetric:
			of(label("family")).B = fields[1]
		case bus.JetStreamAPICutTimestampMetric:
			served["cut_timestamp"] = fields[1]
		case bus.JetStreamAPICutValidMetric:
			served["cut_valid"] = fields[1]
		case metrics.LifetimeStartMetric:
			served["lifetime_start"] = fields[1]
		case metrics.LifetimeIDMetric:
			parts[label("part")] = fields[1]
		}
	}
	kept := map[string]family{}
	for name, f := range families {
		if f.A != 0 || f.R != 0 || f.F != 0 || (f.B != "" && f.B != "0") {
			kept[name] = *f
		}
	}
	served["families"], served["lifetime_parts"] = kept, parts
	if len(unreadable) > 0 {
		served["unreadable"] = unreadable
	}
	return served
}

// apiProofBody is an answer's body that keeps what its reader reads, and hands it on once, at the
// end of the body or at its close, whether or not the reader read it to its end.
type apiProofBody struct {
	io.ReadCloser
	read  bytes.Buffer
	ended bool
	once  sync.Once
	done  func(body []byte, complete bool)
}

func (b *apiProofBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.read.Write(p[:n])
	if err == io.EOF {
		b.ended = true
		b.once.Do(func() { b.done(bytes.Clone(b.read.Bytes()), true) })
	}
	return n, err
}

func (b *apiProofBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { b.done(bytes.Clone(b.read.Bytes()), b.ended) })
	return err
}

// apiProofHost is the host and port of a base URL.
func apiProofHost(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return base
	}
	return parsed.Host
}

// apiProofFileName is a test name as a file name: each separator a dash.
func apiProofFileName(name string) string {
	return strings.NewReplacer("/", "-", " ", "_").Replace(name)
}

// apiProofTime is at in UTC RFC 3339 with nanoseconds.
func apiProofTime(at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano)
}

// apiProofFromSeconds is a reading in Unix seconds as a time.
func apiProofFromSeconds(seconds float64) time.Time {
	whole, fraction := math.Modf(seconds)
	return time.Unix(int64(whole), int64(fraction*1e9))
}

// apiProofSeconds is each reading in Unix seconds with its time.
func apiProofSeconds(readings []float64) []map[string]any {
	out := make([]map[string]any, 0, len(readings))
	for _, seconds := range readings {
		out = append(out, map[string]any{"seconds": seconds, "at": apiProofTime(apiProofFromSeconds(seconds))})
	}
	return out
}
