package mailrules

import "testing"

func TestMailGivenAgainMovesNoPlace(t *testing.T) {
	f := GiveAgainFacts{Now: 300000000, Session: "a", MailboxID: "m", Place: 90000, Known: true}
	got := SelectGiveAgain(f, GiveAgainRequest{Since: 1})
	if got.Status != "marked" || got.Stretch.Next != 1 || got.Stretch.To != 90000 || got.Stretch.Since != 40800000 || f.Place != 90000 {
		t.Fatalf("got %+v", got)
	}
	f.Open = got.Stretch
	f.Now++
	again := SelectGiveAgain(f, GiveAgainRequest{})
	if !again.EndsOpen || again.Stretch.GivenAt == got.Stretch.GivenAt {
		t.Fatalf("repeat did not start a new showing: %+v", again)
	}
	f.ReplacedMailbox = true
	f.OwnPlace = 80000
	if got := SelectGiveAgain(f, GiveAgainRequest{}); got.Stretch.Next != 80001 || got.Stretch.To != 90000 {
		t.Fatalf("replayed predecessor's own handled mail: %+v", got)
	}
	f.OwnPlace = f.Place
	if got := SelectGiveAgain(f, GiveAgainRequest{}); got.Status != "nothing" {
		t.Fatalf("empty interval: %+v", got)
	}
	if got := SelectGiveAgain(GiveAgainFacts{Known: true, NotKnownHere: true}, GiveAgainRequest{}); got.Status != "not_known_here" {
		t.Fatalf("unknown session: %+v", got)
	}
}

func TestAGiveAgainIsDatedAfterTheOpenShowing(t *testing.T) {
	for _, now := range []int64{300000001, 300000000, 299999999} {
		open := ReplayStretch{Session: "a", MailboxID: "m", Next: 1, To: 9, GivenAt: 300000000}
		got := SelectGiveAgain(GiveAgainFacts{Now: now, Session: "a", MailboxID: "m", Place: 9, Known: true, Open: &open}, GiveAgainRequest{})
		if got.Status != "marked" || got.Stretch == nil || got.Stretch.GivenAt != 300000001 {
			t.Fatalf("at %d the new showing shares or precedes the open one's time: %+v", now, got)
		}
		if left := AdvanceReplay(got.Stretch, []ReplayReceipt{{300000000, "a", 9}}); left == nil || left.Next != 1 {
			t.Fatalf("at %d a receipt of the earlier showing ended the new one: %+v", now, left)
		}
	}
}

func TestAGiveAgainIsDatedAfterAFinishedShowing(t *testing.T) {
	facts := GiveAgainFacts{Now: 300000000, Session: "a", MailboxID: "m", Place: 9, Known: true}
	first := SelectGiveAgain(facts, GiveAgainRequest{})
	if first.Stretch == nil || first.Stretch.GivenAt != 300000000 {
		t.Fatalf("the first showing was not dated now: %+v", first)
	}
	facts.Open = AdvanceReplay(first.Stretch, []ReplayReceipt{{300000000, "a", 9}})
	if facts.Open != nil {
		t.Fatalf("the receipt did not finish the first showing: %+v", facts.Open)
	}
	facts.LastGivenAt = first.Stretch.GivenAt
	for _, tc := range []struct{ now, want int64 }{{299999999, 300000001}, {300000000, 300000001}, {300000001, 300000001}, {300000002, 300000002}} {
		facts.Now = tc.now
		got := SelectGiveAgain(facts, GiveAgainRequest{})
		if got.Status != "marked" || got.EndsOpen || got.Stretch == nil || got.Stretch.GivenAt != tc.want {
			t.Fatalf("at %d the new showing shares or precedes the finished one's time: %+v", tc.now, got)
		}
		if left := AdvanceReplay(got.Stretch, []ReplayReceipt{{300000000, "a", 9}}); left == nil || left.Next != 1 {
			t.Fatalf("at %d a receipt of the finished showing ended the new one: %+v", tc.now, left)
		}
	}
}

func TestALateCopysReceiptMovesNoShowing(t *testing.T) {
	late := ReplayReceipt{GivenAt: NextGivenAt(300000000, 0), Session: "a", Seq: 5}
	marked := SelectGiveAgain(GiveAgainFacts{Now: 300000000, Session: "a", MailboxID: "m", Place: 9, Known: true, LastGivenAt: late.GivenAt}, GiveAgainRequest{})
	next := ReplayReceipt{GivenAt: NextGivenAt(300000000, marked.Stretch.GivenAt), Session: "a", Seq: 6}
	got := ApplyReceipt(ReceiptFacts{MailboxID: "m", ContextID: "c", GivenAgain: marked.Stretch, Late: []ReplayReceipt{late, next}}, Receipt{MailboxID: "m", ContextID: "c", GivenAgain: []ReplayReceipt{late, next}})
	if got.GivenAgain == nil || got.GivenAgain.Next != 1 || len(got.Late) != 0 {
		t.Fatalf("a late copy's receipt moved the showing: %+v", got)
	}
}

