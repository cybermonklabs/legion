package censusfixturetest

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsholdwire"
)

func (f *Fixture) SetHoldResponse(code int, body json.RawMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdStatus = code
	f.holdBody = bytes.Clone(body)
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
	raw(w, code, body)
}
