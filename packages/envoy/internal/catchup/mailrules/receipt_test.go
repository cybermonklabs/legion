package mailrules

import (
	"testing"
)

func TestAReceiptMovesThePlaceOnceAndForward(t *testing.T) {
	for _, tc := range []struct {
		name     string
		old, ask Position
		rights   bool
		want     Position
	}{
		{"forward", Position{3, "l", 7}, Position{5, "l", 9}, true, Position{5, "l", 9}},
		{"repeat", Position{5, "l", 9}, Position{5, "l", 9}, true, Position{5, "l", 9}},
		{"late", Position{5, "l", 9}, Position{3, "l", 7}, true, Position{5, "l", 9}},
		{"old rights", Position{3, "l", 7}, Position{5, "l", 9}, false, Position{3, "l", 7}},
		{"other log", Position{3, "new", 7}, Position{5, "old", 4}, true, Position{5, "old", 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := ReceiptFacts{MailboxID: "m", LogID: "l", ContextID: "new", Mailboxes: []ReceiptMailbox{{Session: "a", Place: tc.old, Newest: 10, Read: true}}}
			context := "old"
			if tc.rights {
				context = "new"
			}
			got := ApplyReceipt(f, Receipt{MailboxID: "m", ContextID: context, Places: []MailboxPlace{{"a", tc.ask}}})
			if got.Status != "stored" || got.Mailboxes[0].Place != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
	f := ReceiptFacts{MailboxID: "m", LogID: "l", ContextID: "c", Mailboxes: []ReceiptMailbox{{Session: "old", Place: Position{3, "l", 5}, OthersPlace: Position{4, "l", 6}, Newest: 10, Read: true, Replaced: true}, {Session: "gone", Place: Position{2, "l", 3}, Newest: 2}}}
	got := ApplyReceipt(f, Receipt{MailboxID: "m", ContextID: "c", Places: []MailboxPlace{{"old", Position{8, "l", 9}}, {"gone", Position{99, "l", 99}}}})
	if got.Status != "stored" || got.Mailboxes[0].Place.Seq != 3 || got.Mailboxes[0].OthersPlace.Seq != 8 || len(got.Places) != 1 || got.Places[0].Position.Seq != 8 {
		t.Fatalf("replaced mailbox: %+v", got)
	}
	if f.Mailboxes[0].OthersPlace.Seq != 4 {
		t.Fatal("changed facts")
	}
}

func TestAReceiptAboveTheNewestCopyIsRefused(t *testing.T) {
	f := ReceiptFacts{MailboxID: "m", ContextID: "c", Mailboxes: []ReceiptMailbox{{Session: "a", Newest: 5, Read: true}, {Session: "b", Newest: 8, Read: true}}}
	got := ApplyReceipt(f, Receipt{MailboxID: "m", ContextID: "c", Places: []MailboxPlace{{"a", Position{4, "l", 4}}, {"b", Position{9, "l", 9}}}, Handled: &Handled{"l", 9, "id"}})
	if got.Status != "unavailable" || got.Handled != nil || got.Mailboxes != nil {
		t.Fatalf("partial receipt: %+v", got)
	}
	got = ApplyReceipt(f, Receipt{MailboxID: "other"})
	if got.Status != "other_mailbox" {
		t.Fatalf("wrong identity: %+v", got)
	}
	f.ContextID = "new"
	got = ApplyReceipt(f, Receipt{MailboxID: "m", ContextID: "old", Places: []MailboxPlace{{"a", Position{99, "l", 99}}}, Handled: &Handled{"l", 99, "id"}})
	if got.Status != "stored" || got.Handled == nil || got.Mailboxes[0].Place.Seq != 0 {
		t.Fatalf("obsolete place refused independent confirmation: %+v", got)
	}
}

func TestHandledNeverGoesBack(t *testing.T) {
	for _, tc := range []struct {
		name      string
		old, next Handled
		want      Handled
	}{
		{"forward", Handled{"l", 4, "a"}, Handled{"l", 5, "b"}, Handled{"l", 5, "b"}},
		{"late", Handled{"l", 5, "b"}, Handled{"l", 4, "a"}, Handled{"l", 5, "b"}},
		{"same", Handled{"l", 5, "b"}, Handled{"l", 5, "other"}, Handled{"l", 5, "b"}},
		{"current replaces old", Handled{"old", 99, "a"}, Handled{"l", 1, "b"}, Handled{"l", 1, "b"}},
		{"old cannot replace current", Handled{"l", 1, "b"}, Handled{"old", 99, "a"}, Handled{"l", 1, "b"}},
		{"unrelated old logs", Handled{"old", 4, "a"}, Handled{"older", 99, "b"}, Handled{"old", 4, "a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := AdvanceHandled(&tc.old, &tc.next, "l")
			if got == nil || *got != tc.want {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	f := ReceiptFacts{MailboxID: "m", ContextID: "new", LogID: "l", Gaps: []Gap{gap}, GivenAgain: &ReplayStretch{Session: "a", Next: 4, To: 5, GivenAt: 100}}
	got := ApplyReceipt(f, Receipt{MailboxID: "m", ContextID: "old", Handled: &Handled{"l", 8, "id"}, Gaps: gapReceipts(gap), GivenAgain: []ReplayReceipt{{100, "a", 4}}})
	if got.Handled == nil || got.Handled.LogSeq != 8 || len(got.Gaps) != 0 || got.GivenAgain == nil || got.GivenAgain.Next != 5 {
		t.Fatalf("old-rights receipt lost non-place effects: %+v", got)
	}
}
