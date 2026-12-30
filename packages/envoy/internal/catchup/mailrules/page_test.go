package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func TestAPageNamesWhatItCouldNotRead(t *testing.T) {
	start := Position{3, "l", 30}
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 5, Since: 100}
	steps := []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "lost", Gap: &gap}, {Position: Position{8, "l", 80}, Before: 5, Disposition: "copy", AnswerBytes: 100}}
	stretch, err := NewStretch("a", "m", 0, start, Position{8, "l", 80}, steps, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	steps[1].Before = 0
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000}, []Stretch{stretch})
	if err != nil || page.More || page.RetryAfterMS != 0 || len(page.Gaps) != 1 || len(page.Copies) != 1 || page.Through[0].Position.Seq != 8 {
		t.Fatalf("got %+v, %v", page, err)
	}
	for _, tc := range []struct {
		name    string
		steps   []PageStep
		through Position
	}{
		{"unspoken missing copy", []PageStep{{Position: Position{8, "l", 80}, Before: 5, Disposition: "copy"}}, Position{8, "l", 80}},
		{"jump at end", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "hidden"}}, Position{8, "l", 80}},
		{"loss without gap", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "lost"}}, Position{5, "l", 50}},
		{"nonpositive", []PageStep{{Position: Position{3, "l", 30}, Before: 3, Disposition: "copy"}}, Position{3, "l", 30}},
		{"unknown judgement", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "unknown"}}, Position{5, "l", 50}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewStretch("a", "m", 0, start, tc.through, tc.steps, StretchComplete, nil, nil); err == nil {
				t.Fatal("constructed a page with an unaccounted step")
			}
		})
	}
	if _, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", RetryAfterMS: 5000}, []Stretch{{}}); err == nil {
		t.Fatal("zero stretch counted as proof")
	}
}

func TestMissingNumbersAfterOnePlace(t *testing.T) {
	index := MailboxIndex{Numbers: []uint64{4, 9, 12}, Before: 2, Newest: 12}
	for _, tc := range []struct {
		after    uint64
		want     []uint64
		complete bool
	}{{2, []uint64{4, 9, 12}, true}, {4, []uint64{9, 12}, true}, {7, []uint64{9, 12}, true}, {12, nil, true}, {0, []uint64{4, 9, 12}, false}} {
		got := MissingAfter(index, tc.after)
		if !reflect.DeepEqual(got.Numbers, tc.want) || got.Complete != tc.complete {
			t.Fatalf("after %d: %+v", tc.after, got)
		}
	}
	if got := MissingAfter(MailboxIndex{Numbers: []uint64{9, 4}, Newest: 9}, 0); got.Complete || len(got.Numbers) != 0 {
		t.Fatalf("bad index used: %+v", got)
	}
}

func TestAPageHasMoreOrAWaitButNeverBoth(t *testing.T) {
	makeStretch := func(session string, n, bytes int, stop StretchStop) Stretch {
		steps := make([]PageStep, n)
		for i := range steps {
			steps[i] = PageStep{Position: Position{uint64(i + 1), "l", uint64(i + 1)}, Before: uint64(i), Disposition: "copy", AnswerBytes: bytes}
		}
		s, err := NewStretch(session, "m", 0, Position{}, Position{uint64(n), "l", uint64(n)}, steps, stop, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		name               string
		n, bytes, envelope int
		stop               StretchStop
		own                string
		copies             int
		more               bool
		retry              int64
	}{
		{"100 copies", 101, 1, 0, StretchComplete, "a", 100, true, 0},
		{"wire bound", 2, 524288, 0, StretchComplete, "a", 2, false, 0},
		{"one byte above", 2, 524288, 1, StretchComplete, "a", 1, true, 0},
		{"not fetched", 1, 100, 0, StretchFetching, "a", 1, false, 5000},
		{"own not reached", 1, 100, 0, StretchComplete, "own", 1, false, 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := BuildPage(PageFacts{Own: tc.own, MailboxID: "m", EnvelopeBytes: tc.envelope, RetryAfterMS: 5000}, []Stretch{makeStretch("a", tc.n, tc.bytes, tc.stop)})
			if err != nil || len(page.Copies) != tc.copies || page.More != tc.more || page.RetryAfterMS != tc.retry {
				t.Fatalf("got %+v, %v", page, err)
			}
		})
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", Reach: 3, RetryAfterMS: 6000}, []Stretch{makeStretch("a", 2, 1, StretchComplete)})
	if err != nil || page.RetryAfterMS != 6000 {
		t.Fatalf("reach was ignored: %+v %v", page, err)
	}
	if _, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 1048577, RetryAfterMS: 5000}, nil); err == nil {
		t.Fatal("oversized envelope accepted")
	}
}

