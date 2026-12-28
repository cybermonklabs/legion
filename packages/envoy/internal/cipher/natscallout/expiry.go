package natscallout

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

// SessionExpiryBudget divides the time from a credential-ending commit to a closed session socket.
// Six of its terms sum to that time; the jitter is outside the sum, because it only moves an
// expiry earlier.
type SessionExpiryBudget struct {
	// Horizon is how long after the answer's send a session user may live.
	Horizon time.Duration
	// Freshness is the age an answer may have when the expiry is set.
	Freshness time.Duration
	// Skew is the allowance between the callout's clock and the server's.
	Skew time.Duration
	// Quantum is how late the server's expiry timer may fire, since it arms whole seconds.
	Quantum time.Duration
	// AuthTimeout is how long the server waits for the callout after a second CONNECT, and the
	// longest wait a request may allow.
	AuthTimeout time.Duration
	// Scheduling is the margin from the timer to the closed socket.
	Scheduling time.Duration
	// Jitter is the largest spread drawn for one connection.
	Jitter time.Duration
}

// budgetBound is the time from the credential-ending commit to the closed socket that the six
// summed terms divide.
const budgetBound = 10 * time.Second

// serverQuantum is the whole second the NATS server arms its expiry timer for.
const serverQuantum = time.Second

var (
	// ErrExpiryUnset is what a zero budget answers: the setting is absent, so no session takes an
	// expiry from it and no wait is refused for it.
	ErrExpiryUnset = errors.New("natscallout: no session expiry budget is set")

	// ErrNoIssueTime, ErrNoRequestExpiry and ErrLongAuthWait are the three refusals of Admit.
	ErrNoIssueTime     = errors.New("natscallout: the authorization request carries no issue time")
	ErrNoRequestExpiry = errors.New("natscallout: the authorization request carries no expiry")
	ErrLongAuthWait    = errors.New("natscallout: the authorization request allows a longer wait than the budget's authorization timeout")
)

// ServerClock holds what a session CONNECT's decision knows of the server's clock. IssuedAt and
// RequestExpires are the authorization request's own stamps, written by the server on its clock.
// The two durations run on the callout's monotonic clock from the request's arrival: to the start
// of the introspection whose answer admits the connection, and to the moment the callout sets the
// expiry. Nothing here reads a wall clock.
type ServerClock struct {
	IssuedAt, RequestExpires               time.Time
	ArrivalToIntrospection, ArrivalToReply time.Duration
}

