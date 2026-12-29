package docs

import (
	"encoding/json"
	"flag"
	"maps"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var recordsBlockWork = sync.OnceValue(func() bool {
	if flag.Lookup("test.v") == nil {
		return false
	}
	bench := flag.Lookup("test.bench")
	return bench == nil || bench.Value.String() == ""
})

type blockWorkRecorder struct {
	mu               sync.Mutex
	read             map[string]int
	copied           map[string]int
	rendered         []blockWorkRenderRow
	readBackRendered map[string]int
	whole            []blockWorkWholeRow
	streamed         []blockWorkPassRow
	loaded           []blockWorkLoadRow
}

type blockWorkRenderRow struct {
	Block string `json:"block"`
	Tag   string `json:"tag,omitempty"`
}

type blockWorkWholeRow struct {
	Site  string `json:"site"`
	Cause string `json:"cause,omitempty"`
}

type blockWorkPassRow struct {
	Site string `json:"site"`
}

type blockWorkLoadRow struct {
	Tag string `json:"tag"`
}

const blockWorkColdLoad = "cold load"

type blockWorkJSON struct {
	Read             map[string]int       `json:"read"`
	Copied           map[string]int       `json:"copied"`
	Rendered         []blockWorkRenderRow `json:"rendered"`
	ReadBackRendered map[string]int       `json:"read_back_rendered"`
	Whole            []blockWorkWholeRow  `json:"whole"`
	Streamed         []blockWorkPassRow   `json:"streamed"`
	Loaded           []blockWorkLoadRow   `json:"loaded"`
}

func (r *blockWorkRecorder) readBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.read == nil {
		r.read = map[string]int{}
	}
	r.read[id]++
}

func (r *blockWorkRecorder) copiedBlock(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.copied == nil {
		r.copied = map[string]int{}
	}
	r.copied[id]++
}

func (r *blockWorkRecorder) renderedBlock(id, tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rendered = append(r.rendered, blockWorkRenderRow{Block: id, Tag: tag})
}

func (r *blockWorkRecorder) renderedReadBack(id string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.readBackRendered == nil {
		r.readBackRendered = map[string]int{}
	}
	r.readBackRendered[id]++
}

func (r *blockWorkRecorder) wholeDocument(site, cause string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.whole = append(r.whole, blockWorkWholeRow{Site: site, Cause: cause})
}

func (r *blockWorkRecorder) streamedPass(site string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.streamed = append(r.streamed, blockWorkPassRow{Site: site})
}

func (r *blockWorkRecorder) loadedState(tag string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.loaded = append(r.loaded, blockWorkLoadRow{Tag: tag})
}

func (r *blockWorkRecorder) encode() []byte {
	var answer blockWorkJSON
	if r != nil {
		r.mu.Lock()
		answer = blockWorkJSON{
			Read: maps.Clone(r.read), Copied: maps.Clone(r.copied), Rendered: slices.Clone(r.rendered),
			ReadBackRendered: maps.Clone(r.readBackRendered), Whole: slices.Clone(r.whole),
			Streamed: slices.Clone(r.streamed), Loaded: slices.Clone(r.loaded),
		}
		r.mu.Unlock()
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		panic("encode document block work: " + err.Error())
	}
	return encoded
}

var blockWorkServices sync.Map

type blockWorkState struct {
	work atomic.Pointer[blockWorkRecorder]
}

func (s *Service) blockWorkStateOf() *blockWorkState {
	key := weak.Make(s)
	if held, ok := blockWorkServices.Load(key); ok {
		return held.(*blockWorkState)
	}
	state := &blockWorkState{}
	if held, loaded := blockWorkServices.LoadOrStore(key, state); loaded {
		return held.(*blockWorkState)
	}
	runtime.AddCleanup(s, func(key weak.Pointer[Service]) { blockWorkServices.Delete(key) }, key)
	return state
}

func (s *Service) blockWork() *blockWorkRecorder {
	if s == nil || !recordsBlockWork() {
		return nil
	}
	return s.blockWorkStateOf().work.Load()
}

func (s *Service) startBlockWork() {
	if s != nil && recordsBlockWork() {
		s.blockWorkStateOf().work.Store(&blockWorkRecorder{})
	}
}

// BlockWorkForTest returns the primitive work recorded for this service's latest edit.
func (s *Service) BlockWorkForTest() []byte { return s.blockWork().encode() }

type blockWorkScope struct {
	service *Service
	write   *liveWrite
	mu      sync.Mutex
	site    string
	cause   string
}

func (c *blockWorkScope) countWholeLocked(site, cause string) {
	if cause == "load" && c.write.loadWhole {
		return
	}
	c.write.wholeWork++
	if cause != "" && !slices.Contains(c.write.wholeCauses, cause) {
		c.write.wholeCauses = append(c.write.wholeCauses, cause)
	}
	c.service.blockWork().wholeDocument(site, cause)
}

func (c *blockWorkScope) countWhole(site, cause string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.countWholeLocked(site, cause)
}

func countWholeLoad(write *liveWrite) {
	write.scope.mu.Lock()
	defer write.scope.mu.Unlock()
	write.loadWhole = true
	write.wholeWork++
	if !slices.Contains(write.wholeCauses, "load") {
		write.wholeCauses = append(write.wholeCauses, "load")
	}
	write.blockWork().wholeDocument(blockWorkColdLoad, "load")
}

func (w *liveWrite) blockWork() *blockWorkRecorder {
	if w == nil || w.scope == nil {
		return nil
	}
	return w.scope.service.blockWork()
}

func (w *liveWrite) wholeCause() string {
	if w.cold && !w.loadCounted {
		return "load"
	}
	return ""
}

func (w *liveWrite) countWholeRead(site string) {
	if w == nil {
		return
	}
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	cause := w.scope.cause
	if cause == "" {
		cause = w.wholeCause()
	}
	w.scope.countWholeLocked(site, cause)
	w.loadCounted = true
}

func (w *liveWrite) countForkTreeRead(site string) {
	if w == nil {
		return
	}
	w.forkTreeReads++
	w.countWholeRead(site)
}

func (w *liveWrite) wholeRenderAt(site, cause string) func() {
	if w == nil {
		return func() {}
	}
	scope := w.scope
	scope.mu.Lock()
	previousSite, previousCause := scope.site, scope.cause
	scope.site, scope.cause = site, cause
	scope.mu.Unlock()
	return func() {
		scope.mu.Lock()
		scope.site, scope.cause = previousSite, previousCause
		scope.mu.Unlock()
	}
}

func (w *liveWrite) countWholeRender() {
	if w == nil {
		return
	}
	w.scope.mu.Lock()
	defer w.scope.mu.Unlock()
	site, cause := w.scope.site, w.scope.cause
	if site == "" {
		site = "renderDocument"
	}
	if cause == "" {
		cause = w.wholeCause()
	}
	w.scope.countWholeLocked(site, cause)
}

func (w *liveWrite) wholeRenders() pmdoc.WholeRenderCount {
	if w == nil {
		return nil
	}
	return w.countWholeRender
}

func (w *liveWrite) shadowRenders() pmdoc.WholeRenderCount {
	if w == nil {
		return nil
	}
	scope := w.scope
	return func() {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		scope.countWholeLocked("renderDocument", w.wholeCause())
	}
}