func TestAStretchThatGoesOnGivesMore(t *testing.T) {
	start, end := Position{3, "l", 30}, Position{5, "l", 50}
	copied := []PageStep{{Position: end, Before: 3, Disposition: "copy", AnswerBytes: 10}}
	stretch := func(session string, steps []PageStep, stop StretchStop) Stretch {
		t.Helper()
		through := start
		if len(steps) != 0 {
			through = steps[len(steps)-1].Position
		}
		s, err := NewStretch(session, "m", 0, start, through, steps, stop, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	lost := func(session string) []PageStep {
		return []PageStep{{Position: end, Before: 3, Disposition: "lost", Gap: &Gap{ID: gapOne, Kind: "lost", Session: session, MailboxID: "m", LastLost: 5}}}
	}
	for _, tc := range []struct {
		name      string
		stretches []Stretch
		through   []MailboxPlace
		more      bool
	}{
		{"behind_a_copy", []Stretch{stretch("a", copied, StretchCut)}, []MailboxPlace{{"a", end}}, true},
		{"behind_a_gap", []Stretch{stretch("a", lost("a"), StretchCut)}, []MailboxPlace{{"a", end}}, true},
		{"with_nothing_before_it", []Stretch{stretch("a", nil, StretchCut)}, []MailboxPlace{{"a", start}}, false},
		{"in_a_replaced_mailbox", []Stretch{stretch("p", copied, StretchCut), stretch("a", copied, StretchComplete)}, []MailboxPlace{{"p", end}}, true},
		{"in_a_replaced_mailbox_behind_a_gap", []Stretch{stretch("p", lost("p"), StretchCut)}, []MailboxPlace{{"p", end}}, true},
		{"in_a_replaced_mailbox_with_nothing_before_it", []Stretch{stretch("p", nil, StretchCut), stretch("a", copied, StretchComplete)}, []MailboxPlace{{"p", start}}, false},
		{"in_the_own_mailbox_behind_a_copy_of_another", []Stretch{stretch("p", copied, StretchComplete), stretch("a", nil, StretchCut)}, []MailboxPlace{{"p", end}, {"a", start}}, true},
		{"beside_a_mailbox_that_is_fetched", []Stretch{stretch("p", nil, StretchFetching), stretch("q", copied, StretchCut)}, []MailboxPlace{{"p", start}, {"q", end}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wait := int64(5000)
			if tc.more {
				wait = 0
			}
			page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", RetryAfterMS: 5000}, tc.stretches)
			if err != nil || page.More != tc.more || page.RetryAfterMS != wait || !slices.Equal(page.Through, tc.through) {
				t.Fatalf("got %+v, %v", page, err)
			}
		})
	}
	told := PageFacts{Own: "a", MailboxID: "m", RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{"a": {{Gap: Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m"}, AnswerBytes: 10}}}}
	page, err := BuildPage(told, []Stretch{stretch("a", nil, StretchCut)})
	if err != nil || len(page.Gaps) != 1 || page.More || page.RetryAfterMS != 5000 {
		t.Fatalf("a gap of the record without a risen number: %+v, %v", page, err)
	}
}

func TestOwnMailWaitsAtMostOneMinute(t *testing.T) {
	for _, tc := range []struct {
		at                    int64
		drained, passed, want bool
	}{{59999, false, false, false}, {60000, false, false, true}, {10, true, false, false}, {10, true, true, true}} {
		if got := OwnMailReady(tc.at, []InheritedWait{{TakenAt: 0, Drained: tc.drained, Passed: tc.passed}}); got != tc.want {
			t.Fatalf("at %d: %v", tc.at, got)
		}
	}
}

func TestAFirstGapCanAdvanceThroughWithoutALogNumber(t *testing.T) {
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	first, err := NewStretch("a", "m", 0, Position{}, Position{Seq: 1}, []PageStep{{Position: Position{Seq: 1}, Disposition: "fanout_gap", Gap: &gap}}, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{first})
	if err != nil || len(page.Through) != 1 || page.Through[0].Position != (Position{Seq: 1}) || len(page.Gaps) != 1 || page.More || page.RetryAfterMS != 0 {
		t.Fatalf("first gap: %+v, %v", page, err)
	}
	next, err := NewStretch("a", "m", 0, page.Through[0].Position, Position{2, "l", 7}, []PageStep{{Position: Position{2, "l", 7}, Before: 1, Disposition: "copy"}}, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err = BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{next})
	if err != nil || len(page.Copies) != 1 || page.Through[0].Position != (Position{2, "l", 7}) {
		t.Fatalf("mail after first gap: %+v, %v", page, err)
	}
	if _, err := NewStretch("a", "m", 0, Position{}, Position{LogID: "l", LogSeq: 7}, nil, StretchComplete, nil, nil); err == nil {
		t.Fatal("zero mailbox number accepted a positive log number")
	}
	if _, err := NewStretch("a", "m", 0, Position{}, Position{Seq: 1}, []PageStep{{Position: Position{Seq: 1}, Disposition: "copy"}}, StretchComplete, nil, nil); err == nil {
		t.Fatal("ordinary copy without its source log number was accepted")
	}
}

func TestAStretchRejectsInvalidGapByteCosts(t *testing.T) {
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	for _, step := range []PageStep{
		{Position: Position{Seq: 1}, Disposition: "lost", Gap: &gap, AnswerBytes: 10, GapBytes: -1},
		{Position: Position{Seq: 1}, Disposition: "lost", Gap: &gap, AnswerBytes: 10, GapBytes: 11},
		{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: 10, GapBytes: 1},
	} {
		if _, err := NewStretch("a", "m", 0, Position{}, step.Position, []PageStep{step}, StretchComplete, nil, nil); err == nil {
			t.Fatalf("invalid gap cost accepted: %+v", step)
		}
	}
}

func TestAGapOnlyReceiptAllowsAPagePastTheNotedLoss(t *testing.T) {
	after := Position{3, "l", 30}
	lost := Position{5, "l", 50}
	last := Position{8, "l", 80}
	record := MailboxNumbers{MailboxID: "m", Place: after}
	loss := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 5, Since: 100}, Previous: 3, LostThrough: 5}
	noted := NoteMailboxLoss(record, after, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{loss}})
	if !noted.Write || len(noted.Record.Gaps) != 1 || !slices.Equal(noted.Record.NotedLost, []NumberRange{{4, 5}}) {
		t.Fatalf("the initial loss has no gap and range: %+v", noted)
	}
	record = noted.Record
	first, err := NewStretch("a", "m", 0, after, lost, []PageStep{{Position: lost, Before: 3, Disposition: "lost", Gap: &record.Gaps[0]}}, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{first})
	if err != nil || !slices.Equal(page.Gaps, record.Gaps) {
		t.Fatalf("the first page did not deliver the gap: %+v, %v", page, err)
	}
	receipt := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", Gaps: record.Gaps, Mailboxes: []ReceiptMailbox{{Session: "a", Place: after, Read: true, Newest: 8}}}, Receipt{MailboxID: "m", ContextID: "c", Gaps: gapReceipts(page.Gaps...)})
	if receipt.Status != "stored" || len(receipt.Gaps) != 0 || receipt.Mailboxes[0].Place != after {
		t.Fatalf("the gap-only receipt changed place: %+v", receipt)
	}
	record.Gaps, record.Place = receipt.Gaps, receipt.Mailboxes[0].Place
	again := NoteMailboxLoss(record, record.Place, MailboxLossFacts{ID: gapTwo, JoinedID: gapOne, Losses: []MailboxLoss{loss}})
	if again.Write || len(again.Record.Gaps) != 0 || !slices.Equal(again.Record.NotedLost, []NumberRange{{4, 5}}) {
		t.Fatalf("the confirmed loss got a second gap: %+v", again)
	}
	steps := []PageStep{{Position: lost, Before: 3, Disposition: "noted_lost"}, {Position: last, Before: 5, Disposition: "copy", AnswerBytes: 10}}
	next, err := NewStretch("a", "m", 0, record.Place, last, steps, StretchComplete, record.NotedLost, nil)
	if err != nil {
		t.Fatalf("the noted loss stopped later mail: %v", err)
	}
	page, err = BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 20}, []Stretch{next})
	if err != nil || !slices.Equal(page.Through, []MailboxPlace{{"a", last}}) || !slices.Equal(page.Copies, []PageCopy{{"a", last}}) || len(page.Gaps) != 0 || page.More || page.RetryAfterMS != 0 || page.AnswerBytes != 30 {
		t.Fatalf("the page did not advance beyond the confirmed loss: %+v, %v", page, err)
	}
}

func TestAConfirmedFanoutGapIsPassedByItsOwnNumber(t *testing.T) {
	entry, last := Position{Seq: 7}, Position{9, "l", 12}
	loss := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 100, OpenStart: true}, Fanout: &entry}
	noted := NoteMailboxLoss(MailboxNumbers{MailboxID: "m"}, Position{}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{loss}})
	if !noted.Write || len(noted.Record.Gaps) != 1 || !slices.Equal(noted.Record.NotedLost, []NumberRange{{7, 7}}) {
		t.Fatalf("the gap entry was not noted by its own number: %+v", noted)
	}
	record := noted.Record
	first, err := NewStretch("a", "m", 0, Position{}, entry, []PageStep{{Position: entry, Disposition: "fanout_gap", Gap: &record.Gaps[0]}}, StretchComplete, record.NotedLost, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{first})
	if err != nil || !slices.Equal(page.Gaps, record.Gaps) {
		t.Fatalf("the first page did not deliver the gap: %+v, %v", page, err)
	}
	receipt := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", Gaps: record.Gaps, Mailboxes: []ReceiptMailbox{{Session: "a", Read: true, Newest: 9}}}, Receipt{MailboxID: "m", ContextID: "c", Gaps: gapReceipts(page.Gaps...)})
	if receipt.Status != "stored" || len(receipt.Gaps) != 0 || receipt.Mailboxes[0].Place != (Position{}) {
		t.Fatalf("the gap-only receipt changed place: %+v", receipt)
	}
	record.Gaps = receipt.Gaps
	if again := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapTwo, JoinedID: gapThree, Losses: []MailboxLoss{loss}}); again.Write {
		t.Fatalf("the confirmed gap entry got a second gap: %+v", again)
	}
	steps := []PageStep{{Position: entry, Disposition: "noted_fanout_gap"}, {Position: last, Before: 7, Disposition: "copy", AnswerBytes: 10}}
	next, err := NewStretch("a", "m", 0, Position{}, last, steps, StretchComplete, record.NotedLost, nil)
	if err != nil {
		t.Fatalf("the confirmed gap entry stopped later mail: %v", err)
	}
	page, err = BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 20}, []Stretch{next})
	if err != nil || !slices.Equal(page.Through, []MailboxPlace{{"a", last}}) || !slices.Equal(page.Copies, []PageCopy{{"a", last}}) || len(page.Gaps) != 0 || page.More || page.RetryAfterMS != 0 || page.AnswerBytes != 30 {
		t.Fatalf("the page did not advance beyond the confirmed gap entry: %+v, %v", page, err)
	}
}

