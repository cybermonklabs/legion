package mailrules

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func gapReceipts(gaps ...Gap) []GapReceipt {
	out := make([]GapReceipt, len(gaps))
	for i, gap := range gaps {
		out[i] = GapReceipt{Session: gap.Session, ID: gap.ID}
	}
	return out
}

func TestEachLossIsToldOnce(t *testing.T) {
	old := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 100}
	for _, tc := range []struct {
		name string
		add  Gap
	}{
		{"identical meaning", Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 100}},
		{"higher", Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 200}},
		{"unknown end", Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", Since: 200}},
		{"other mailbox", Gap{ID: gapTwo, Kind: "lost", Session: "b", MailboxID: "m", LastLost: 9, Since: 200}},
		{"other identity", Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "n", LastLost: 9, Since: 200}},
		{"went back is not loss", Gap{ID: gapTwo, Kind: "went_back", Session: "a", MailboxID: "m", Since: 200}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := []Gap{old}
			got := AddGap(open, tc.add, gapThree)
			if !got.Write || got.GapsFull || !reflect.DeepEqual(got.Gaps, []Gap{old, tc.add}) || open[0] != old {
				t.Fatalf("distinct loss or input changed: %+v", got)
			}
			if left := ConfirmGaps(got.Gaps, gapReceipts(old)); !reflect.DeepEqual(left, []Gap{tc.add}) {
				t.Fatalf("old receipt ended another loss: %+v", left)
			}
			if left := ConfirmGaps(got.Gaps, gapReceipts(got.Gaps...)); len(left) != 0 {
				t.Fatalf("receipt left %v", left)
			}
		})
	}
	if got := AddGap(nil, old, gapThree); !got.Write || !reflect.DeepEqual(got.Gaps, []Gap{old}) {
		t.Fatalf("first loss: %+v", got)
	}
}

func fullGapRecord() []Gap {
	open := make([]Gap, 32)
	for i := range open {
		open[i] = Gap{ID: fmt.Sprintf("%032x", i+100), Kind: "went_back", Session: "a", MailboxID: "m", Since: int64(1000 + i)}
	}
	return open
}

func TestTheThirtyThirdGapJoinsOnlyTheNewestLossesOfOneMailbox(t *testing.T) {
	open := fullGapRecord()
	open[0] = Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 4, Since: 400}
	open[20] = Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 80}
	open[30] = Gap{ID: gapThree, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 50}
	before := append([]Gap(nil), open...)
	for _, last := range []uint64{10, 0} {
		next := Gap{ID: gapFour, Kind: "lost", Session: "a", MailboxID: "m", LastLost: last, Since: 20}
		decision := AddGap(open, next, "ffffffffffffffffffffffffffffffff")
		got := decision.Gaps
		if !decision.Write || len(got) != 32 || got[0] != open[0] || got[20] != open[20] || got[31].Since != 20 || got[31].LastLost != max(uint64(9), last) || got[31].ID != "ffffffffffffffffffffffffffffffff" {
			t.Fatalf("overflow: %+v", decision)
		}
		if !reflect.DeepEqual(open, before) {
			t.Fatal("overflow changed input")
		}
		if remaining := ConfirmGaps(got, gapReceipts(open[30], next)); len(remaining) != 32 {
			t.Fatal("an old id ended the joined loss")
		}
	}
	open[30].LastLost = 0
	unknown := AddGap(open, Gap{ID: gapFour, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 10, Since: 20}, "ffffffffffffffffffffffffffffffff")
	if !unknown.Write || unknown.Gaps[31].LastLost != 10 {
		t.Fatalf("joining an unnumbered gap lost the known end: %+v", unknown)
	}
	open[30].LastLost, open[30].MailboxID = 9, "other"
	decision := AddGap(open, Gap{ID: gapFour, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 10, Since: 20}, "ffffffffffffffffffffffffffffffff")
	if !decision.Write || len(decision.Gaps) != 32 || decision.Gaps[29] != open[30] || decision.Gaps[31].Since != 20 || decision.Gaps[31].LastLost != 10 {
		t.Fatalf("joined across mailbox identities: %+v", decision)
	}
	for i := range open {
		open[i].Kind = "went_to"
	}
	if got := AddGap(open, Gap{ID: gapFour, Kind: "lost", Session: "a", MailboxID: "m", Since: 1}, gapOne); got.Write || !got.GapsFull || got.Gaps != nil {
		t.Fatalf("loss was swallowed or a move gap was joined: %+v", got)
	}
}

func TestAJoinedGapStaysAtTheLaterMembersPlace(t *testing.T) {
	open := fullGapRecord()
	open[3] = Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 4, Since: 20}
	open[10] = Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 19}
	open[20] = Gap{ID: gapThree, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 6, Since: 50}
	open[30] = Gap{ID: gapFour, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 20}
	next := Gap{ID: "fffffffffffffffffffffffffffffffe", Kind: "went_to", Session: "a", MailboxID: "m", Since: 2000, To: "b"}
	before := append([]Gap(nil), open...)
	got := AddGap(open, next, "ffffffffffffffffffffffffffffffff")
	joined := Gap{ID: "ffffffffffffffffffffffffffffffff", Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 20}
	if !got.Write || got.GapsFull || len(got.Gaps) != 32 || got.Gaps[29] != joined || got.Gaps[30] != open[31] || got.Gaps[31] != next {
		t.Fatalf("joined loss moved behind later noted gaps or reused an id: %+v", got)
	}
	if !reflect.DeepEqual(open, before) || len(ConfirmGaps(got.Gaps, gapReceipts(open[20], open[30]))) != 32 {
		t.Fatal("joining changed the input or an old receipt ended the joined gap")
	}
	rest := fullGapRecord()
	older := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 4, Since: 20}
	next = Gap{ID: gapThree, Kind: "lost", Session: "a", MailboxID: "other", LastLost: 9, Since: 10}
	for _, tc := range []struct {
		name  string
		later Gap
		want  GapDecision
	}{
		{"new loss of another mailbox", Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 50}, GapDecision{Gaps: slices.Concat(rest[:10], rest[11:20], []Gap{joined}, rest[21:], []Gap{next}), Write: true}},
		{"new loss without an older pair", Gap{ID: gapTwo, Kind: "lost", Session: "b", MailboxID: "m", LastLost: 7, Since: 50}, GapDecision{GapsFull: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			open := fullGapRecord()
			open[10], open[20] = older, tc.later
			before := slices.Clone(open)
			if got := AddGap(open, next, joined.ID); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(open, before) {
				t.Fatal("overflow changed the input")
			}
		})
	}
}

func TestAnOpenStartIsNotPartOfAGapsReceiptName(t *testing.T) {
	for _, openStart := range []bool{false, true} {
		open := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 100, OpenStart: openStart}
		if got := ConfirmGaps([]Gap{open}, []GapReceipt{{Session: "different", ID: gapOne}}); len(got) != 0 {
			t.Fatalf("meaning qualified a matching id: %+v", got)
		}
		next := open
		next.ID, next.OpenStart = gapTwo, !openStart
		if got := AddGap([]Gap{open}, next, gapThree); !got.Write || got.Gaps[1] != next {
			t.Fatalf("new meaning changed the stored time: %+v", got)
		}
	}
}

