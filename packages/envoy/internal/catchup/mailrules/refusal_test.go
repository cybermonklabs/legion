package mailrules

import "testing"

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
		base.Reservations[i] = RefusalReservation{uint64(i + 20), "old"}
	}
	if got := JudgeRefusal(base, "m", 8, "id"); got.Status != "later" {
		t.Fatalf("exceeded bound: %+v", got)
	}
	if got := JudgeRefusal(base, "wrong", 8, "id"); got.Status != "other_mailbox" {
		t.Fatalf("wrong identity: %+v", got)
	}
	base.Reservations = append(base.Reservations[:255], RefusalReservation{8, "saved"})
	if got := JudgeRefusal(base, "m", 8, "id"); got.Notice != "saved" || got.Status != "reserved" {
		t.Fatalf("full repeat: %+v", got)
	}
}