func TestANotedFanoutGapCoversOnlyItsOwnNumber(t *testing.T) {
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m"}
	for _, tc := range []struct {
		name        string
		disposition string
		place       uint64
		gap         *Gap
		noted       []NumberRange
		want        bool
	}{
		{"its_own_number", "noted_fanout_gap", 0, nil, []NumberRange{{7, 7}}, true},
		{"a_wider_range", "noted_fanout_gap", 0, nil, []NumberRange{{1, 9}}, true},
		{"no_evidence", "noted_fanout_gap", 0, nil, nil, false},
		{"the_number_below", "noted_fanout_gap", 0, nil, []NumberRange{{1, 6}}, false},
		{"the_number_above", "noted_fanout_gap", 0, nil, []NumberRange{{8, 8}}, false},
		{"an_open_gap", "noted_fanout_gap", 0, &gap, []NumberRange{{7, 7}}, false},
		{"missing_copies_below_it", "noted_lost", 0, nil, []NumberRange{{7, 7}}, false},
		{"a_saved_place_below_it", "noted_fanout_gap", 6, nil, nil, false},
		{"a_saved_place_that_passed_it", "noted_fanout_gap", 7, nil, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := PageStep{Position: Position{Seq: 7}, Disposition: tc.disposition, Gap: tc.gap}
			stretch, err := NewStretch("a", "m", tc.place, Position{}, step.Position, []PageStep{step}, StretchComplete, tc.noted, nil)
			if (err == nil) != tc.want {
				t.Fatalf("coverage %v: stretch %+v, error %v", tc.noted, stretch, err)
			}
		})
	}
}

