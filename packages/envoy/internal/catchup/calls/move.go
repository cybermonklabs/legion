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

const (
	moveOpen    = "open"
	moveClosed  = "closed"
	moveMissing = "missing"
	moveUnread  = "unread"
)

type moveRecord struct {
	state      string
	err        error
	onNewPath  bool
	change     uint64
	since      int64
	start      mailrules.LogPosition
	startKnown bool
	topics     []string
}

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

func (r moveRecord) tellsAlone() bool {
	return r.state != moveMissing && r.state != moveUnread
}

func (c *Calls) admit(session string, record moveRecord, request native.SessionListRequest, last listentry.List) error {
	cameBy := valueOf(last.CameBy)
	named := &cameBy
	if request.Start {
		named = request.PathChange
	}
	access := moveAccess(record, named, last)
	if access.Alarm {
		c.settings.Found(MoveUnknown, session)
	}
	if access.Serve {
		return nil
	}
	return &lists.TryAgain{Why: "the session's move is " + record.state, Err: record.err}
}

func moveAccess(record moveRecord, named *uint64, last listentry.List) mailrules.MoveAccessDecision {
	return mailrules.MoveAccess(mailrules.MoveAccessFacts{
		State: record.state, PathChange: named, LastCameBy: valueOf(last.CameBy), LastLeftBy: valueOf(last.LeftBy),
		RecordChange: record.change, OnNewPath: record.onNewPath,
	})
}

type stay struct {
	mailrules.MoveDecision
	move  uint64
	old   []string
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

func readSavedWord(word string) *mailrules.MoveSaved {
	number, logID, _ := strings.Cut(word, ".")
	move, err := strconv.ParseUint(number, 10, 64)
	if err != nil || move == 0 || logID == "" || savedWord(move, logID) != word {
		return nil
	}
	return &mailrules.MoveSaved{Move: move, LogID: logID}
}
