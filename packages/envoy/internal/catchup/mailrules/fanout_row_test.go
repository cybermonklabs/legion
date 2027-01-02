package mailrules

import "testing"

// FanoutRowFacts holds what fan-out has when it reads Next: its row for the session, the first place
// of its slice, whether Next rests on another list, and whether the mailbox holds an entry of the session.
type FanoutRowFacts struct {
	RowLogID, RowID       string
	Began                 LogPosition
	Next                  ListEntry
	RestsOn, MailboxHolds bool
}

// ListPredecessorLost is fan-out's rule, which the models of the lists need and no rule of the service calls.
func ListPredecessorLost(f FanoutRowFacts) bool {
	if f.RowID != "" {
		return f.RowLogID == f.Next.LogID && f.RowID != f.Next.WriteID && f.RowID != f.Next.BeforeID
	}
	first := f.Next.Kind == "list" && f.Next.BeforeID == "" && f.Next.FirstNumber == 0 && f.Next.FirstWrite == "" && !f.RestsOn
	if first && !f.MailboxHolds {
		return false
	}
	return f.Began.LogID != f.Next.LogID || f.Next.Before >= f.Began.LogSeq
}

func TestAMissingFanoutRowIsLostUnlessTheSessionIsNewOrTheSliceBeganLater(t *testing.T) {
	first := ListEntry{LogID: "l", WriteID: "initial", Kind: "list"}
	next := ListEntry{LogID: "l", WriteID: "next", Before: 20, BeforeID: "before", Kind: "list"}
	renewal := ListEntry{LogID: "l", FirstNumber: 5, WriteID: "renewal", FirstWrite: "first", Before: 20, BeforeID: "before", Kind: "list"}
	for _, tc := range []struct {
		name                  string
		began                 LogPosition
		next                  ListEntry
		restsOn, mailboxHolds bool
		want                  bool
	}{
		{name: "the_entry_before_above_began", began: LogPosition{"l", 19}, next: next, want: true},
		{name: "the_entry_before_at_began", began: LogPosition{"l", 20}, next: next, want: true},
		{name: "the_entry_before_below_began", began: LogPosition{"l", 21}, next: next},
		{name: "began_missing", next: next, want: true},
		{name: "began_unread_in_the_current_log", began: LogPosition{"l", 0}, next: next, want: true},
		{name: "began_in_another_log", began: LogPosition{"old", 21}, next: next, want: true},
		{name: "a_renewal_first_written_below_began", began: LogPosition{"l", 20}, next: renewal, want: true},
		{name: "a_renewal_of_an_entry_below_began", began: LogPosition{"l", 21}, next: renewal},
		{name: "a_first_list_after_began", began: LogPosition{"l", 1}, next: first},
		{name: "a_first_list_with_began_missing", next: first},
		{name: "a_first_list_that_rests_on_another", next: first, restsOn: true, want: true},
		{name: "a_list_with_a_first_number_alone", next: ListEntry{LogID: "l", WriteID: "again", FirstNumber: 10, Kind: "list"}, want: true},
		{name: "a_list_with_a_first_writing_alone_under_a_new_log", began: LogPosition{"old", 1}, next: ListEntry{LogID: "l", WriteID: "again", FirstWrite: "first", Kind: "list"}, want: true},
		{name: "an_end_without_an_entry_before", next: ListEntry{LogID: "l", WriteID: "end", Kind: "session_end"}, want: true},
		{name: "a_handover_without_an_entry_before", next: ListEntry{LogID: "l", WriteID: "handover", Kind: "handover"}, want: true},
		{name: "a_first_list_beside_a_copy", began: LogPosition{"l", 1}, next: first, mailboxHolds: true},
		{name: "a_first_list_beside_a_copy_with_began_in_another_log", began: LogPosition{"old", 1}, next: first, mailboxHolds: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ListPredecessorLost(FanoutRowFacts{Began: tc.began, Next: tc.next, RestsOn: tc.restsOn, MailboxHolds: tc.mailboxHolds}); got != tc.want {
				t.Fatalf("%+v: %v", tc, got)
			}
		})
	}
}
