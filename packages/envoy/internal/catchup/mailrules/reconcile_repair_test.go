package mailrules

import "testing"

func TestAPassedFinishedListIsRepairedBeforeEveryCanAnswerNoList(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 50, Count: 5, WriteID: "A", Kind: "list"}
	older := ListEntry{LogID: "l", Number: 30, Count: 4, WriteID: "B", Kind: "list"}
	for _, row := range []struct {
		name       string
		position   LogPosition
		write      string
		entry      *ListEntry
		atFinished *ListEntry
		newest     *ListEntry
		passed     uint64
		repair     bool
	}{
		{"older_list", LogPosition{"l", 30}, "B", &older, &finished, &finished, 90, true},
		{"no_entry", LogPosition{}, "", nil, &finished, &finished, 90, true},
		{"another_log", LogPosition{"old", 60}, "C", nil, &finished, &finished, 50, true},
		{"finished_lost_from_log", LogPosition{"l", 30}, "B", &older, nil, &older, 90, true},
		{"fanout_not_yet_there", LogPosition{"l", 30}, "B", &older, &finished, &finished, 49, false},
		{"names_finished", LogPosition{"l", 50}, "A", &finished, &finished, &finished, 90, false},
	} {
		for _, mark := range []struct {
			name  string
			value *WholeWanted
		}{
			{"none", nil},
			{"every", &WholeWanted{Every: true, Since: 1}},
			{"above", &WholeWanted{Above: LogPosition{"l", 40}, Since: 1}},
		} {
			t.Run(row.name+"/"+mark.name, func(t *testing.T) {
				facts := ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 90, Finished: &finished, AtFinished: row.atFinished, Newest: row.newest, NewestRead: true, Row: row.position, RowID: row.write, AtRow: row.entry, RowKnown: true, Fanout: LogPosition{"l", row.passed}, RecordsCurrent: true, AllSlicesPlaced: true, WholeWanted: mark.value, Now: 900000000}
				got := ReconcileList(facts)
				want := "take"
				if row.repair {
					want = "repair"
				} else if mark.name == "every" {
					want = "no_list"
				}
				if got.Status != want || got.Gap != row.repair || got.Entry == nil || *got.Entry != finished {
					t.Fatalf("got %+v; want %s, gap %t, finished A@50", got, want, row.repair)
				}
				if !row.repair {
					return
				}
				if got.GapSince != 640800000 || !got.OpenStart {
					t.Fatalf("repair omitted its loss start: %+v", got)
				}
				rewrite := BeforeListRewrite(LandingFacts{LogID: "l", RecordLogID: "l", Finished: finished, Landing: row.newest, Fanout: facts.Fanout, Row: row.position, RowID: row.write, Above: &got.Above, LogLast: 90})
				if rewrite.Take != nil || !rewrite.Send || rewrite.Writing.Entry.WriteID != "A" || rewrite.Writing.Above < 90 && row.passed == 90 {
					t.Fatalf("passed entry did not get a fenced rewrite: %+v", rewrite)
				}
				back := rewrite.Writing.Entry
				back.Number = 91
				if !ListWriteLanded(rewrite.Writing, back) {
					t.Fatalf("repaired entry above the fence did not land: %+v", back)
				}
				facts.Finished, facts.AtFinished, facts.Newest = &back, &back, &back
				facts.LogLast = 91
				ready := ReconcileList(facts)
				want = "take"
				if mark.name == "every" {
					want = "no_list"
				}
				if ready.Status != want || ready.Gap {
					t.Fatalf("repaired entry did not permit the ordinary answer: %+v", ready)
				}
			})
		}
	}
}

func TestAReappearedFinishedWritingIsAdoptedBeforeItsBaseIsJudged(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, Count: 2, WriteID: "B", Kind: "list"}
	for _, test := range []struct {
		name   string
		base   *LogPosition
		atBase *ListEntry
		lost   bool
		answer string
	}{
		{"no_base", nil, nil, false, "changed"},
		{"original_number", &LogPosition{"l", 10}, &finished, false, "changed"},
		{"original_number_lost", &LogPosition{"l", 10}, nil, true, "changed"},
		{"written_back_number", &LogPosition{"l", 20}, nil, false, "take"},
		{"written_back_number_above_the_row", &LogPosition{"l", 20}, nil, false, "take"},
	} {
		t.Run(test.name, func(t *testing.T) {
			reappeared := ListEntry{LogID: "l", Number: 20, Count: 2, WriteID: "B", Kind: "list"}
			facts := ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 30, Finished: &finished, Newest: &reappeared, NewestRead: true, Row: LogPosition{"l", 20}, RowID: "B", AtRow: &reappeared, RowKnown: true, Fanout: LogPosition{"l", 30}, RecordsCurrent: true, AllSlicesPlaced: true, Now: 900000000, Base: test.base, BaseWrite: "B"}
			if test.name == "written_back_number_above_the_row" {
				row := ListEntry{LogID: "l", Number: 4, Count: 1, WriteID: "A", Kind: "list"}
				facts.Row, facts.RowID, facts.AtRow, facts.Fanout.LogSeq = LogPosition{"l", 4}, "A", &row, 19
			}
			got := ReconcileList(facts)
			if got.Status != "take_over" || got.BaseLost || got.WholeWanted != nil || got.Entry == nil || *got.Entry != reappeared || !got.Gap || got.GapSince != 640800000 || !got.OpenStart || got.Base != test.base || got.BaseWrite != "B" {
				t.Fatalf("base was judged before adopting the writing's new place: %+v", got)
			}
			facts.Finished, facts.AtFinished = got.Entry, got.Entry
			var read *ListBaseRead
			if test.base != nil && test.base.LogSeq == 10 {
				if early := ReconcileList(facts); early.Status != "read_base" {
					t.Fatalf("the log was not read at the base's lower number: %+v", early)
				}
				read = &ListBaseRead{LogID: "l", Number: 10, First: 1, Leader: true, NothingForTenMinutes: true, SessionMatches: true, Entry: test.atBase}
			}
			facts.AtBase = read
			ready := ReconcileList(facts)
			if ready.Status != "take" || ready.BaseLost != test.lost || ready.Gap != test.lost || ready.WholeWanted != nil || ready.BaseWrite != "B" || *ready.Entry != reappeared {
				t.Fatalf("the adopted writing was not taken as the finished list: %+v", ready)
			}
			answer := ClassifyListBase(ListBaseFacts{LogID: "l", Base: ready.Base, BaseWrite: "B", AtBase: read, Finished: ready.Entry, Newest: ready.Entry, NewestRead: true, Now: facts.Now})
			if answer.Status != test.answer || answer.BaseLost != test.lost {
				t.Fatalf("base %+v was answered %+v, want %s", test.base, answer, test.answer)
			}
		})
	}
}

