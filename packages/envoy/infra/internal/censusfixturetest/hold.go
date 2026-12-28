package censusfixturetest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
	"k8s.io/apimachinery/pkg/types"
)

type holdMove struct {
	code       int
	ended      json.RawMessage
	job        types.UID
	finished   bool
	phase      string
	generation int64
}

// HoldEvent records a hold transition or one of the census's safety observations.
type HoldEvent struct {
	Job        types.UID
	Generation int64
	Phase      string
	Read       bool
}

// HoldEvents returns transitions and safety reads in their request order.
func (f *Fixture) HoldEvents() []HoldEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.holdEvents)
}

func (f *Fixture) noteHold(body []byte, read bool) {
	var row struct {
		Gen   int64  `json:"gen"`
		Phase string `json:"phase"`
	}
	if json.Unmarshal(body, &row) != nil {
		return
	}
	event := HoldEvent{Generation: row.Gen, Phase: row.Phase, Read: read}
	if f.holdMove != nil {
		event.Job = f.holdMove.job
	}
	f.holdEvents = append(f.holdEvents, event)
}

func (f *Fixture) SetHoldResponse(code int, body json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdStatus = code
	f.holdBody = bytes.Clone(body)
}

// SetHoldDuringJob prepares the next generation when the next Job is created, then releases
// to ended when that Job ends. The two census safety reads surround both transitions.
func (f *Fixture) SetHoldDuringJob(code int, ended json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdMove = &holdMove{code: code, ended: bytes.Clone(ended)}
}

// SetHoldOperator makes the hold route's only caller entry the operator's ServiceAccount
// namespace/name: it admits a TokenRequest token the fixture minted for that ServiceAccount with
// the broker audience, and refuses every Google ID token.
func (f *Fixture) SetHoldOperator(namespace, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.operator = kubernetesCaller(namespace, name)
}
func (f *Fixture) readHold(w http.ResponseWriter, r *http.Request) {
	value, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token, known := f.tokens[value]
	entry := f.operator
	if entry == "" {
		entry = googleCaller(f.ReaderServiceAccount)
	}
	if !bearer || !known || token.caller != entry || !slices.Contains(token.audiences, f.BrokerAudience) || !f.now().Before(token.expires) {
		http.Error(w, "the hold route admits no such caller", http.StatusUnauthorized)
		return
	}
	versions, marked := r.Header[natsholdwire.SnapshotHeader]
	if marked && (len(versions) != 1 || versions[0] != natsholdwire.SnapshotVersion) {
		raw(w, http.StatusBadRequest, []byte(`{"error":"bad_request","message":"invalid snapshot version"}`))
		return
	}
	f.effects.HoldReads++
	code, body := f.holdStatus, f.holdBody
	if f.holdMove != nil && f.holdMove.job != "" {
		code = f.holdMove.code
		if f.holdMove.finished {
			body = f.holdMove.ended
		} else {
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(f.holdMove.ended, &fields)
			fields["gen"], _ = json.Marshal(f.holdMove.generation)
			fields["phase"], _ = json.Marshal(f.holdMove.phase)
			fields["effective_phase"], _ = json.Marshal(f.holdMove.phase)
			body, _ = json.Marshal(fields)
		}
	}
	if code == 0 {
		now := f.now().UTC()
		old := now.Add(-2 * time.Hour).Format(time.RFC3339Nano)
		code = http.StatusOK
		body, _ = json.Marshal(map[string]any{"gen": 1, "phase": "released", "hold_id": "", "reason": "fixture", "updated_at": old, "updated_by": "fixture", "signed_at": old, "sig": "fixture-verified-by-route", "now": now.Format(time.RFC3339Nano), "effective_phase": "released", "effective_reason": "", "effective_at": old})
	}
	acknowledge := code == http.StatusOK
	if code == http.StatusNotFound {
		noRow, err := natsholdwire.DecodeNoRow(body)
		acknowledge = err == nil && noRow.Error == "no_row"
	}
	if marked && acknowledge {
		w.Header().Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
	}
	f.noteHold(body, true)
	raw(w, code, body)
}
