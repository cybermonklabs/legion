// Package forms turns the stored values of a session's list and record into the values of the rules, and back.
package forms

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Finished is the copy's finished entry. logID is the identity under which the copy's numbers count. nil gives nil.
func Finished(stored *stores.FinishedList, logID string) (*mailrules.ListEntry, error) {
	if stored == nil {
		return nil, nil
	}
	list, err := listentry.DecodeList(stored.List)
	if err != nil {
		return nil, err
	}
	entry := stated(list)
	entry.LogID, entry.Number, entry.WriteID, entry.Count = logID, stored.Seq, stored.Write, stored.Count
	if stored.FirstSeq != stored.Seq {
		entry.FirstNumber = stored.FirstSeq
	}
	return &entry, nil
}

// Landed is an entry as the log holds it. A value that holds nothing gives nil.
//
// Before and BeforeID of the rules' entry stay empty, and stand in the listentry.Entry alone. The copy has no word for
// them, and mailrules.ReconcileList takes two entries that differ in any field for two writings.
func Landed(value bus.StreamValue, logID string) (*mailrules.ListEntry, listentry.Entry, error) {
	if value.Seq == 0 {
		return nil, listentry.Entry{}, nil
	}
	header, err := nats.DecodeHeadersMsg(value.Header)
	if err != nil {
		return nil, listentry.Entry{}, fmt.Errorf("forms: read the headers of the list entry at %d: %w", value.Seq, err)
	}
	held, err := listentry.Decode(header, value.Data)
	if err != nil {
		return nil, listentry.Entry{}, fmt.Errorf("forms: read the list entry at %d: %w", value.Seq, err)
	}
	entry := stated(held.List)
	entry.LogID, entry.Number, entry.WriteID, entry.Count = logID, value.Seq, held.Write, held.Count
	entry.FirstNumber = orZero(held.List.FirstSeq)
	return &entry, held, nil
}

// Unfinished is the entry that the copy says is being written. nil gives nil.
func Unfinished(stored *stores.WritingList) (*mailrules.ListWrite, error) {
	if stored == nil {
		return nil, nil
	}
	list, err := listentry.DecodeList(stored.List)
	if err != nil {
		return nil, err
	}
	entry := stated(list)
	entry.LogID, entry.WriteID, entry.Count = stored.LogID, stored.Write, stored.Count
	entry.Before, entry.BeforeID = stored.After, stored.WriteBefore
	entry.FirstNumber = orZero(list.FirstSeq)
	return &mailrules.ListWrite{Entry: entry, After: stored.After, Above: stored.Above, LogID: stored.LogID}, nil
}

// stated is what the text of an entry says of it, without its numbers and its own id.
func stated(list listentry.List) mailrules.ListEntry {
	entry := mailrules.ListEntry{Kind: "list", FirstWrite: list.FirstWrite}
	switch (listentry.Entry{List: list}).Kind() {
	case listentry.OwnEnd:
		entry.Kind = "session_end"
	case listentry.MoveEnd:
		entry.Kind = "move_end"
	case listentry.Handover:
		entry.Kind = "handover"
		entry.OfList, entry.OfWrite, entry.OwnEnd = list.Handover.OfList, list.Handover.OfWrite, list.Handover.OwnEnd
		entry.TopicsMissing = list.Topics == nil
		// A handover has no word for the end that it repeats. Only the number of the move is left of an end by a move.
		entry.BeforeMove = list.LeftBy != nil
	}
	return entry
}

// Kept is the entry that the log has taken, as the copy keeps it.
func Kept(entry mailrules.ListEntry, list listentry.List) (*stores.FinishedList, error) {
	body, err := listentry.EncodeList(list)
	if err != nil {
		return nil, err
	}
	return &stores.FinishedList{
		Seq: entry.Number, FirstSeq: firstNumber(entry), Write: entry.WriteID, FirstWrite: cmp.Or(list.FirstWrite, entry.WriteID),
		Count: entry.Count, List: body,
	}, nil
}

// Row is the list that fan-out's row names, by its number and its id. A row without a list gives neither.
func Row(row native.FanoutRow) (at mailrules.LogPosition, id string) {
	if row.List == nil {
		return mailrules.LogPosition{}, ""
	}
	return mailrules.LogPosition{LogID: row.LogID, LogSeq: row.List.LogSeq}, row.List.WriteID
}

// Place is fan-out's place in the log.
func Place(place native.FanoutPlace) mailrules.LogPosition {
	return mailrules.LogPosition{LogID: place.LogID, LogSeq: place.LogSeq}
}

// Mark is the copy's whole_wanted. logID is the identity under which the copy's numbers count. nil gives nil.
func Mark(stored *stores.WholeWanted, logID string) *mailrules.WholeWanted {
	if stored == nil {
		return nil
	}
	mark := mailrules.WholeWanted{Every: stored.Every, Since: stored.Since}
	if stored.Above != 0 {
		mark.Above = mailrules.LogPosition{LogID: logID, LogSeq: stored.Above}
	}
	return &mark
}

// StoredMark is mark written on old, whose unknown fields it keeps. It holds the number of Above alone, so it belongs
// into a copy whose log_id is the log of that number.
func StoredMark(old *stores.WholeWanted, mark *mailrules.WholeWanted) *stores.WholeWanted {
	if mark == nil {
		return nil
	}
	var out stores.WholeWanted
	if old != nil {
		out = *old
	}
	out.Above, out.Every, out.Since = mark.Above.LogSeq, mark.Every, mark.Since
	return &out
}