func TestAReplayReceiptEndsOnlyItsShowing(t *testing.T) {
	open := &ReplayStretch{Session: "a", Next: 4, To: 5, GivenAt: 100}
	if got := AdvanceReplay(open, []ReplayReceipt{{99, "a", 4}, {100, "other", 4}, {100, "a", 3}, {100, "a", 6}}); got == nil || got.Next != 4 {
		t.Fatalf("unrelated receipt advanced: %+v", got)
	}
	got := AdvanceReplay(open, []ReplayReceipt{{100, "a", 5}, {100, "a", 4}})
	if got != nil || open.Next != 4 {
		t.Fatalf("whole receipt did not finish without mutating facts: %+v", got)
	}
}

func TestReplayReceiptsAdvanceAcrossSparseMailboxNumbers(t *testing.T) {
	open := &ReplayStretch{Session: "a", MailboxID: "m", Next: 4, To: 6, GivenAt: 100}
	if got := AdvanceReplay(open, nil); got == nil || got.Next != 4 {
		t.Fatalf("an outstanding lower copy was passed: %+v", got)
	}
	first := AdvanceReplay(open, []ReplayReceipt{{100, "a", 4}})
	if first == nil || first.Next != 5 || open.Next != 4 {
		t.Fatalf("first sparse copy: %+v; facts %+v", first, open)
	}
	if got := AdvanceReplay(first, []ReplayReceipt{{100, "a", 6}}); got != nil {
		t.Fatalf("receipt for the last sparse copy left a phantom copy: %+v", got)
	}
	for _, receipts := range [][]ReplayReceipt{
		{{100, "a", 4}, {100, "a", 6}},
		{{100, "a", 6}, {100, "a", 4}},
		{{100, "a", 6}},
	} {
		if got := AdvanceReplay(open, receipts); got != nil {
			t.Fatalf("settled prefix %v did not finish: %+v", receipts, got)
		}
	}
}

func TestSparseReplayReceiptsPassThroughApplyReceipt(t *testing.T) {
	facts := ReceiptFacts{MailboxID: "m", ContextID: "c", GivenAgain: &ReplayStretch{Session: "a", MailboxID: "m", Next: 4, To: 6, GivenAt: 100}}
	got := ApplyReceipt(facts, Receipt{MailboxID: "m", ContextID: "c", GivenAgain: []ReplayReceipt{{100, "a", 4}, {100, "a", 6}}})
	if got.Status != "stored" || got.GivenAgain != nil || facts.GivenAgain.Next != 4 {
		t.Fatalf("sparse confirmations did not close the stored stretch: %+v", got)
	}
}

func TestReplayJudgesEachCopyNow(t *testing.T) {
	stretch := ReplayStretch{Next: 1, To: 9, Since: 10, GivenAt: 1}
	for _, tc := range []struct {
		name string
		copy ReplayCopyFacts
		want string
	}{
		{"message", ReplayCopyFacts{Seq: 1, LogAt: 10, State: "present", Visibility: "allow"}, "copy"},
		{"old", ReplayCopyFacts{Seq: 1, LogAt: 9, State: "present"}, "skip"},
		{"ended", ReplayCopyFacts{Seq: 1, State: "ended"}, "skip"},
		{"absent on all three servers", ReplayCopyFacts{Seq: 1, State: "absent"}, "skip"},
		{"unanswered copy of an old showing", ReplayCopyFacts{Seq: 1, LogAt: 1, State: "unanswered", Visibility: "allow"}, "later"},
		{"hidden", ReplayCopyFacts{Seq: 1, LogAt: 10, Visibility: "deny"}, "skip"},
		{"unread right", ReplayCopyFacts{Seq: 1, LogAt: 10, State: "present"}, "later"},
		{"unread copy without time", ReplayCopyFacts{Seq: 1, State: "unread"}, "later"},
		{"unread copy with old time", ReplayCopyFacts{Seq: 1, LogAt: 9, State: "unread", Visibility: "allow"}, "later"},
		{"present copy without time", ReplayCopyFacts{Seq: 1, State: "present", Visibility: "allow"}, "later"},
		{"outside", ReplayCopyFacts{Seq: 10, State: "unread"}, "outside"},
		{"daemon", ReplayCopyFacts{Seq: 1, LogAt: 10, Daemon: true}, "skip"},
		{"project removed", ReplayCopyFacts{Seq: 1, LogAt: 10, Kind: "project_removed"}, "skip"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := JudgeReplayCopy(stretch, tc.copy); got != tc.want {
				t.Fatalf("got %s", got)
			}
		})
	}
}
