package shim

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/envoy/steprecord"
)

const (
	ownPrefix       = "legion-shim-"
	maxWaitingReads = 16
)

var refusedWaiting = fmt.Sprintf("%d reads already wait for the harness", maxWaitingReads)

type totals struct {
	mu              sync.Mutex
	unavailable     bool
	counts          map[string]uint64
	outsideForm     uint64
	overflowed      bool
	read            uint64
	setModel        string
	setModelDecided bool
	readyID         string
	pending         map[string]string
	exited          bool
	lastChange      time.Time
}

func (t *totals) called() bool {
	return len(t.counts) > 0 || t.outsideForm > 0 || t.overflowed
}

func setModelName(provider, id string) string {
	if name := shimwire.ModelName(provider, id); id != "" && steprecord.AgentTextHolds(name) {
		return name
	}
	return ""
}

func (t *totals) call(raw json.RawMessage) {
	var frame struct {
		Message struct {
			Role       string `json:"role"`
			Provider   string `json:"provider"`
			Model      string `json:"model"`
			StopReason string `json:"stopReason"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	m := frame.Message
	if m.Role != "assistant" || m.Model == "" || m.Model == shimwire.SyntheticModel || m.StopReason == "error" {
		return
	}
	name := shimwire.ModelName(m.Provider, m.Model)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lastChange = time.Now()
	if !steprecord.AgentTextHolds(name) {
		t.outsideForm++
		return
	}
	if _, counted := t.counts[name]; !counted && len(t.counts) >= shimwire.MaxTotalsModels {
		t.overflowed = true
		return
	}
	if t.counts == nil {
		t.counts = map[string]uint64{}
	}
	t.counts[name]++
}

func (t *totals) askReady() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.unavailable || t.readyID != "" {
		return ""
	}
	t.readyID = ownPrefix + "ready-" + rand.Text()
	return t.readyID
}

func (t *totals) bridgeNames(f shimwire.LegionSetModel) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.setModelDecided {
		return
	}
	t.setModelDecided = true
	t.setModel = setModelName(f.Provider, f.ID)
	t.lastChange = time.Now()
}

func (t *totals) ask(readID string) (stateID, refusal string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case t.unavailable:
		return "", "model call totals are unavailable for Codex"
	case t.exited:
		return "", shimwire.ModelTotalsExited
	case len(t.pending) >= maxWaitingReads:
		return "", refusedWaiting
	}
	if t.pending == nil {
		t.pending = map[string]string{}
	}
	stateID = ownPrefix + "totals-" + rand.Text()
	t.pending[stateID] = readID
	return stateID, ""
}

func (t *totals) answered(response shimwire.Response) *shimwire.ModelTotalsResult {
	t.mu.Lock()
	defer t.mu.Unlock()
	if response.ID == t.readyID && !t.setModelDecided {
		t.setModelDecided = true
		var state struct {
			Model *struct {
				Provider string `json:"provider"`
				ID       string `json:"id"`
			} `json:"model"`
		}
		if !t.called() && response.Success && json.Unmarshal(response.Data, &state) == nil && state.Model != nil {
			t.setModel = setModelName(state.Model.Provider, state.Model.ID)
			t.lastChange = time.Now()
		}
	}
	if readID, waiting := t.pending[response.ID]; waiting {
		delete(t.pending, response.ID)
		t.read++
		answer := t.snapshot()
		var stableFor time.Duration
		if !t.lastChange.IsZero() {
			stableFor = time.Since(t.lastChange)
		}
		return &shimwire.ModelTotalsResult{ID: readID, OK: true, Totals: &answer, StableFor: stableFor}
	}
	return nil
}

func (t *totals) exit() ([]shimwire.ModelTotalsResult, shimwire.ModelTotalsFinal) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.exited = true
	refused := make([]shimwire.ModelTotalsResult, 0, len(t.pending))
	for _, readID := range t.pending {
		refused = append(refused, shimwire.ModelTotalsResult{ID: readID, Error: shimwire.ModelTotalsExited})
	}
	slices.SortFunc(refused, func(a, b shimwire.ModelTotalsResult) int { return cmp.Compare(a.ID, b.ID) })
	t.pending = nil
	t.read++
	return refused, shimwire.ModelTotalsFinal{Totals: t.snapshot()}
}

func (t *totals) snapshot() shimwire.Totals {
	counts := make([]shimwire.ModelCount, 0, len(t.counts))
	for model, calls := range t.counts {
		counts = append(counts, shimwire.ModelCount{Model: model, Calls: calls})
	}
	slices.SortFunc(counts, func(a, b shimwire.ModelCount) int { return cmp.Compare(a.Model, b.Model) })
	return shimwire.Totals{
		Read:        t.read,
		SetModel:    t.setModel,
		Counts:      counts,
		OutsideForm: t.outsideForm,
		Overflowed:  t.overflowed,
	}
}
