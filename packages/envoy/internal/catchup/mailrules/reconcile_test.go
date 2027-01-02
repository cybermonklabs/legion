package mailrules

import (
	"fmt"
	"testing"
)

func TestTheCopyOfAListIsNeverBehindTheLog(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 9, WriteID: "finished", Count: 2, Kind: "handover"}
	atFirst := &ListBaseRead{LogID: "l", Number: 9, First: 1, Leader: true, NothingForTenMinutes: true}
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
			got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, AtFirst: atFirst, Landing: &tc.landing, Fanout: LogPosition{"l", tc.passed}, Row: LogPosition{"l", tc.rowNumber}, RowID: tc.rowID, LogLast: tc.logLast})
			if (got.Take != nil) != tc.take || got.LogBehind != tc.behind || (got.Send) != (!tc.take && tc.behind == 0) {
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
	if got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, AtFirst: atFirst, LogLast: 9}); !got.Send || got.Writing.Entry.Before != 0 || got.Writing.Entry.BeforeID != "" {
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
	if got.Take != nil || !got.Send || got.Writing.Entry.WriteID != "second" || got.Writing.Entry.Count != 6 || got.Writing.After != 10 || got.Writing.Entry.BeforeID != "first" {
		t.Fatalf("cancelled writing replaced the finished one: %+v", got)
	}
	seen := ReconcileList(ReconcileFacts{LogID: "l", Finished: &finished, AtFinished: &late, Newest: &late, AtRow: &late, Row: LogPosition{"l", 10}, RowID: "first", Fanout: LogPosition{"l", 10}, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if seen.Status != "repair" || !seen.Gap || seen.Entry.WriteID != "second" {
		t.Fatalf("cancelled writing counted at the finished one's number: %+v", seen)
	}
	onLog := second.Entry
	onLog.Number = 11
	noCopy := ReconcileList(ReconcileFacts{LogID: "l", Newest: &onLog, AtRow: &late, Row: LogPosition{"l", 10}, RowID: "first", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if noCopy.Status != "take_over" || noCopy.Entry.WriteID != "second" {
		t.Fatalf("without a copy the last log entry did not count: %+v", noCopy)
	}
	onLog.Number, late.Number = 10, 11
	noCopy = ReconcileList(ReconcileFacts{LogID: "l", Newest: &late, AtRow: &onLog, Row: LogPosition{"l", 10}, RowID: "second", RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
	if noCopy.Status != "take_over" || noCopy.Entry.WriteID != "first" {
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
		if got.Take != nil || got.Send || got.LogBehind != 3-last || got.Writing.Above != 3 {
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
	if !got.Send || got.Writing.After != 1 || got.Writing.Above != 3 {
		t.Fatalf("rewrite after catch-up: %+v", got)
	}
	back := List{LogID: "l", Name: 4, ListID: "program", Kind: "list", TopicList: TopicList{Topics: []string{"kept"}}}
	late := ChangeList(ListFacts{Current: &back, LogID: "l", AllSlicesPlaced: true}, ListChange{Base: &LogPosition{"l", 2}, Add: []string{"x"}}, []TopicVerdict{{Topic: "x"}})
	if late.Status != "changed" || late.Write {
		t.Fatalf("old base fitted the rewritten list: %+v", late)
	}
	lower := saved
	lower.Number = 2
	if got := BeforeListRewrite(LandingFacts{LogID: "l", Finished: saved, Landing: &lower, LogLast: 3}); got.Take != nil || !got.Send {
		t.Fatalf("same id taken below its saved number: %+v", got)
	}
	got = BeforeListRewrite(LandingFacts{LogID: "new", Finished: saved})
	if got.LogBehind != 0 || !got.Send || got.Writing.After != 0 || got.Writing.Above != 0 {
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
	if got := ReconcileList(f); got.Status != "take_over" || !got.Gap || got.Entry.Number != 11 {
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
	if got := ReconcileList(f); got.Status != "take_over" || got.Entry.WriteID != "new" || !got.Gap {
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
			if got.Take == nil || *got.Take != landing || got.Send || got.Gap != tc.wantGap {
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
			want := "take_over"
			if got.Status != want || !got.Gap || got.WholeWanted == nil || !got.WholeWanted.Every || got.WholeWanted.Since != 9 || got.Entry == nil || *got.Entry != kept {
				t.Fatalf("survivor %s lost its normal answer, mark or record gap: %+v", proof, got)
			}
			f.Finished, f.AtFinished, f.WholeWanted, f.Base = got.Entry, got.Entry, got.WholeWanted, got.Base
			f.RecordLogID, f.RecordsCurrent, f.BothStoresChanged = "l", true, false
			ready := ReconcileList(f)
			want = "take"
			if proof == "null" {
				want = "no_list"
			}
			if ready.Status != want || ready.Gap || ready.WholeWanted == nil || !ready.WholeWanted.Every {
				t.Fatalf("survivor %s was not judged after adoption: %+v", proof, ready)
			}
			list := List{LogID: "l", Name: kept.Number, WriteID: kept.WriteID, Kind: kept.Kind}
			change := ChangeList(ListFacts{LogID: "l", Current: &list, WholeWanted: ready.WholeWanted, AllSlicesPlaced: true}, ListChange{Base: ready.Base, BaseWrite: ready.BaseWrite}, nil)
			want = "stored"
			if proof == "null" {
				want = "no_list"
			}
			if change.Status != want || change.Write != (proof != "null") {
				t.Fatalf("survivor %s did not retain its ordinary answer: %+v", proof, change)
			}
		})
	}
}

func TestANewRecordsIdentityNotesAGapEvenWhenEveryAnswersNoList(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 7, WriteID: "P", Count: 5, Kind: "list"}
	got := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 8, Finished: &entry, Newest: &entry, NewestRead: true, Row: LogPosition{"l", 7}, RowID: "P", AtRow: &entry, Fanout: LogPosition{"l", 8}, BackupReached: true, WholeWanted: &WholeWanted{Every: true, Since: 1}, RowKnown: true, AllSlicesPlaced: true})
	if got.Status != "take_over" || !got.Gap || got.WholeWanted == nil || !got.WholeWanted.Every {
		t.Fatalf("the every mark hid a new records identity: %+v", got)
	}
}

func TestARestoreOfTheRecordsIsNotedWithTheirNameAlone(t *testing.T) {
	t.Parallel()
	entry := ListEntry{LogID: "l", Number: 7, WriteID: "P", Count: 5, Kind: "list"}
	for _, copied := range []struct {
		name   string
		list   *ListEntry
		status string
	}{{"a copy with a list", &entry, "take_over"}, {"a copy without a list", nil, "no_list"}} {
		for _, noted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, noted=%t", copied.name, noted), func(t *testing.T) {
				f := ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 8, Finished: copied.list, Newest: copied.list, NewestRead: true, Fanout: LogPosition{"l", 8}, Copied: true, RestoreNoted: noted, BackupReached: true, RowKnown: true, AllSlicesPlaced: true, Now: 900000000}
				got := ReconcileList(f)
				if got.Status != copied.status || got.Gap == noted {
					t.Fatalf("the gap for the restore belongs to the write that names the records: %+v", got)
				}
			})
		}
	}
}

func TestANotedNumberSpeaksForItsOwnFindingAlone(t *testing.T) {
	t.Parallel()
	kept := ListEntry{LogID: "l", Number: 40, WriteID: "P", Count: 5, Kind: "list"}
	wanted := &WholeWanted{Above: LogPosition{"l", 90}, Since: 7}
	rowNames := func(number uint64) func(*ReconcileFacts) {
		return func(f *ReconcileFacts) { f.Row, f.RowID = LogPosition{"l", number}, "gone" }
	}
	ages := func(f *ReconcileFacts) {
		f.Row, f.RowID, f.RowExpired, f.AtFinished = LogPosition{"l", 40}, "P", true, nil
	}
	standsAgainAt := func(number uint64) func(*ReconcileFacts) {
		return func(f *ReconcileFacts) {
			again := kept
			again.Number = number
			f.Newest, f.AtRow, f.Row, f.RowID, f.WholeWanted = &again, &again, LogPosition{"l", number}, "P", wanted
		}
	}
	for _, tc := range []struct {
		name        string
		lost, again uint64
		set         func(*ReconcileFacts)
		status      string
		gap         bool
		since       int64
		seen        [2]uint64
	}{
		{"the row names the noted number and the copy is older", 90, 0, rowNames(90), "take", false, 0, [2]uint64{}},
		{"the row names a number that only the mark names", 0, 0, func(f *ReconcileFacts) {
			f.Row, f.RowID, f.WholeWanted = LogPosition{"l", 90}, "gone", wanted
		}, "take", true, 640800000, [2]uint64{90, 0}},
		{"the row names a lost list and a program a higher one", 0, 0, func(f *ReconcileFacts) {
			f.Row, f.RowID, f.Base, f.BaseWrite = LogPosition{"l", 90}, "gone", &LogPosition{"l", 95}, "R"
		}, "no_list", true, 640800000, [2]uint64{90, 0}},
		{"a program names the noted number", 90, 90, func(f *ReconcileFacts) {
			f.Row, f.RowID, f.WholeWanted, f.Base, f.BaseWrite = LogPosition{"l", 90}, "gone", wanted, &LogPosition{"l", 90}, "R"
		}, "no_list", true, 640800000, [2]uint64{}},
		{"the row names a higher number", 90, 0, rowNames(91), "take", true, 640800000, [2]uint64{91, 0}},
		{"the row names a number and only a list that stood again is noted", 0, 95, rowNames(90), "take", true, 640800000, [2]uint64{90, 0}},
		{"the list of the noted number left the log by its age and the copy is older", 40, 0, ages, "no_list", false, 0, [2]uint64{}},
		{"a later list left the log by its age", 30, 95, ages, "no_list", true, 640800000, [2]uint64{40, 0}},
		{"the list stands again at the noted number and the copy is older", 90, 70, standsAgainAt(70), "take_over", false, 0, [2]uint64{}},
		{"the list stands again higher than before", 90, 70, standsAgainAt(75), "take_over", true, 640800000, [2]uint64{0, 75}},
		{"the list stands again below a number that the row showed", 90, 0, standsAgainAt(70), "take_over", true, 640800000, [2]uint64{0, 70}},
		{"a program's list ends the mark of a noted number", 90, 90, func(f *ReconcileFacts) {
			f.Newest, f.WholeWanted, f.ProgramList = &ListEntry{LogID: "l", Number: 96, WriteID: "S", Count: 8, Kind: "list"}, wanted, true
		}, "take_over", true, 7, [2]uint64{}},
		{"a program names a list that was lost below a noted number", 90, 90, func(f *ReconcileFacts) {
			inForce := ListEntry{LogID: "l", Number: 95, WriteID: "Q", Count: 7, Kind: "list"}
			f.Finished, f.Newest, f.AtFinished, f.AtRow, f.Row, f.RowID = &inForce, &inForce, &inForce, &inForce, LogPosition{"l", 95}, "Q"
			f.Base, f.BaseWrite, f.AtBase = &LogPosition{"l", 80}, "R", &ListBaseRead{LogID: "l", Number: 80, First: 1, Leader: true, NothingForTenMinutes: true}
		}, "take", true, 640800000, [2]uint64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 99, Finished: &kept, AtFinished: &kept, NewestRead: true, Fanout: LogPosition{"l", 99}, Copied: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Now: 900000000, NotedListLost: tc.lost, NotedListAgain: tc.again}
			tc.set(&f)
			got := ReconcileList(f)
			if got.Status != tc.status || got.Gap != tc.gap || got.GapSince != tc.since || [2]uint64{got.NotedListLost, got.NotedListAgain} != tc.seen {
				t.Fatalf("got %+v", got)
			}
			if f.RowID == "gone" && f.Base == nil && (got.WholeWanted == nil || got.WholeWanted.Above != f.Row) {
				t.Fatalf("whoever finds a noted loss still asks for the whole list: %+v", got)
			}
		})
	}
}

