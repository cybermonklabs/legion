package fakegcs

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxControlBody     = 16 << 10
	maxMetadataBlocked = 16
	maxMetadataTrace   = 256
	maxControlTimeout  = 300000
)

type metadataControl struct {
	mu   sync.Mutex
	gate *metadataGate
}

type metadataGate struct {
	status                                  metadataStatus
	bucket, object                          string
	generation                              int64
	deadline                                time.Time
	opened, changed                         chan struct{}
	timer                                   *time.Timer
	active, sequence                        int
	mismatchGeneration, mismatchTimeCreated string
	mismatchUsed                            bool
}

type metadataStatus struct {
	ID        string          `json:"id"`
	Mode      string          `json:"mode"`
	State     string          `json:"state"`
	Matched   int             `json:"matched"`
	Blocked   int             `json:"blocked"`
	Responded int             `json:"responded"`
	Cancelled int             `json:"cancelled"`
	Trace     []metadataEvent `json:"trace"`
	Overflow  bool            `json:"overflow"`
}

type metadataEvent struct {
	Sequence              int    `json:"sequence"`
	Kind                  string `json:"kind"`
	API                   string `json:"api"`
	Method                string `json:"method"`
	Bucket                string `json:"bucket"`
	Object                string `json:"object"`
	Generation            string `json:"generation"`
	IfGenerationMatch     string `json:"if_generation_match,omitempty"`
	IfMetagenerationMatch string `json:"if_metageneration_match,omitempty"`
	State                 string `json:"state"`
	Status                int    `json:"status,omitempty"`
	ResponseGeneration    string `json:"response_generation,omitempty"`
	ResponseTimeCreated   string `json:"response_time_created,omitempty"`
	InjectedWireFault     bool   `json:"injected_wire_fault,omitempty"`
	WithAuthorization     bool   `json:"with_authorization"`
}

type metadataArm struct {
	ID                  string `json:"id"`
	Bucket              string `json:"bucket"`
	Object              string `json:"object"`
	Generation          string `json:"generation"`
	Mode                string `json:"mode"`
	TimeoutMS           int    `json:"timeout_ms"`
	MismatchGeneration  string `json:"mismatch_generation,omitempty"`
	MismatchTimeCreated string `json:"mismatch_time_created,omitempty"`
}

// ControlHandler serves private metadata gates on a separate loopback listener.
// It must not be mounted on the data listener. Deadlines use wall time, not Options.Now.
func (s *Server) ControlHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil || !net.ParseIP(host).IsLoopback() {
			http.Error(w, "metadata control requires a loopback peer", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/_test/metadata/arm":
			if r.Method == http.MethodPost {
				s.armMetadata(w, r)
				return
			}
		case "/_test/metadata/status", "/_test/metadata/wait":
			if r.Method == http.MethodGet {
				s.metadataStatus(w, r)
				return
			}
		case "/_test/metadata/release":
			if r.Method == http.MethodPost {
				s.releaseMetadata(w, r)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})
}

func decodeObject(w http.ResponseWriter, r *http.Request, limit int64, out any) bool {
	raw, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		http.Error(w, "JSON object exceeds its body bound or cannot be read", http.StatusBadRequest)
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		http.Error(w, "body must be one JSON object", http.StatusBadRequest)
		return false
	}
	keys := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok || keys[key] {
			http.Error(w, "JSON object has an invalid or repeated field", http.StatusBadRequest)
			return false
		}
		keys[key] = true
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			http.Error(w, "JSON object has an invalid value", http.StatusBadRequest)
			return false
		}
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		http.Error(w, "body must be one JSON object", http.StatusBadRequest)
		return false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		http.Error(w, "body must hold nothing after its JSON object", http.StatusBadRequest)
		return false
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		http.Error(w, "JSON object has an unknown field or invalid field type", http.StatusBadRequest)
		return false
	}
	return true
}

