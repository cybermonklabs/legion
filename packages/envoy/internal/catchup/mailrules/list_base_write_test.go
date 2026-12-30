package mailrules

import "testing"

func TestAnEqualNumberWithAnotherWriteDoesNotTakeTheChange(t *testing.T) {
	list := List{LogID: "l", Name: 2, WriteID: "A", Kind: "list", TopicList: TopicList{Topics: []string{"keep"}}}
	gap := Gap{ID: gapOne, Kind: "lost", OpenStart: true}
	got := ChangeList(ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true, BaseLost: true, Gap: &gap}, ListChange{Base: &LogPosition{"l", 2}, BaseWrite: "B", Remove: []string{"keep"}}, nil)
	if got.Status != "changed" || got.Write || got.Gap == nil || !got.Gap.OpenStart || len(got.List.Topics) != 1 {
		t.Fatalf("a lost base changed another list: %+v", got)
	}
}

func TestAnEqualBaseNamesTheListInForceNotItsLogReplacement(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 2, WriteID: "A", Kind: "list"}
	other := ListEntry{LogID: "l", Number: 2, WriteID: "B", Kind: "list"}
	read := ListBaseRead{LogID: "l", Number: 2, Leader: true, Entry: &other, SessionMatches: true}
	got := ClassifyListBase(ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 2}, BaseWrite: "B", Finished: &entry, AtBase: &read})
	if got.Status != "changed" || !got.Gap || !got.OpenStart || got.WholeWanted != nil {
		t.Fatalf("the log replacement authenticated another in-force list: %+v", got)
	}
	reconciled := ReconcileList(ReconcileFacts{LogID: "l", Base: &LogPosition{"l", 2}, BaseWrite: "B", Finished: &entry, Newest: &other, NewestRead: true, AtBase: &read, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if !reconciled.Gap || !reconciled.OpenStart || reconciled.BaseWrite != "B" {
		t.Fatalf("recovery trusted the replacement instead of the list in force: %+v", reconciled)
	}
}

func TestALowerBaseIsReadBeforeAnEndCanAnswerNoList(t *testing.T) {
	for _, kind := range []string{"list", "session_end", "move_end", "handover"} {
		t.Run(kind, func(t *testing.T) {
			entry := ListEntry{LogID: "l", Number: 8, WriteID: "new", Kind: kind, OwnEnd: kind == "handover"}
			facts := ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 3}, BaseWrite: "lost", Finished: &entry}
			if got := ClassifyListBase(facts); got.Status != "read_base" || got.Gap {
				t.Fatalf("answered before reading the lower base: %+v", got)
			}
			facts.AtBase = &ListBaseRead{LogID: "l", Number: 3, Leader: true, NothingForTenMinutes: true}
			got := ClassifyListBase(facts)
			want := "no_list"
			if kind == "list" {
				want = "changed"
			}
			if got.Status != want || !got.Gap || !got.OpenStart || got.WholeWanted != nil {
				t.Fatalf("the missing lower list was not told before %s: %+v", want, got)
			}
		})
	}
}