func TestARowLostWithBothStoresAsksForEachList(t *testing.T) {
	got := ReconcileList(ReconcileFacts{LogID: "new", RecordLogID: "old", LogLast: 9, NewestRead: true, Row: LogPosition{"new", 7}, RowID: "gone", Fanout: LogPosition{"new", 8}, BackupReached: true, BothStoresChanged: true, RowKnown: true, AllSlicesPlaced: true, Now: 900000000})
	if got.Status != "no_list" || got.Entry != nil || !got.Gap || got.GapSince != 640800000 || !got.OpenStart || got.WholeWanted == nil || !got.WholeWanted.Every || got.WholeWanted.Since != 900000000 {
		t.Fatalf("both changed stores hid the lost list: %+v", got)
	}
}

func TestEveryReconciliationGapKeepsItsContractStart(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 10, WriteID: "a", Count: 2, Kind: "list"}
	old := entry
	old.LogID = "old"
	for _, tc := range []struct {
		name  string
		set   func(*ReconcileFacts)
		since int64
		open  bool
	}{
		{"fanout row lost", func(f *ReconcileFacts) {
			f.Row, f.RowID, f.Fanout = LogPosition{"l", 18}, "lost", LogPosition{"l", 20}
		}, 640800000, true},
		{"records restored", func(f *ReconcileFacts) {
			f.RecordsCurrent = false
		}, 640800000, true},
		{"records restored, and it is known since when they lack something", func(f *ReconcileFacts) {
			f.RecordsCurrent, f.RecordsLostAt = false, 800000000
		}, 800000000, false},
		{"records restored since a known time, and nobody has the list", func(f *ReconcileFacts) {
			f.RecordsCurrent, f.RecordsLostAt, f.Finished, f.Newest, f.AtFinished = false, 800000000, nil, nil, nil
		}, 800000000, false},
		{"both stores restored", func(f *ReconcileFacts) {
			f.BothStoresChanged, f.RecordsCurrent, f.RecordLogID, f.Finished = true, false, "old", &old
		}, 640800000, true},
		{"previous log retained entry", func(f *ReconcileFacts) {
			f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = "old", "old", &old, old.Number
		}, 123, false},
		{"previous log lost entry", func(f *ReconcileFacts) {
			f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = "old", "old", &old, old.Number-1
		}, 123, true},
		{"previous log lost renewal", func(f *ReconcileFacts) {
			renewed := old
			renewed.FirstNumber, renewed.FirstWrite = 3, "first"
			f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = "old", "old", &renewed, old.Number-1
		}, 123, true},
		{"older log retained entry", func(f *ReconcileFacts) {
			f.RecordLogID, f.PreviousLogID, f.Finished = "old", "intermediate", &old
		}, 640800000, true},
		{"log alone lost list", func(f *ReconcileFacts) {
			f.Newest, f.AtFinished, f.LogLast, f.Fanout = nil, nil, 12, LogPosition{"l", 12}
		}, 640800000, true},
		{"records and previous log", func(f *ReconcileFacts) {
			f.RecordsCurrent, f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = false, "old", "old", &old, old.Number
			f.LogLossAt = 800000000
		}, 640800000, true},
		{"earlier log and records", func(f *ReconcileFacts) {
			f.RecordsCurrent, f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = false, "old", "old", &old, old.Number
		}, 123, true},
		{"implausible start and previous log", func(f *ReconcileFacts) {
			f.RecordLogID, f.PreviousLogID, f.Finished, f.Through = "old", "old", &old, old.Number
			f.Base, f.Start = &LogPosition{"l", 1000041}, true
		}, 123, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &entry, AtFinished: &entry, Newest: &entry, NewestRead: true, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, BackupReached: true, LogLast: 40, Now: 900000000, LogLossAt: 123}
			tc.set(&f)
			got := ReconcileList(f)
			if !got.Gap || got.GapSince != tc.since || got.OpenStart != tc.open {
				t.Fatalf("the loss lost its contract start: %+v", got)
			}
		})
	}
}

