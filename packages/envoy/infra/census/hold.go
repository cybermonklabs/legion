package census

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/signedrecord"
	"github.com/cybermonklabs/legion/packages/envoy/natsholdwire"
)

type holdObservation struct {
	present, held bool
	generation    int64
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
	request.Header.Set(natsholdwire.SnapshotHeader, natsholdwire.SnapshotVersion)
	response, err := deps.http.Do(request)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold read failed")
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 1024*1024+1))
	if err != nil || len(raw) > 1024*1024 {
		return refuse(ReasonHoldUnreadable, "broker hold answer exceeds the read bound")
	}
	if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusNotFound {
		versions := response.Header.Values(natsholdwire.SnapshotHeader)
		if len(versions) != 1 || versions[0] != natsholdwire.SnapshotVersion {
			return refuse(ReasonHoldUnreadable, "broker hold answer has no exact verified-snapshot acknowledgment")
		}
	}
	if response.StatusCode == http.StatusNotFound {
		absent, err := natsholdwire.DecodeNoRow(raw)
		if err != nil || absent.Error != "no_row" || absent.HoldRead == nil || *absent.HoldRead {
			return refuse(ReasonHoldUnreadable, "broker no_row does not explicitly disable hold reads")
		}
		return holdObservation{}, nil
	}
	if response.StatusCode != http.StatusOK {
		return refuse(ReasonHoldUnreadable, fmt.Sprintf("broker hold read was refused with HTTP %d", response.StatusCode))
	}
	answer, effective, err := natsholdwire.DecodeRead(raw)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold answer is invalid: "+err.Error())
	}
	if answer.Gen < 0 || answer.Sig == "" || answer.UpdatedBy == "" {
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
	signedAt, err := utc(answer.SignedAt)
	if err != nil {
		return refuse(ReasonHoldUnreadable, "broker hold signature time is invalid")
	}
	if req.Credential.operator {
		if err := signedrecord.Verify(req.Credential.verifyKeys, answer.Sig, signedrecord.HoldRow(uint64(answer.Gen), answer.Row.Phase, answer.HoldID, signedAt)); err != nil {
			return refuse(ReasonHoldUnreadable, "broker hold row does not verify against the operator's hold verify keys: "+err.Error())
		}
	}
	if answer.Row.Phase != "released" && answer.Row.Phase != "prepare" && answer.Row.Phase != "held" {
		return refuse(ReasonHoldUnreadable, "broker stored hold phase is invalid")
	}
	phase, at := answer.Row.Phase, updated
	if effective {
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
	return holdObservation{present: true, held: phase != "released", generation: answer.Gen}, nil
}