func TestBeforeListRewriteUsesTheLastLogEntryToBreakAnUnfinishedCountTie(t *testing.T) {
	for _, place := range []struct {
		name   string
		number uint64
		take   bool
	}{
		{"below_finished_number", 30, false},
		{"above_finished_number", 60, true},
	} {
		for _, owner := range []struct {
			name  string
			write string
			count uint64
			want  string
		}{
			{"neither_finished", "F", 2, "L"},
			{"recovered_finished", "R", 3, "R"},
			{"last_finished", "L", 3, "L"},
		} {
			t.Run(place.name+"/"+owner.name, func(t *testing.T) {
				finished := ListEntry{LogID: "l", Number: 50, Count: owner.count, WriteID: owner.write, Kind: "list"}
				recovered := ListEntry{LogID: "l", Number: 20, Count: 3, WriteID: "R", Kind: "list"}
				last := ListEntry{LogID: "l", Number: place.number, Count: 3, WriteID: "L", Kind: "list"}
				facts := LandingFacts{LogID: "l", RecordLogID: "l", LogLast: 90, Finished: finished, Recovered: &recovered, Landing: &last, Fanout: LogPosition{"l", 25}, Row: LogPosition{"l", 20}, RowID: "R"}
				got := BeforeListRewrite(facts)
				if owner.want == "L" && place.take {
					if got.Take == nil || *got.Take != last || got.Send {
						t.Fatalf("last entry did not win the count tie: %+v", got)
					}
				} else if got.Take != nil || !got.Send || got.Writing.Entry.WriteID != owner.want || got.Writing.Entry.Count != 3 || got.Writing.After != place.number || got.Writing.Entry.BeforeID != "L" || got.Writing.Above != 50 {
					t.Fatalf("rewrite chose the wrong count-tie entry or fence: %+v", got)
				}
				reconciled := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 90, Finished: &finished, Newest: &last, NewestRead: true, Row: facts.Row, RowID: "R", AtRow: &recovered, RowKnown: true, Fanout: facts.Fanout, RecordsCurrent: true, AllSlicesPlaced: true})
				if reconciled.Entry == nil || reconciled.Entry.WriteID != owner.want {
					t.Fatalf("rewrite and reconciliation disagreed about the count tie: %+v", reconciled)
				}
			})
		}
	}
}

func TestFinishingWholeWantedReturnsItsMarkAndGapTogether(t *testing.T) {
	finished := ListEntry{LogID: "l", Number: 10, WriteID: "old", Count: 5, Kind: "list"}
	next := ListEntry{LogID: "l", Number: 21, WriteID: "new", Count: 6, Kind: "list"}
	for _, since := range []int64{0, 77} {
		mark := &WholeWanted{Every: true, Above: LogPosition{"l", 20}, Since: since}
		kept, gap := WholeWantedAfterList(mark, finished, next, true)
		if kept != nil || gap == nil || *gap != since || mark.Since != since || mark.Above.LogSeq != 20 {
			t.Fatalf("clearing lost the gap or changed the input: mark %+v, gap %v", kept, gap)
		}
		kept, gap = WholeWantedAfterList(mark, finished, next, false)
		if kept != mark || gap != nil {
			t.Fatalf("a service list cleared the mark or invented a gap: mark %+v, gap %v", kept, gap)
		}
		kept, gap = WholeWantedAfterList(mark, finished, finished, true)
		if kept != mark || gap != nil {
			t.Fatalf("an unfinished list cleared the mark or invented a gap: mark %+v, gap %v", kept, gap)
		}
	}
	kept, gap := WholeWantedAfterList(nil, finished, next, true)
	if kept != nil || gap != nil {
		t.Fatalf("an absent mark invented a finishing gap: mark %+v, gap %v", kept, gap)
	}
}
