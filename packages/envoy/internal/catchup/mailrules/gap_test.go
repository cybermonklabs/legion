package mailrules

import (
	"reflect"
	"testing"
)

func TestEachLossIsToldOnce(t *testing.T) {
	old := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 100}
	for _, tc := range []struct {
		name string
		old  []Gap
		add  Gap
		want []Gap
	}{
		{"first", nil, old, []Gap{old}},
		{"distinct same name", []Gap{{Kind: "lost", Session: "a", MailboxID: "m", Since: 100}}, Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 100}, []Gap{{Kind: "lost", Session: "a", MailboxID: "m", Since: 100}, {Kind: "lost", Session: "a", MailboxID: "m", Since: 101}}},
		{"higher", []Gap{old}, Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 200}, []Gap{old, {Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 200}}},
		{"unknown end", []Gap{old}, Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 200}, []Gap{old, {Kind: "lost", Session: "a", MailboxID: "m", Since: 200}}},
		{"other mailbox", []Gap{old}, Gap{Kind: "lost", Session: "b", MailboxID: "m", LastLost: 9, Since: 200}, []Gap{old, {Kind: "lost", Session: "b", MailboxID: "m", LastLost: 9, Since: 200}}},
		{"other identity", []Gap{old}, Gap{Kind: "lost", Session: "a", MailboxID: "n", LastLost: 9, Since: 200}, []Gap{old, {Kind: "lost", Session: "a", MailboxID: "n", LastLost: 9, Since: 200}}},
		{"went back is not loss", []Gap{old}, Gap{Kind: "went_back", Session: "a", MailboxID: "m", Since: 200}, []Gap{old, {Kind: "went_back", Session: "a", MailboxID: "m", Since: 200}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]Gap(nil), tc.old...)
			got := AddGap(tc.old, tc.add)
			if !got.Write || got.Retry || got.LogError || !reflect.DeepEqual(got.Gaps, tc.want) {
				t.Fatalf("got %+v; want %v", got, tc.want)
			}
			if !reflect.DeepEqual(tc.old, before) {
				t.Fatal("changed input")
			}
		})
	}
	added := AddGap([]Gap{old}, Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 200})
	if !added.Write {
		t.Fatalf("could not add loss: %+v", added)
	}
	open := added.Gaps
	if got := ConfirmGaps(open, []Gap{old}); len(got) != 1 || got[0].LastLost != 9 {
		t.Fatalf("old receipt ended another loss: %+v", got)
	}
	if got := ConfirmGaps(open, open); len(got) != 0 {
		t.Fatalf("receipt left %v", got)
	}
	went := Gap{Kind: "went_to", Session: "a", MailboxID: "m", Since: 300, To: "b"}
	if got := ConfirmGaps([]Gap{went}, []Gap{{Kind: "went_to", Session: "a", MailboxID: "m", Since: 300, To: "other"}}); len(got) != 1 {
		t.Fatal("receipt for another destination ended gap")
	}
	collisions := []Gap{{Kind: "lost", Session: "a", MailboxID: "m", Since: 100}, {Kind: "lost", Session: "a", MailboxID: "m", Since: 101}}
	if got := AddGap(collisions, Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 100}); !got.Write || got.Gaps[2].Since != 102 {
		t.Fatalf("name collision was not advanced: %+v", got)
	}
}

func TestTheThirtyThirdGapJoinsOnlyTheNewestLossesOfOneMailbox(t *testing.T) {
	open := make([]Gap, 32)
	for i := range open {
		open[i] = Gap{Kind: "went_back", Session: "a", MailboxID: "m", Since: int64(1000 + i)}
	}
	open[0] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 4, Since: 400}
	open[20] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 80}
	open[30] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 50}
	before := append([]Gap(nil), open...)
	for _, last := range []uint64{10, 0} {
		next := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: last, Since: 20}
		decision := AddGap(open, next)
		got := decision.Gaps
		if !decision.Write || len(got) != 32 || got[0] != open[0] || got[20] != open[20] || got[31].Since != 19 || got[31].LastLost != max(uint64(9), last) {
			t.Fatalf("overflow: %+v", decision)
		}
		if !reflect.DeepEqual(open, before) {
			t.Fatal("overflow changed input")
		}
		if remaining := ConfirmGaps(got, []Gap{open[30], next}); len(remaining) != 32 {
			t.Fatal("an old name ended the joined loss")
		}
	}
	open[30].LastLost = 0
	unknown := AddGap(open, Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 10, Since: 20})
	if !unknown.Write || unknown.Gaps[31].LastLost != 10 {
		t.Fatalf("joining an unnumbered gap lost the known end: %+v", unknown)
	}
	open[30].LastLost = 9
	open[30].MailboxID = "other"
	decision := AddGap(open, Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 10, Since: 20})
	if !decision.Write || len(decision.Gaps) != 32 || decision.Gaps[29] != open[30] || decision.Gaps[31].Since != 19 || decision.Gaps[31].LastLost != 10 {
		t.Fatalf("joined across mailbox identities: %+v", decision)
	}
	for i := range open {
		open[i].Kind = "went_to"
	}
	if got := AddGap(open, Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 1}); got.Write || !got.Retry || !got.LogError || got.Gaps != nil {
		t.Fatalf("loss was swallowed or a move gap was joined: %+v", got)
	}
}

