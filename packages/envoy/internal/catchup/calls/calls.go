// Package calls answers what a session asks about its mail. It knows no subject of a call, no login and no metric.
//
// A call reads at most 32 replaced sessions at once: there can be a thousand of them, and all calls of a replica
// share its places.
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
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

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

// ReplacedUnread keeps the whole mail part of a heartbeat unknown, for as long as it lasts.
const ReplacedUnread lists.Case = "replaced_unread"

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
	// Renames are the former names of GitHub's repositories, under which references to CI events can still lie.
	Renames ghrename.Renames
	// SourceCheck leaves a stored message out whose stated source may not stand on the subject under which it was first
	// stored.
	SourceCheck bool
	Found       func(c lists.Case, session string)
	Walker      *chains.Walker
	// Member is the member that each session is judged as, since no sign-in says which one it is. The zero value is a
	// limited member, and the service leaves it so.
	Member visible.Member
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
	// ReadLater is a text that Mail has read more than a minute after the log stored its message, whether or not it then
	// went out.
	ReadLater Fate = "read_later"
)

// ErrBusy means that the session has a call of the same kind under way.
var ErrBusy = errors.New("calls: the session has a call of the same kind under way")

type Calls struct {
	settings Settings
	moves    func(ctx context.Context, store *stores.Store, session string) moveRecord

	mu     sync.Mutex
	taken  map[takenEntry]int64
	hidden map[string]hiddenLate

	searches, singles sync.Map
	oneTurn           chan struct{}
}

func New(s Settings) *Calls {
	return &Calls{settings: s, moves: readMove, taken: map[takenEntry]int64{}, hidden: map[string]hiddenLate{}, oneTurn: make(chan struct{}, 1)}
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

// Wait is when the caller of a failed call may ask again, and whether the record has no room for a gap. The time is
// drawn at random between Min and Max, and is shorter for a sign-in that waited behind others.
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

func overtaken(err error) bool {
	var again *lists.TryAgain
	return errors.Is(err, lists.ErrChanged) && !errors.As(err, &again)
}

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
