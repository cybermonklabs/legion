package relay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/coder/websocket"
	internalcipher "github.com/sjawhar/envoy/internal/cipherclient"
)

const (
	closeExpired = 4401
	closeRefused = 4403
)

// CredentialError means that the host has no broker credential for its relay session.
type CredentialError struct {
	BearerSource string
}

func (e *CredentialError) Error() string {
	if e.BearerSource != "" {
		return "the listener relay requires the session's broker token. " + e.BearerSource + " supplies a plain HTTP bearer"
	}
	return "the listener relay requires the session's broker token"
}

// RefusalError is a relay error frame for a subscription or publication.
type RefusalError struct {
	Code    string
	Subject string
}

func (e *RefusalError) Error() string {
	return fmt.Sprintf("the listener relay refused %q (%s)", e.Subject, e.Code)
}

// UpgradeError is an unsuccessful HTTP response to the WebSocket upgrade. ProvedFor is the URL that
// the upgrade's DPoP proof named, set only for an HTTP 401 with a JSON body and no code: that is
// how the listener refuses a proof for a URL that is not its ENVOY_PUBLIC_URL or an entry of its
// ENVOY_PROOF_ORIGINS.
type UpgradeError struct {
	Status    int
	ProvedFor string
}

func (e *UpgradeError) Error() string {
	refused := fmt.Sprintf("the listener relay refused the WebSocket upgrade (HTTP %d)", e.Status)
	if e.ProvedFor == "" {
		return refused
	}
	origin := e.ProvedFor
	if proved, err := url.Parse(e.ProvedFor); err == nil {
		origin = proved.Scheme + "://" + proved.Host
	}
	return fmt.Sprintf("%s: if the listener refused the DPoP proof, its ENVOY_PUBLIC_URL or an entry of its ENVOY_PROOF_ORIGINS must be %s, because the proof was for %s",
		refused, origin, e.ProvedFor)
}

func uncodedRefusal(response *http.Response) bool {
	var answer struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<10))
	return err == nil && json.Unmarshal(body, &answer) == nil && answer.Error != "" && answer.Code == ""
}

// CloseError is the end of one relay connection. Run can reopen it, including after a slow consumer.
type CloseError struct {
	Code   int
	Reason string
	cause  error
}

func (e *CloseError) Error() string {
	if e.Reason == "" {
		return fmt.Sprintf("the listener relay closed (%d)", e.Code)
	}
	return fmt.Sprintf("the listener relay closed (%d %s)", e.Code, e.Reason)
}

func (e *CloseError) Unwrap() error { return e.cause }

func closeError(err error) error {
	if close, ok := errors.AsType[websocket.CloseError](err); ok {
		return &CloseError{Code: int(close.Code), Reason: close.Reason}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &CloseError{Code: int(websocket.StatusAbnormalClosure), cause: err}
}

type tradeError struct{ cause error }

func (e *tradeError) Error() string {
	return "the listener relay could not obtain its broker token: " + e.cause.Error()
}
func (e *tradeError) Unwrap() error { return e.cause }

type retryClass struct {
	kind string
	code int
}

type reconnect struct {
	streak    map[retryClass]int
	lastClose int
}

func (r *reconnect) opened() { r.lastClose = 0 }

func (r *reconnect) reset() { clear(r.streak) }

func (r *reconnect) delay(err error) time.Duration {
	class := retryClass{kind: "unopened"}
	if closed, ok := errors.AsType[*CloseError](err); ok {
		r.lastClose = closed.Code
		switch closed.Code {
		case closeExpired, int(websocket.StatusServiceRestart):
			return 0
		case closeRefused:
			class.kind = "token"
		case int(websocket.StatusTryAgainLater):
			class.kind = "broker"
		default:
			class = retryClass{kind: "closed", code: closed.Code}
		}
	} else if upgrade, ok := errors.AsType[*UpgradeError](err); ok {
		switch {
		case upgrade.Status == http.StatusUnauthorized || upgrade.Status == http.StatusForbidden:
			class.kind = "token"
		case upgrade.Status == http.StatusServiceUnavailable && r.lastClose == int(websocket.StatusTryAgainLater):
			class.kind = "broker"
		}
	} else if trade, ok := errors.AsType[*tradeError](err); ok && internalcipher.Unanswered(trade.cause) {
		class.kind = "broker"
	}
	if r.streak == nil {
		r.streak = make(map[retryClass]int)
	}
	count := r.streak[class]
	r.streak[class] = min(count+1, 7)
	first := time.Second
	switch {
	case class.kind == "broker":
		first = 5 * time.Second
	case class.code == int(websocket.StatusGoingAway) || class.code == int(websocket.StatusAbnormalClosure):
		if count == 0 {
			return 0
		}
		count--
	}
	return min(first<<count, time.Minute)
}