// ParseSessionExpiryBudget reads the value of BROKER_NATIVE_SESSION_EXPIRY: each of the seven
// terms once, as a key and a Go duration, separated by spaces.
func ParseSessionExpiryBudget(value string) (SessionExpiryBudget, error) {
	var budget SessionExpiryBudget
	terms := map[string]*time.Duration{
		"horizon":     &budget.Horizon,
		"freshness":   &budget.Freshness,
		"skew":        &budget.Skew,
		"quantum":     &budget.Quantum,
		"authtimeout": &budget.AuthTimeout,
		"scheduling":  &budget.Scheduling,
		"jitter":      &budget.Jitter,
	}
	read := map[string]bool{}
	for _, field := range strings.Fields(value) {
		key, raw, found := strings.Cut(field, "=")
		if !found {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q is no key and Go duration separated by %q", field, "=")
		}
		term, known := terms[key]
		if !known {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q names no budget term; the terms are %s", key, strings.Join(termNames(), ", "))
		}
		if read[key] {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q is set more than once", key)
		}
		length, err := time.ParseDuration(raw)
		if err != nil {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q is no Go duration: %w", key, err)
		}
		if length < 0 {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q is %s, and no term is negative", key, length)
		}
		// No term is longer than the bound, so the six summed below stay far inside a Duration.
		if length > budgetBound {
			return SessionExpiryBudget{}, fmt.Errorf("the term %q is %s, past the %s from the ending commit to the closed socket", key, length, budgetBound)
		}
		*term, read[key] = length, true
	}
	var missing []string
	for _, key := range termNames() {
		if !read[key] {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return SessionExpiryBudget{}, fmt.Errorf("the terms %s are missing", strings.Join(missing, ", "))
	}
	if sum := budget.sum(); sum > budgetBound {
		return SessionExpiryBudget{}, fmt.Errorf("the summed terms are %s, past the %s from the ending commit to the closed socket", sum, budgetBound)
	}
	if budget.Jitter > budget.Horizon/2 {
		return SessionExpiryBudget{}, fmt.Errorf("the jitter %s is past half the horizon %s", budget.Jitter, budget.Horizon)
	}
	if budget.Quantum != serverQuantum {
		return SessionExpiryBudget{}, fmt.Errorf("the quantum is %s, and the server arms its timer for %s", budget.Quantum, serverQuantum)
	}
	if budget.AuthTimeout%time.Second != 0 {
		return SessionExpiryBudget{}, fmt.Errorf("the authorization timeout %s is no whole number of seconds, which is all the request's wait reads", budget.AuthTimeout)
	}
	return budget, nil
}

// termNames lists the keys in the order the setting's value writes them.
func termNames() []string {
	return []string{"horizon", "freshness", "skew", "quantum", "authtimeout", "scheduling", "jitter"}
}

// sum is the six terms that divide the bound. The jitter is outside it. The parser refuses each
// term past the bound before it sums, so the sum cannot wrap.
func (b SessionExpiryBudget) sum() time.Duration {
	return b.Horizon + b.Freshness + b.Skew + b.Quantum + b.AuthTimeout + b.Scheduling
}

// Set reports whether a budget was parsed from a present setting.
func (b SessionExpiryBudget) Set() bool { return b != SessionExpiryBudget{} }

// Admit refuses, before a decision commits anything, a session CONNECT whose authorization
// request carries no issue time, one whose request carries no expiry, and one whose request
// allows a longer wait than the budget's authorization timeout. It reads no clock. A zero budget
// answers ErrExpiryUnset and refuses nothing.
func (b SessionExpiryBudget) Admit(c ServerClock) error {
	if !b.Set() {
		return ErrExpiryUnset
	}
	if c.IssuedAt.IsZero() {
		return ErrNoIssueTime
	}
	if c.RequestExpires.IsZero() {
		return ErrNoRequestExpiry
	}
	if wait := c.RequestExpires.Sub(c.IssuedAt); wait > b.AuthTimeout {
		return fmt.Errorf("%w: the request allows %s and the term is %s", ErrLongAuthWait, wait, b.AuthTimeout)
	}
	return nil
}

// For is the expiry a session user takes, read on the server's own clock: the earliest of the
// token's expiry, the person's not-held deadline, the answer's send plus its validity, the
// answer's send plus the horizon, and the moment the callout sets the expiry plus the horizon
// less this connection's jitter, rounded down to the whole second.
//
// The anchor of the callout's two moments is the request's issue time, which the server stamps on
// its own clock, plus the time the callout's monotonic clock has run since the request arrived, so
// no clock skew enters and no wall clock is read. The jitter counts from the reply, not from the
// send, so a slow decision does not spend a life it never had; the send-based times then hold it.
func (b SessionExpiryBudget) For(answer oauthwire.Introspection, c ServerClock, jitter time.Duration) (time.Time, error) {
	if err := b.Admit(c); err != nil {
		return time.Time{}, err
	}
	if jitter < 0 || jitter > b.Jitter {
		return time.Time{}, fmt.Errorf("natscallout: this connection's jitter %s is outside the budget's 0 to %s", jitter, b.Jitter)
	}
	validFor, err := ciphertoken.ValidFor(answer)
	if err != nil {
		return time.Time{}, err
	}
	send, reply := c.IssuedAt.Add(c.ArrivalToIntrospection), c.IssuedAt.Add(c.ArrivalToReply)
	expiry := send.Add(b.Horizon)
	for _, candidate := range []time.Time{
		send.Add(validFor),
		reply.Add(b.Horizon - jitter),
	} {
		if candidate.Before(expiry) {
			expiry = candidate
		}
	}
	for _, unix := range []int64{answer.ExpiresAt, answer.NotHeldUntil} {
		if unix > 0 {
			if candidate := time.Unix(unix, 0); candidate.Before(expiry) {
				expiry = candidate
			}
		}
	}
	return expiry.Truncate(time.Second), nil
}