func TestTakingOverAListRequiresAnotherReconciliation(t *testing.T) {
	entry := func(n, count uint64, write string) *ListEntry {
		return &ListEntry{LogID: "l", Number: n, Count: count, WriteID: write, Kind: "list"}
	}
	for _, tc := range []struct {
		name      string
		set       func(*ReconcileFacts)
		firstGap  bool
		second    string
		baseLost  bool
		wantAbove uint64
	}{
		{"new copy with lost lower base", func(f *ReconcileFacts) {
			f.Newest, f.Base, f.BaseWrite = entry(10, 2, "b"), &LogPosition{"l", 7}, "a"
			f.AtBase = &ListBaseRead{LogID: "l", Number: 7, First: 1, Leader: true, NothingForTenMinutes: true}
		}, false, "take", true, 0},
		{"new copy below a lost higher base", func(f *ReconcileFacts) {
			f.Newest, f.Base, f.BaseWrite = entry(10, 2, "b"), &LogPosition{"l", 15}, "a"
		}, false, "no_list", true, 15},
		{"newer list over a replaced base", func(f *ReconcileFacts) {
			f.Finished, f.AtFinished, f.Newest = entry(10, 2, "a"), entry(10, 2, "x"), entry(15, 3, "b")
			f.Base, f.BaseWrite = &LogPosition{"l", 10}, "a"
			f.AtBase = &ListBaseRead{LogID: "l", Number: 10, First: 1, Leader: true, SessionMatches: true, Entry: f.AtFinished}
		}, false, "take", true, 0},
		{"newer list below a lost fanout row", func(f *ReconcileFacts) {
			f.Finished, f.Newest = entry(10, 2, "a"), entry(15, 3, "b")
			f.AtFinished = f.Finished
			f.Row, f.RowID, f.Fanout = LogPosition{"l", 18}, "c", LogPosition{"l", 20}
		}, false, "take", false, 18},
		{"both stores restored below the base", func(f *ReconcileFacts) {
			f.BothStoresChanged, f.RecordsCurrent, f.RecordLogID = true, false, "old"
			f.Finished, f.Newest = entry(10, 2, "a"), entry(10, 2, "a")
			f.Base, f.BaseWrite = &LogPosition{"l", 15}, "p"
			f.AtBase = &ListBaseRead{LogID: "l", Number: 15, First: 1, Leader: true, NothingForTenMinutes: true}
		}, true, "no_list", true, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ReconcileFacts{LogID: "l", RecordLogID: "l", NewestRead: true, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, BackupReached: true, LogLast: 40, Now: 900000000}
			tc.set(&f)
			first := ReconcileList(f)
			if first.Status != "take_over" || first.Entry == nil || first.Gap != tc.firstGap || first.BaseLost {
				t.Fatalf("the first call permitted an answer before storing the selected entry: %+v", first)
			}
			f.Finished, f.AtFinished, f.WholeWanted = first.Entry, first.Entry, first.WholeWanted
			f.RecordLogID, f.RecordsCurrent, f.BothStoresChanged = "l", true, false
			second := ReconcileList(f)
			if second.Status != tc.second || !second.Gap || second.GapSince != 640800000 || !second.OpenStart || second.BaseLost != tc.baseLost {
				t.Fatalf("the second call did not expose the loss behind the takeover: %+v", second)
			}
			if (tc.wantAbove != 0) != (second.WholeWanted != nil) || (second.WholeWanted != nil && second.WholeWanted.Above != (LogPosition{"l", tc.wantAbove})) {
				t.Fatalf("the second call lost its whole-list fence: %+v", second)
			}
		})
	}
}

