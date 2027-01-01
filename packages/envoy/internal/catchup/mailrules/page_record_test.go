package mailrules

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func pageRecordGaps(session string, first, count, bytes int) []PageRecordGap {
	gaps := make([]PageRecordGap, count)
	for i := range gaps {
		gaps[i] = PageRecordGap{Gap: Gap{ID: fmt.Sprintf("%032x", first+i), Kind: "lost", Session: session, MailboxID: "m", Since: int64(first + i)}, AnswerBytes: bytes}
	}
	return gaps
}

func pageRecordStretch(t *testing.T, session string, after Position, steps ...PageStep) Stretch {
	t.Helper()
	through := after
	if len(steps) != 0 {
		through = steps[len(steps)-1].Position
	}
	stretch, err := NewStretch(session, "m", 0, after, through, steps, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return stretch
}

func TestAPageKeepsTheFirstThirtyTwoRecordGapsBeforeCopies(t *testing.T) {
	for _, copyA := range []bool{false, true} {
		t.Run(fmt.Sprintf("a_copy_%v", copyA), func(t *testing.T) {
			afterA, afterB := Position{3, "l", 30}, Position{7, "l", 70}
			var stepsA []PageStep
			if copyA {
				stepsA = []PageStep{{Position: Position{4, "l", 40}, Before: 3, Disposition: "copy", AnswerBytes: 7}}
			}
			stepB := PageStep{Position: Position{8, "l", 80}, Before: 7, Disposition: "copy", AnswerBytes: 7}
			stretches := []Stretch{pageRecordStretch(t, "a", afterA, stepsA...), pageRecordStretch(t, "b", afterB, stepB), pageRecordStretch(t, "own", Position{})}
			facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{
				"a": pageRecordGaps("a", 1, 20, 10),
				"b": pageRecordGaps("b", 101, 20, 10),
			}}
			wantGaps := make([]Gap, 0, 32)
			for _, gap := range facts.MailboxGaps["a"] {
				wantGaps = append(wantGaps, gap.Gap)
			}
			for _, gap := range facts.MailboxGaps["b"][:12] {
				wantGaps = append(wantGaps, gap.Gap)
			}
			wantThrough := []MailboxPlace{{"a", afterA}, {"b", afterB}}
			wantCopies, wantBytes, wantRetry := 0, 420, int64(5000)
			if copyA {
				wantThrough[0].Position = Position{4, "l", 40}
				wantCopies, wantBytes, wantRetry = 1, 427, 0
			}
			page, err := BuildPage(facts, stretches)
			if err != nil || !slices.Equal(page.Gaps, wantGaps) || !slices.Equal(page.Through, wantThrough) || len(page.Copies) != wantCopies || page.More != copyA || page.RetryAfterMS != wantRetry || page.AnswerBytes != wantBytes || page.GapsFull {
				t.Fatalf("record gaps or the cut changed: %+v, %v", page, err)
			}
			if copyA && page.Copies[0] != (PageCopy{"a", Position{4, "l", 40}}) {
				t.Fatalf("a copy passed b's unfinished record gaps: %+v", page.Copies)
			}
			repeated, err := BuildPage(facts, stretches)
			if err != nil || !reflect.DeepEqual(repeated, page) {
				t.Fatalf("an unconfirmed read changed the gap IDs or place: %+v, %v", repeated, err)
			}
			open := make([]Gap, 0, 40)
			for _, session := range []string{"a", "b"} {
				for _, gap := range facts.MailboxGaps[session] {
					open = append(open, gap.Gap)
				}
			}
			receipt := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", Gaps: open, Mailboxes: []ReceiptMailbox{
				{Session: "a", OthersPlace: afterA, Newest: 4, Read: true, Replaced: true},
				{Session: "b", OthersPlace: afterB, Newest: 8, Read: true, Replaced: true},
			}}, Receipt{MailboxID: "m", ContextID: "c", Places: page.Through, Gaps: gapReceipts(page.Gaps...)})
			if receipt.Status != "stored" || !slices.Equal(receipt.Gaps, open[32:]) || receipt.Mailboxes[1].OthersPlace != afterB {
				t.Fatalf("the gap receipt moved b or ended its remaining eight gaps: %+v", receipt)
			}
			facts.MailboxGaps["a"] = nil
			facts.MailboxGaps["b"] = facts.MailboxGaps["b"][12:]
			stretches[0] = pageRecordStretch(t, "a", receipt.Mailboxes[0].OthersPlace)
			next, err := BuildPage(facts, stretches)
			wantNextThrough := []MailboxPlace{{"a", wantThrough[0].Position}, {"b", Position{8, "l", 80}}, {"own", Position{}}}
			if err != nil || !slices.Equal(next.Gaps, open[32:]) || !slices.Equal(next.Copies, []PageCopy{{"b", Position{8, "l", 80}}}) || !slices.Equal(next.Through, wantNextThrough) || next.More || next.RetryAfterMS != 0 || next.AnswerBytes != 187 || next.GapsFull {
				t.Fatalf("the next page did not give b's remaining eight gaps and then its copy: %+v, %v", next, err)
			}
		})
	}
}

