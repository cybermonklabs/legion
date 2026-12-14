package cipherclient

import (
	"encoding/json"
	"fmt"
	"time"
)

// GrantRequiresLifetimeCode is the code POST /v1/requests refuses a secret request with when a
// secret it names bounds the grant's lifetime below the one the request asks for: the lifetime it
// signed, or, signing none, the broker's default. A secret's max-grant tag sets that bound, and so
// do the judge seconds of a key the model judge decides.
const GrantRequiresLifetimeCode = "GRANT_REQUIRES_LIFETIME"

// LifetimeBoundError is a GRANT_REQUIRES_LIFETIME refusal that names the longest lifetime the
// request may sign (LifetimeBound). A client that asks again within it asks for a lifetime the
// broker said it serves; the grant it gets still ends at the expires_at its release answers,
// which can come sooner.
type LifetimeBoundError struct {
	// MaxLifetimeSeconds is the bound, the refusal's max_lifetime_seconds: the one that refused
	// the request, or the smallest where it names several bounded secrets. It is at least 1.
	MaxLifetimeSeconds int
}

// Error names the bound and the code. It holds no word of the broker's own message, which the
// refusal that carries this error prints as it always has.
func (e *LifetimeBoundError) Error() string {
	return fmt.Sprintf("the broker grants this request at most %d seconds (%s)", e.MaxLifetimeSeconds, GrantRequiresLifetimeCode)
}

// LifetimeBound reads the body of a refusal the broker answered and answers the bound it names: a
// *LifetimeBoundError for a GRANT_REQUIRES_LIFETIME body whose max_lifetime_seconds is a whole
// number of at least one second. It answers nil for every other body: one of another code, one
// that is no JSON object, and the GRANT_REQUIRES_LIFETIME of a broker from before
// max_lifetime_seconds, which names no bound. A client that has no bound has none to ask within,
// so it stays refused rather than guessing one or reading the message's words.
func LifetimeBound(body []byte) *LifetimeBoundError {
	var refusal struct {
		Code               string `json:"code"`
		MaxLifetimeSeconds *int   `json:"max_lifetime_seconds"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.Code != GrantRequiresLifetimeCode ||
		refusal.MaxLifetimeSeconds == nil || *refusal.MaxLifetimeSeconds < 1 {
		return nil
	}
	return &LifetimeBoundError{MaxLifetimeSeconds: *refusal.MaxLifetimeSeconds}
}

// GrantNeverEndsCode is the code POST /v1/requests refuses a successor request with when the grant
// its replaces names is the caller's own and lasts until its session ends: it needs no successor,
// and no grant can end later than it. Nothing was reused or written.
const GrantNeverEndsCode = "GRANT_NEVER_ENDS"

// GrantNeverEndsError is that refusal (GrantNeverEnds). A client that holds such a grant keeps
// using it and asks for no successor.
type GrantNeverEndsError struct{}

// Error names the refusal and its code, and no word of the broker's own message.
func (*GrantNeverEndsError) Error() string {
	return "the replaced grant lasts until its session ends and needs no successor (" + GrantNeverEndsCode + ")"
}

// GrantNeverEnds reads the body of a refusal the broker answered: a *GrantNeverEndsError for a
// GRANT_NEVER_ENDS body, and nil for every other body.
func GrantNeverEnds(body []byte) *GrantNeverEndsError {
	var refusal struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.Code != GrantNeverEndsCode {
		return nil
	}
	return &GrantNeverEndsError{}
}

// SuccessorNotLaterCode refuses a successor whose end would not pass the replaced grant's end.
const SuccessorNotLaterCode = "SUCCESSOR_NOT_LATER"

// SuccessorNotLaterError leaves the replaced grant usable until ReplacedExpiresAt.
// The caller retries before that end instead of treating the refusal as a policy denial.
type SuccessorNotLaterError struct {
	ReplacedExpiresAt time.Time
}

func (e *SuccessorNotLaterError) Error() string {
	return fmt.Sprintf("a successor would not end later than the replaced grant, which ends at %s (%s)", e.ReplacedExpiresAt.Format(time.RFC3339Nano), SuccessorNotLaterCode)
}

// SuccessorNotLater reads only a no-progress refusal that names a finite replaced end.
func SuccessorNotLater(body []byte) *SuccessorNotLaterError {
	var refusal struct {
		Code              string     `json:"code"`
		ReplacedExpiresAt *time.Time `json:"replaced_expires_at"`
	}
	if json.Unmarshal(body, &refusal) != nil || refusal.Code != SuccessorNotLaterCode ||
		refusal.ReplacedExpiresAt == nil || refusal.ReplacedExpiresAt.IsZero() {
		return nil
	}
	return &SuccessorNotLaterError{ReplacedExpiresAt: *refusal.ReplacedExpiresAt}
}
