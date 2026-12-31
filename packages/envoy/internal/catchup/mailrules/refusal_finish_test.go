package mailrules

import "testing"

func TestRefusalWaitsForItsRecordAndNotice(t *testing.T) {
	for _, tc := range []struct{ record, notice, want string }{{"", "", "later"}, {"saved", "", "later"}, {"saved", "other", "later"}, {"saved", "saved", "refused"}} {
		got := FinishRefusal(RefusalWrites{Reservation: RefusalReservation{Seq: 9, Notice: "saved"}, DeadLetterNotice: tc.record, SenderNotice: tc.notice})
		if got != tc.want {
			t.Fatalf("record %q, notice %q: got %s", tc.record, tc.notice, got)
		}
	}
}