func TestAJoinedGapKeepsEitherOpenStartAndItsKnownLostNumber(t *testing.T) {
	for _, flags := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
		open := fullGapRecord()
		open[31] = Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 100, OpenStart: flags[0]}
		got := AddGap(open, Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", Since: 200, OpenStart: flags[1]}, gapThree)
		if !got.Write || len(got.Gaps) != 32 || got.Gaps[31].LastLost != 9 || got.Gaps[31].OpenStart != (flags[0] || flags[1]) {
			t.Fatalf("joined gap lost evidence for %v: %+v", flags, got)
		}
		if GapAlreadyNoted(GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 8}) {
			t.Fatal("an open gap substituted for exact noted ranges")
		}
	}
}

func TestAJoinedGapKeepsTheNewestReasonThatOneOfThemHas(t *testing.T) {
	for _, tc := range []struct{ older, newer, want string }{
		{"stood_still", "row_lost", "row_lost"},
		{"stood_still", "", "stood_still"},
		{"", "row_lost", "row_lost"},
		{"", "", ""},
	} {
		older := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100, Reason: tc.older}
		newer := Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", Since: 200, Reason: tc.newer}
		got := AddListBaseGap([]Gap{older}, newer, gapThree)
		if len(got) != 1 || got[0].ID != gapThree || got[0].Reason != tc.want {
			t.Errorf("%q joined with %q: got %+v, want the reason %q", tc.older, tc.newer, got, tc.want)
		}
	}
}

func TestPersistedLossEvidencePreventsAnotherGapAfterRestart(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts GapCauseFacts
		noted bool
	}{
		{"new cause", GapCauseFacts{}, false},
		{"writing mark", GapCauseFacts{WritingWhy: "lost", WritingNoted: true}, true},
		{"unnoted writing", GapCauseFacts{WritingWhy: "lost"}, false},
		{"another writing reason", GapCauseFacts{WritingWhy: "renewal", WritingNoted: true}, false},
		{"exact noted range", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, NotedLost: []NumberRange{{1, 7}}}, true},
		{"uncovered number", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, NotedLost: []NumberRange{{1, 5}, {7, 9}}}, false},
		{"range of another store", GapCauseFacts{MailboxID: "n", RecordMailboxID: "m", LostThrough: 7, NotedLost: []NumberRange{{1, 9}}}, false},
		{"place passed loss", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, Place: 9}, true},
		{"place before loss", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 10, Place: 9}, false},
		{"place above a loss below the page start", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 6, Place: 7, PageStart: 7}, false},
		{"place above a loss at the page start", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, Place: 9, PageStart: 7}, false},
		{"place passed a loss above the page start", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 8, Place: 9, PageStart: 7}, true},
		{"own range of a loss below the page start", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 6, Place: 7, PageStart: 7, NotedLost: []NumberRange{{6, 6}}}, true},
		{"own range of a loss between the place and the page start", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 6, Place: 3, PageStart: 7, NotedLost: []NumberRange{{6, 6}}}, true},
		{"page start above the place is not the place", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 6, Place: 3, PageStart: 7, NotedLost: []NumberRange{{4, 5}, {7, 7}}}, false},
		{"unknown loss", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m"}, false},
		{"fanout mailbox number", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 900, Fanout: &Position{Seq: 7, LogSeq: 900}, NotedLost: []NumberRange{{7, 7}}}, true},
		{"new fanout mailbox number", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", Fanout: &Position{Seq: 8, LogSeq: 6}, NotedLost: []NumberRange{{7, 7}}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				if got := GapAlreadyNoted(tc.facts); got != tc.noted {
					t.Fatalf("got %v, want %v", got, tc.noted)
				}
			}
		})
	}
	record := MailboxNumbers{MailboxID: "m"}
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 100}
	for range 10 {
		decision := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapOne, Losses: []MailboxLoss{{Gap: gap, Fanout: &Position{Seq: 7, LogSeq: 900}}}})
		record = decision.Record
	}
	if !reflect.DeepEqual(record.Gaps, []Gap{gap}) {
		t.Fatalf("replayed cause made another gap: %+v", record)
	}
}

func TestWhenAGapIsOwed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts LossFacts
		want  bool
	}{
		{"quiet", LossFacts{Place: 9, LostThrough: 9}, false},
		{"expired unread", LossFacts{Place: 8, LostThrough: 9}, true},
		{"first expired", LossFacts{LostThrough: 1}, true},
		{"store", LossFacts{StoreChanged: true}, true},
		{"damaged", LossFacts{Damaged: true}, true},
		{"server waited", LossFacts{ServerWaitEnded: true}, true},
		{"fanout", LossFacts{FanoutEnded: true}, true},
		{"long absence", LossFacts{NoList: true}, true},
		{"new", LossFacts{NoList: true, NewSession: true}, false},
		{"first move reaches start", LossFacts{NoList: true, FirstMove: true}, false},
		{"first move lost start", LossFacts{NoList: true, FirstMove: true, MoveGap: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := GapOwed(tc.facts); got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

const (
	gapOne   = "00000000000000000000000000000001"
	gapTwo   = "00000000000000000000000000000002"
	gapThree = "00000000000000000000000000000003"
	gapFour  = "00000000000000000000000000000004"
)

func TestRequestTopicBytesAreCheckedBeforeTopicJudgment(t *testing.T) {
	for _, field := range []string{"add", "remove", "saved"} {
		for _, whole := range []bool{false, true} {
			for _, size := range []int{63996, 63997} {
				request := ListChange{Whole: whole}
				topics := []string{strings.Repeat("x", size)}
				switch field {
				case "add":
					request.Add = topics
				case "remove":
					request.Remove = topics
				case "saved":
					request.Saved = topics
				}
				want := ""
				if !whole && size == 63997 {
					want = "list_too_large"
				}
				if got := CheckListRequestSize(request); got != want {
					t.Fatalf("%s whole=%v size=%d: %q, want %q", field, whole, size, got, want)
				}
			}
		}
	}
	request := ListChange{Add: []string{strings.Repeat("\\", 31998)}}
	if got := CheckListRequestSize(request); got != "" {
		t.Fatalf("exact escaped bound: %q", got)
	}
	request.Add[0] += "\\"
	if got := CheckListRequestSize(request); got != "list_too_large" {
		t.Fatalf("escaped topic exceeded the stored count: %q", got)
	}
	request = ListChange{Add: []string{strings.Repeat("a", 39996)}, Remove: []string{strings.Repeat("b", 39996)}, Saved: []string{strings.Repeat("c", 39996)}}
	if got := CheckListRequestSize(request); got != "" {
		t.Fatalf("separate fields were added together: %q", got)
	}
	request.Remove = []string{strings.Repeat("x", 64001)}
	got := ChangeList(ListFacts{AllSlicesPlaced: true}, request, nil)
	if got.Status != "list_too_large" || got.Write {
		t.Fatalf("topic judgment preceded request refusal: %+v", got)
	}
}

func TestASecondReturnToTheSameLogEntryHasANewGapID(t *testing.T) {
	first := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	oldReceipt := []GapReceipt{{Session: "untrusted", ID: gapOne}}
	for _, when := range []string{"before", "within", "never"} {
		t.Run(when, func(t *testing.T) {
			open := ConfirmGaps(AddGap(nil, first, gapThree).Gaps, oldReceipt)
			if len(open) != 0 {
				t.Fatal("the first receipt did not end its id")
			}
			if when == "before" || when == "within" {
				open = ConfirmGaps(open, oldReceipt)
			}
			second := first
			second.ID = gapTwo
			open = AddGap(open, second, gapFour).Gaps
			if when == "before" {
				open = ConfirmGaps(open, oldReceipt)
			}
			if len(open) != 1 || open[0] != second || open[0].ID == first.ID || open[0].Since != 100 {
				t.Fatalf("the second loss was erased, renamed by time or mistaken for the first: %+v", open)
			}
			if got := ConfirmGaps(open, []GapReceipt{{ID: gapThree}}); !reflect.DeepEqual(got, open) {
				t.Fatalf("an unknown receipt changed the record: %+v", got)
			}
		})
	}
}

func TestAGapReceiptComparesOnlyItsID(t *testing.T) {
	open := []Gap{{ID: gapOne, Kind: "went_to", Session: "other", MailboxID: "m", Since: 100, To: "reader"}}
	if got := ConfirmGaps(open, []GapReceipt{{Session: "not-the-gap-session", ID: gapOne}}); len(got) != 0 {
		t.Fatalf("session or gap fields qualified a matching id: %+v", got)
	}
	if got := ConfirmGaps(open, []GapReceipt{{Session: "other", ID: gapTwo}}); !reflect.DeepEqual(got, open) {
		t.Fatalf("a matching session ended another id: %+v", got)
	}
}

func TestOneCallsDiscoveriesJoinWithoutChangingTheirTimes(t *testing.T) {
	old := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 80, LastLost: 5}
	finds := []Gap{{Kind: "lost", Session: "a", MailboxID: "m", Since: 100, LastLost: 7}, {Kind: "lost", Session: "a", MailboxID: "m", Since: 90, LastLost: 9, OpenStart: true}}
	one := CombineGapDiscoveries(finds, gapTwo)
	if one.Since != 90 || one.LastLost != 9 || !one.OpenStart || one.ID != gapTwo {
		t.Fatalf("one call produced incomplete evidence: %+v", one)
	}
	joined := AddListBaseGap([]Gap{old}, one, gapThree)
	if len(joined) != 1 || joined[0].ID != gapThree || joined[0].Since != 80 || joined[0].LastLost != 9 || !joined[0].OpenStart {
		t.Fatalf("the list loss did not join the call's loss: %+v", joined)
	}
	if got := ConfirmGaps(joined, []GapReceipt{{ID: gapOne}, {ID: gapTwo}}); len(got) != 1 {
		t.Fatalf("an in-flight receipt ended the joined loss: %+v", got)
	}
}

func TestALossJoinsOnlyTheGapThatItsOwnCallHasNoted(t *testing.T) {
	t.Parallel()
	earlier := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 3, Since: 50}
	noted := Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	found := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 200, OpenStart: true, Reason: "stood_still"}
	joined, alone := found, found
	joined.ID, joined.Since, alone.ID = gapThree, 100, gapThree
	full := fullGapRecord()
	full[31] = noted
	for _, tc := range []struct {
		name  string
		open  []Gap
		noted string
		want  []Gap
	}{
		{"the call has noted a gap", []Gap{earlier, noted}, gapTwo, []Gap{earlier, joined}},
		{"an earlier call has noted both", []Gap{earlier, noted}, "", []Gap{earlier, noted, alone}},
		{"a receipt has ended the call's gap", []Gap{earlier}, gapTwo, []Gap{earlier, alone}},
		{"a full record", full, gapTwo, append(full[:31:31], joined)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stood := slices.Clone(tc.open)
			got := NoteMailboxLoss(MailboxNumbers{MailboxID: "m", Gaps: tc.open}, Position{}, MailboxLossFacts{
				Losses: []MailboxLoss{{Gap: found, Previous: 6, LostThrough: 7}}, ID: gapThree, JoinedID: gapFour, Noted: tc.noted,
			})
			if !got.Write || !reflect.DeepEqual(got.Record.Gaps, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !reflect.DeepEqual(tc.open, stood) {
				t.Fatalf("the record that was read has changed: %+v", tc.open)
			}
		})
	}
}