func TestAConnectionBehindTheSavedPlacePassesALossThatThePlaceHasPassed(t *testing.T) {
	for _, tc := range []struct {
		place uint64
		want  bool
		noted []NumberRange
	}{{10, false, []NumberRange{{11, 12}}}, {11, false, []NumberRange{{12, 12}}}, {12, true, nil}, {15, true, nil}} {
		record := MailboxNumbers{MailboxID: "m", Place: Position{tc.place, "l", 100}}
		loss := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 12}, Previous: 10, LostThrough: 12}
		noted := NoteMailboxLoss(record, Position{Seq: 10}, MailboxLossFacts{ID: gapOne, Losses: []MailboxLoss{loss}})
		if !slices.Equal(noted.Record.NotedLost, tc.noted) {
			t.Fatalf("at place %d: noted %v, want %v without a number that the place passed", tc.place, noted.Record.NotedLost, tc.noted)
		}
		step := PageStep{Position: Position{Seq: 12}, Before: 10, Disposition: "noted_lost"}
		_, err := NewStretch("a", "m", tc.place, Position{10, "l", 90}, step.Position, []PageStep{step}, StretchComplete, nil, nil)
		if noted.Write == tc.want || (err == nil) != tc.want {
			t.Fatalf("at place %d: gap written %t, step refused with %v", tc.place, noted.Write, err)
		}
	}
}