func validControlID(id string) bool {
	if len(id) < 1 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func controlTimeout(value int) bool { return value >= 1 && value <= maxControlTimeout }

func (s *Server) armMetadata(w http.ResponseWriter, r *http.Request) {
	var arm metadataArm
	if !decodeObject(w, r, maxControlBody, &arm) {
		return
	}
	generation, validGeneration := decimal(arm.Generation)
	if !validControlID(arm.ID) || !validBucket(arm.Bucket) || !validName(arm.Object) || !validGeneration || generation == 0 || !controlTimeout(arm.TimeoutMS) || arm.Mode != "hold" && arm.Mode != "mismatch_once" {
		http.Error(w, "arm needs a valid id, bucket, object, generation, mode and timeout_ms", http.StatusBadRequest)
		return
	}
	var mismatchTime time.Time
	var mismatchGeneration int64
	if arm.Mode == "mismatch_once" {
		var ok bool
		mismatchGeneration, ok = decimal(arm.MismatchGeneration)
		var err error
		mismatchTime, err = time.Parse(time.RFC3339Nano, arm.MismatchTimeCreated)
		if !ok || mismatchGeneration == 0 || err != nil || mismatchGeneration == generation {
			http.Error(w, "mismatch_once needs a different mismatch_generation and RFC3339Nano mismatch_time_created", http.StatusBadRequest)
			return
		}
	} else if arm.MismatchGeneration != "" || arm.MismatchTimeCreated != "" {
		http.Error(w, "hold takes no mismatch fields", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	if arm.Mode == "mismatch_once" {
		o := s.objects[objectKey{arm.Bucket, arm.Object}]
		if o == nil || o.generation != generation {
			s.mu.Unlock()
			http.Error(w, "mismatch_once needs matching pre-arm metadata", http.StatusConflict)
			return
		}
		created, _ := time.Parse(time.RFC3339Nano, gcsTime(o.created))
		if mismatchTime.Equal(created) {
			s.mu.Unlock()
			http.Error(w, "mismatch_time_created must differ from pre-arm timeCreated", http.StatusBadRequest)
			return
		}
	}
	c := &s.metadata
	c.mu.Lock()
	s.mu.Unlock()
	if previous := c.gate; previous != nil {
		previous.expire()
		if !previous.terminal() || previous.active != 0 {
			c.mu.Unlock()
			http.Error(w, "previous metadata gate still has an open gate or selected handlers", http.StatusConflict)
			return
		}
	}
	gate := &metadataGate{
		status: metadataStatus{ID: arm.ID, Mode: arm.Mode, State: "armed", Trace: make([]metadataEvent, 0)},
		bucket: arm.Bucket, object: arm.Object, generation: generation,
		deadline: time.Now().Add(time.Duration(arm.TimeoutMS) * time.Millisecond),
		opened:   make(chan struct{}), changed: make(chan struct{}),
		mismatchGeneration: strconv.FormatInt(mismatchGeneration, 10), mismatchTimeCreated: arm.MismatchTimeCreated,
	}
	c.gate = gate
	gate.timer = time.AfterFunc(time.Until(gate.deadline), func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		gate.expire()
	})
	status := gate.snapshot()
	c.mu.Unlock()
	writeJSON(w, http.StatusOK, status)
}

func (g *metadataGate) terminal() bool {
	return g.status.State == "released" || g.status.State == "expired"
}

func (g *metadataGate) notify() {
	close(g.changed)
	g.changed = make(chan struct{})
}

func (g *metadataGate) expire() {
	if !g.terminal() && !time.Now().Before(g.deadline) {
		g.status.State = "expired"
		g.event(metadataEvent{Kind: "control", State: "expired"})
		close(g.opened)
		g.notify()
	}
}

func (g *metadataGate) snapshot() metadataStatus {
	status := g.status
	status.Trace = slices.Clone(status.Trace)
	return status
}

func (g *metadataGate) event(event metadataEvent) {
	g.sequence++
	event.Sequence = g.sequence
	if len(g.status.Trace) == maxMetadataTrace {
		g.status.Overflow = true
		return
	}
	g.status.Trace = append(g.status.Trace, event)
}

func (s *Server) metadataStatus(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	id := query.Get("id")
	wait := strings.HasSuffix(r.URL.Path, "/wait")
	if !validControlID(id) || len(query["id"]) != 1 || len(query) != 1 && !wait || wait && len(query) != 2 {
		http.Error(w, "status needs one id; wait also needs one timeout_ms", http.StatusBadRequest)
		return
	}
	var timeout time.Duration
	if wait {
		values := query["timeout_ms"]
		if len(values) != 1 {
			http.Error(w, "wait needs timeout_ms", http.StatusBadRequest)
			return
		}
		ms, ok := decimal(values[0])
		if !ok || ms < 1 || ms > maxControlTimeout {
			http.Error(w, "invalid timeout_ms", http.StatusBadRequest)
			return
		}
		timeout = time.Duration(ms) * time.Millisecond
	}
	c := &s.metadata
	c.mu.Lock()
	g := c.gate
	if g == nil || g.status.ID != id {
		c.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	end := time.Now().Add(timeout)
	for {
		g.expire()
		if !wait || !g.terminal() && g.status.Blocked > 0 {
			status := g.snapshot()
			c.mu.Unlock()
			if r.Context().Err() == nil {
				writeJSON(w, http.StatusOK, status)
			}
			return
		}
		if g.terminal() {
			c.mu.Unlock()
			http.Error(w, "metadata gate became terminal before the wait", http.StatusConflict)
			return
		}
		changed := g.changed
		remaining := time.Until(end)
		if remaining <= 0 {
			c.mu.Unlock()
			http.Error(w, "metadata wait timed out", http.StatusRequestTimeout)
			return
		}
		timer := time.NewTimer(min(remaining, time.Until(g.deadline)))
		c.mu.Unlock()
		select {
		case <-r.Context().Done():
			timer.Stop()
			return
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
		c.mu.Lock()
	}
}

func (s *Server) releaseMetadata(w http.ResponseWriter, r *http.Request) {
	var release struct {
		ID string `json:"id"`
	}
	if !decodeObject(w, r, maxControlBody, &release) {
		return
	}
	if !validControlID(release.ID) {
		http.Error(w, "release needs a valid id", http.StatusBadRequest)
		return
	}
	c := &s.metadata
	c.mu.Lock()
	g := c.gate
	if g == nil || g.status.ID != release.ID {
		c.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	g.expire()
	if !g.terminal() {
		g.status.State = "released"
		g.timer.Stop()
		g.event(metadataEvent{Kind: "control", State: "released"})
		close(g.opened)
		g.notify()
	}
	status := g.snapshot()
	c.mu.Unlock()
	writeJSON(w, http.StatusOK, status)
}

type metadataRequest struct {
	control  *metadataControl
	gate     *metadataGate
	event    metadataEvent
	selected bool
}

func (c *metadataControl) begin(r *http.Request, route Route) *metadataRequest {
	c.mu.Lock()
	enabled := c.gate != nil
	c.mu.Unlock()
	if !enabled {
		return nil
	}
	kind := ""
	switch route {
	case RouteGet:
		kind = "metadata"
	case RouteDownload:
		kind = "media"
	case RoutePatch, RouteDelete, RouteUpload, RouteUploadChunk:
		kind = "mutation"
	default:
		return nil
	}
	query := r.URL.Query()
	bucket, name := "", ""
	path := r.URL.EscapedPath()
	api := "xml"
	if strings.HasPrefix(path, "/storage/v1/b/") || strings.HasPrefix(path, "/upload/storage/v1/b/") {
		api = "json"
	}
	switch {
	case strings.HasPrefix(path, "/storage/v1/b/"):
		bucket, name, _, _ = objectPath(strings.TrimPrefix(path, "/storage/v1/b/"))
	case strings.HasPrefix(path, "/upload/storage/v1/b/"):
		bucket, _, _, _ = objectPath(strings.TrimPrefix(path, "/upload/storage/v1/b/"))
		name = query.Get("name")
	default:
		bucket, name, _ = strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	}
	event := metadataEvent{
		Kind: kind, API: api, Method: r.Method, Bucket: bucket, Object: name,
		Generation: query.Get("generation"), IfGenerationMatch: query.Get("ifGenerationMatch"),
		IfMetagenerationMatch: query.Get("ifMetagenerationMatch"),
		WithAuthorization:     r.Header.Get("Authorization") != "", State: "observed",
	}
	if event.IfGenerationMatch == "" {
		event.IfGenerationMatch = r.Header.Get("X-Goog-If-Generation-Match")
	}
	if event.IfMetagenerationMatch == "" {
		event.IfMetagenerationMatch = r.Header.Get("X-Goog-If-Metageneration-Match")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gate.expire()
	c.gate.event(event)
	return &metadataRequest{control: c, gate: c.gate, event: event}
}

func traceUpload(w http.ResponseWriter, attrs uploadAttrs) {
	if traced, ok := w.(*metadataResponse); ok {
		traced.request.event.Bucket = attrs.bucket
		traced.request.event.Object = attrs.name
		if attrs.cond.set {
			traced.request.event.IfGenerationMatch = strconv.FormatInt(attrs.cond.generation, 10)
		}
	}
}

func traceResource(w http.ResponseWriter, resource objectResource) {
	if traced, ok := w.(*metadataResponse); ok {
		traced.request.event.ResponseGeneration = resource.Generation
		traced.request.event.ResponseTimeCreated = resource.TimeCreated
	}
}

func (m *metadataRequest) wait(w http.ResponseWriter, r *http.Request, bucket, name string, generation int64) bool {
	c, g := m.control, m.gate
	c.mu.Lock()
	g.expire()
	if g.terminal() || bucket != g.bucket || name != g.object || generation != g.generation {
		c.mu.Unlock()
		return r.Context().Err() == nil
	}
	m.selected = true
	g.active++
	g.status.Matched++
	if g.status.Blocked == maxMetadataBlocked || g.status.Overflow {
		g.status.Overflow = true
		c.mu.Unlock()
		writeStorageError(w, http.StatusServiceUnavailable, storageErrorItem{Message: "metadata gate exceeded its request or trace bound", Reason: "fixtureOverflow"})
		return false
	}
	g.status.State = "holding"
	g.status.Blocked++
	event := m.event
	event.State = "blocked"
	g.event(event)
	g.notify()
	c.mu.Unlock()
	select {
	case <-r.Context().Done():
	case <-g.opened:
	}
	c.mu.Lock()
	g.status.Blocked--
	g.expire()
	expired := g.status.State == "expired"
	g.notify()
	c.mu.Unlock()
	if r.Context().Err() != nil {
		return false
	}
	if expired {
		writeStorageError(w, http.StatusServiceUnavailable, storageErrorItem{Message: "metadata gate expired; fixture setup failed", Reason: "fixtureExpired"})
		return false
	}
	return true
}

func (m *metadataRequest) metadataAnswer(w *metadataResponse, r *http.Request, resource objectResource) {
	c, g := m.control, m.gate
	c.mu.Lock()
	inject := m.selected && g.status.State == "released" && g.status.Mode == "mismatch_once" && !g.mismatchUsed
	if inject {
		resource.Generation = g.mismatchGeneration
		resource.TimeCreated = g.mismatchTimeCreated
	}
	if r.Context().Err() != nil {
		c.mu.Unlock()
		return
	}
	body, err := json.Marshal(resource)
	if err != nil {
		c.mu.Unlock()
		http.Error(w, "cannot encode object metadata", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=UTF-8")
	w.WriteHeader(http.StatusOK)
	if w.status != 0 {
		if inject {
			g.mismatchUsed = true
			m.event.InjectedWireFault = true
		}
		m.event.ResponseGeneration = resource.Generation
		m.event.ResponseTimeCreated = resource.TimeCreated
	}
	c.mu.Unlock()
	_, _ = w.Write(body)
}

func (m *metadataRequest) finish(r *http.Request, response *metadataResponse) {
	c, g := m.control, m.gate
	c.mu.Lock()
	defer c.mu.Unlock()
	event := m.event
	if response.status == 0 && r.Context().Err() != nil {
		event.State = "cancelled"
		if m.selected {
			g.status.Cancelled++
		}
	} else if response.status != 0 {
		event.State, event.Status = "responded", response.status
		if m.selected {
			g.status.Responded++
		}
	} else {
		event.State = "finished_without_response"
	}
	g.event(event)
	if m.selected {
		g.active--
	}
	g.notify()
}

type metadataResponse struct {
	http.ResponseWriter
	request     *metadataRequest
	contextDone <-chan struct{}
	status      int
}

func (w *metadataResponse) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	select {
	case <-w.contextDone:
		return
	default:
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *metadataResponse) Write(body []byte) (int, error) {
	select {
	case <-w.contextDone:
		return 0, errors.New("request cancelled")
	default:
	}
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if w.status == 0 {
		return 0, errors.New("request cancelled")
	}
	return w.ResponseWriter.Write(body)
}
