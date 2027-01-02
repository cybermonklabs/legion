// Package lists keeps one session's list right across the log, its copy and fan-out's row, and notes each loss in
// the session's record before the copy forgets what shows it, and before anybody goes by the list. The record also has
// the rights of a list before the copy has the list, since a receipt under other rights moves no place.
package lists

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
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
	ListOld           Case = "list_old"
	HandoverOld       Case = "handover_old"
)

// Did is a write that the service made by itself.
type Did string

const (
	Renewed    Did = "renewed"
	Repaired   Did = "repaired"
	TakenOver  Did = "taken_over"
	Compared   Did = "compared"
	HandedOver Did = "handed_over"
	NamesKept  Did = "names_kept"
)

// Cause is what kept a call from a decision, in the word of envoy_catchup_calls_total. It names no session.
type Cause string

const (
	// CauseNoTurn is a wait behind others of its kind that took too long.
	CauseNoTurn Cause = "no_turn"
	// CauseMove is a move of the session that is open, has no known state, or has led it to the old path.
	CauseMove Cause = "move"
	// CauseOtherWriter is another writer that was first, or that still writes the list.
	CauseOtherWriter Cause = "other_writer"
	// CauseOtherIdentity is a store that took the place of another or lost its newest numbers, or an entry that counts in
	// another log.
	CauseOtherIdentity Cause = "other_identity"
	// CauseNotCompared is a store that is new, and to which the comparison of the lists or fan-out has not come yet.
	CauseNotCompared Cause = "not_compared"
	// CausePrivateProjects is a list of the private projects that is not read.
	CausePrivateProjects Cause = "private_projects"
)

type Settings struct {
	Clock clock.Clock
	Found func(c Case, session string)
	Done  func(d Did)
	// Wanted hears once of each new whole_wanted, after the copy holds it: the older list has to be renewed if no
	// whole one has come a minute later. It runs on the goroutine of the write, so it must return at once. It can be nil.
	Wanted func(session string)
}

// Keeper holds what the calls and duties of one replica share. It holds no connection and no answer.
type Keeper struct {
	settings Settings
	signIns  *logReads
	others   *logReads
	missing  *missing

	mu     sync.Mutex
	placed [2]string
}

func NewKeeper(s Settings) *Keeper {
	read := newReadGroups()
	return &Keeper{settings: s, signIns: newLogReads(signInGroups, read), others: newLogReads(otherGroups, read), missing: newMissing(s.Clock)}
}

// TryAgain says that nothing can be decided now. Whatever was written until then is right by itself. Crowded says that
// others took what the call needed, and Group that it was the wait for a group of the log's numbers that took too long.
// Cause is set where Err does not tell it.
type TryAgain struct {
	Why      string
	Err      error
	Cause    Cause
	GapsFull bool
	Crowded  bool
	Group    bool
}

func (e *TryAgain) Error() string {
	if e.Err == nil {
		return "lists: " + e.Why
	}
	return fmt.Sprintf("lists: %s: %v", e.Why, e.Err)
}

func (e *TryAgain) Unwrap() error { return e.Err }

// ErrBeingWritten says that a writing of the list began less than WriterHas ago. After that time whoever meets it
// finishes it.
var ErrBeingWritten = &TryAgain{Why: "the list is being written", Cause: CauseOtherWriter}

// ErrChanged says that another writer was first. The caller settles again.
var ErrChanged = errors.New("lists: the copy has changed since it was read")

// ErrOtherStore is ErrChanged where a store has taken the place of another since it was read.
var ErrOtherStore = fmt.Errorf("%w: a store has another identity", ErrChanged)

// ErrLogTakesNothing says that the log itself refused or did not answer, so that the next list has little hope either.
var ErrLogTakesNothing = errors.New("lists: the log refuses or does not answer")

// Ask is what a call brings.
type Ask struct {
	Base      *mailrules.LogPosition
	BaseWrite string
	Start     bool
	Whole     bool
	// AllSlices asks whether each slice of fan-out has a place. A heartbeat does not need it, and only a call without
	// it goes on while a renewal is being written. Once each has a place in a log, that stays so, and nobody asks again.
	AllSlices bool
	// Move is the number of the session's newest move. A list with a lower one is from before it.
	Move uint64
}

// State is a session whose list is settled. Place was read before Row, so that Row speaks for all that Place has passed.
type State struct {
	Session        string
	Log            stores.Identity
	Mailboxes      stores.Identity
	FanoutID       string
	FanoutRecovery stores.Recovery
	Place          native.FanoutPlace
	Row            native.FanoutRow
	// RowStands says that fan-out has a row for the session, whatever list the row names.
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
	// WritingList is the list that is being written, where Copy has one.
	WritingList listentry.List
	// Gap is the gap that this call has noted, or whoever finished its list, as the record holds it.
	Gap *mailrules.Gap
	// Wrote says that the server has answered yes to the write that made this Record. It is false where nothing had to
	// be written, and where only the stored bytes show that the write stands: another replica can have written the same.
	Wrote bool

	ask              Ask
	recordMayBeNewer bool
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
	// TopicsGone leaves the topics out of a handover that is renewed.
	TopicsGone bool
}

// Put writes one value of session among the records, in the version of at. ErrChanged says that another writer was
// first.
func (k *Keeper) Put(ctx context.Context, store *stores.Store, session string, at stores.Record, body []byte) (stores.Record, error) {
	return k.put(ctx, &call{store: store}, session, at, body)
}

// Delete takes one value of session out of the records, in the version of at. ErrChanged says that another writer was
// first.
func (k *Keeper) Delete(ctx context.Context, store *stores.Store, session string, at stores.Record) error {
	got, err := store.DeleteRecord(ctx, stores.WriteTimeout(ctx), at, false)
	switch {
	case err != nil:
		return k.failed(session, "the session's "+at.Key+" was not deleted", err)
	case got.Operation == stores.Stored:
		return nil
	case got.Current.Value.Seq != at.Value.Seq:
		return ErrChanged
	}
	return k.failed(session, "the session's "+at.Key+" was not deleted", got.WriteError)
}

// Failed is the error of a store that a call reads by itself. It counts what an operator has to hear of.
func (k *Keeper) Failed(session, why string, err error) error { return k.failed(session, why, err) }

func (k *Keeper) failed(session, why string, err error) error {
	var again *TryAgain
	switch {
	case errors.Is(err, ErrChanged), errors.As(err, &again):
		return err
	case errors.Is(err, bus.ErrStreamIdentityChanged):
		return fmt.Errorf("%w: %w", ErrChanged, err)
	case errors.Is(err, bus.ErrStreamWentBack):
		k.settings.Found(NumberWentBack, session)
	case errors.Is(err, stores.ErrRecordsSettings):
		k.settings.Found(StoreSettings, session)
	case errors.Is(err, stores.ErrRecordTooLarge):
		k.settings.Found(ValueTooLarge, session)
	}
	return &TryAgain{Why: why, Err: err, Crowded: errors.Is(err, stores.ErrNoPlace)}
}

func fromLog(err error) error {
	if stores.LogTakesNothing(err) {
		return fmt.Errorf("%w: %w", ErrLogTakesNothing, err)
	}
	return err
}