func TestAPageCutInTheFirstMailboxNamesEveryReplacedMailbox(t *testing.T) {
	facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 1048556, RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{
		"a":   pageRecordGaps("a", 1, 2, 11),
		"b":   pageRecordGaps("b", 101, 1, 1),
		"c":   pageRecordGaps("c", 201, 1, 1),
		"own": pageRecordGaps("own", 301, 1, 1),
	}}
	stretches := []Stretch{pageRecordStretch(t, "a", Position{3, "l", 30}), pageRecordStretch(t, "b", Position{7, "l", 70}), pageRecordStretch(t, "c", Position{9, "l", 90}), pageRecordStretch(t, "own", Position{})}
	page, err := BuildPage(facts, stretches)
	wantThrough := []MailboxPlace{{"a", Position{3, "l", 30}}, {"b", Position{7, "l", 70}}, {"c", Position{9, "l", 90}}}
	if err != nil || !slices.Equal(page.Through, wantThrough) || !slices.Equal(page.Gaps, []Gap{facts.MailboxGaps["a"][0].Gap}) || len(page.Copies) != 0 || page.More || page.RetryAfterMS != 5000 || page.AnswerBytes != 1048567 {
		t.Fatalf("a cut lost a replaced mailbox or exposed later mail: %+v, %v", page, err)
	}
}

func TestRecordGapsAndStepGapsShareOneEncodedChargePerID(t *testing.T) {
	gaps := pageRecordGaps("a", 1, 32, 10)
	gap := gaps[0].Gap
	step := PageStep{Position: Position{4, "l", 40}, Before: 3, Disposition: "lost", Gap: &gap, AnswerBytes: 15, GapBytes: 10}
	facts := PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 1048251, MailboxGaps: map[string][]PageRecordGap{"a": append(slices.Clone(gaps), gaps[0])}}
	page, err := BuildPage(facts, []Stretch{pageRecordStretch(t, "a", Position{3, "l", 30}, step)})
	if err != nil || len(page.Gaps) != 32 || page.Gaps[0] != gap || page.AnswerBytes != 1048576 || page.Through[0].Position != step.Position || page.More || page.RetryAfterMS != 0 {
		t.Fatalf("a repeated ID consumed a gap slot or encoded bytes: %+v, %v", page, err)
	}
	step.Position, step.Before = Position{5, "l", 50}, 4
	first := step
	first.Position, first.Before = Position{4, "l", 40}, 3
	facts.EnvelopeBytes, facts.MailboxGaps = 1048556, nil
	page, err = BuildPage(facts, []Stretch{pageRecordStretch(t, "a", Position{3, "l", 30}, first, step)})
	if err != nil || len(page.Gaps) != 1 || page.AnswerBytes != 1048576 || page.Through[0].Position != step.Position {
		t.Fatalf("two steps charged the same gap twice: %+v, %v", page, err)
	}
}