func TestAProgramListTakeoverReturnsTheFinishingGap(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 5, Count: 1, WriteID: "old", Kind: "list"}
	next := ListEntry{LogID: "l", Number: 9, Count: 2, WriteID: "new", Kind: "list"}
	for _, tc := range []struct {
		name    string
		base    uint64
		since   int64
		want    int64
		open    bool
		restore bool
	}{
		{"finishing gap", 5, 77, 77, false, false},
		{"zero finishing start", 5, 0, 0, false, false},
		{"earlier finishing gap joins restored records", 5, 77, 77, true, true},
		{"earlier records gap joins finishing gap", 5, 800000000, 640800000, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wanted := &WholeWanted{Above: LogPosition{"l", 8}, Since: tc.since}
			f := ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &finished, AtFinished: &finished, Newest: &next, NewestRead: true, Row: LogPosition{"l", 5}, RowID: "old", AtRow: &finished, Fanout: LogPosition{"l", 5}, ProgramList: true, WholeWanted: wanted, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true, Base: &LogPosition{"l", tc.base}, BaseWrite: "old", AtBase: &ListBaseRead{LogID: "l", Number: tc.base, First: 1, Leader: true, NothingForTenMinutes: true}, LogLast: 40, Now: 900000000}
			if tc.restore {
				f.RecordsCurrent, f.BackupReached = false, true
			}
			first := ReconcileList(f)
			if first.Status != "take_over" || first.WholeWanted != nil || !first.Gap || first.GapSince != tc.want || first.OpenStart != tc.open {
				t.Fatalf("clearing whole_wanted omitted or replaced its finishing gap: %+v", first)
			}
			if wanted.Since != tc.since || wanted.Above.LogSeq != 8 {
				t.Fatal("finishing changed the input mark")
			}
			held := Gap{ID: gapOne, Kind: "lost", Since: first.GapSince, OpenStart: first.OpenStart}
			if answer := ListAnswerGap("stored", first.BaseLost, true, &held); answer == nil || *answer != held {
				t.Fatalf("stored omitted the finishing gap: %+v", answer)
			}
		})
	}
}