// TestALossWithAnOpenStartTellsWhatFanoutHadWritten has an entry of fan-out at the mailbox's newest number when the gap
// was noted, and the one after it.
func TestALossWithAnOpenStartTellsWhatFanoutHadWritten(t *testing.T) {
	t.Parallel()
	told := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 500, OpenStart: true}
	entry := func(seq uint64) MailboxLoss {
		return MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 50, OpenStart: true, Reason: "stood_still"}, Fanout: &Position{Seq: seq}, LossEntry: true}
	}
	record := NoteOpenStart(MailboxNumbers{MailboxID: "m", Gaps: []Gap{told}}, told, 5)
	for _, noted := range []string{"", gapOne} {
		got := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapTwo, JoinedID: gapFour, Noted: noted, Losses: []MailboxLoss{entry(1), entry(5)}})
		if !got.Write || !reflect.DeepEqual(got.Record.Gaps, []Gap{told}) || !slices.Equal(got.Record.NotedLost, []NumberRange{{1, 1}, {5, 5}}) {
			t.Fatalf("an entry up to the newest number changed the gap: %+v", got)
		}
	}
	later := entry(6)
	later.Gap.ID = gapTwo
	got := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapTwo, JoinedID: gapFour, Losses: []MailboxLoss{entry(5), entry(6)}})
	if !reflect.DeepEqual(got.Record.Gaps, []Gap{told, later.Gap}) {
		t.Fatalf("a later entry has no gap of its own: %+v", got)
	}
	told.OpenStart = false
	if got := NoteOpenStart(MailboxNumbers{MailboxID: "m"}, told, 5); got.CoveredUpTo != (MailboxSeq{}) {
		t.Fatalf("a gap with a sure start says nothing of what was lost before it: %+v", got)
	}
}

func TestAFanoutGapIsTheCopyBeforeALoss(t *testing.T) {
	at := int64(1234)
	since, open := LostGapStart(900000000, &at)
	if since != 1234 || open {
		t.Fatalf("a preceding fan-out gap did not bound the loss: %d, %v", since, open)
	}
	since, open = LostGapStart(900000000, nil)
	if since != 640800000 || !open {
		t.Fatalf("an unbounded loss did not cover older mail: %d, %v", since, open)
	}
}

func TestOnlySubagentMailBeforeListGivesAFanoutGapASureStart(t *testing.T) {
	for _, tc := range []struct {
		reason string
		open   bool
	}{
		{"stood_still", true},
		{"log_lost", true},
		{"bucket_lost", true},
		{"list_missing", true},
		{"before_first_copy", true},
		{"list_chain_broken", true},
		{"chain_not_readable", true},
		{"row_lost", true},
		{"copy_missing", true},
		{"subagent_mail_before_list", false},
		{"reason_of_a_later_release", true},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			since, open := FanoutGapStart(tc.reason, 1234)
			if since != 1234 || open != tc.open {
				t.Fatalf("got %d, %v; want 1234, %v", since, open, tc.open)
			}
		})
	}
}

func TestALowerLossIsNotCoveredByAHigherNotedNumber(t *testing.T) {
	for _, first := range []struct {
		name           string
		previous, last uint64
		fanout         *Position
		later          NumberRange
	}{
		{"fanout gap then waiting copy expires", 0, 0, &Position{Seq: 3}, NumberRange{1, 1}},
		{"copy seven lost then five and six expire", 6, 7, nil, NumberRange{5, 6}},
	} {
		for _, confirm := range []bool{false, true} {
			record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: first.later.From - 1}}
			gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100, LastLost: first.last}
			got := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapOne, JoinedID: gapThree, Losses: []MailboxLoss{{Gap: gap, Previous: first.previous, LostThrough: first.last, Fanout: first.fanout}}})
			if !got.Write || len(got.Record.NotedLost) != 1 {
				t.Fatalf("%s: gap and ranges were not one write: %+v", first.name, got)
			}
			record = got.Record
			if confirm {
				record.Gaps = ConfirmGaps(record.Gaps, []GapReceipt{{ID: gapOne}})
			}
			facts := GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", Place: record.Place.Seq, Previous: first.later.From - 1, LostThrough: first.later.To, NotedLost: record.NotedLost}
			if GapAlreadyNoted(facts) {
				t.Fatalf("%s confirmed=%v: a higher loss covered %v", first.name, confirm, first.later)
			}
			gap.ID, gap.LastLost, gap.Since = gapTwo, first.later.To, 200
			next := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapTwo, JoinedID: gapFour, Losses: []MailboxLoss{{Gap: gap, Previous: first.later.From - 1, LostThrough: first.later.To}}})
			if !next.Write || len(next.Record.Gaps) != len(record.Gaps)+1 || !GapAlreadyNoted(GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", Place: record.Place.Seq, Previous: first.later.From - 1, LostThrough: first.later.To, NotedLost: next.Record.NotedLost}) {
				t.Fatalf("%s: the lower loss was not stored: %+v", first.name, next)
			}
		}
	}
}