func TestALowerBaseIsJudgedByTheLeadersAnswer(t *testing.T) {
	current := ListEntry{LogID: "l", Number: 8, WriteID: "new", Kind: "list"}
	old := ListEntry{LogID: "l", Number: 3, WriteID: "old", Kind: "list"}
	other := old
	other.WriteID = "other"
	end := old
	end.Kind = "handover"
	for _, tc := range []struct {
		name   string
		read   ListBaseRead
		status string
		gap    bool
	}{
		{"same list", ListBaseRead{LogID: "l", Number: 3, Leader: true, SessionMatches: true, Entry: &old}, "changed", false},
		{"different writing", ListBaseRead{LogID: "l", Number: 3, Leader: true, SessionMatches: true, Entry: &other}, "changed", true},
		{"different session", ListBaseRead{LogID: "l", Number: 3, Leader: true, Entry: &old}, "changed", true},
		{"handover of that list", ListBaseRead{LogID: "l", Number: 3, Leader: true, SessionMatches: true, Entry: &end}, "changed", false},
		{"another subject", ListBaseRead{LogID: "l", Number: 3, Leader: true, OtherSubject: true}, "changed", true},
		{"first retained number missing", ListBaseRead{LogID: "l", Number: 3, Leader: true, First: 3, NothingForTenMinutes: true}, "changed", true},
		{"nothing for ten minutes", ListBaseRead{LogID: "l", Number: 3, Leader: true, NothingForTenMinutes: true}, "changed", true},
		{"nothing for less than ten minutes", ListBaseRead{LogID: "l", Number: 3, Leader: true}, "read_base", false},
		{"lagging server", ListBaseRead{LogID: "l", Number: 3, SessionMatches: true, Entry: &old}, "read_base", false},
		{"stale log identity", ListBaseRead{LogID: "old", Number: 3, Leader: true, SessionMatches: true, Entry: &old}, "read_base", false},
		{"another number", ListBaseRead{LogID: "l", Number: 2, Leader: true, NothingForTenMinutes: true}, "read_base", false},
		{"below first", ListBaseRead{LogID: "l", Number: 3, Leader: true, First: 4}, "changed", false},
		{"unreadable", ListBaseRead{LogID: "l", Number: 3, Leader: true, Unavailable: true}, "unavailable", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyListBase(ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 3}, BaseWrite: "old", Finished: &current, AtBase: &tc.read})
			if got.Status != tc.status || got.Gap != tc.gap || got.OpenStart != tc.gap || got.WholeWanted != nil {
				t.Fatalf("read %+v answered %+v", tc.read, got)
			}
		})
	}
}

func TestABaseAcrossRecoveryUsesThroughOrItsWrite(t *testing.T) {
	entry := ListEntry{LogID: "new", Number: 3, WriteID: "same", Kind: "list"}
	other := entry
	other.WriteID = "other"
	for _, tc := range []struct {
		name, log string
		through   uint64
		read      *ListBaseRead
		status    string
		gap, kept bool
	}{
		{"previous retained", "previous", 3, nil, "take", false, true},
		{"previous by id", "previous", 2, &ListBaseRead{LogID: "new", Number: 3, Leader: true, SessionMatches: true, Entry: &entry}, "take", false, true},
		{"previous replaced", "previous", 2, &ListBaseRead{LogID: "new", Number: 3, Leader: true, SessionMatches: true, Entry: &other}, "changed", true, false},
		{"previous missing", "previous", 2, &ListBaseRead{LogID: "new", Number: 3, Leader: true, NothingForTenMinutes: true}, "changed", true, false},
		{"previous below first", "previous", 2, &ListBaseRead{LogID: "new", Number: 3, Leader: true, First: 4}, "changed", false, false},
		{"older by id", "older", 9, &ListBaseRead{LogID: "new", Number: 3, Leader: true, SessionMatches: true, Entry: &entry}, "take", false, true},
		{"older missing", "older", 9, &ListBaseRead{LogID: "new", Number: 3, Leader: true, NothingForTenMinutes: true}, "changed", true, false},
		{"unreadable", "previous", 2, &ListBaseRead{LogID: "new", Number: 3, Leader: true, Unavailable: true}, "unavailable", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyListBase(ListBaseFacts{LogID: "new", PreviousLogID: "previous", Through: tc.through, Base: &LogPosition{tc.log, 3}, BaseWrite: "same", Finished: &entry, AtBase: tc.read})
			if got.Status != tc.status || got.Gap != tc.gap || (got.Base != nil) != tc.kept || got.OpenStart != (tc.gap && tc.log == "older") {
				t.Fatalf("recovery base: %+v", got)
			}
			if got.Base != nil && (tc.status != "unavailable" && got.Base.LogID != "new" || got.BaseWrite != "same") {
				t.Fatalf("the adopted base did not keep its write: %+v", got.Base)
			}
		})
	}
}