func TestATakenOverIdentityJudgesItsBaseOnlyAfterAdoption(t *testing.T) {
	finished := ListEntry{LogID: "old", Number: 10, WriteID: "kept", Count: 2, Kind: "list"}
	retained := finished
	retained.LogID = "l"
	f := ReconcileFacts{LogID: "l", RecordLogID: "old", PreviousLogID: "old", Through: 10, LogLossAt: 800000000, Finished: &finished, AtFinished: &retained, NewestRead: true, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, LogLast: 40, Now: 900000000, Base: &LogPosition{"l", 7}, BaseWrite: "lost", AtBase: &ListBaseRead{LogID: "l", Number: 7, First: 1, Leader: true, NothingForTenMinutes: true}}
	first := ReconcileList(f)
	if first.Status != "take_over" || first.BaseLost || !first.Gap || first.GapSince != 800000000 || first.OpenStart || first.Entry == nil {
		t.Fatalf("identity adoption also reported its unjudged base: %+v", first)
	}
	f.Finished, f.AtFinished, f.RecordLogID = first.Entry, first.Entry, "l"
	second := ReconcileList(f)
	if second.Status != "take" || !second.BaseLost || !second.Gap || second.GapSince != 640800000 || !second.OpenStart {
		t.Fatalf("adoption hid the lost base from the recheck: %+v", second)
	}
}

