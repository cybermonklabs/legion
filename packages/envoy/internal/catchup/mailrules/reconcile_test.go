package mailrules

import "testing"

func TestTheCopyOfAListIsNeverBehindTheLog(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 9, WriteID: "finished", Count: 2, Kind: "handover"}
	for _, tc := range []struct {
		name      string
		landing   ListEntry
		passed    uint64
		rowNumber uint64
		rowID     string
		logLast   uint64
		take      bool
		behind    uint64
		writeID   string
	}{
		{"higher count below old number", ListEntry{LogID: "l", Number: 2, WriteID: "new", Count: 3}, 0, 0, "", 20, false, 0, "new"},
		{"higher count while the log is behind", ListEntry{LogID: "l", Number: 2, WriteID: "new", Count: 3}, 0, 0, "", 2, false, 7, "new"},
		{"higher count above", ListEntry{LogID: "l", Number: 12, WriteID: "new", Count: 3}, 0, 0, "", 20, true, 0, ""},
		{"higher number lower count", ListEntry{LogID: "l", Number: 12, WriteID: "old", Count: 1}, 0, 0, "", 20, false, 0, "finished"},
		{"same identity at its number", ListEntry{LogID: "l", Number: 9, WriteID: "finished", Count: 2}, 8, 0, "", 20, true, 0, ""},
		{"same identity above", ListEntry{LogID: "l", Number: 12, WriteID: "finished", Count: 2}, 8, 0, "", 20, true, 0, ""},
		{"same identity below", ListEntry{LogID: "l", Number: 2, WriteID: "finished", Count: 2}, 0, 0, "", 20, false, 0, "finished"},
		{"same identity passed over", ListEntry{LogID: "l", Number: 12, WriteID: "finished", Count: 2}, 12, 9, "old", 20, false, 0, "finished"},
		{"same identity in row", ListEntry{LogID: "l", Number: 12, WriteID: "finished", Count: 2}, 12, 12, "finished", 20, true, 0, ""},
		{"same count another identity", ListEntry{LogID: "l", Number: 12, WriteID: "other", Count: 2}, 0, 0, "", 20, false, 0, "finished"},
		{"log one short of the saved number", ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 1}, 0, 0, "", 8, false, 1, "finished"},
		{"log reached the saved number", ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 1}, 0, 0, "", 9, false, 0, "finished"},
		{"log below the place of fanout", ListEntry{LogID: "l", Number: 2, WriteID: "old", Count: 1}, 11, 2, "old", 9, false, 2, "finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, Landing: &tc.landing, Fanout: LogPosition{"l", tc.passed}, Row: LogPosition{"l", tc.rowNumber}, RowID: tc.rowID, LogLast: tc.logLast})
			if (got.Take != nil) != tc.take || got.LogBehind != tc.behind || (got.Rewrite != nil) != (!tc.take && tc.behind == 0) {
				t.Fatalf("got %+v", got)
			}
			if tc.take {
				return
			}
			if got.Writing.Entry.WriteID != tc.writeID || got.Writing.After != tc.landing.Number || got.Writing.Entry.BeforeID != tc.landing.WriteID || got.Writing.Above < 9 {
				t.Fatalf("rewrite lost its chosen entry, predecessor or fence: %+v", got)
			}
			if tc.writeID == "finished" && (got.Writing.Entry.Count != 2 || got.Writing.Entry.Kind != "handover") {
				t.Fatalf("rewrite changed the finished entry: %+v", got)
			}
		})
	}
	finished.BeforeID = "stale"
	if got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, LogLast: 9}); got.Rewrite == nil || got.Rewrite.Entry.Before != 0 || got.Rewrite.Entry.BeforeID != "" {
		t.Fatalf("missing landing retained predecessor: %+v", got)
	}
}