func TestNotedLossRangesNeedEveryNumberAndJoinOnlyAtTheirBound(t *testing.T) {
	facts := GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", Previous: 3, LostThrough: 9, NotedLost: []NumberRange{{4, 5}, {7, 9}}}
	if GapAlreadyNoted(facts) {
		t.Fatal("an uncovered number inside the loss was ignored")
	}
	facts.NotedLost = []NumberRange{{7, 9}, {4, 6}}
	if !GapAlreadyNoted(facts) {
		t.Fatal("unsorted adjacent noted ranges did not cover the loss")
	}
	facts.NotedLost = []NumberRange{{7, 9}, {4, 7}}
	if !GapAlreadyNoted(facts) {
		t.Fatal("unsorted overlapping noted ranges did not cover the loss")
	}
	record := MailboxNumbers{MailboxID: "m"}
	for i := uint64(256); i > 0; i-- {
		record.NotedLost = append(record.NotedLost, NumberRange{2 * i, 2 * i})
	}
	got := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapOne, Losses: []MailboxLoss{{Gap: Gap{Kind: "lost", MailboxID: "m"}, Fanout: &Position{Seq: 514}}}})
	if !got.Write || len(got.Record.NotedLost) != 256 || got.Record.NotedLost[0] != (NumberRange{2, 4}) || got.Record.NotedLost[255] != (NumberRange{514, 514}) {
		t.Fatalf("overflow did not join the lowest ranges: %+v", got.Record.NotedLost)
	}
	full := make([]Gap, 32)
	for i := range full {
		full[i] = Gap{ID: gapOne, Kind: "went_to"}
	}
	refused := NoteMailboxLoss(MailboxNumbers{MailboxID: "m", Gaps: full}, Position{}, MailboxLossFacts{ID: gapTwo, Losses: []MailboxLoss{{Gap: Gap{Kind: "lost", MailboxID: "m"}, LostThrough: 1}}})
	if refused.Write || !refused.GapsFull || refused.Record.NotedLost != nil {
		t.Fatalf("ranges were noted without their gap: %+v", refused)
	}
}

func TestTheReaderOfAReplacedMailboxDropsRangesByTheHigherPlace(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{MailboxID: "m", Place: placeAt(5), OthersPlace: placeAt(10), NotedLost: []NumberRange{{7, 7}}}
	facts := MailboxLossFacts{ID: gapOne, JoinedID: gapThree, First: 12, Losses: []MailboxLoss{passedByLoss(11)}}
	for replaced, want := range map[bool][]NumberRange{false: {{7, 7}, {11, 11}}, true: {{11, 11}}} {
		facts.Replaced = replaced
		if got := NoteMailboxLoss(record, placeAt(10), facts); !got.Write || !slices.Equal(got.Record.NotedLost, want) {
			t.Errorf("replaced %v: got %+v, want %v", replaced, got.Record.NotedLost, want)
		}
	}
}

func TestALossAtOrBelowThePageStartIsNotedAloneSoThatALowerOneIsStillTold(t *testing.T) {
	for _, place := range []uint64{0, 7, 9} {
		record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: place}}
		facts := MailboxLossFacts{ID: gapOne, JoinedID: gapThree, Losses: []MailboxLoss{passedByLoss(6), passedByLoss(3), passedByLoss(7)}}
		noted := NoteMailboxLoss(record, Position{Seq: 7}, facts)
		if !noted.Write || len(noted.Record.Gaps) != 1 || noted.Record.Gaps[0].LastLost != 7 || !slices.Equal(noted.Record.NotedLost, []NumberRange{{3, 3}, {6, 7}}) {
			t.Fatalf("place %d: single losses took in the numbers below them: %+v", place, noted)
		}
		facts.ID, facts.Losses = gapTwo, []MailboxLoss{passedByLoss(5)}
		next := NoteMailboxLoss(noted.Record, Position{Seq: 7}, facts)
		if !next.Write || len(next.Record.Gaps) != 2 || next.Record.Gaps[1].LastLost != 5 || !slices.Equal(next.Record.NotedLost, []NumberRange{{3, 3}, {5, 7}}) {
			t.Fatalf("place %d: 5 was hidden by the ranges around it: %+v", place, next)
		}
	}
}

func TestALossAboveThePageStartDoesNotTakeInANumberThatThePageBeforePassedBy(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m"}
	eight := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 100}, LostThrough: 8}
	noted := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapOne, JoinedID: gapThree, Losses: []MailboxLoss{eight}})
	if !noted.Write || !slices.Equal(noted.Record.NotedLost, []NumberRange{{8, 8}}) {
		t.Fatalf("the range of 8 reached below the page: %+v", noted)
	}
	if six := NoteMailboxLoss(noted.Record, Position{Seq: 7}, MailboxLossFacts{ID: gapTwo, JoinedID: gapThree, Losses: []MailboxLoss{passedByLoss(6)}}); !six.Write {
		t.Fatalf("the loss of 8 hid that of 6: %+v", six)
	}
}

func TestANotedRangeStaysUntilThePlacePassedItAndTheMailboxBeginsAboveThePlace(t *testing.T) {
	noted := []NumberRange{{2, 2}, {5, 7}, {9, 11}, {20, 20}}
	for _, tc := range []struct {
		name          string
		place, others uint64
		first         uint64
		want          []NumberRange
	}{
		{"unknown_first_number", 9, 0, 0, []NumberRange{{2, 2}, {5, 7}, {9, 11}, {20, 20}, {30, 30}}},
		{"a_copy_at_the_place_stands", 9, 0, 9, []NumberRange{{2, 2}, {5, 7}, {9, 11}, {20, 20}, {30, 30}}},
		{"no_copy_up_to_the_place_stands", 9, 0, 10, []NumberRange{{9, 11}, {20, 20}, {30, 30}}},
		{"the_place_is_inside_a_range", 6, 0, 25, []NumberRange{{5, 7}, {9, 11}, {20, 20}, {30, 30}}},
		{"only_another_reader_passed_it", 2, 9, 10, []NumberRange{{5, 7}, {9, 11}, {20, 20}, {30, 30}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: tc.place}, OthersPlace: Position{Seq: tc.others}, NotedLost: slices.Clone(noted)}
			loss := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 30}, Previous: 29, LostThrough: 30}
			got := NoteMailboxLoss(record, Position{Seq: 28}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, First: tc.first, Losses: []MailboxLoss{loss}})
			if !got.Write || !slices.Equal(got.Record.NotedLost, tc.want) || !slices.Equal(record.NotedLost, noted) {
				t.Fatalf("got %+v, want %v and the input as it was", got.Record.NotedLost, tc.want)
			}
		})
	}
}

