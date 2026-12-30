// Package calls answers what a session asks about its mail. It knows no subject, no login and no metric.
package calls

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The waits of an answer unavailable are drawn at random between Min and Max. The shorter ones are for a sign-in
// that waited behind others.
const (
	RetryMin       = 5 * time.Second
	RetryMax       = 30 * time.Second
	SignInRetryMin = 2 * time.Second
	SignInRetryMax = 10 * time.Second
)

// MoveUnknown is counted beside the cases of lists.
const MoveUnknown lists.Case = "move_unknown"

// PlaceWrong is a place of the record above each copy of its mailbox.
const PlaceWrong lists.Case = "place_wrong"

// The kinds of an entry on a session's list subject, in the words of the rules.
const (
	kindList     = "list"
	kindOwnEnd   = "session_end"
	kindHandover = "handover"
)

type Settings struct {
	Clock   clock.Clock
	Places  *stores.Places
	Keeper  *lists.Keeper
	Private *topics.Private
	// MayFollow holds the patterns of what a program may follow.
	MayFollow []string
	Found     func(c lists.Case, session string)
	Walker    *chains.Walker
	// Copies counts what became of n copies.
	Copies func(what Fate, n int)
}

// Fate is what became of a copy.
type Fate string

const (
	Confirmed Fate = "confirmed"
	Rejected  Fate = "refused"
	Repeated  Fate = "repeated"
	Expired   Fate = "expired"
)

type Calls struct {
	settings Settings
	moves    func(ctx context.Context, store *stores.Store, session string) moveRecord

	mu    sync.Mutex
	taken map[takenEntry]int64
}

func New(s Settings) *Calls {
	return &Calls{settings: s, moves: readMove, taken: map[takenEntry]int64{}}
}

// Caller is a session whose stated rights fit the subject of its call.
type Caller struct {
	Session   string
	ContextID string
	Scope     native.CanonicalScope
}

// Refused is a refusal of the whole call that is no wait. MailboxID stands beside other_mailbox alone.
type Refused struct{ Code, MailboxID string }

func (e *Refused) Error() string {
	return "calls: refused with " + e.Code
}

// Wait is when the caller of a failed call may ask again, and whether the record has no room for a gap.
func Wait(err error) (after time.Duration, gapsFull bool) {
	var again *lists.TryAgain
	if !errors.As(err, &again) {
		return between(RetryMin, RetryMax), false
	}
	if again.Crowded {
		return between(SignInRetryMin, SignInRetryMax), again.GapsFull
	}
	return between(RetryMin, RetryMax), again.GapsFull
}

// overtaken reports whether another writer was first. A lists.TryAgain can have that for its reason, and then
// deciding anew has been tried already.
func overtaken(err error) bool {
	var again *lists.TryAgain
	return errors.Is(err, lists.ErrChanged) && !errors.As(err, &again)
}

// notCrowded is the failure of a call that is no sign-in: only a sign-in comes back after the shorter wait.
func notCrowded(err error) error {
	var again *lists.TryAgain
	if !errors.As(err, &again) || !again.Crowded {
		return err
	}
	longer := *again
	longer.Crowded = false
	return &longer
}

func between(least, most time.Duration) time.Duration {
	return least + mathrand.N(most-least+1)
}

func retryAfterMs() uint64 {
	return uint64(between(RetryMin, RetryMax).Milliseconds())
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// lastEntry is the last entry on a settled session's list subject, or nil. rights are those that it states.
func lastEntry(at lists.State, rights mailrules.ListRights) *mailrules.List {
	if at.Newest == nil {
		return nil
	}
	entry := forms.Current(*at.Newest, at.NewestList, rights)
	return &entry
}

func scopeOf(at lists.State) (native.CanonicalScope, error) {
	var scope native.CanonicalScope
	if err := json.Unmarshal(at.NewestList.Scope, &scope); err != nil {
		return native.CanonicalScope{}, fmt.Errorf("calls: read the rights of the list: %w", err)
	}
	return scope, nil
}

func valueOf(number *uint64) uint64 {
	if number == nil {
		return 0
	}
	return *number
}
