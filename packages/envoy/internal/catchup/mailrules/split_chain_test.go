package mailrules

import (
	"slices"
	"testing"
)

func passedByLoss(number uint64) MailboxLoss {
	since, open := LostGapStart(900000000, nil)
	return MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: number, Since: since, OpenStart: open}, LostThrough: number}
}

func seqCopy(seq, before uint64) PageStep {
	return PageStep{Position: Position{seq, "l", 10 * seq}, Before: before, Disposition: "copy", AnswerBytes: 1}
}

func readsOn(record MailboxNumbers, after uint64, start *StartEntry, steps ...PageStep) (Stretch, error) {
	return NewStretch("a", "m", record.Place.Seq, Position{after, "l", 10 * after}, steps[len(steps)-1].Position, steps, StretchComplete, record.NotedLost, start)
}

func confirms(t *testing.T, record MailboxNumbers, place, newest uint64) MailboxNumbers {
	t.Helper()
	got := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", Gaps: record.Gaps, Mailboxes: []ReceiptMailbox{{Session: "a", Place: record.Place, Newest: newest, Read: true}}},
		Receipt{MailboxID: "m", ContextID: "c", Places: []MailboxPlace{{"a", Position{place, "l", 10 * place}}}, Gaps: gapReceipts(record.Gaps...)})
	if got.Status != "stored" || got.Mailboxes[0].Place.Seq != place || len(got.Gaps) != 0 {
		t.Fatalf("the receipt of %d was not stored: %+v", place, got)
	}
	record.Place, record.Gaps = got.Mailboxes[0].Place, got.Gaps
	return record
}

func TestAPageTellsTheCopyThatASplitChainPassedBy(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{7, "l", 70}}
	start := &StartEntry{Readable: true, SessionMatches: true, Before: 4}
	if passed, known := CopyPassedBy(7, 6, start); !passed || !known {
		t.Fatalf("7 names 4 and 9 names 6, but 6 was not passed by: %v, known %v", passed, known)
	}
	if _, err := readsOn(record, 7, start, seqCopy(9, 6)); err == nil {
		t.Fatal("the page passed 6 before its loss stood in the record")
	}
	facts := MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{passedByLoss(6)}}
	noted := NoteMailboxLoss(record, Position{Seq: 7}, facts)
	want := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 6, Since: 640800000, OpenStart: true}
	if !noted.Write || !slices.Equal(noted.Record.Gaps, []Gap{want}) || !slices.Equal(noted.Record.NotedLost, []NumberRange{{6, 6}}) {
		t.Fatalf("the place above 6 hid its loss: %+v", noted)
	}
	stretch, err := readsOn(noted.Record, 7, start, seqCopy(9, 6))
	if err != nil {
		t.Fatalf("the noted loss of 6 stopped 9: %v", err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", MailboxGaps: map[string][]PageRecordGap{"a": {{Gap: want}}}}, []Stretch{stretch})
	if err != nil || !slices.Equal(page.Gaps, []Gap{want}) || !slices.Equal(page.Copies, []PageCopy{{"a", Position{9, "l", 90}}}) || page.Through[0].Position.Seq != 9 {
		t.Fatalf("the page did not name 6 as lost and hand out 9: %+v, %v", page, err)
	}
	if again := NoteMailboxLoss(noted.Record, Position{Seq: 7}, facts); again.Write {
		t.Fatalf("a second read of the page told 6 again: %+v", again)
	}
}

func TestAPageSaysNothingWhereTheEntryAtItsStartShowsNoSecondBranch(t *testing.T) {
	for _, tc := range []struct {
		name  string
		named uint64
		start *StartEntry
	}{
		{"it_names_the_same_copy", 6, &StartEntry{Readable: true, SessionMatches: true, Before: 6}},
		{"it_has_ended", 6, &StartEntry{}},
		{"it_cannot_be_read", 6, &StartEntry{SessionMatches: true}},
		{"it_is_of_another_session", 6, &StartEntry{Readable: true, Before: 4}},
		{"the_first_entry_names_zero_and_needs_no_answer", 0, nil},
		{"the_first_entry_names_the_start_and_needs_no_answer", 7, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if passed, known := CopyPassedBy(7, tc.named, tc.start); passed || !known {
				t.Fatalf("passed by %v, known %v", passed, known)
			}
			stretch, err := readsOn(MailboxNumbers{Place: Position{Seq: 7}}, 7, tc.start, seqCopy(9, tc.named))
			if err != nil {
				t.Fatalf("the page did not go on: %v", err)
			}
			page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{stretch})
			if err != nil || len(page.Gaps) != 0 || len(page.Copies) != 1 || page.Through[0].Position.Seq != 9 {
				t.Fatalf("the page did not hand out 9 alone: %+v, %v", page, err)
			}
		})
	}
}