func TestANotedRangeStaysWhileOneOfItsNumbersIsAskedFor(t *testing.T) {
	t.Parallel()
	for by, places := range map[string][2]uint64{"": {5, 0}, "n": {0, 5}} {
		record := MailboxNumbers{
			MailboxID: "m", Place: Position{Seq: places[0]}, OthersPlace: Position{Seq: places[1]},
			NotedLost: []NumberRange{{2, 2}, {4, 5}}, MustAsk: []CopyQuestion{{5, 1}},
		}
		eight := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8}, Previous: 7, LostThrough: 8}
		got := NoteMailboxLoss(record, Position{Seq: 5}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, First: 6, Losses: []MailboxLoss{eight}, Replaced: by != ""})
		if !got.Write || !slices.Equal(got.Record.NotedLost, []NumberRange{{4, 5}, {8, 8}}) {
			t.Fatalf("by %q: %v, want the range of 5 beside that of 8", by, got.Record.NotedLost)
		}
		if moved := MovePlace(got.Record, placeAt(8), by); !slices.Equal(moved.MustAsk, record.MustAsk) {
			t.Fatalf("by %q: nobody asks for the copy of 5 any more: %v", by, moved.MustAsk)
		}
	}
}

func TestNotedRangesOverTheirBoundGoBelowThePlaceFirstSoThatAnUnreadNumberKeepsItsOwnLoss(t *testing.T) {
	above := func(count int) []NumberRange {
		ranges := make([]NumberRange, count)
		for i := range ranges {
			number := uint64(9 + 2*i)
			ranges[i] = NumberRange{number, number}
		}
		return ranges
	}
	at := func(number uint64) MailboxLoss {
		loss := passedByLoss(number)
		loss.Previous = number - 1
		return loss
	}
	last := NumberRange{1001, 1001}
	for _, tc := range []struct {
		name  string
		noted []NumberRange
		asked []CopyQuestion
		loss  MailboxLoss
		want  []NumberRange
	}{
		{"the_lowest_passed_range_goes", slices.Concat([]NumberRange{{2, 2}, {6, 6}}, above(254)), nil, at(1001), slices.Concat([]NumberRange{{6, 6}}, above(254), []NumberRange{last})},
		{"only_as_many_go_as_must", slices.Concat([]NumberRange{{2, 2}, {4, 4}, {6, 6}}, above(253)), nil, at(1001), slices.Concat([]NumberRange{{4, 4}, {6, 6}}, above(253), []NumberRange{last})},
		{"the_range_of_this_write_stays", slices.Concat([]NumberRange{{4, 4}, {6, 6}}, above(254)), nil, at(2), slices.Concat([]NumberRange{{2, 2}, {6, 6}}, above(254))},
		{"two_above_are_joined_where_none_below_can_go", above(256), nil, at(6), slices.Concat([]NumberRange{{6, 6}, {9, 11}}, above(256)[2:])},
		{"one_that_is_asked_for_goes_behind_the_others", slices.Concat([]NumberRange{{2, 2}, {6, 6}}, above(254)), []CopyQuestion{{2, 1}}, at(1001), slices.Concat([]NumberRange{{2, 2}}, above(254), []NumberRange{last})},
		{"the_lowest_goes_where_each_is_asked_for", slices.Concat([]NumberRange{{2, 2}, {6, 6}}, above(254)), []CopyQuestion{{6, 1}, {2, 1}}, at(1001), slices.Concat([]NumberRange{{6, 6}}, above(254), []NumberRange{last})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: 7}, NotedLost: tc.noted, MustAsk: tc.asked}
			got := NoteMailboxLoss(record, Position{Seq: 7}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{tc.loss}})
			if !got.Write || !slices.Equal(got.Record.NotedLost, tc.want) {
				t.Fatalf("got %d ranges %v, want %v", len(got.Record.NotedLost), got.Record.NotedLost, tc.want)
			}
			eight := NoteMailboxLoss(got.Record, Position{Seq: 7}, MailboxLossFacts{ID: gapTwo, JoinedID: gapThree, Losses: []MailboxLoss{at(8)}})
			if !eight.Write || len(eight.Record.Gaps) != 2 || eight.Record.Gaps[1].LastLost != 8 {
				t.Fatalf("8 stood unread between two ranges, ended, and nobody was told: %+v", eight.Record.Gaps)
			}
		})
	}
}

func TestOneWriteOfMoreLossesThanTheBoundKeepsEachOneToldAndHidesNoneAboveThePlace(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: 700}, NotedLost: []NumberRange{{702, 702}, {704, 704}}}
	facts := MailboxLossFacts{ID: gapOne, JoinedID: gapTwo}
	for number := uint64(2); number <= 600; number += 2 {
		facts.Losses = append(facts.Losses, passedByLoss(number))
	}
	got := NoteMailboxLoss(record, Position{Seq: 700}, facts)
	if !got.Write || len(got.Record.NotedLost) != 256 || got.Record.NotedLost[255] != (NumberRange{704, 704}) || got.Record.NotedLost[254] != (NumberRange{702, 702}) || got.Record.NotedLost[253] != (NumberRange{600, 600}) {
		t.Fatalf("300 losses of one write left %d ranges: %v", len(got.Record.NotedLost), got.Record.NotedLost)
	}
	if again := NoteMailboxLoss(got.Record, Position{Seq: 700}, facts); again.Write {
		t.Fatalf("each read of the page told its losses anew: %+v", again.Record.Gaps)
	}
	unread := passedByLoss(703)
	unread.Previous = 702
	if next := NoteMailboxLoss(got.Record, Position{Seq: 702}, MailboxLossFacts{ID: gapTwo, JoinedID: gapThree, Losses: []MailboxLoss{unread}}); !next.Write {
		t.Fatalf("703 stood unread between two ranges, ended, and nobody was told: %v", got.Record.NotedLost[254:])
	}
}

func TestALostRecoveredBaseAlwaysHasAnOpenStart(t *testing.T) {
	t.Parallel()
	entry := ListEntry{LogID: "now", Number: 8, WriteID: "new", Kind: "list"}
	for _, old := range []string{"previous", "older"} {
		for _, first := range []uint64{1, 4} {
			got := ClassifyListBase(ListBaseFacts{LogID: "now", PreviousLogID: "previous", LogLossAt: 123, Now: 900000000, Base: &LogPosition{old, 3}, BaseWrite: "lost", Finished: &entry, AtBase: &ListBaseRead{LogID: "now", Number: 3, First: first, Leader: true, NothingForTenMinutes: true}})
			lost := first == 1
			wantSince := int64(123)
			if old == "older" {
				wantSince = 640800000
			}
			if got.Status != "changed" || got.BaseLost != lost || got.Gap != lost || got.OpenStart != lost || lost && got.GapSince != wantSince {
				t.Fatalf("%s first=%d: %+v", old, first, got)
			}
		}
	}
}