func TestRecordGapsWaitWithTheirMailbox(t *testing.T) {
	gap := pageRecordGaps("another", 1, 1, 10)[0]
	gap.Gap.Kind, gap.Gap.To = "went_to", "elsewhere"
	facts := PageFacts{Own: "own", MailboxID: "m", OwnBlocked: true, RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{
		"a":   {gap},
		"own": pageRecordGaps("own", 101, 1, 20),
	}}
	stretches := []Stretch{pageRecordStretch(t, "a", Position{}), pageRecordStretch(t, "own", Position{})}
	page, err := BuildPage(facts, stretches)
	if err != nil || !slices.Equal(page.Gaps, []Gap{gap.Gap}) || !slices.Equal(page.Through, []MailboxPlace{{"a", Position{}}}) || page.AnswerBytes != 10 || page.More || page.RetryAfterMS != 5000 {
		t.Fatalf("record ownership followed the gap's session or own mail escaped its wait: %+v, %v", page, err)
	}
	facts.OwnBlocked = false
	page, err = BuildPage(facts, stretches)
	if err != nil || !slices.Equal(page.Gaps, []Gap{gap.Gap, facts.MailboxGaps["own"][0].Gap}) || len(page.Through) != 2 || page.AnswerBytes != 30 || page.More || page.RetryAfterMS != 0 {
		t.Fatalf("reached own mail omitted its record gap: %+v, %v", page, err)
	}
}

func TestAnUnreadReplacedStretchKeepsLaterStartingPlaces(t *testing.T) {
	first := pageRecordStretch(t, "a", Position{3, "l", 30}, PageStep{Position: Position{4, "l", 40}, Before: 3, Disposition: "copy", AnswerBytes: 7})
	first.stop = StretchUnjudged
	page, err := BuildPage(PageFacts{Own: "own", MailboxID: "m", RetryAfterMS: 5000}, []Stretch{
		first, pageRecordStretch(t, "b", Position{7, "l", 70}), pageRecordStretch(t, "c", Position{9, "l", 90}), pageRecordStretch(t, "own", Position{}),
	})
	wantThrough := []MailboxPlace{{"a", Position{4, "l", 40}}, {"b", Position{7, "l", 70}}, {"c", Position{9, "l", 90}}}
	if err != nil || !slices.Equal(page.Through, wantThrough) || !slices.Equal(page.Copies, []PageCopy{{"a", Position{4, "l", 40}}}) || page.More || page.RetryAfterMS != 5000 {
		t.Fatalf("an unread replaced stretch lost a later mailbox or reached own mail: %+v, %v", page, err)
	}
}

func TestARecordGapCutErrorsOnlyWhenThePageIsEmpty(t *testing.T) {
	for _, tc := range []struct {
		name      string
		gapBytes  []int
		copyBytes int
		wantGaps  int
		wantBytes int
		wantError bool
	}{
		{"negative_gap_cost", []int{-1}, 0, 0, 0, true},
		{"first_gap", []int{21}, 0, 0, 0, true},
		{"later_gap", []int{10, 11}, 0, 1, 1048566, false},
		{"copy_after_gap", []int{10}, 11, 1, 1048566, false},
		{"first_copy", nil, 21, 0, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gaps := pageRecordGaps("a", 1, len(tc.gapBytes), 0)
			for i, bytes := range tc.gapBytes {
				gaps[i].AnswerBytes = bytes
			}
			var steps []PageStep
			if tc.copyBytes != 0 {
				steps = []PageStep{{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: tc.copyBytes}}
			}
			facts := PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 1048556, RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{"a": gaps}}
			stretches := []Stretch{pageRecordStretch(t, "a", Position{}, steps...)}
			page, err := BuildPage(facts, stretches)
			if (err != nil) != tc.wantError {
				t.Fatalf("wrong empty-page refusal: %+v, %v", page, err)
			}
			if tc.wantError {
				return
			}
			if len(page.Gaps) != tc.wantGaps || len(page.Copies) != 0 || page.More || page.RetryAfterMS != 5000 || page.AnswerBytes != tc.wantBytes || !slices.Equal(page.Through, []MailboxPlace{{"a", Position{}}}) {
				t.Fatalf("a record-only prefix was refused or advertised progress: %+v", page)
			}
			facts.RetryAfterMS = 0
			if _, err := BuildPage(facts, stretches); err == nil {
				t.Fatal("a record-only cut without a retry time was accepted")
			}
		})
	}
}

