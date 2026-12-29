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

func TestAReplayReceiptEndsOnlyItsShowing(t *testing.T) {
	open := &ReplayStretch{Session: "a", Next: 4, To: 5, GivenAt: 100}
	if got := AdvanceReplay(open, []ReplayReceipt{{99, "a", 4}, {100, "other", 4}, {100, "a", 5}}); got == nil || got.Next != 4 {
		t.Fatalf("unrelated receipt advanced: %+v", got)
	}
	got := AdvanceReplay(open, []ReplayReceipt{{100, "a", 5}, {100, "a", 4}})
	if got != nil || open.Next != 4 {
		t.Fatalf("whole receipt did not finish without mutating facts: %+v", got)
	}
}

func TestReplayJudgesEachCopyNow(t *testing.T) {
	stretch := ReplayStretch{Next: 1, To: 9, Since: 10}
	for _, tc := range []struct {
		name string
		copy ReplayCopyFacts
		want string
	}{
		{"message", ReplayCopyFacts{Seq: 1, LogAt: 10, State: "present", Visibility: "allow"}, "copy"},
		{"old", ReplayCopyFacts{Seq: 1, LogAt: 9}, "skip"},
		{"ended", ReplayCopyFacts{Seq: 1, State: "ended"}, "skip"},
		{"hidden", ReplayCopyFacts{Seq: 1, LogAt: 10, Visibility: "deny"}, "skip"},
		{"unread right", ReplayCopyFacts{Seq: 1, LogAt: 10, State: "present"}, "later"},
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
