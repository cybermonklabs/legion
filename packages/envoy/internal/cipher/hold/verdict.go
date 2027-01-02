package hold

import "net/http"

type Kind int

const (
	Served Kind = iota
	Held
	Uncheckable
)

const (
	CodeHeld        = "MEMBERSHIP_HELD"
	CodeUncheckable = "HOLD_UNCHECKABLE"
)

type Verdict struct {
	Kind   Kind
	Person string
	Err    error
}

func (v Verdict) Words() string {
	switch v.Kind {
	case Served:
		return ""
	case Held:
		return v.HeldWords()
	}
	return "Cipher cannot reach the sign-in service, so it cannot check holds. Nothing is revoked. Try again in a few minutes. A new sign-in does not help."
}

func (v Verdict) HeldWords() string {
	return "Your credentials are held by the sign-in service. Sign in to Dispatch again to end the hold. Nothing needs to be issued again."
}

func (v Verdict) Refusal() (status int, code, words string) {
	switch v.Kind {
	case Served:
		return 0, "", ""
	case Held:
		return http.StatusForbidden, CodeHeld, v.Words()
	}
	return http.StatusServiceUnavailable, CodeUncheckable, v.Words()
}
