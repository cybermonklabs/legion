package hold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread"
)

type Kind int

const (
	Served Kind = iota
	Held
	HeldUnkept
	DeadlinePassed
	Uncheckable
	BrokerRefused
)

const (
	CodeHeld        = "MEMBERSHIP_HELD"
	CodeUncheckable = "HOLD_UNCHECKABLE"
)

type Verdict struct {
	Kind            Kind
	Person          string
	Until           time.Time
	Err             error
	words           string
	requireDeadline bool
}

func (g *Gate) Decide(ctx context.Context, person string) Verdict {
	until, err := g.checkUntil(ctx, person)
	kind, words := decode(err)
	return Verdict{Kind: kind, Person: person, Until: until, Err: err, words: words, requireDeadline: g != nil && g.access.RequireDeadline}
}

func decode(err error) (Kind, string) {
	switch held := errors.Is(err, errHeld); {
	case err == nil:
		return Served, ""
	case held && errors.Is(err, errUncheckable):
		return HeldUnkept, kindWords(HeldUnkept)
	case held:
		return Held, ""
	case errors.Is(err, errDeadlinePassed):
		return DeadlinePassed, kindWords(DeadlinePassed)
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return BrokerRefused, kindWords(BrokerRefused)
	case errors.Is(err, errNoDeadline):
		return Uncheckable, "Dispatch's answer that they are not held names no deadline, which this broker requires"
	case errors.Is(err, errNoAnswer):
		return Uncheckable, "the broker could not ask Dispatch, and keeps no answer Dispatch gave for them"
	}
	return Uncheckable, kindWords(Uncheckable)
}

func (v Verdict) Words() string {
	switch v.Kind {
	case Served:
		return ""
	case Held:
		return v.HeldWords()
	}
	words := v.words
	if words == "" {
		words = kindWords(v.Kind)
	}
	return "whether Dispatch holds " + v.Person + " cannot be read: " + words
}

func kindWords(k Kind) string {
	switch k {
	case HeldUnkept:
		return "the broker could not keep Dispatch's answer that holds them"
	case DeadlinePassed:
		return "Dispatch's answer that they are not held has passed its deadline, or Dispatch has never confirmed them"
	case BrokerRefused:
		return "Dispatch refused the broker's own account"
	}
	return "the broker could not ask Dispatch, nor read the last answer Dispatch gave"
}

func (v Verdict) HeldWords() string {
	if v.requireDeadline {
		return fmt.Sprintf("Google's Workspace Directory no longer confirms %s; their credentials work again once it does", v.Person)
	}
	return fmt.Sprintf("%[1]s's credentials are held by Dispatch; they work again when %[1]s signs in to Dispatch, or when Dispatch can confirm %[1]s with Google again", v.Person)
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