func TestANotedLostStepRequiresCoverageOfItsWholeLoss(t *testing.T) {
	for _, tc := range []struct {
		name  string
		noted []NumberRange
		want  bool
	}{
		{"no_evidence", nil, false},
		{"only_the_last_number", []NumberRange{{5, 5}}, false},
		{"only_the_first_number", []NumberRange{{4, 4}}, false},
		{"a_hole", []NumberRange{{1, 3}, {5, 9}}, false},
		{"another_loss", []NumberRange{{7, 9}}, false},
		{"the_exact_range", []NumberRange{{4, 5}}, true},
		{"a_wider_range", []NumberRange{{1, 9}}, true},
		{"adjacent_ranges_out_of_order", []NumberRange{{5, 5}, {4, 4}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := PageStep{Position: Position{5, "l", 50}, Before: 3, Disposition: "noted_lost"}
			stretch, err := NewStretch("a", "m", 0, Position{3, "l", 30}, step.Position, []PageStep{step}, StretchComplete, tc.noted, nil)
			if (err == nil) != tc.want {
				t.Fatalf("coverage %v: stretch %+v, error %v", tc.noted, stretch, err)
			}
		})
	}
	for _, step := range []PageStep{
		{Position: Position{5, "l", 50}, Before: 3, Disposition: "lost"},
		{Position: Position{5, "l", 50}, Before: 3, Disposition: "noted_lost", Gap: &Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m"}},
	} {
		if _, err := NewStretch("a", "m", 0, Position{3, "l", 30}, step.Position, []PageStep{step}, StretchComplete, []NumberRange{{4, 5}}, nil); err == nil {
			t.Fatalf("the noted ranges allowed an invalid loss form: %+v", step)
		}
	}
	if _, err := NewStretch("a", "m", 0, Position{}, Position{}, nil, StretchStop("unknown"), nil, nil); err == nil {
		t.Fatal("an unknown stretch stop was accepted")
	}
}