func TestChangedAndStoredBringTheRecomputedGapButTerminalAnswersDoNot(t *testing.T) {
	gap := Gap{ID: gapTwo, Kind: "lost", Session: "a", MailboxID: "m", Since: 123}
	list := List{LogID: "l", Name: 4, WriteID: "new", Kind: "list", ListID: "program"}
	facts := ListFacts{LogID: "l", Current: &list, AllSlicesPlaced: true, BaseLost: true, Gap: &gap}
	request := ListChange{Base: &LogPosition{"l", 3}, BaseWrite: "lost"}
	changed := ChangeList(facts, request, nil)
	if changed.Status != "changed" || changed.Gap == nil || *changed.Gap != gap {
		t.Fatalf("changed lost its recomputed gap: %+v", changed)
	}
	request.Base, request.BaseWrite = &LogPosition{"l", 4}, "new"
	stored := ChangeList(facts, request, nil)
	if stored.Status != "stored" || stored.Gap == nil || *stored.Gap != gap {
		t.Fatalf("stored lost its call-local evidence: %+v", stored)
	}
	facts.WholeWanted = &WholeWanted{Above: LogPosition{"l", 8}, Since: 77}
	facts.BaseLost = false
	held := gap
	held.ID = gapThree
	if answer := ListAnswerGap("stored", false, true, &held); answer == nil || answer.ID != gapThree {
		t.Fatalf("stored did not use the gap held after finishing: %+v", answer)
	}
	for _, status := range []string{"no_list", "ended", "unavailable"} {
		if answer := ListAnswerGap(status, true, true, &held); answer != nil {
			t.Fatalf("%s carried a gap without taking a new number: %+v", status, answer)
		}
	}
	if ListAnswerGap("changed", false, false, &held) != nil || ListAnswerGap("stored", true, false, nil) != nil {
		t.Fatal("an unrelated answer invented a gap")
	}
	list.Kind = "session_end"
	noList := ChangeList(facts, request, nil)
	if noList.Status != "no_list" || noList.Gap != nil {
		t.Fatalf("no_list carried an answer gap: %+v", noList)
	}
	endedAnswer := ChangeList(facts, ListChange{End: true, ListID: "program"}, nil)
	if endedAnswer.Status != "ended" || endedAnswer.Gap != nil {
		t.Fatalf("ended carried an answer gap: %+v", endedAnswer)
	}
}

func TestWholeListKeepsTheFinishedConditionWhenTheLogIsOlder(t *testing.T) {
	copy := ListEntry{LogID: "l", Number: 2, WriteID: "copy", Count: 2, Kind: "list"}
	last := ListEntry{LogID: "l", Number: 1, WriteID: "old", Count: 1, Kind: "list"}
	base := LogPosition{"l", 3}
	lost := ClassifyListBase(ListBaseFacts{LogID: "l", Base: &base, BaseWrite: "lost", Finished: &copy, Newest: &last, NewestRead: true, Now: 100})
	if lost.Status != "no_list" || !lost.BaseLost {
		t.Fatalf("the lost base did not ask for the whole list: %+v", lost)
	}
	whole := BeginListWrite(NewListWriteFacts{LogID: "l", Finished: copy, Landing: &last, Base: &base, WriteID: "whole", Kind: "list"})
	if whole.After != 2 || whole.Entry.BeforeID != "copy" {
		t.Fatalf("a whole list substituted the log's last entry as its condition: %+v", whole)
	}
	if wait := BeforeListSend(ListSendFacts{LogID: "l", LogLast: 1, Write: whole}); wait.Send || wait.LogBehind != 2 {
		t.Fatalf("the whole list passed a short log: %+v", wait)
	}
	repair := BeforeListRewrite(LandingFacts{LogID: "l", Finished: copy, Landing: &last, Base: &base, LogLast: 3})
	if !repair.Send || repair.Writing.Above != 3 {
		t.Fatalf("the copy was not written above base: %+v", repair)
	}
	back := repair.Writing.Entry
	back.Number = 4
	answer := ClassifyListBase(ListBaseFacts{LogID: "l", Base: &base, BaseWrite: "lost", Finished: &back, AtBase: &ListBaseRead{LogID: "l", Number: 3, Leader: true, NothingForTenMinutes: true}})
	if answer.Status != "changed" || !answer.BaseLost || !answer.Gap {
		t.Fatalf("the rewritten copy hid the lost base: %+v", answer)
	}
}

func TestAHandoverAtBaseComparesOfWriteNotOnlyItsNumber(t *testing.T) {
	current := ListEntry{LogID: "l", Number: 9, WriteID: "now", Kind: "list"}
	handover := ListEntry{LogID: "l", Number: 3, WriteID: "handover", OfWrite: "other", OfList: 3, Kind: "handover"}
	facts := ListBaseFacts{LogID: "l", Base: &LogPosition{"l", 3}, BaseWrite: "lost", Finished: &current, AtBase: &ListBaseRead{LogID: "l", Number: 3, Leader: true, SessionMatches: true, Entry: &handover}}
	if got := ClassifyListBase(facts); got.Status != "changed" || !got.BaseLost || !got.Gap {
		t.Fatalf("the handover's number authenticated another list: %+v", got)
	}
	handover.OfWrite = "lost"
	if got := ClassifyListBase(facts); got.Status != "changed" || got.BaseLost || got.Gap {
		t.Fatalf("the handover did not preserve its repeated list: %+v", got)
	}
}

func TestTheFirstReplacedReceiptKeepsTheHighestOfThreePlaces(t *testing.T) {
	for _, places := range [][3]uint64{{9, 4, 6}, {4, 9, 6}, {4, 6, 9}} {
		facts := ReceiptFacts{MailboxID: "m", ContextID: "c", Mailboxes: []ReceiptMailbox{{Session: "old", Read: true, Replaced: true, Newest: 10, Place: Position{Seq: places[0]}, OthersPlace: Position{Seq: places[1]}}}}
		got := ApplyReceipt(facts, Receipt{MailboxID: "m", ContextID: "c", Places: []MailboxPlace{{Session: "old", Position: Position{Seq: places[2]}}}})
		if got.Status != "stored" || len(got.Places) != 1 || got.Places[0].Position.Seq != 9 {
			t.Fatalf("places %v: %+v", places, got)
		}
	}
}

func TestAReceiptAboveTheFanoutRowMovesNoPlace(t *testing.T) {
	t.Parallel()
	facts := ReceiptFacts{MailboxID: "m", ContextID: "c", Mailboxes: []ReceiptMailbox{{Session: "a", Newest: 3, Read: true}}}
	got := ApplyReceipt(facts, Receipt{MailboxID: "m", ContextID: "c", Places: []MailboxPlace{{Session: "a", Position: Position{Seq: 4}}}, Handled: &Handled{LogSeq: 4}})
	if !reflect.DeepEqual(got, ReceiptDecision{Status: "unavailable"}) {
		t.Fatalf("the refused receipt made a partial update: %+v", got)
	}
}

func TestAFullRecordLetsMailMakeRoomBeforeItsListCanStand(t *testing.T) {
	gaps := fullGapRecord()
	facts := PageFacts{RecordedGaps: gaps, GapNoRoom: true, RetryAfterMS: 5000}
	page, err := BuildPage(facts, []Stretch{{}})
	if err != nil || !page.GapsFull || !slices.Equal(page.Gaps, gaps) || len(page.Copies) != 0 || len(page.Through) != 0 || page.More || page.RetryAfterMS != 5000 {
		t.Fatalf("full record did not supply its gaps alone: %+v, %v", page, err)
	}
	if replay, err := AddReplayCopies(page, []ReplayPageCopy{{AnswerBytes: 1}}); err != nil || len(replay) != 0 {
		t.Fatalf("a full-gap page acquired replay copies: %+v, %v", replay, err)
	}
	more := facts
	more.RecordedGaps = append(slices.Clone(gaps), Gap{ID: gapOne, Kind: "lost", MailboxID: "m"})
	if page, err := BuildPage(more, nil); err != nil || !page.GapsFull || !slices.Equal(page.Gaps, gaps) || page.RetryAfterMS != 5000 {
		t.Fatalf("a record with 33 gaps did not supply the first 32: %+v, %v", page, err)
	}
	for name, change := range map[string]func(*PageFacts){
		"room for its gaps": func(f *PageFacts) { f.GapNoRoom = false },
		"31 gaps":           func(f *PageFacts) { f.RecordedGaps = gaps[:31] },
	} {
		other := facts
		change(&other)
		if page, err := BuildPage(other, nil); err != nil || page.GapsFull || len(page.Gaps) != 0 {
			t.Fatalf("%s incorrectly supplied a full-gap page: %+v, %v", name, page, err)
		}
	}
	facts.RetryAfterMS = 0
	if page, err := BuildPage(facts, nil); err == nil || page.GapsFull {
		t.Fatalf("a full-gap page without a retry time was accepted: %+v, %v", page, err)
	}
}

