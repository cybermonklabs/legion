package hold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
)

// Kind is what one check of a person decided.
type Kind int

const (
	// Served is a person the gate serves.
	Served Kind = iota
	// Held is a person Dispatch holds, by an answer the broker keeps.
	Held
	// HeldUnkept is a person Dispatch holds by an answer the broker could not keep. A route
	// refuses them as a check that decides nothing, since the broker cannot keep them held through
	// a later outage of Dispatch; the airlock's watch of a carried call cuts the call as for Held,
	// since the answer still says Dispatch holds them.
	HeldUnkept
	// DeadlinePassed means Dispatch's deadline for a not-held answer has passed.
	DeadlinePassed
	// Uncheckable is every other check that decides nothing.
	Uncheckable
	// BrokerRefused is a Dispatch refusal of the broker's own account, a misconfiguration that the
	// token endpoint answers with refusedByDispatch rather than an ordinary HOLD_UNCHECKABLE error.
	BrokerRefused
	// AskBudgetElapsed means a direct request had no time to obtain a current hold answer.
	AskBudgetElapsed
)

// The codes a JSON route answers a refusal with: 403 MEMBERSHIP_HELD for Held, and 503
// HOLD_UNCHECKABLE for every kind that decides nothing.
const (
	CodeHeld        = "MEMBERSHIP_HELD"
	CodeUncheckable = "HOLD_UNCHECKABLE"
)

// Verdict classifies a check's error once. A held answer the broker could not keep and a passed
// deadline each match two sentinels, so callers switch on Kind rather than reclassifying Err.
type Verdict struct {
	// Kind is what the check decided.
	Kind Kind
	// Person is the person checked, as the caller named them.
	Person string
	// Until is the deadline of the not-held answer a Served person was served on (not_held_until),
	// the zero time for none.
	Until time.Time
	// PendingUntil is nonzero only when a fallback served while the person's
	// question to Dispatch was still inside its original ask budget.
	PendingUntil time.Time
	// Err is the check's error, nil for Served. It is for the log alone: it can carry a Postgres
	// error's database user, name and address. Words say what a refused caller may read.
	Err error
}

// Decide checks a direct admission. It never substitutes an older not-held
// answer when the request left too little time to ask Dispatch. A nil gate serves everyone.
func (g *Gate) Decide(ctx context.Context, person string) Verdict {
	until, err := g.checkUntil(ctx, person, admissionCheck, nil)
	return Verdict{Kind: decode(err), Person: person, Until: until, Err: err}
}

// DecideWaitingForAsk lets an open call's watch use a timely
// reply to a question already in flight. It waits no later than that question's
// original ask deadline or the caller's deadline, whichever is earlier.
func (g *Gate) DecideWaitingForAsk(ctx context.Context, person string) Verdict {
	var pending time.Time
	until, err := g.checkUntil(ctx, person, waitingCheck, &pending)
	return Verdict{Kind: decode(err), Person: person, Until: until, PendingUntil: pending, Err: err}
}

// DecideForNATS starts a question even if the callout has no time to wait for
// it. A saved or absent answer used in the meantime carries its pending cutoff.
func (g *Gate) DecideForNATS(ctx context.Context, person string) Verdict {
	var pending time.Time
	until, err := g.checkUntil(ctx, person, natsCheck, &pending)
	return Verdict{Kind: decode(err), Person: person, Until: until, PendingUntil: pending, Err: err}
}

// decode classifies a held-but-unkept answer and a passed deadline before their shared
// errUncheckable sentinel.
func decode(err error) Kind {
	switch held := errors.Is(err, errHeld); {
	case err == nil:
		return Served
	case held && errors.Is(err, errUncheckable):
		return HeldUnkept
	case held:
		return Held
	case errors.Is(err, errDeadlinePassed):
		return DeadlinePassed
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return BrokerRefused
	case errors.Is(err, errAdmissionAskBudget):
		return AskBudgetElapsed
	}
	return Uncheckable
}

// Words gives callers the reason for a refusal without exposing the underlying error.
func (v Verdict) Words() string {
	switch v.Kind {
	case Served:
		return ""
	case Held:
		return v.HeldWords()
	}
	return "whether Dispatch holds " + v.Person + " cannot be read: " + kindWords(v.Kind)
}

// kindWords gives the fixed reason for a check that could not decide whether the person is held.
func kindWords(k Kind) string {
	switch k {
	case HeldUnkept:
		return "the broker could not keep Dispatch's answer that holds them"
	case DeadlinePassed:
		return "Dispatch's answer that they are not held has passed its deadline, or Dispatch has never confirmed them"
	case BrokerRefused:
		return "Dispatch refused the broker's own account"
	case AskBudgetElapsed:
		return "the request did not leave enough time to ask Dispatch; try again"
	}
	return "the broker could not ask Dispatch, nor read the last answer Dispatch gave"
}

// HeldWords is what a point that refuses the person as held says: who is held and what ends the
// hold: the person's next sign-in to Dispatch, or Dispatch confirming them with Google again.
// The airlock's watch says it for HeldUnkept too.
func (v Verdict) HeldWords() string {
	return fmt.Sprintf("%[1]s's credentials are held by Dispatch; they work again when %[1]s signs in to Dispatch, or when Dispatch can confirm %[1]s with Google again", v.Person)
}

// Refusal is how a route refuses the person: 0, "" and "" for Served; 403 CodeHeld for Held; and
// 503 CodeUncheckable for every kind that decides nothing, HeldUnkept among them; each with Words.
func (v Verdict) Refusal() (status int, code, words string) {
	switch v.Kind {
	case Served:
		return 0, "", ""
	case Held:
		return http.StatusForbidden, CodeHeld, v.Words()
	}
	return http.StatusServiceUnavailable, CodeUncheckable, v.Words()
}
