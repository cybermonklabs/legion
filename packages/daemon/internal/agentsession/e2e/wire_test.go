package e2e

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"sync"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
)

type wire struct {
	r       *bufio.Reader
	pending []byte
	ended   chan struct{}
	end     sync.Once
	freed   sync.Once

	mu      sync.Mutex
	lines   [][]byte
	marker  []byte
	block   bool
	held    chan struct{}
	release chan struct{}
}

func newWire(r io.Reader) *wire {
	return &wire{r: bufio.NewReader(r), ended: make(chan struct{})}
}

func (w *wire) holdAfter(marker string) <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.marker, w.held, w.release = []byte(marker), make(chan struct{}), make(chan struct{})
	return w.held
}

func (w *wire) free() {
	w.mu.Lock()
	release := w.release
	w.mu.Unlock()
	if release != nil {
		w.freed.Do(func() { close(release) })
	}
}

func (w *wire) Read(p []byte) (int, error) {
	if len(w.pending) == 0 {
		w.mu.Lock()
		block, held, release := w.block, w.held, w.release
		w.block = false
		w.mu.Unlock()
		if block {
			close(held)
			<-release
		}
		line, err := w.r.ReadBytes('\n')
		if len(line) == 0 {
			w.end.Do(func() { close(w.ended) })
			return 0, err
		}
		w.mu.Lock()
		w.lines = append(w.lines, line)
		if w.marker != nil && bytes.Contains(line, w.marker) {
			w.block, w.marker = true, nil
		}
		w.mu.Unlock()
		w.pending = line
	}
	n := copy(p, w.pending)
	w.pending = w.pending[n:]
	return n, nil
}

func (w *wire) shown() []shownUpdate {
	w.mu.Lock()
	lines := slices.Clone(w.lines)
	w.mu.Unlock()
	var out []shownUpdate
	for _, line := range lines {
		var f struct {
			Method string `json:"method"`
			Params struct {
				Meta acp.Meta `json:"_meta"`
			} `json:"params"`
			Result struct {
				Meta acp.Meta `json:"_meta"`
			} `json:"result"`
		}
		if json.Unmarshal(line, &f) != nil {
			continue
		}
		if _, ok := f.Result.Meta[legionacp.KeyLoad]; ok {
			out = append(out, shownUpdate{answer: true})
			continue
		}
		var seq int64
		if f.Method != acp.ClientMethodSessionUpdate || f.Params.Meta.Get(legionacp.KeySeq, &seq) != nil || seq <= 0 {
			continue
		}
		var window bool
		_ = f.Params.Meta.Get(legionacp.KeyCheckpoint, &window)
		out = append(out, shownUpdate{seq: seq, window: window})
	}
	return out
}
