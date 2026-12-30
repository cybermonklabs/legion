package calls

import (
	"context"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The states of the record of a session's moves, in the words of the rules.
const (
	moveOpen    = "open"
	moveClosed  = "closed"
	moveMissing = "missing"
	moveUnread  = "unread"
)

// moveRecord is what the record of a session's moves between its two paths says of the newest one.
type moveRecord struct {
	state      string
	err        error
	onNewPath  bool
	change     uint64
	start      mailrules.LogPosition
	startKnown bool
	topics     []string
}

// readMove takes each record that stands for a move under way: the form of this build names neither the log's
// identity at the move nor the end of a move.
func readMove(ctx context.Context, store *stores.Store, session string) moveRecord {
	at, _, err := store.ReadTransfer(ctx, session)
	switch {
	case err != nil:
		return moveRecord{state: moveUnread, err: err}
	case at.Value.Data == nil:
		return moveRecord{state: moveMissing}
	}
	return moveRecord{state: moveOpen}
}

// tellsAlone reports whether the record decides without the session's last entry.
func (r moveRecord) tellsAlone() bool {
	return r.state != moveMissing && r.state != moveUnread
}

// admit refuses a session that is on the move, that has moved back, or of which nobody can tell. last is the last
// entry on its list subject.
//
// Only a sign-in names its move. Any other call rests on a list that a sign-in brought, so that list's move stands
// for it.
func (c *Calls) admit(session string, record moveRecord, request native.SessionListRequest, last listentry.List) error {
	cameBy := valueOf(last.CameBy)
	named := &cameBy
	if request.Start {
		named = request.PathChange
	}
	access := mailrules.MoveAccess(mailrules.MoveAccessFacts{
		State: record.state, PathChange: named, LastCameBy: cameBy, LastLeftBy: valueOf(last.LeftBy),
		RecordChange: record.change, OnNewPath: record.onNewPath,
	})
	if access.Alarm {
		c.settings.Found(MoveUnknown, session)
	}
	if access.Serve {
		return nil
	}
	return &lists.TryAgain{Why: "the session's move is " + record.state, Err: record.err}
}

// stay is how a session came to this path, and what its next list owes to that.
type stay struct {
	mailrules.MoveDecision
	move uint64
	// old holds the topics of the old path of which the answer has to speak.
	old []string
	// saved is the word for the host, empty where the session never moved or its move could not be read.
	saved string
}

func stayOf(record moveRecord, request native.SessionListRequest, at lists.State) stay {
	if record.state != moveClosed {
		return stay{move: valueOf(at.NewestList.CameBy)}
	}
	out := stay{move: record.change, MoveDecision: mailrules.FirstListAfterMove(moveFacts(record, at, request.PathChangeSaved))}
	if request.Start && record.change != 0 {
		out.saved = savedWord(record.change, at.Log.Name)
		if out.GetsOldTopics {
			out.old = record.topics
		}
	}
	return out
}

func moveFacts(record moveRecord, at lists.State, word string) mailrules.MoveFacts {
	facts := mailrules.MoveFacts{
		Move: record.change, LogID: at.Log.Name, Start: record.start, StartKnown: record.startKnown, LogFirst: at.Log.Info.State.FirstSeq,
		LastMove: valueOf(at.NewestList.CameBy), RecordMove: at.Record.PlaceSetFor, FirstListOpen: at.Record.FirstListOpen,
		Saved: readSavedWord(word),
	}
	if from := at.NewestList.From; from != nil {
		facts.LastFrom = &mailrules.LogPosition{LogID: from.LogID, LogSeq: from.LogSeq}
	}
	if at.RowStands {
		facts.Newest.Seq, facts.CopyMove = chains.Index(at.Row, at.Mailboxes).Newest, at.Row.Change
	}
	return facts
}

func savedWord(move uint64, logID string) string {
	return strconv.FormatUint(move, 10) + "." + logID
}

// readSavedWord returns nil for a word that savedWord did not make.
func readSavedWord(word string) *mailrules.MoveSaved {
	number, logID, _ := strings.Cut(word, ".")
	move, err := strconv.ParseUint(number, 10, 64)
	if err != nil || move == 0 || logID == "" || savedWord(move, logID) != word {
		return nil
	}
	return &mailrules.MoveSaved{Move: move, LogID: logID}
}