func TestACancelledWritingNeverReplacesTheFinishedOne(t *testing.T) {
	base := ListEntry{LogID: "l", Number: 9, WriteID: "base", Count: 5, Kind: "list"}
	first := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: base, Landing: &base, WriteID: "first", Kind: "list"})
	second := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: base, Landing: &base, WriteID: "second", Kind: "list"})
	if first.Entry.Count != 6 || second.Entry.Count != 6 {
		t.Fatalf("cancelled attempt advanced the finished count: %+v, %+v", first, second)
	}
	finished := second.Entry
	finished.Number = 10
	late := first.Entry
	late.Number = 10
	got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, Landing: &late, LogLast: 10})
	if got.Take != nil || got.Rewrite == nil || got.Rewrite.Entry.WriteID != "second" || got.Rewrite.Entry.Count != 6 || got.Rewrite.After != 10 || got.Rewrite.Entry.BeforeID != "first" {
		t.Fatalf("cancelled writing replaced the finished one: %+v", got)
	}
	seen := ReconcileList(ReconcileFacts{LogID: "l", Finished: &finished, AtFinished: &late, Newest: &late, AtRow: &late, Row: LogPosition{"l", 10}, RowID: "first", Fanout: LogPosition{"l", 10}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if seen.Status != "repair" || !seen.Gap || seen.Entry.WriteID != "second" {
		t.Fatalf("cancelled writing counted at the finished one's number: %+v", seen)
	}
	onLog := second.Entry
	onLog.Number = 11
	noCopy := ReconcileList(ReconcileFacts{LogID: "l", Newest: &onLog, AtRow: &late, Row: LogPosition{"l", 10}, RowID: "first", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if noCopy.Status != "take" || noCopy.Entry.WriteID != "second" {
		t.Fatalf("without a copy the last log entry did not count: %+v", noCopy)
	}
	onLog.Number, late.Number = 10, 11
	noCopy = ReconcileList(ReconcileFacts{LogID: "l", Newest: &late, AtRow: &onLog, Row: LogPosition{"l", 10}, RowID: "second", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if noCopy.Status != "take" || noCopy.Entry.WriteID != "first" {
		t.Fatalf("without a copy the last log entry did not count: %+v", noCopy)
	}
}

func TestAListGoesBackAtItsNumberOrAbove(t *testing.T) {
	first := ListEntry{LogID: "l", Number: 1, WriteID: "A", Count: 1, Kind: "list"}
	saved := ListEntry{LogID: "l", Number: 3, WriteID: "D", Count: 3, Kind: "list"}
	facts := LandingFacts{LogID: "l", Finished: saved, Landing: &first, LogLast: 1, Base: &LogPosition{"l", 2}}
	for _, last := range []uint64{1, 2} {
		facts.LogLast = last
		got := BeforeListRewrite(facts)
		if got.Take != nil || got.Rewrite != nil || got.LogBehind != 3-last || got.Writing.Above != 3 {
			t.Fatalf("log at %d: %+v", last, got)
		}
		for range 10 {
			wait := BeforeListSend(ListSendFacts{Write: got.Writing, LogID: "l", LogLast: last, Lost: true, GapNoted: true, Takeover: true, Since: 1, Now: 20000})
			if wait.TakeUp || wait.NoteGap || wait.Send {
				t.Fatalf("waiting writing was taken up: %+v", wait)
			}
		}
	}
	facts.LogLast = 3
	got := BeforeListRewrite(facts)
	if got.Rewrite == nil || got.Rewrite.After != 1 || got.Rewrite.Above != 3 {
		t.Fatalf("rewrite after catch-up: %+v", got)
	}
	back := List{LogID: "l", Name: 4, ListID: "program", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}
	late := ChangeList(ListFacts{Current: &back, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 2}, Add: []string{"x"}}, []TopicVerdict{{Topic: "x"}})
	if late.Status != "changed" || late.Write {
		t.Fatalf("old base fitted the rewritten list: %+v", late)
	}
	lower := saved
	lower.Number = 2
	if got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: saved, Landing: &lower, LogLast: 3}); got.Take != nil || got.Rewrite == nil {
		t.Fatalf("same id taken below its saved number: %+v", got)
	}
	got = BeforeListRewrite(LandingFacts{LogID: "new", Finished: saved})
	if got.LogBehind != 0 || got.Rewrite == nil || got.Rewrite.After != 0 || got.Rewrite.Above != 0 {
		t.Fatalf("empty log under another identity waited: %+v", got)
	}
}

func TestTheReportSaysHowFarTheLogIsBehind(t *testing.T) {
	saved := ListEntry{LogID: "l", Number: 9, WriteID: "D", Count: 3}
	wait := BeforeListRewrite(LandingFacts{LogID: "l", Finished: saved, Fanout: LogPosition{"l", 12}, LogLast: 5})
	got := ReportReasons(ReportFacts{ListKnown: true, ListKind: "list", ListWriting: true, ListLost: true, LogBehind: wait.LogBehind, ListWritingSince: 77})
	if wait.LogBehind != 7 || len(got) != 1 || got[0].Code != "list_writing" || got[0].LogBehind == nil || *got[0].LogBehind != 7 || got[0].Since == nil || *got[0].Since != 77 {
		t.Fatalf("wait %+v, report %+v", wait, got)
	}
}

func TestTheLogLacksTheNewestList(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 9, WriteID: "new", Count: 3, Kind: "session_end"}
	old := ListEntry{LogID: "l", Number: 9, WriteID: "old", Count: 1, Kind: "list"}
	if _, ok := RowEntry(LogPosition{"l", 9}, "new", &old); ok {
		t.Fatal("row compared only by number")
	}
	if _, ok := RowEntry(LogPosition{"l", 9}, "new", &finished); !ok {
		t.Fatal("matching row rejected")
	}
	f := ReconcileFacts{LogID: "l", Finished: &finished, AtFinished: &old, AtRow: &old, Row: LogPosition{"l", 9}, RowID: "old", Fanout: LogPosition{"l", 9}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
	if got := ReconcileList(f); got.Status != "repair" || !got.Gap || got.Entry.Kind != "session_end" {
		t.Fatalf("lost end became a list: %+v", got)
	}
	f.AtFinished, f.AtRow, f.RowID = &finished, &finished, "new"
	if got := ReconcileList(f); got.Status != "take" || got.Gap {
		t.Fatalf("intact entry changed: %+v", got)
	}
	old.Number = 12
	f.Newest = &old
	if got := ReconcileList(f); got.Status != "repair" || !got.Alarm {
		t.Fatalf("stale writer above copy counted: %+v", got)
	}
	moved := finished
	moved.Number = 11
	f = ReconcileFacts{LogID: "l", Finished: &finished, Newest: &moved, AtRow: &moved, Row: LogPosition{"l", 11}, RowID: "new", Fanout: LogPosition{"l", 11}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
	if got := ReconcileList(f); got.Status != "take" || !got.Gap || got.Entry.Number != 11 {
		t.Fatalf("entry landed above its number: %+v", got)
	}
}

func TestListsFromABackup(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 9, WriteID: "new", Count: 3}
	f := ReconcileFacts{LogID: "l", Row: LogPosition{"l", 9}, RowID: "new", AtRow: &entry, RowKnown: true, AllSlicesPlaced: true}
	if got := ReconcileList(f); got.Status != "later" {
		t.Fatalf("backup before barrier: %+v", got)
	}
	f.BackupReached = true
	if got := ReconcileList(f); got.Status != "take" || got.Entry.WriteID != "new" || !got.Gap {
		t.Fatalf("backup not restored from row: %+v", got)
	}
	other := entry
	other.WriteID = "reused-number"
	f.AtRow, f.NewestRead = &other, true
	if got := ReconcileList(f); got.Status != "no_list" || !got.Gap || got.WholeWanted == nil {
		t.Fatalf("row identity ignored: %+v", got)
	}
}

func TestAReplayedFinishedListNamesItsLossBeforeTakingTheHigherNumber(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 2, WriteID: "B", Count: 2, Kind: "list"}
	for _, tc := range []struct {
		name    string
		number  uint64
		row     LogPosition
		rowID   string
		wantGap bool
	}{
		{"original number", 2, LogPosition{"l", 2}, "B", false},
		{"replay before fanout reaches it", 4, LogPosition{"l", 3}, "C", true},
		{"replay already read by fanout", 4, LogPosition{"l", 4}, "B", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			landing := finished
			landing.Number = tc.number
			got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, Landing: &landing, Fanout: tc.row, Row: tc.row, RowID: tc.rowID, LogLast: tc.number})
			if got.Take == nil || *got.Take != landing || got.Rewrite != nil || got.Gap != tc.wantGap {
				t.Fatalf("the replay hid its loss or changed the entry: %+v", got)
			}
		})
	}
}

