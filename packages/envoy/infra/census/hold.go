package census

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/natsholdwire"
)

type holdObservation struct {
	present    bool
	generation int64
}

func readHold(ctx context.Context, req Request, deps dependencies) (holdObservation, *Reason) {
	refuse := func(code ReasonCode, message string) (holdObservation, *Reason) {
		return holdObservation{}, &Reason{Code: code, Message: message}
	}
	token, err := deps.mint(ctx, req.Credential, req.Kubeconfig, deps.http)
	if err != nil {
		return refuse(ReasonTokenMint, err.Error())
	}
	if token.value == "" || token.expires.Sub(deps.clock.Now()) < 30*time.Minute {
		return refuse(ReasonTokenExpiry, "minted broker credential expires less than thirty minutes after the read")
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(req.BrokerURL, "/")+"/v1/nats-hold", nil)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "cannot construct broker hold read")
	}
	request.Header.Set("Authorization", "Bearer "+token.value)
	response, err := deps.http.Do(request)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold read failed")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 {
		return refuse(ReasonHoldUnreadable, "broker hold answer exceeds the read bound")
	}
	if response.StatusCode == http.StatusNotFound {
		var absent natsholdwire.NoRow
		if decodeStrict(raw, &absent, []string{"error", "message", "hold_read"}) != nil || absent.Error != "no_row" || absent.HoldRead == nil || *absent.HoldRead {
			return refuse(ReasonHoldUnreadable, "broker no_row does not explicitly disable hold reads")
		}
		return holdObservation{}, nil
	}
	if response.StatusCode != http.StatusOK {
		return refuse(ReasonHoldUnreadable, fmt.Sprintf("broker hold read was refused with HTTP %d", response.StatusCode))
	}
	if uniqueJSON(raw) != nil {
		return refuse(ReasonHoldUnreadable, "broker hold answer is not a unique JSON object")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil {
		return refuse(ReasonHoldUnreadable, "broker hold answer is invalid")
	}
	base := []string{"gen", "phase", "hold_id", "reason", "updated_at", "updated_by", "signed_at", "sig", "now"}
	effective := []string{"effective_phase", "effective_reason", "effective_at"}
	effectiveCount := 0
	for _, field := range effective {
		if _, ok := object[field]; ok {
			effectiveCount++
		}
	}
	if effectiveCount != 0 && effectiveCount != 3 {
		return refuse(ReasonHoldUnreadable, "broker effective hold metadata is incomplete")
	}
	keys := base
	if effectiveCount == 3 {
		keys = append(append([]string{}, base...), effective...)
	}
	if _, err := fields(raw, keys); err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold answer omits required fields")
	}
	var answer natsholdwire.Read
	if json.Unmarshal(raw, &answer) != nil || answer.Gen < 0 || answer.Sig == "" || answer.UpdatedBy == "" {
		return refuse(ReasonHoldUnreadable, "broker hold answer has invalid stored fields")
	}
	now, err := utc(answer.Now)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold answer has no database transaction clock")
	}
	updated, err := utc(answer.UpdatedAt)
	if err != nil || updated.After(now) {
		return refuse(ReasonHoldUnreadable, "broker hold update is later than its database transaction clock")
	}
	if _, err := utc(answer.SignedAt); err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold signature time is invalid")
	}
	if answer.Row.Phase != "released" && answer.Row.Phase != "prepare" && answer.Row.Phase != "held" {
		return refuse(ReasonHoldUnreadable, "broker stored hold phase is invalid")
	}
	phase, at := answer.Row.Phase, updated
	if effectiveCount == 3 {
		at, err = utc(answer.Effective.At)
		if err != nil || at.After(now) || at.Before(updated) {
			return refuse(ReasonHoldUnreadable, "broker effective hold instant is outside its database transaction")
		}
		phase = answer.Effective.Phase
		ordinary := phase == answer.Row.Phase && answer.Effective.Reason == "" && at.Equal(updated)
		bound := (answer.Row.Phase == "prepare" || answer.Row.Phase == "held") && phase == "released" && answer.Effective.Reason == "bound"
		if !ordinary && !bound {
			return refuse(ReasonHoldUnreadable, "broker effective hold metadata is inconsistent with the stored row")
		}
	}
	if phase == "released" {
		if now.Sub(at) < time.Minute {
			return refuse(ReasonHoldRecentRelease, "broker hold was released less than one database minute before its read")
		}
	} else if answer.HoldID == "" || req.HoldID == "" || answer.HoldID != req.HoldID {
		return refuse(ReasonHoldActive, "broker hold is active for another caller")
	}
	return holdObservation{present: true, generation: answer.Gen}, nil
}
