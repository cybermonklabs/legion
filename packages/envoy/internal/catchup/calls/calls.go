// Package calls answers what a session asks about its mail, and what an operator asks about the mail of a session. It also
// takes the steps that package duties asks for: through an open look (Calls.GoThrough), and through the names of a renewed
// list (Calls.NamesStand). It knows no subject of a call, no login and no metric.
//
// A heartbeat reads at most 16 replaced sessions at once: there can be a thousand of them, and all calls of a replica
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
	"github.com/sjawhar/envoy/internal/bus"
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

	saysWhyWithin = 200 * time.Millisecond
)

// MoveUnknown is counted beside the cases of lists.
const MoveUnknown lists.Case = "move_unknown"

// PlaceWrong is a place of the record above each copy of its mailbox.
const PlaceWrong lists.Case = "place_wrong"

// ReplacedUnread keeps the whole mail part of a heartbeat unknown, for as long as it lasts.
const ReplacedUnread lists.Case = "replaced_unread"

// LeftOutStays is a session beyond the newest ones that another keeps the names of. Its handover to that one was not
// ended, or it still stands among the unfinished ones there.
const LeftOutStays lists.Case = "left_out_stays"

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
	// Copies counts what became of n copies.
	Copies func(what Fate, n int)
	// Seen gives what the service's own record and the presence say of a session, and when it was last heard. That is
	// zero where the store has forgotten the session.
	Seen func(ctx context.Context, session string) (facts mailrules.PresenceFacts, last time.Time)
	// Heard gives the programs of a session too, for a report. An error says that the presence was not read.
	Heard func(ctx context.Context, session string) (Heard, error)
	// OldSilent says for a report whether the consumer of the reader of old copies gives no answer or is not there. Only
	// the replica that reads old copies knows it.
	OldSilent func(ctx context.Context) (silent, known bool)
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

	mu     sync.Mutex
	taken  map[takenEntry]int64
	hidden map[string]hiddenLate
	asked  map[string]time.Time
	rounds map[string]round

	searches, singles sync.Map
	oneTurn           chan struct{}
}

func New(s Settings) *Calls {
	return &Calls{settings: s, taken: map[takenEntry]int64{}, hidden: map[string]hiddenLate{}, asked: map[string]time.Time{}, rounds: map[string]round{}, oneTurn: make(chan struct{}, 1)}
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

type soonAgain struct{ error }

func (s soonAgain) Unwrap() error { return s.error }

func againSoon(err error, soon bool) error {
	if err == nil || !soon {
		return err
	}
	return soonAgain{err}
}

func soonInACrowd(ctx context.Context, store *stores.Store, err error) error {
	soon := ctx.Err() != nil || store.MetSilence()
	for _, met := range []error{context.DeadlineExceeded, stores.ErrNoPlace, bus.ErrNoLeaderAnswered, lists.ErrChanged} {
		soon = soon || errors.Is(err, met)
	}
	return againSoon(err, soon)
}

// Soon gives err the shortest time of Wait, for a call that failed while a connection of its service was lost or made
// anew. An error that says that others had taken all places keeps its time.
func Soon(err error) error {
	var again *lists.TryAgain
	behindOthers := errors.Is(err, stores.ErrNoPlace) || errors.As(err, &again) && again.Crowded
	return againSoon(err, !behindOthers)
}

func (c *Calls) privateProjects(ctx context.Context, conns stores.Conns, store *stores.Store) visible.PrivateList {
	defer store.NotesWait(time.Now())
	return c.settings.Private.List(ctx, conns)
}

func inTimeToSayWhy(ctx context.Context) (context.Context, context.CancelFunc) {
	ends, limited := ctx.Deadline()
	if !limited {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, ends.Add(-saysWhyWithin))
}

// Wait is when the caller of a failed call may ask again, and whether the record has no room for a gap. The time is
// drawn at random between Min and Max. It is shorter for a sign-in that waited behind others. It is shortest where the
// list is being written, since that is soon over, where the call has waited long for a store, where a crowd has kept a
// Mail or a Receipt back, and for an error of Soon.
func Wait(err error) (after time.Duration, gapsFull bool) {
	var again *lists.TryAgain
	decidesLater := errors.As(err, &again)
	gapsFull = decidesLater && again.GapsFull
	switch {
	case errors.As(err, new(soonAgain)):
		return between(shortRetryMin, shortRetryMax), gapsFull
	case decidesLater && again.Crowded:
		return between(SignInRetryMin, SignInRetryMax), gapsFull
	case decidesLater && errors.Is(err, lists.ErrBeingWritten):
		return between(shortRetryMin, shortRetryMax), gapsFull
	}
	return between(RetryMin, RetryMax), gapsFull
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