func TestReconciliationDoesNotHideALowerUnreadableBase(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 8, WriteID: "end", Kind: "session_end"}
	facts := ReconcileFacts{LogID: "l", Finished: &entry, Newest: &entry, AtFinished: &entry, NewestRead: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Base: &LogPosition{"l", 3}, BaseWrite: "lost"}
	if got := ReconcileList(facts); got.Status != "read_base" {
		t.Fatalf("reconciled before lower-base read: %+v", got)
	}
	facts.AtBase = &ListBaseRead{LogID: "l", Number: 3, Leader: true, Unavailable: true}
	if got := ReconcileList(facts); got.Status != "unavailable" || got.Gap {
		t.Fatalf("unreadable base was treated as no loss: %+v", got)
	}
}

func TestListBaseLossJoinsAnOpenGap(t *testing.T) {
	open := Gap{ID: gapOne, Kind: "lost", Session: "s", MailboxID: "m", Since: 100, LastLost: 7}
	next := Gap{ID: gapTwo, Kind: "lost", Session: "s", MailboxID: "m", Since: 200, OpenStart: true}
	got := AddListBaseGap([]Gap{{ID: gapFour, Kind: "move", Session: "s", Since: 90}, open}, next, gapThree)
	if !got.Write || len(got.Gaps) != 2 || !got.Gaps[1].OpenStart || got.Gaps[1].LastLost != 7 || got.Gaps[1].Since != 100 || got.Gaps[1].ID != gapThree || open.OpenStart {
		t.Fatalf("base loss did not extend the open loss: %+v", got)
	}
	if kept := ConfirmGaps(got.Gaps, gapReceipts(open)); len(kept) != 2 {
		t.Fatalf("an old receipt erased the new loss: %+v", kept)
	}
	if kept := ConfirmGaps(got.Gaps, gapReceipts(got.Gaps[1])); len(kept) != 1 || kept[0].Kind != "move" {
		t.Fatalf("the new receipt did not clear only the joined loss: %+v", kept)
	}
	trailing := Gap{ID: gapFour, Kind: "went_to", Session: "s", MailboxID: "m", Since: 300, To: "other"}
	ordered := AddListBaseGap([]Gap{open, trailing}, next, gapThree)
	if !ordered.Write || len(ordered.Gaps) != 2 || ordered.Gaps[0] != trailing || ordered.Gaps[1].Since != 100 {
		t.Fatalf("joining moved a later-noted gap behind the new loss: %+v", ordered)
	}
	collision := Gap{ID: "ffffffffffffffffffffffffffffffff", Kind: "lost", Session: "s", MailboxID: "m", Since: 100, LastLost: 7}
	unique := AddListBaseGap([]Gap{collision, open, trailing}, next, gapThree)
	if !unique.Write || len(unique.Gaps) != 3 || unique.Gaps[2].Since != 100 || len(ConfirmGaps(unique.Gaps, gapReceipts(collision, open))) != 2 {
		t.Fatalf("the joined loss reused a receipt id: %+v", unique)
	}
	fresh := AddListBaseGap([]Gap{trailing}, next, gapThree)
	if !fresh.Write || len(fresh.Gaps) != 2 || !fresh.Gaps[1].OpenStart || fresh.Gaps[1].Since != 200 || fresh.Gaps[1].ID != gapTwo {
		t.Fatalf("the first base loss did not use ordinary gap insertion: %+v", fresh)
	}
}