func TestAJoinedGapStaysAtTheLaterMembersPlace(t *testing.T) {
	open := make([]Gap, 32)
	for i := range open {
		open[i] = Gap{Kind: "went_back", Session: "a", MailboxID: "m", Since: int64(1000 + i)}
	}
	open[3] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 4, Since: 20}
	open[10] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 19}
	open[20] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 6, Since: 50}
	open[30] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 20}
	next := Gap{Kind: "went_to", Session: "a", MailboxID: "m", Since: 2000, To: "b"}
	before := append([]Gap(nil), open...)
	got := AddGap(open, next)
	joined := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 18}
	if !got.Write || got.Retry || got.LogError || len(got.Gaps) != 32 || got.Gaps[29] != joined || got.Gaps[30] != open[31] || got.Gaps[31] != next {
		t.Fatalf("joined loss moved behind later noted gaps or reused a name: %+v", got)
	}
	if !reflect.DeepEqual(open, before) {
		t.Fatal("joining changed the open record")
	}
	if remaining := ConfirmGaps(got.Gaps, []Gap{open[20], open[30]}); len(remaining) != 32 {
		t.Fatal("an old receipt ended the joined gap")
	}
}

func TestAnOpenStartIsNotPartOfAGapsReceiptName(t *testing.T) {
	for _, openStart := range []bool{false, true} {
		open := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 8, Since: 100, OpenStart: openStart}
		saved := open
		saved.OpenStart = !openStart
		if got := ConfirmGaps([]Gap{open}, []Gap{saved}); len(got) != 0 {
			t.Fatalf("open_start changed a receipt's name: %+v", got)
		}
		got := AddGap([]Gap{open}, saved)
		if !got.Write || got.Gaps[1].Since != 101 || got.Gaps[1].OpenStart != saved.OpenStart {
			t.Fatalf("open_start hid a name collision: %+v", got)
		}
	}
}

func TestAJoinedGapKeepsEitherOpenStartAndItsKnownLostNumber(t *testing.T) {
	for _, flags := range [][2]bool{{false, false}, {false, true}, {true, false}, {true, true}} {
		open := make([]Gap, 32)
		for i := range open {
			open[i] = Gap{Kind: "went_back", Session: "a", MailboxID: "m", Since: int64(1000 + i)}
		}
		open[31] = Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 9, Since: 100, OpenStart: flags[0]}
		got := AddGap(open, Gap{Kind: "lost", Session: "a", MailboxID: "m", Since: 200, OpenStart: flags[1]})
		if !got.Write || len(got.Gaps) != 32 || got.Gaps[31].LastLost != 9 || got.Gaps[31].OpenStart != (flags[0] || flags[1]) {
			t.Fatalf("joined gap lost evidence for %v: %+v", flags, got)
		}
		if !GapAlreadyNoted(GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", LostThrough: 8, Open: got.Gaps}) {
			t.Fatalf("joined gap forgot a number already told: %+v", got)
		}
	}
}

func TestPersistedLossEvidencePreventsAnotherGapAfterRestart(t *testing.T) {
	stored := Gap{Kind: "lost", Session: "a", MailboxID: "m", LastLost: 7, Since: 100}
	for _, tc := range []struct {
		name  string
		facts GapCauseFacts
		noted bool
	}{
		{"new cause", GapCauseFacts{}, false},
		{"writing mark", GapCauseFacts{WritingWhy: "lost", WritingNoted: true}, true},
		{"unnoted writing", GapCauseFacts{WritingWhy: "lost"}, false},
		{"another writing reason", GapCauseFacts{WritingWhy: "renewal", WritingNoted: true}, false},
		{"same open loss", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, Open: []Gap{stored}}, true},
		{"lower open loss", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", LostThrough: 4, Open: []Gap{stored}}, true},
		{"newer loss", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", LostThrough: 8, Open: []Gap{stored}}, false},
		{"confirmed end", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, ConfirmedLost: []NumberRange{{1, 5}, {7, 9}}}, true},
		{"range of another store", GapCauseFacts{MailboxID: "n", RecordMailboxID: "m", LostThrough: 7, ConfirmedLost: []NumberRange{{1, 9}}}, false},
		{"place passed loss", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, Place: 9}, true},
		{"place before loss", GapCauseFacts{MailboxID: "m", RecordMailboxID: "m", LostThrough: 10, Place: 9}, false},
		{"open loss of another session", GapCauseFacts{Session: "b", MailboxID: "m", RecordMailboxID: "m", LostThrough: 7, Open: []Gap{stored}}, false},
		{"open loss of another identity", GapCauseFacts{Session: "a", MailboxID: "n", RecordMailboxID: "n", LostThrough: 7, Open: []Gap{stored}}, false},
		{"unknown loss", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", Open: []Gap{stored}}, false},
		{"fanout mailbox number", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", LostThrough: 900, Fanout: &Position{Seq: 7, LogSeq: 900}, Open: []Gap{stored}}, true},
		{"new fanout mailbox number", GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", Fanout: &Position{Seq: 8, LogSeq: 6}, Open: []Gap{stored}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 2 {
				if got := GapAlreadyNoted(tc.facts); got != tc.noted {
					t.Fatalf("got %v, want %v", got, tc.noted)
				}
			}
		})
	}
	open := []Gap{stored}
	for range 10 {
		if !GapAlreadyNoted(GapCauseFacts{Session: "a", MailboxID: "m", RecordMailboxID: "m", Fanout: &Position{Seq: 7, LogSeq: 900}, Open: open}) {
			decision := AddGap(open, stored)
			if !decision.Write {
				t.Fatalf("could not add loss: %+v", decision)
			}
			open = decision.Gaps
		}
	}
	if !reflect.DeepEqual(open, []Gap{stored}) {
		t.Fatalf("replayed cause made another name: %+v", open)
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