func TestALossThatHasToStandGoesIntoAFullRecord(t *testing.T) {
	t.Parallel()
	full := fullGapRecord()
	loss := func(id, mailbox string, since int64) Gap {
		return Gap{ID: id, Kind: "lost", Session: "a", MailboxID: mailbox, Since: since}
	}
	first := loss(gapOne, "new", 100)
	for name, add := range map[string]func([]Gap, Gap, string) []Gap{"the list's": AddListBaseGap, "a store's": AddLoss} {
		one := add(full, first, gapTwo)
		if !slices.Equal(one, append(slices.Clone(full), first)) || len(full) != 32 {
			t.Fatalf("%s loss is not the thirty-third gap: %+v", name, one)
		}
		joined := add(one, loss(gapThree, "new", 90), gapFour)
		if want := append(slices.Clone(full), loss(gapFour, "new", 90)); !slices.Equal(joined, want) {
			t.Fatalf("%s next loss of that mailbox did not join: %+v", name, joined)
		}
		if next := add(joined, loss(gapOne, "newer", 80), gapTwo); len(next) != 34 || next[33].MailboxID != "newer" {
			t.Fatalf("%s loss of another mailbox has no room: %+v", name, next)
		}
		if move := AddGap(joined, Gap{ID: gapOne, Kind: "went_to", Session: "a", MailboxID: "new", To: "b"}, gapTwo); !move.GapsFull || move.Write {
			t.Fatalf("the gap of a move came in as one more: %+v", move)
		}
	}
	recovery := RecoverMailbox(MailboxNumbers{MailboxID: "old", Gaps: full}, MailboxRecoveryFacts{MailboxID: "new", Gap: first})
	if !recovery.Write || recovery.Record.MailboxID != "new" || !slices.Equal(recovery.Record.Gaps, append(slices.Clone(full), first)) {
		t.Fatalf("the recovery of a full record did not tell its loss: %+v", recovery)
	}
}

func TestRestoredListProofPrecedesEvery(t *testing.T) {
	entry := ListEntry{LogID: "now", Number: 8, WriteID: "kept", Count: 2, Kind: "list"}
	restore := ReconcileList(ReconcileFacts{LogID: "now", Newest: &entry, NewestRead: true, BothStoresChanged: true, BackupReached: true, RowKnown: true, AllSlicesPlaced: true})
	if restore.WholeWanted == nil || !restore.WholeWanted.Every {
		t.Fatalf("restore did not retain its every mark: %+v", restore)
	}
	for _, proof := range []string{"through", "write", "none", "null"} {
		facts := ListBaseFacts{LogID: "now", PreviousLogID: "before", Base: &LogPosition{"before", 8}, BaseWrite: "kept", Finished: &entry, WholeWanted: restore.WholeWanted}
		switch proof {
		case "through":
			facts.Through = 8
		case "write":
			facts.AtBase = &ListBaseRead{LogID: "now", Number: 8, Leader: true, SessionMatches: true, Entry: &entry}
		case "none":
			facts.AtBase = &ListBaseRead{LogID: "now", Number: 8, Leader: true, NothingForTenMinutes: true}
		case "null":
			facts.Base = nil
		}
		got := ClassifyListBase(facts)
		want := "no_list"
		if proof == "through" || proof == "write" {
			want = "take"
		}
		if got.Status != want {
			t.Fatalf("%s: every preceded survivor proof: %+v", proof, got)
		}
	}
}

func TestAnEqualDifferentWriteNotesItsGapWithoutReadingTheLog(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 90, FirstNumber: 8, WriteID: "renewal", FirstWrite: "new", Count: 9, Kind: "list"}
	for _, test := range []struct {
		name string
		read *ListBaseRead
	}{
		{name: "no_read"},
		{name: "below_first", read: &ListBaseRead{LogID: "l", Number: 8, First: 40, Leader: true, NothingForTenMinutes: true}},
		{name: "unreadable", read: &ListBaseRead{LogID: "l", Number: 8, Leader: true, Unavailable: true}},
	} {
		t.Run(test.name, func(t *testing.T) {
			base := LogPosition{"l", 8}
			got := ClassifyListBase(ListBaseFacts{LogID: "l", LogLast: 95, Finished: &entry, Base: &base, BaseWrite: "old", AtBase: test.read, Now: 900000000})
			if got.Status != "changed" || !got.Gap || !got.BaseLost || !got.OpenStart || got.GapSince != 900000000-259200000 {
				t.Fatalf("the equal replacement did not note its gap: %+v", got)
			}
			reconciled := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", LogLast: 95, Finished: &entry, Newest: &entry, NewestRead: true, AtFinished: &entry, Row: LogPosition{"l", 90}, RowID: "renewal", AtRow: &entry, RowKnown: true, Fanout: LogPosition{"l", 95}, RecordsCurrent: true, AllSlicesPlaced: true, Base: &base, BaseWrite: "old", AtBase: test.read, Now: 900000000})
			if !reconciled.Gap || !reconciled.BaseLost || !reconciled.OpenStart || reconciled.GapSince != 900000000-259200000 {
				t.Fatalf("reconciliation did not note the equal replacement's gap: %+v", reconciled)
			}
		})
	}
}

func TestOneCallsMailboxLossesShareOneGapAndAllRanges(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m", NotedLost: []NumberRange{{3, 3}}}
	loss := func(since int64, last uint64) Gap {
		return Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: since, LastLost: last}
	}
	got := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapOne, JoinedID: gapTwo, Losses: []MailboxLoss{
		{Gap: loss(90, 3), Fanout: &Position{Seq: 3}},
		{Gap: loss(100, 7), Previous: 5, LostThrough: 7},
		{Gap: loss(80, 10), Previous: 9, LostThrough: 10},
	}})
	if !got.Write || len(got.Record.Gaps) != 1 || got.Record.Gaps[0].ID != gapOne || got.Record.Gaps[0].Since != 80 || got.Record.Gaps[0].LastLost != 10 || !slices.Equal(got.Record.NotedLost, []NumberRange{{3, 3}, {6, 7}, {10, 10}}) {
		t.Fatalf("one call split its gap or lost a range: %+v", got)
	}
	if !slices.Equal(record.NotedLost, []NumberRange{{3, 3}}) || record.Gaps != nil {
		t.Fatal("noting the losses changed the input")
	}
}