func TestAListWriteKeepsItsFirstWriteAcrossServiceCopies(t *testing.T) {
	first := ListEntry{LogID: "l", Number: 3, WriteID: "first", Kind: "list", Count: 1}
	renew := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: first, WriteID: "renew", Kind: "list", Renewal: true})
	renew.Entry.Number = 8
	if renew.Entry.WriteID != "renew" || renew.Entry.FirstWrite != "first" || listWriteName(renew.Entry) != "first" {
		t.Fatalf("renewal changed the base identity: %+v", renew)
	}
	handover := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: renew.Entry, WriteID: "handover", Kind: "handover"})
	if handover.Entry.OfWrite != "first" || listWriteName(handover.Entry) != "first" {
		t.Fatalf("handover forgot the repeated list's identity: %+v", handover)
	}
	handover.Entry.Number = 9
	renewedHandover := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: handover.Entry, WriteID: "renewed-handover", Kind: "handover", Renewal: true})
	if renewedHandover.Entry.FirstWrite != "handover" || renewedHandover.Entry.OfWrite != "first" || listWriteName(renewedHandover.Entry) != "first" {
		t.Fatalf("handover renewal confused its first writing with its repeated list: %+v", renewedHandover)
	}
	rewrite := BeforeListRewrite(LandingFacts{LogID: "new", Finished: renew.Entry})
	if rewrite.Writing.Entry.FirstWrite != "first" || listWriteName(rewrite.Writing.Entry) != "first" {
		t.Fatalf("recovery changed the stable writing: %+v", rewrite)
	}
}

func TestAnEqualLostBaseBeforeAnOwnEndNotesAGapThenNoList(t *testing.T) {
	for _, tc := range []struct {
		name, kind    string
		own, noTopics bool
	}{
		{"session_end", "session_end", false, false},
		{"move_end", "move_end", false, false},
		{"handover", "handover", true, false},
		{"handover_without_topics", "handover", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := ListEntry{LogID: "l", Number: 2, WriteID: "end", Kind: tc.kind, OwnEnd: tc.own, TopicsMissing: tc.noTopics}
			base := LogPosition{"l", 2}
			got := ClassifyListBase(ListBaseFacts{LogID: "l", Base: &base, BaseWrite: "lost", Finished: &entry, AtBase: &ListBaseRead{LogID: "l", Number: 2, Leader: true, NothingForTenMinutes: true}})
			if got.Status != "no_list" || !got.Gap || !got.OpenStart || got.WholeWanted != nil {
				t.Fatalf("terminal entry hid the lost base or counted as a list: %+v", got)
			}
			list := List{LogID: "l", Name: 2, WriteID: "end", Kind: tc.kind, OwnEnd: entry.OwnEnd, TopicsMissing: entry.TopicsMissing}
			answer := ChangeList(ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true}, ListChange{Base: &base, BaseWrite: "lost", Start: true}, nil)
			if answer.Status != "no_list" || answer.List != nil || answer.Gap != nil || answer.Write {
				t.Fatalf("terminal answer carried a gap or returned an end as a list: %+v", answer)
			}
		})
	}
}

func TestARetainedBaseWaitsForTheCopyToAdoptItsLogIdentity(t *testing.T) {
	saved := ListEntry{LogID: "old", Number: 3, WriteID: "saved", Count: 2, Kind: "list"}
	retained := saved
	retained.LogID = "new"
	facts := ReconcileFacts{LogID: "new", PreviousLogID: "old", Through: 3, Base: &LogPosition{"old", 3}, BaseWrite: "saved", Finished: &saved, AtFinished: &retained, Newest: &retained, NewestRead: true, RecordLogID: "old", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
	got := ReconcileList(facts)
	if got.Status != "take_over" || !got.Gap || got.OpenStart || got.WholeWanted != nil || got.Entry == nil || got.Entry.LogID != "new" || got.Base == nil || got.Base.LogID != "new" || got.BaseWrite != "saved" {
		t.Fatalf("a retained base was mistaken for a higher lost list: %+v", got)
	}
	facts.RecordLogID, facts.Finished = "new", &retained
	got = ReconcileList(facts)
	if got.Status != "take" || got.Gap || got.OpenStart || got.WholeWanted != nil || got.BaseWrite != "saved" {
		t.Fatalf("adopted base did not settle: %+v", got)
	}
}
