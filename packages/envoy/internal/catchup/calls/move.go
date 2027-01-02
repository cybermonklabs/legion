package calls

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	moveOpen    = "open"
	moveClosed  = "closed"
	moveUnknown = "unknown"
	moveMissing = "missing"
	moveUnread  = "unread"
)

var errMoveUnknown = errors.New("calls: the record of the move has the state unknown, or one that this build does not know")

type moveRecord struct {
	state      string
	err        error
	onNewPath  bool
	change     uint64
	opened     int64
	began      time.Time
	log        string
	start      uint64
	startKnown bool
	topics     []string
	lost       []native.TransferLoss
}

func readMove(ctx context.Context, store *stores.Store, session string) moveRecord {
	at, transfer, err := store.ReadTransfer(ctx, session)
	switch {
	case err != nil:
		return moveRecord{state: moveUnread, err: err}
	case at.Value.Data == nil:
		return moveRecord{state: moveMissing}
	}
	return moveOf(transfer)
}

func knownMove(ctx context.Context, store *stores.Store, session string) (moveRecord, error) {
	record := readMove(ctx, store, session)
	if record.state == moveUnread || record.state == moveUnknown {
		return record, &lists.TryAgain{Why: "the session's move is " + record.state, Err: record.err}
	}
	return record, nil
}

func moveOf(transfer native.Transfer) moveRecord {
	switch transfer.State {
	case native.TransferOpen:
		record := moveRecord{state: moveOpen, opened: transfer.OpenedAt.UnixMilli()}
		if change := transfer.Change; change != nil && change.TransferID == transfer.TransferID {
			record.change = change.Place
		}
		return record
	case native.TransferClosed:
		return endedMove(transfer.OpenedAt, transfer.Change)
	}
	return moveRecord{state: moveUnknown, err: errMoveUnknown}
}

func endedMove(opened time.Time, change *native.TransferChange) moveRecord {
	if change == nil {
		return moveRecord{state: moveMissing}
	}
	record := moveRecord{state: moveClosed, change: change.Place, onNewPath: change.Side == native.SideNative}
	if start := change.Start; start != nil {
		record.log, record.start, record.startKnown, record.topics = start.Log, start.Seq, start.Reason == "", start.Topics
		record.began = change.At
		if opened.Before(record.began) {
			record.began = opened
		}
		if !start.At.IsZero() {
			record.began = start.At
		}
		record.lost = start.Lost
	}
	return record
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
	facts := accessFacts(record, named, last)
	facts.Start, facts.Saved = request.Start, readSavedWord(request.PathChangeSaved)
	access := mailrules.MoveAccess(facts)
	if access.Alarm {
		c.settings.Found(MoveUnknown, session)
	}
	if access.Serve {
		return nil
	}
	return &lists.TryAgain{Why: "the session's move is " + record.state, Err: record.err}
}

func accessFacts(record moveRecord, named *uint64, last listentry.List) mailrules.MoveAccessFacts {
	return mailrules.MoveAccessFacts{
		State: record.state, PathChange: named, LastCameBy: valueOf(last.CameBy), LastLeftBy: valueOf(last.LeftBy),
		RecordChange: record.change, OnNewPath: record.onNewPath,
	}
}

type stay struct {
	mailrules.MoveDecision
	move     uint64
	moveLost uint64
	old      []string
	saved    string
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
	if len(record.lost) != 0 && !out.Gap {
		out.moveLost = record.change
	}
	return out
}

func moveFacts(record moveRecord, at lists.State, word string) mailrules.MoveFacts {
	start := mailrules.LogPosition{LogID: at.Log.NameAt(record.log, record.began), LogSeq: record.start}
	facts := mailrules.MoveFacts{
		Move: record.change, LogID: at.Log.Name, Start: start, StartKnown: record.startKnown, LogFirst: at.Log.Info.State.FirstSeq,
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
