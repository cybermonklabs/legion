package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func TestARefusalTellsTheSender(t *testing.T) {
	base := RefusalFacts{MailboxID: "m", Session: "a", Read: true, Place: 3, Newest: 9, CopySession: "a", CopyState: "present", Visibility: "allow"}
	for _, tc := range []struct {
		name   string
		seq    uint64
		change func(*RefusalFacts)
		status string
	}{
		{"at place", 3, nil, "not_here"},
		{"old", 2, nil, "not_here"},
		{"above row", 10, nil, "later"},
		{"foreign mailbox", 8, func(f *RefusalFacts) { f.Read = false }, "not_here"},
		{"read needed", 8, func(f *RefusalFacts) { f.CopyState = "unread" }, "read"},
		{"ended", 8, func(f *RefusalFacts) { f.CopyState = "ended" }, "not_here"},
		{"unknown copy", 8, func(f *RefusalFacts) { f.CopyState = "later" }, "later"},
		{"other session", 8, func(f *RefusalFacts) { f.CopySession = "b" }, "not_here"},
		{"hidden", 8, func(f *RefusalFacts) { f.Visibility = "deny" }, "not_here"},
		{"unknown right", 8, func(f *RefusalFacts) { f.Visibility = "wait" }, "later"},
		{"refuse", 8, nil, "reserve"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			if tc.change != nil {
				tc.change(&f)
			}
			got := JudgeRefusal(f, "m", tc.seq, "0123456789abcdef0123456789abcdef")
			if got.Status != tc.status {
				t.Fatalf("got %+v, want %s", got, tc.status)
			}
		})
	}
	first := JudgeRefusal(base, "m", 8, "0123456789abcdef0123456789abcdef")
	if first.Notice != "0123456789abcdef0123456789abcdef" || len(first.Reservations) != 1 {
		t.Fatalf("reservation: %+v", first)
	}
	base.Reservations = first.Reservations
	repeat := JudgeRefusal(base, "m", 8, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if repeat.Notice != first.Notice || repeat.Status != "reserved" || len(repeat.Reservations) != 1 {
		t.Fatalf("repeat changed notice: %+v", repeat)
	}
	base.Reservations = make([]RefusalReservation, 256)
	for i := range base.Reservations {
		base.Reservations[i] = RefusalReservation{Seq: uint64(i + 20), Notice: "old"}
	}
	if got := JudgeRefusal(base, "m", 8, "id"); got.Status != "full" || got.Reservations != nil {
		t.Fatalf("exceeded bound: %+v", got)
	}
	unread := base
	unread.CopyState = "unread"
	if got := JudgeRefusal(unread, "m", 8, ""); got.Status != "full" {
		t.Fatalf("the copy is read for a record without room: %+v", got)
	}
	if got := JudgeRefusal(base, "wrong", 8, "id"); got.Status != "other_mailbox" {
		t.Fatalf("wrong identity: %+v", got)
	}
	unread.Reservations = base.Reservations[:255]
	if got := JudgeRefusal(unread, "m", 8, ""); got.Status != "read" {
		t.Fatalf("a record has room for 256 numbers: %+v", got)
	}
	base.Reservations = append(base.Reservations[:255], RefusalReservation{Seq: 8, Notice: "saved"})
	if got := JudgeRefusal(base, "m", 8, "id"); got.Notice != "saved" || got.Status != "reserved" {
		t.Fatalf("full repeat: %+v", got)
	}
}

func TestARefusalThatIsToldNeedsNoSecondWrite(t *testing.T) {
	t.Parallel()
	facts := RefusalFacts{MailboxID: "m", Session: "a", Read: true, Place: 3, Newest: 9, CopyState: "unread", Reservations: []RefusalReservation{{Seq: 7, Notice: "seven", Told: true}, {Seq: 8, Notice: "eight"}}}
	for _, tc := range []struct {
		seq  uint64
		want RefusalDecision
	}{
		{7, RefusalDecision{Status: "refused"}},
		{8, RefusalDecision{Status: "reserved", Notice: "eight", Reservations: facts.Reservations}},
		{9, RefusalDecision{Status: "read"}},
	} {
		if got := JudgeRefusal(facts, "m", tc.seq, "another"); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("copy %d: got %+v, want %+v", tc.seq, got, tc.want)
		}
	}
	facts.Place = 7
	if got := JudgeRefusal(facts, "m", 7, "another"); got.Status != "not_here" {
		t.Fatalf("a copy at the place: %+v", got)
	}
}

func TestASavedRefusalIsJudgedByItsCopyAgain(t *testing.T) {
	t.Parallel()
	saved := []RefusalReservation{{Seq: 7, Notice: "seven"}, {Seq: 8, Notice: "eight"}}
	for _, tc := range []struct{ state, visibility, want string }{
		{"unread", "", "reserved"},
		{"present", "allow", "reserved"},
		{"present", "deny", "not_here"},
		{"present", "", "later"},
		{"ended", "", "not_here"},
		{"", "", "later"},
	} {
		got := JudgeRefusal(RefusalFacts{
			MailboxID: "m", Session: "a", Read: true, Place: 3, Newest: 9, CopySession: "a", CopyState: tc.state, Visibility: tc.visibility, Reservations: saved,
		}, "m", 7, "another")
		if got.Status != tc.want || got.Status == "reserved" && (got.Notice != "seven" || !slices.Equal(got.Reservations, saved)) {
			t.Errorf("a copy that is %q and %q: got %+v, want %s", tc.state, tc.visibility, got, tc.want)
		}
	}
	told := TellRefusal(saved, 7)
	if want := []RefusalReservation{{Seq: 7, Notice: "seven", Told: true}, {Seq: 8, Notice: "eight"}}; !slices.Equal(told, want) || saved[0].Told {
		t.Fatalf("got %+v of %+v", told, saved)
	}
}