func TestAPageWaitsWhileTheReadAtItsStartHasNoAnswer(t *testing.T) {
	if passed, known := CopyPassedBy(7, 6, nil); passed || known {
		t.Fatalf("a read without an answer decided the chain: passed by %v, known %v", passed, known)
	}
	record := MailboxNumbers{Place: Position{Seq: 7}, NotedLost: []NumberRange{{6, 6}}}
	if _, err := readsOn(record, 7, nil, seqCopy(9, 6)); err == nil {
		t.Fatal("the page went on without the answer")
	}
	waiting, err := NewStretch("a", "m", 7, Position{Seq: 7}, Position{Seq: 7}, nil, StretchUnjudged, record.NotedLost, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", RetryAfterMS: 5000}, []Stretch{waiting})
	if err != nil || page.RetryAfterMS != 5000 || page.More || len(page.Copies) != 0 || page.Through[0].Position.Seq != 7 {
		t.Fatalf("the page did not wait at its start: %+v, %v", page, err)
	}
}

func TestAStretchTakesAFirstLinkBelowItsStartOnlyWithTheEntryThere(t *testing.T) {
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m"}
	other := &StartEntry{Readable: true, SessionMatches: true, Before: 4}
	same := &StartEntry{Readable: true, SessionMatches: true, Before: 6}
	entry := func(disposition string, before uint64) PageStep {
		step := PageStep{Position: Position{Seq: 9}, Before: before, Disposition: disposition}
		if disposition == "fanout_gap" || disposition == "lost" {
			step.Gap = &gap
		}
		return step
	}
	for _, tc := range []struct {
		name  string
		place uint64
		start *StartEntry
		noted []NumberRange
		steps []PageStep
		want  bool
	}{
		{"passed_by_and_noted", 7, other, []NumberRange{{6, 6}}, []PageStep{seqCopy(9, 6)}, true},
		{"passed_by_with_only_its_neighbours_noted", 7, other, []NumberRange{{1, 5}, {7, 9}}, []PageStep{seqCopy(9, 6)}, false},
		{"passed_by_below_a_higher_place", 12, other, nil, []PageStep{seqCopy(9, 6)}, false},
		{"same_copy_without_a_range", 7, same, nil, []PageStep{seqCopy(9, 6)}, true},
		{"gap_entry_passes_a_noted_copy", 7, other, []NumberRange{{6, 6}}, []PageStep{entry("fanout_gap", 6)}, true},
		{"gap_entry_passes_an_unnoted_copy", 7, other, nil, []PageStep{entry("fanout_gap", 6)}, false},
		{"noted_gap_entry_passes_a_noted_copy", 7, other, []NumberRange{{6, 6}, {9, 9}}, []PageStep{entry("noted_fanout_gap", 6)}, true},
		{"noted_gap_entry_passes_an_unnoted_copy", 7, other, []NumberRange{{9, 9}}, []PageStep{entry("noted_fanout_gap", 6)}, false},
		{"gap_entry_names_zero", 7, nil, nil, []PageStep{entry("fanout_gap", 0)}, true},
		{"a_lost_number_names_no_copy", 7, same, []NumberRange{{6, 9}}, []PageStep{entry("lost", 6)}, false},
		{"a_noted_lost_number_names_no_copy", 7, same, []NumberRange{{6, 9}}, []PageStep{entry("noted_lost", 6)}, false},
		{"a_first_link_above_the_start", 7, same, []NumberRange{{8, 8}}, []PageStep{seqCopy(9, 8)}, false},
		{"a_later_link_below_the_start", 7, same, []NumberRange{{6, 6}}, []PageStep{seqCopy(9, 7), seqCopy(10, 6)}, false},
		{"a_later_link_that_names_zero", 7, same, nil, []PageStep{seqCopy(9, 7), seqCopy(10, 0)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := readsOn(MailboxNumbers{Place: Position{Seq: tc.place}, NotedLost: tc.noted}, 7, tc.start, tc.steps...)
			if (err == nil) != tc.want {
				t.Fatalf("got error %v, want the stretch taken: %v", err, tc.want)
			}
		})
	}
}

func TestAGapEntryOfFanoutAsTheFirstEntryTellsThePassedCopyInItsOwnGap(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{7, "l", 70}}
	start := &StartEntry{Readable: true, SessionMatches: true, Before: 4}
	entry := Position{Seq: 9}
	since, open := FanoutGapStart("stood_still", 880000000)
	own := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: since, OpenStart: open, Reason: "stood_still"}, Fanout: &entry}
	noted := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{passedByLoss(6), own}})
	want := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 640800000, OpenStart: true, Reason: "stood_still"}
	if !noted.Write || !slices.Equal(noted.Record.Gaps, []Gap{want}) || !slices.Equal(noted.Record.NotedLost, []NumberRange{{6, 6}, {9, 9}}) {
		t.Fatalf("the gap entry hid the copy that it shows as passed by: %+v", noted)
	}
	if _, err := readsOn(noted.Record, 7, start, PageStep{Position: entry, Before: 6, Disposition: "fanout_gap", Gap: &want}); err != nil {
		t.Fatalf("the noted losses stopped the gap entry: %v", err)
	}
	confirmed := noted.Record
	confirmed.Gaps = ConfirmGaps(confirmed.Gaps, gapReceipts(want))
	if _, err := readsOn(confirmed, 7, start, PageStep{Position: entry, Before: 6, Disposition: "noted_fanout_gap"}, seqCopy(10, 9)); err != nil {
		t.Fatalf("the confirmed gap stopped the mail behind its entry: %v", err)
	}
}

