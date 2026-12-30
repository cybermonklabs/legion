// Package lists keeps one session's list right across the log, its copy and fan-out's row, and notes each loss in
// the session's record before anybody goes by the list.
package lists

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
)

// Case is a finding that an operator has to hear of.
type Case string

const (
	ListForeign       Case = "list_foreign"
	ListPassedOver    Case = "list_passed_over"
	ListNumberTooHigh Case = "list_number_too_high"
	NumberWentBack    Case = "number_went_back"
	StoreSettings     Case = "store_settings"
	ValueTooLarge     Case = "value_too_large"
)

// Did is a write that the service made by itself.
type Did string

const (
	Renewed   Did = "renewed"
	Repaired  Did = "repaired"
	TakenOver Did = "taken_over"
	Compared  Did = "compared"
)

type Settings struct {
	Clock  clock.Clock
	Owners marks.Owners
	Found  func(c Case, session string)
	Done   func(d Did)
}

// Keeper holds what the calls and duties of one replica share. It holds no connection and no answer.
type Keeper struct{}

func NewKeeper(s Settings) *Keeper {
	panic("signature only")
}

// TryAgain says that nothing can be decided now. Whatever was written until then is right by itself.
type TryAgain struct {
	Why      string
	Err      error
	GapsFull bool
	Crowded  bool
}

func (e *TryAgain) Error() string {
	panic("signature only")
}

func (e *TryAgain) Unwrap() error {
	panic("signature only")
}

// Ask is what a call brings.
type Ask struct {
	Base      *mailrules.LogPosition
	BaseWrite string
	Start     bool
	Whole     bool
	// AllSlices asks whether each slice of fan-out has a place. A heartbeat does not need it.
	AllSlices bool
	// Move is the number of the session's newest move. A list with a lower one is from before it.
	Move uint64
}

// State is a session whose list is settled.
type State struct {
	Session    string
	Log        stores.Identity
	Mailboxes  stores.Identity
	FanoutID   string
	Place      native.FanoutPlace
	Row        native.FanoutRow
	RowStands  bool
	CopyAt     stores.Record
	Copy       stores.ListCopy
	RecordAt   stores.Record
	Record     stores.Session
	Newest     *mailrules.ListEntry
	NewestList listentry.List
	Mark       *mailrules.WholeWanted
	Base       *mailrules.LogPosition
	BaseWrite  string
	BaseLost   bool
	Gap        *mailrules.Gap
	NoList     bool
}

// Settle reads a session until its copy, the log and fan-out's row agree, and puts right what differs. Each failure
// is a *TryAgain.
func (k *Keeper) Settle(ctx context.Context, store *stores.Store, session string, ask Ask) (State, error) {
	panic("signature only")
}

// Why is the reason of a writing, in the word of the copy.
type Why string

const (
	Change Why = "change"
	// Closed is a list from which the service took a topic that is closed now. No program sent it.
	Closed  Why = "closed"
	Renewal Why = "renewal"
	Lost    Why = "lost"
)

// Next is the entry to write.
type Next struct {
	List listentry.List
	Kind string
	Why  Why
	Base *mailrules.LogPosition
}

// ErrChanged says that another writer was first. The caller settles again.
var ErrChanged = errors.New("lists: the copy has changed since it was read")

// Write stores next in the copy, the log and the copy again, each on the condition of what at says.
func (k *Keeper) Write(ctx context.Context, store *stores.Store, at State, next Next) (State, error) {
	panic("signature only")
}

// Note changes the record in one conditional write.
func (k *Keeper) Note(ctx context.Context, store *stores.Store, at State, edit func(*stores.Session) error) (State, error) {
	panic("signature only")
}

// NoteGap is Note with a gap in the same write. It joins the gap with an open one of the same mailbox.
func (k *Keeper) NoteGap(ctx context.Context, store *stores.Store, at State, gap mailrules.Gap, edit func(*stores.Session) error) (State, error) {
	panic("signature only")
}

// SignInWait is how long a sign-in waits for its place and its group together.
const SignInWait = 7 * time.Second

// AwaitGroup waits until both ends of the group of seq were read in the last minute.
func (k *Keeper) AwaitGroup(ctx context.Context, store *stores.Store, seq uint64) error {
	panic("signature only")
}

// Attendance is when a session was last heard, and whether it counts as present.
type Attendance struct {
	Present bool
	Last    time.Time
}

// Renew writes a session's list again if its age or the session's absence asks for it, and reports whether it did.
func (k *Keeper) Renew(ctx context.Context, store *stores.Store, session string, seen Attendance) (bool, error) {
	panic("signature only")
}

// Compare settles a session for the holder of the duty, who may ask for a last entry where no number is known.
func (k *Keeper) Compare(ctx context.Context, store *stores.Store, session string) error {
	panic("signature only")
}