func TestAPageChecksEveryStretchBeforeReturningACut(t *testing.T) {
	first := pageRecordStretch(t, "a", Position{})
	other := pageRecordStretch(t, "b", Position{})
	other.mailboxID = "other"
	own := pageRecordStretch(t, "own", Position{})
	facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 1048575, RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{"a": pageRecordGaps("a", 1, 2, 1)}}
	if page, err := BuildPage(facts, []Stretch{first}); err != nil || len(page.Gaps) != 1 || page.RetryAfterMS != 5000 {
		t.Fatalf("the control cut did not return a valid record-only page: %+v, %v", page, err)
	}
	for _, tc := range []struct {
		name string
		tail []Stretch
	}{
		{"invalid", []Stretch{{}}},
		{"duplicate", []Stretch{first}},
		{"other_mailbox", []Stretch{other}},
		{"replaced_after_own", []Stretch{own, pageRecordStretch(t, "b", Position{})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := BuildPage(facts, append([]Stretch{first}, tc.tail...)); err == nil {
				t.Fatal("a cut hid an invalid or unordered later stretch")
			}
		})
	}
}

func TestAPageKeepsAtMostSixtyFourReplacedStartingPlaces(t *testing.T) {
	stretches := make([]Stretch, 0, 66)
	for i := range 65 {
		stretches = append(stretches, pageRecordStretch(t, fmt.Sprintf("a%02d", i), Position{Seq: uint64(i + 1)}))
	}
	stretches = append(stretches, pageRecordStretch(t, "own", Position{}))
	facts := PageFacts{Own: "own", MailboxID: "m", RetryAfterMS: 5000, MailboxGaps: map[string][]PageRecordGap{"a00": pageRecordGaps("a00", 1, 2, 11)}}
	for _, envelope := range []int{1048556, 0} {
		facts.EnvelopeBytes = envelope
		page, err := BuildPage(facts, stretches)
		if err != nil || len(page.Through) != 64 || page.Through[0] != (MailboxPlace{"a00", Position{Seq: 1}}) || page.Through[63] != (MailboxPlace{"a63", Position{Seq: 64}}) || page.More || page.RetryAfterMS != 5000 {
			t.Fatalf("envelope %d: page exceeded or forgot its selected mailboxes: %+v, %v", envelope, page, err)
		}
	}
	stretches[0] = pageRecordStretch(t, "a00", Position{Seq: 1}, PageStep{Position: Position{2, "l", 2}, Before: 1, Disposition: "copy"})
	page, err := BuildPage(facts, stretches)
	if err != nil || len(page.Through) != 64 || page.Through[0].Position.Seq != 2 || !page.More || page.RetryAfterMS != 0 {
		t.Fatalf("a mailbox-bound cut did not report its actual progress: %+v, %v", page, err)
	}
}

func TestSixtyFourInheritedFetchesLeaveOwnMailItsPlace(t *testing.T) {
	for _, tc := range []struct {
		replaced int
		wantOwn  bool
	}{{63, true}, {64, true}, {65, false}} {
		t.Run(fmt.Sprintf("%d_replaced", tc.replaced), func(t *testing.T) {
			var stretches []Stretch
			var wantThrough []MailboxPlace
			for i := range tc.replaced {
				session, start := fmt.Sprintf("a%02d", i), Position{Seq: uint64(i + 1)}
				stretch, err := NewStretch(session, "m", 0, start, start, nil, StretchFetching, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				stretches = append(stretches, stretch)
				if i < 64 {
					wantThrough = append(wantThrough, MailboxPlace{session, start})
				}
			}
			last := Position{200, "l", 300}
			stretches = append(stretches, pageRecordStretch(t, "own", Position{199, "l", 290}, PageStep{Position: last, Before: 199, Disposition: "copy", AnswerBytes: 10}))
			facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000, OwnBlocked: !OwnMailReady(60000, []InheritedWait{{TakenAt: 0}}), MailboxGaps: map[string][]PageRecordGap{"own": pageRecordGaps("own", 1, 1, 7)}}
			var wantCopies []PageCopy
			var wantGaps []Gap
			wantBytes := 100
			if tc.wantOwn {
				wantThrough = append(wantThrough, MailboxPlace{"own", last})
				wantCopies, wantGaps, wantBytes = []PageCopy{{"own", last}}, []Gap{facts.MailboxGaps["own"][0].Gap}, 117
			}
			page, err := BuildPage(facts, stretches)
			if err != nil || !slices.Equal(page.Through, wantThrough) || !slices.Equal(page.Copies, wantCopies) || !slices.Equal(page.Gaps, wantGaps) || page.AnswerBytes != wantBytes || page.More || page.RetryAfterMS != 5000 {
				t.Fatalf("the replaced mailboxes took the own mailbox's place or passed their bound: %+v, %v", page, err)
			}
		})
	}
}