func TestACopyThatWasPassedByIsToldAlsoWhereItHasEndedSince(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{4, "l", 40}}
	if _, err := readsOn(record, 4, nil, seqCopy(7, 4)); err != nil {
		t.Fatal(err)
	}
	record = confirms(t, record, 7, 7)
	noted := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, First: 7, Losses: []MailboxLoss{passedByLoss(6)}})
	if !noted.Write || len(noted.Record.Gaps) != 1 || noted.Record.Gaps[0].LastLost != 6 || !slices.Equal(noted.Record.NotedLost, []NumberRange{{6, 6}}) {
		t.Fatalf("6 ended unread in a mailbox that begins at 7, and nobody was told: %+v", noted)
	}
	if _, err := readsOn(noted.Record, 7, &StartEntry{Readable: true, SessionMatches: true, Before: 4}, seqCopy(9, 6)); err != nil {
		t.Fatalf("the noted loss of 6 stopped 9: %v", err)
	}
}

func TestACopyNotedBesideTheChainIsToldOnceWhereALaterCopyNamesItBehindTheReceipt(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{4, "l", 40}}
	beside := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 6, Since: 100}, Previous: 5, LostThrough: 6}
	first := NoteMailboxLoss(record, Position{Seq: 4}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, First: 4, Losses: []MailboxLoss{beside}})
	if !first.Write || !slices.Equal(first.Record.NotedLost, []NumberRange{{6, 6}}) {
		t.Fatalf("6 beside the chain was not noted: %+v", first)
	}
	if _, err := readsOn(first.Record, 4, nil, seqCopy(7, 4)); err != nil {
		t.Fatal(err)
	}
	record = confirms(t, first.Record, 7, 7)
	again := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapTwo, JoinedID: gapThree, First: 4, Losses: []MailboxLoss{passedByLoss(6)}})
	if again.Write || len(again.Record.Gaps) != 0 {
		t.Fatalf("6 was told a second time because the receipt of 7 took its range: %+v", again)
	}
	if _, err := readsOn(record, 7, &StartEntry{Readable: true, SessionMatches: true, Before: 4}, seqCopy(9, 6)); err != nil {
		t.Fatalf("the loss of 6 that was told already stopped 9: %v", err)
	}
}

func TestALossIsMeantToBeToldASecondTimeOnceAllCopiesUpToThePlaceHaveEndedAndItsRangeIsGone(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{7, "l", 70}, NotedLost: []NumberRange{{6, 6}}}
	eight := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 100}, Previous: 7, LostThrough: 8}
	cleared := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapOne, JoinedID: gapFour, First: 9, Losses: []MailboxLoss{eight}})
	if !cleared.Write || !slices.Equal(cleared.Record.NotedLost, []NumberRange{{8, 8}}) {
		t.Fatalf("the range of 6 stayed in a mailbox that begins at 9, above the place 7: %+v", cleared)
	}
	record = confirms(t, cleared.Record, 7, 12)
	facts := MailboxLossFacts{ID: gapTwo, JoinedID: gapFour, First: 9, Losses: []MailboxLoss{passedByLoss(6)}}
	second := NoteMailboxLoss(record, Position{Seq: 9}, facts)
	if !second.Write || len(second.Record.Gaps) != 1 || second.Record.Gaps[0].LastLost != 6 || !slices.Equal(second.Record.NotedLost, []NumberRange{{6, 6}, {8, 8}}) {
		t.Fatalf("a copy beside the chain names 6 again, and nobody was told: %+v", second)
	}
	if third := NoteMailboxLoss(second.Record, Position{Seq: 9}, facts); third.Write {
		t.Fatalf("each read of the same page told 6 anew: %+v", third)
	}
}

func TestARangeOnWhichThePageRestsStaysWhileTheSameCallNotesAnotherLoss(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{7, "l", 70}, NotedLost: []NumberRange{{3, 3}, {6, 6}}}
	fourteen := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 14, Since: 100}, Previous: 12, LostThrough: 14}
	noted := NoteMailboxLoss(record, Position{Seq: 9}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, First: 8, Losses: []MailboxLoss{passedByLoss(6), fourteen}})
	if !noted.Write || noted.Record.Gaps[0].LastLost != 14 || noted.Record.Gaps[0].Since != 100 || !slices.Equal(noted.Record.NotedLost, []NumberRange{{6, 6}, {13, 14}}) {
		t.Fatalf("the write of 14 took the range of 6 from under its page, or kept that of 3: %+v", noted)
	}
	lost := PageStep{Position: Position{Seq: 14}, Before: 12, Disposition: "lost", Gap: &noted.Record.Gaps[0]}
	if _, err := readsOn(noted.Record, 9, &StartEntry{Readable: true, SessionMatches: true, Before: 8}, seqCopy(12, 6), lost, seqCopy(15, 14)); err != nil {
		t.Fatalf("the page could not pass 6, which was told already: %v", err)
	}
}