// Current is the list that the rules change. rights are those of its scope.
func Current(entry mailrules.ListEntry, stored listentry.List, rights mailrules.ListRights) mailrules.List {
	list := mailrules.List{
		TopicList: mailrules.TopicList{Topics: stored.Topics},
		LogID:     entry.LogID, Name: firstNumber(entry), ListID: stored.ListID,
		WriteID: entry.WriteID, FirstWrite: entry.FirstWrite, OfWrite: entry.OfWrite, OfList: entry.OfList,
		Kind: entry.Kind, ContextID: stored.ContextID, Rights: rights,
		TopicsMissing: entry.TopicsMissing, OwnEnd: entry.OwnEnd, BeforeMove: entry.BeforeMove,
		CameBy: orZero(stored.CameBy),
	}
	for _, reason := range slices.Sorted(maps.Keys(stored.TakenOff)) {
		for _, topic := range stored.TakenOff[reason] {
			list.TakenOff = append(list.TakenOff, mailrules.TopicRefusal{Topic: topic, Reason: reason})
		}
	}
	if waiting := stored.Waiting; waiting != nil {
		for _, topic := range waiting.Topics {
			list.Waiting = append(list.Waiting, mailrules.WaitingTopic{Topic: topic, Since: waiting.Since})
		}
	}
	if came := stored.CameBack; came != nil {
		list.CameBack = &mailrules.RightsReturn{After: came.After, Projects: came.Projects, Others: came.Others}
	}
	if from := stored.From; from != nil {
		list.From = &mailrules.LogPosition{LogID: from.LogID, LogSeq: from.LogSeq}
	}
	return list
}

// Author is what a call adds to a list beside its topics. Where the service writes by no rights of a call, as for an
// own end or a topic that is closed now, Scope and Owner are those of the list before.
type Author struct {
	Scope   json.RawMessage
	Owner   string
	SignIn  bool
	RestsOn *uint64
}

// Body is the stored text of next, written on before. It keeps the fields of before that this build does not know.
//
// next is a list or an own end. It is a first writing, so it never has the first number and id of before.
func Body(before *listentry.List, next mailrules.List, by Author) listentry.List {
	var list listentry.List
	if before != nil {
		list = *before
	}
	list.ContextID, list.ListID = next.ContextID, next.ListID
	list.Scope, list.Owner, list.SignIn, list.RestsOn = by.Scope, by.Owner, by.SignIn, by.RestsOn
	list.FirstSeq, list.FirstWrite = nil, ""
	list.Handover, list.LeftBy, list.Ended = nil, nil, ""
	if next.Kind == "session_end" {
		list.Ended = "session"
	}
	list.CameBy = nil
	if next.CameBy != 0 {
		list.CameBy = &next.CameBy
	}
	list.Topics = next.Topics
	if list.Topics == nil {
		list.Topics = []string{}
	}
	list.TakenOff = make(map[string][]string, len(list.TakenOff))
	for _, taken := range next.TakenOff {
		list.TakenOff[taken.Reason] = append(list.TakenOff[taken.Reason], taken.Topic)
	}
	list.Waiting = waiting(list.Waiting, next.Waiting)
	list.CameBack = cameBack(list.CameBack, next.CameBack)
	list.From = from(list.From, next.From)
	return list
}

// waiting has one time for all topics. The earliest one counts, or a gap could begin too late.
func waiting(before *listentry.Waiting, topics []mailrules.WaitingTopic) *listentry.Waiting {
	if len(topics) == 0 {
		return nil
	}
	var out listentry.Waiting
	if before != nil {
		out = *before
	}
	out.Since, out.Topics = topics[0].Since, make([]string, len(topics))
	for i, topic := range topics {
		out.Since, out.Topics[i] = min(out.Since, topic.Since), topic.Topic
	}
	return &out
}

func cameBack(before *listentry.CameBack, came *mailrules.RightsReturn) *listentry.CameBack {
	if came == nil {
		return nil
	}
	var out listentry.CameBack
	if before != nil {
		out = *before
	}
	out.After, out.Projects, out.Others = came.After, came.Projects, came.Others
	if out.Projects == nil {
		out.Projects = []string{}
	}
	return &out
}

func from(before *listentry.Position, start *mailrules.LogPosition) *listentry.Position {
	if start == nil {
		return nil
	}
	var out listentry.Position
	if before != nil {
		out = *before
	}
	out.LogID, out.LogSeq = start.LogID, start.LogSeq
	return &out
}

// Again is stored once more as what it was, for its age or after a loss: a list, an end or a handover.
//
// entry is that of the new writing, so it says which first number and id the text carries. logID is the identity under
// which the numbers of stored count. The number in came_back counts in no other log.
func Again(stored listentry.List, entry mailrules.ListEntry, logID string) listentry.List {
	list := stored
	list.FirstSeq, list.FirstWrite = nil, entry.FirstWrite
	if entry.FirstNumber != 0 {
		list.FirstSeq = &entry.FirstNumber
	}
	// A repeat is no sign-in, and only a repeat names its first writing.
	list.SignIn = stored.SignIn && entry.FirstWrite == ""
	if stored.Handover != nil {
		handover := *stored.Handover
		handover.OfList, handover.OfWrite = entry.OfList, entry.OfWrite
		list.Handover = &handover
	}
	if stored.CameBack != nil && entry.LogID != logID {
		came := *stored.CameBack
		came.After = 0
		list.CameBack = &came
	}
	return list
}

// Entry joins a write of the rules with its body for the log.
func Entry(write mailrules.ListWrite, list listentry.List) listentry.Entry {
	return listentry.Entry{Write: write.Entry.WriteID, Count: write.Entry.Count, WriteBefore: write.Entry.BeforeID, Before: write.After, List: list}
}

func firstNumber(entry mailrules.ListEntry) uint64 { return cmp.Or(entry.FirstNumber, entry.Number) }

func orZero(number *uint64) uint64 {
	if number == nil {
		return 0
	}
	return *number
}