func TestANewerLowRowWithALostBaseStillNeedsRepair(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 2, Kind: "list"}
	row := ListEntry{LogID: "l", Number: 7, WriteID: "new", Count: 3, Kind: "list"}
	f := ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &finished, AtFinished: &finished, Newest: &row, NewestRead: true, Row: LogPosition{"l", 7}, RowID: "new", AtRow: &row, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, LogLast: 40, Now: 900000000, Base: &LogPosition{"l", 15}, BaseWrite: "lost"}
	got := ReconcileList(f)
	if got.Status != "repair" || got.Entry == nil || *got.Entry != row || !got.Gap || !got.BaseLost || got.Above.LogSeq != 15 || got.WholeWanted == nil || got.WholeWanted.Above.LogSeq != 15 {
		t.Fatalf("a newer low row was adopted below the known fence: %+v", got)
	}
	rewrite := BeforeListRewrite(LandingFacts{LogID: "l", Finished: finished, Recovered: got.Entry, Landing: &row, Above: &got.Above, LogLast: 40})
	if rewrite.Take != nil || !rewrite.Send || rewrite.Writing.Above != 15 || rewrite.Writing.Entry.WriteID != "new" {
		t.Fatalf("repair did not keep the newer entry above its fence: %+v", rewrite)
	}
}