func TestAPageStopsBeforeItsThirtyThirdStepGap(t *testing.T) {
	gaps := pageRecordGaps("a", 1, 33, 1)
	steps := make([]PageStep, len(gaps))
	for i := range steps {
		steps[i] = PageStep{Position: Position{Seq: uint64(i + 1)}, Before: uint64(i), Disposition: "fanout_gap", Gap: &gaps[i].Gap, AnswerBytes: 1, GapBytes: 1}
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{pageRecordStretch(t, "a", Position{}, steps...)})
	if err != nil || len(page.Gaps) != 32 || page.Gaps[31] != gaps[31].Gap || page.Through[0].Position.Seq != 32 || page.AnswerBytes != 32 || !page.More || page.RetryAfterMS != 0 {
		t.Fatalf("the step gap bound changed: %+v, %v", page, err)
	}
}

func TestRecordGapDeduplicationUsesOnlyItsID(t *testing.T) {
	first := pageRecordGaps("about", 1, 1, 10)[0]
	first.Gap.Kind, first.Gap.To = "went_to", "elsewhere"
	duplicate := first
	duplicate.Gap.Session, duplicate.Gap.MailboxID, duplicate.Gap.Since = "another", "before", 999
	duplicate.AnswerBytes = 1048576
	second := first
	second.Gap.ID = gapTwo
	facts := PageFacts{Own: "own", MailboxID: "m", MailboxGaps: map[string][]PageRecordGap{
		"a":   {first},
		"b":   {duplicate, second},
		"own": nil,
	}}
	page, err := BuildPage(facts, []Stretch{pageRecordStretch(t, "a", Position{}), pageRecordStretch(t, "b", Position{}), pageRecordStretch(t, "own", Position{})})
	if err != nil || !slices.Equal(page.Gaps, []Gap{first.Gap, second.Gap}) || len(page.Through) != 3 || page.AnswerBytes != 20 || page.More || page.RetryAfterMS != 0 {
		t.Fatalf("a gap's meaning qualified its ID or merged a distinct loss: %+v, %v", page, err)
	}
	if facts.MailboxGaps["b"][0] != duplicate || facts.MailboxGaps["a"][0] != first {
		t.Fatal("building the page changed its recorded gaps")
	}
}

func TestAListRefusalDoesNotExposeAnyPage(t *testing.T) {
	stretches := []Stretch{
		pageRecordStretch(t, "a", Position{}, PageStep{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: 7}),
		pageRecordStretch(t, "own", Position{}, PageStep{Position: Position{2, "l", 2}, Disposition: "copy", AnswerBytes: 9}),
	}
	for _, signIn := range []bool{false, true} {
		for _, count := range []int{0, 1, 31} {
			t.Run(fmt.Sprintf("sign_in_%v_gaps_%d", signIn, count), func(t *testing.T) {
				gaps := pageRecordGaps("own", 1, count, 10)
				facts := PageFacts{Own: "own", MailboxID: "m", RetryAfterMS: 5000, SignInFirst: signIn, NoList: !signIn, MailboxGaps: map[string][]PageRecordGap{"own": gaps}}
				for _, gap := range gaps {
					facts.RecordedGaps = append(facts.RecordedGaps, gap.Gap)
				}
				page, err := BuildPage(facts, stretches)
				if err == nil || !reflect.DeepEqual(page, PageDecision{}) {
					t.Fatalf("a list refusal exposed a page: %+v, %v", page, err)
				}
			})
		}
	}
}