func TestAConfirmedLossIsNotToldAgainWhenItsCopyReturnsAndIsLostAgain(t *testing.T) {
	record := MailboxNumbers{MailboxID: "m"}
	loss := MailboxLoss{Gap: Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 1, Since: 100}, LostThrough: 1}
	first := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapOne, Losses: []MailboxLoss{loss}})
	if !first.Write || !slices.Equal(first.Record.NotedLost, []NumberRange{{1, 1}}) || len(first.Record.Gaps) != 1 {
		t.Fatalf("the first loss was not noted with its range: %+v", first)
	}
	record = first.Record
	stretch, err := NewStretch("a", "m", 0, Position{}, Position{Seq: 1}, []PageStep{{Position: Position{Seq: 1}, Disposition: "noted_lost"}}, StretchComplete, record.NotedLost, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", MailboxGaps: map[string][]PageRecordGap{"a": {{Gap: record.Gaps[0]}}}}, []Stretch{stretch})
	if err != nil || !slices.Equal(page.Gaps, record.Gaps) {
		t.Fatalf("the first gap was not delivered: %+v, %v", page, err)
	}
	receipt := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", Mailboxes: []ReceiptMailbox{{Session: "a", Read: true, Newest: 1}}}, Receipt{MailboxID: "m", ContextID: "c", Gaps: gapReceipts(page.Gaps...)})
	left := ConfirmGaps(record.Gaps, gapReceipts(page.Gaps...))
	if receipt.Status != "stored" || len(left) != 0 || receipt.Places[0].Position.Seq != 0 {
		t.Fatalf("confirming the gap advanced place or forgot its range: %+v, %+v", receipt, left)
	}
	record.Gaps, record.Place = left, receipt.Places[0].Position
	found, err := NewStretch("a", "m", 0, Position{}, Position{Seq: 1, LogID: "l", LogSeq: 1}, []PageStep{{Position: Position{Seq: 1, LogID: "l", LogSeq: 1}, Disposition: "copy"}}, StretchComplete, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	page, err = BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{found})
	if err != nil || len(page.Copies) != 1 || len(page.Gaps) != 0 || record.Place.Seq != 0 {
		t.Fatalf("the copy did not return without a receipt of its place: %+v, %v", page, err)
	}
	again := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapTwo, Losses: []MailboxLoss{loss}})
	if again.Write || len(again.Record.Gaps) != 0 || !slices.Equal(again.Record.NotedLost, []NumberRange{{1, 1}}) {
		t.Fatalf("the same unread number got a second gap after its receipt: %+v", again)
	}
	nextLoss := loss
	nextLoss.Gap.LastLost, nextLoss.LostThrough = 2, 2
	next := NoteMailboxLoss(record, Position{}, MailboxLossFacts{ID: gapThree, Losses: []MailboxLoss{nextLoss}})
	if !next.Write || len(next.Record.Gaps) != 1 || !slices.Equal(next.Record.NotedLost, []NumberRange{{1, 2}}) {
		t.Fatalf("a newly lost number was suppressed with the old one: %+v", next)
	}
}

func TestListGapIDsFollowEachCallsLossCause(t *testing.T) {
	current := ListEntry{LogID: "l", Number: 10, WriteID: "current", Count: 2, Kind: "list"}
	facts := ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &current, AtFinished: &current, Newest: &current, NewestRead: true, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, LogLast: 40, Base: &LogPosition{"l", 7}, BaseWrite: "lost", AtBase: &ListBaseRead{LogID: "l", Number: 7, First: 1, Leader: true, NothingForTenMinutes: true}, Now: 900000000}
	var open []Gap
	for i, id := range []string{gapOne, gapTwo, gapThree} {
		discovery := ReconcileList(facts)
		if !discovery.Gap || !discovery.BaseLost || discovery.GapSince != 640800000 || !discovery.OpenStart {
			t.Fatalf("lost-base call %d omitted its own cause: %+v", i+1, discovery)
		}
		next := Gap{ID: id, Kind: "lost", Session: "a", MailboxID: "m", Since: discovery.GapSince, OpenStart: discovery.OpenStart}
		recorded := AddListBaseGap(open, next, id)
		if len(recorded) != 1 || recorded[0].ID != id {
			t.Fatalf("lost-base call %d reused or lost its cause's name: %+v", i+1, recorded)
		}
		if i != 0 && len(ConfirmGaps(recorded, gapReceipts(open...))) != 1 {
			t.Fatalf("a previous call's receipt erased call %d: %+v", i+1, recorded)
		}
		open = recorded
	}
	facts.Base, facts.BaseWrite = &LogPosition{"l", 10}, "current"
	if got := ReconcileList(facts); got.Gap || got.BaseLost {
		t.Fatalf("a call on the intact list invented a new loss cause: %+v", got)
	}
}

func TestAFanoutListGapNeedsANewLostRowNumber(t *testing.T) {
	current := ListEntry{LogID: "l", Number: 10, WriteID: "current", Count: 2, Kind: "list"}
	facts := ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &current, AtFinished: &current, Newest: &current, NewestRead: true, RowKnown: true, AllSlicesPlaced: true, RecordsCurrent: true, LogLast: 40, Row: LogPosition{"l", 18}, RowID: "lost", Fanout: LogPosition{"l", 20}, Now: 900000000}
	first := ReconcileList(facts)
	if !first.Gap || first.WholeWanted == nil {
		t.Fatalf("a newly lost row had no cause: %+v", first)
	}
	facts.WholeWanted, facts.NotedListLost = first.WholeWanted, first.NotedListLost
	if again := ReconcileList(facts); again.Gap {
		t.Fatalf("an unchanged row invented a second cause: %+v", again)
	}
	facts.Row.LogSeq = 19
	if next := ReconcileList(facts); !next.Gap || next.WholeWanted == nil || next.WholeWanted.Above.LogSeq != 19 {
		t.Fatalf("a newly lost higher row was suppressed: %+v", next)
	}
}

func TestAWayBackIsNotedOnceUntilTheSessionComesAgain(t *testing.T) {
	t.Parallel()
	open := []Gap{{ID: gapOne, Kind: "went_back", Session: "s"}, {ID: gapTwo, Kind: "lost", Session: "l"}}
	for _, tc := range []struct {
		name       string
		unfinished []string
		session    string
		want       bool
	}{
		{"noted", []string{"x"}, "s", true},
		{"come and gone once more", []string{"x", "s"}, "s", false},
		{"another session", nil, "a", false},
		{"a gap of another kind", nil, "l", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := WentBackNoted(open, tc.unfinished, tc.session); got != tc.want {
				t.Fatalf("noted %v, want %v", got, tc.want)
			}
		})
	}
}

func TestASessionThatWentBackAlwaysHasItsOneGap(t *testing.T) {
	t.Parallel()
	open := fullGapRecord()
	for i := range open {
		open[i].Kind, open[i].To = "went_to", "b"
	}
	first := Gap{ID: gapOne, Kind: "went_back", Session: "x", MailboxID: "m", Since: 500}
	later, earlier, other := first, first, first
	later.ID, later.Since = gapTwo, 900
	earlier.ID, earlier.Since = gapTwo, 100
	other.ID, other.Session = gapTwo, "y"
	again, joined, sooner := first, first, earlier
	again.ID, joined.ID, sooner.ID = gapTwo, gapThree, gapThree
	full := append(slices.Clone(open), first)
	for _, tc := range []struct {
		name string
		open []Gap
		next Gap
		want []Gap
	}{
		{"into_a_full_record", open, first, full},
		{"the_same_again", full, again, full},
		{"once_more_later", full, later, append(slices.Clone(open), joined)},
		{"once_more_with_an_earlier_time", full, earlier, append(slices.Clone(open), sooner)},
		{"another_session", full, other, append(slices.Clone(full), other)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			before := slices.Clone(tc.open)
			if got := AddWentBack(tc.open, tc.next, gapThree); !slices.Equal(got, tc.want) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
			if !slices.Equal(tc.open, before) {
				t.Fatal("the input changed")
			}
		})
	}
}