func TestReconciliationKeepsSurvivorProofBeforeEvery(t *testing.T) {
	old := ListEntry{LogID: "k", Number: 4, WriteID: "O", Count: 4, Kind: "list"}
	kept := ListEntry{LogID: "l", Number: 7, WriteID: "P", Count: 5, Kind: "list"}
	for _, proof := range []string{"in force", "through", "write", "null"} {
		t.Run(proof, func(t *testing.T) {
			f := ReconcileFacts{LogID: "l", RecordLogID: "k", PreviousLogID: "k", Through: 4, LogLast: 8, Finished: &old, Newest: &kept, NewestRead: true, Row: LogPosition{"l", 7}, RowID: "P", AtRow: &kept, Fanout: LogPosition{"l", 8}, BackupReached: true, BothStoresChanged: true, RowKnown: true, AllSlicesPlaced: true, Now: 9}
			switch proof {
			case "in force":
				f.Base, f.BaseWrite = &LogPosition{"l", 7}, "P"
			case "through":
				f.Base, f.BaseWrite = &LogPosition{"k", 7}, "P"
				f.Through = 7
			case "write":
				f.Base, f.BaseWrite = &LogPosition{"k", 7}, "P"
				f.AtBase = &ListBaseRead{LogID: "l", Number: 7, Leader: true, SessionMatches: true, Entry: &kept}
			}
			got := ReconcileList(f)
			want := "take"
			if proof == "null" {
				want = "no_list"
			}
			if got.Status != want || !got.Gap || got.WholeWanted == nil || !got.WholeWanted.Every || got.WholeWanted.Since != 9 || got.Entry == nil || *got.Entry != kept {
				t.Fatalf("survivor %s lost its normal answer, mark or record gap: %+v", proof, got)
			}
		})
	}
}

func TestANewRecordsIdentityNotesAGapEvenWhenEveryAnswersNoList(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 7, WriteID: "P", Count: 5, Kind: "list"}
	got := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 8, Finished: &entry, Newest: &entry, NewestRead: true, Row: LogPosition{"l", 7}, RowID: "P", AtRow: &entry, Fanout: LogPosition{"l", 8}, BackupReached: true, WholeWanted: &WholeWanted{Every: true, Since: 1}, RowKnown: true, AllSlicesPlaced: true})
	if got.Status != "no_list" || !got.Gap || got.WholeWanted == nil || !got.WholeWanted.Every {
		t.Fatalf("the every mark hid a new records identity: %+v", got)
	}
}