func TestAFullOwnGapRecordMakesRoomWhileOwnMailWaits(t *testing.T) {
	var gaps []Gap
	for _, gap := range pageRecordGaps("own", 1, 32, 1) {
		gaps = append(gaps, gap.Gap)
	}
	facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000, OwnBlocked: true, GapNoRoom: true, RecordedGaps: gaps}
	page, err := BuildPage(facts, []Stretch{pageRecordStretch(t, "own", Position{}, PageStep{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: 7})})
	if err != nil || !page.GapsFull || !slices.Equal(page.Gaps, gaps) || len(page.Copies) != 0 || len(page.Through) != 0 || page.More || page.RetryAfterMS != 5000 || page.AnswerBytes != 100 {
		t.Fatalf("waiting own mail prevented its full-gap page: %+v, %v", page, err)
	}
}

func TestInheritedFetchWaitEndsAfterOneMinute(t *testing.T) {
	for _, tc := range []struct {
		name      string
		now       int64
		stop      StretchStop
		ownStop   StretchStop
		wantOwn   bool
		wantBytes int
	}{
		{"fetch_before_minute", 59999, StretchFetching, StretchComplete, false, 117},
		{"fetch_after_minute", 60000, StretchFetching, StretchComplete, true, 157},
		{"unjudged_after_minute", 60000, StretchUnjudged, StretchComplete, false, 117},
		{"own_fetch_after_minute", 60000, StretchComplete, StretchFetching, true, 157},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first, err := NewStretch("a", "m", 0, Position{3, "l", 30}, Position{4, "l", 40}, []PageStep{{Position: Position{4, "l", 40}, Before: 3, Disposition: "copy", AnswerBytes: 7}}, tc.stop, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			second := pageRecordStretch(t, "b", Position{7, "l", 70}, PageStep{Position: Position{8, "l", 80}, Before: 7, Disposition: "copy", AnswerBytes: 8})
			own, err := NewStretch("own", "m", 0, Position{9, "l", 90}, Position{10, "l", 100}, []PageStep{{Position: Position{10, "l", 100}, Before: 9, Disposition: "copy", AnswerBytes: 9}}, tc.ownStop, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000, OwnBlocked: !OwnMailReady(tc.now, []InheritedWait{{TakenAt: 0}}), MailboxGaps: map[string][]PageRecordGap{
				"a":   pageRecordGaps("a", 1, 1, 10),
				"b":   pageRecordGaps("b", 101, 1, 11),
				"own": pageRecordGaps("own", 201, 1, 12),
			}}
			wantThrough := []MailboxPlace{{"a", Position{4, "l", 40}}, {"b", Position{7, "l", 70}}}
			wantCopies := []PageCopy{{"a", Position{4, "l", 40}}}
			wantGaps := []Gap{facts.MailboxGaps["a"][0].Gap}
			if tc.wantOwn {
				wantThrough[1].Position = Position{8, "l", 80}
				wantThrough = append(wantThrough, MailboxPlace{"own", Position{10, "l", 100}})
				wantCopies = append(wantCopies, PageCopy{"b", Position{8, "l", 80}}, PageCopy{"own", Position{10, "l", 100}})
				wantGaps = append(wantGaps, facts.MailboxGaps["b"][0].Gap, facts.MailboxGaps["own"][0].Gap)
			}
			page, err := BuildPage(facts, []Stretch{first, second, own})
			if err != nil || !slices.Equal(page.Through, wantThrough) || !slices.Equal(page.Copies, wantCopies) || !slices.Equal(page.Gaps, wantGaps) || page.AnswerBytes != tc.wantBytes || page.More || page.RetryAfterMS != 5000 || page.GapsFull {
				t.Fatalf("the stretch stop changed ordering, waiting or record gaps: %+v, %v", page, err)
			}
		})
	}
}

func TestAnEmptyInheritedFetchDoesNotHoldOwnMailAfterOneMinute(t *testing.T) {
	old, err := NewStretch("old", "m", 0, Position{}, Position{}, nil, StretchFetching, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	own := pageRecordStretch(t, "own", Position{}, PageStep{Position: Position{1, "l", 5}, Disposition: "copy", AnswerBytes: 10})
	page, err := BuildPage(PageFacts{Own: "own", MailboxID: "m", RetryAfterMS: 5000, OwnBlocked: !OwnMailReady(60000, []InheritedWait{{TakenAt: 0}})}, []Stretch{old, own})
	if err != nil || !slices.Equal(page.Copies, []PageCopy{{"own", Position{1, "l", 5}}}) || !slices.Equal(page.Through, []MailboxPlace{{"old", Position{}}, {"own", Position{1, "l", 5}}}) || page.More || page.RetryAfterMS != 5000 {
		t.Fatalf("an empty inherited fetch held own mail after one minute: %+v, %v", page, err)
	}
}

func TestInheritedFetchDoesNotBypassPageLimits(t *testing.T) {
	first, err := NewStretch("a", "m", 0, Position{}, Position{1, "l", 1}, []PageStep{{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: 1}}, StretchFetching, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		envelope   int
		copies     int
		gaps       int
		mailboxes  int
		wantCopies int
		wantGaps   int
		wantBytes  int
		wantPlaces int
		wantB      Position
	}{
		{"bytes", 1048575, 1, 0, 1, 1, 0, 1048576, 2, Position{}},
		{"gaps", 0, 1, 33, 1, 1, 32, 33, 2, Position{}},
		{"copies", 0, 100, 0, 1, 100, 0, 100, 2, Position{99, "l", 99}},
		{"mailboxes", 0, 0, 0, 64, 1, 0, 1, 64, Position{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := make([]PageStep, tc.copies)
			for i := range steps {
				steps[i] = PageStep{Position: Position{uint64(i + 1), "l", uint64(i + 1)}, Before: uint64(i), Disposition: "copy", AnswerBytes: 1}
			}
			stretches := []Stretch{first, pageRecordStretch(t, "b", Position{}, steps...)}
			for i := 1; i < tc.mailboxes; i++ {
				stretches = append(stretches, pageRecordStretch(t, fmt.Sprintf("b%02d", i), Position{Seq: uint64(i)}))
			}
			stretches = append(stretches, pageRecordStretch(t, "own", Position{}, PageStep{Position: Position{1, "l", 1}, Disposition: "copy", AnswerBytes: 1}))
			facts := PageFacts{Own: "own", MailboxID: "m", EnvelopeBytes: tc.envelope, RetryAfterMS: 5000, OwnBlocked: !OwnMailReady(60000, []InheritedWait{{TakenAt: 0}}), MailboxGaps: map[string][]PageRecordGap{"b": pageRecordGaps("b", 1, tc.gaps, 1)}}
			page, err := BuildPage(facts, stretches)
			if err != nil || len(page.Copies) != tc.wantCopies || len(page.Gaps) != tc.wantGaps || len(page.Through) != tc.wantPlaces || page.Through[0] != (MailboxPlace{"a", Position{1, "l", 1}}) || page.Through[1] != (MailboxPlace{"b", tc.wantB}) || page.AnswerBytes != tc.wantBytes || !page.More || page.RetryAfterMS != 0 || page.GapsFull {
				t.Fatalf("the inherited fetch bypassed a page limit: %+v, %v", page, err)
			}
			for _, place := range page.Through {
				if place.Session == "own" {
					t.Fatalf("own mail passed the %s cut: %+v", tc.name, page)
				}
			}
			for _, copy := range page.Copies {
				if copy.Session == "own" {
					t.Fatalf("own copy passed the %s cut: %+v", tc.name, page)
				}
			}
		})
	}
}

func TestAnInheritedFetchStillRequiresARetryTime(t *testing.T) {
	old, err := NewStretch("old", "m", 0, Position{}, Position{}, nil, StretchFetching, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	own := pageRecordStretch(t, "own", Position{})
	if page, err := BuildPage(PageFacts{Own: "own", MailboxID: "m"}, []Stretch{old, own}); err == nil {
		t.Fatalf("an inherited fetch ended without a retry time: %+v", page)
	}
}
