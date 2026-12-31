package mailrules

import "testing"

func TestAHandoverIsRenewedOnceADay(t *testing.T) {
	const hour = int64(3600000)
	now := 1000 * hour
	read := func(f PresenceFacts) HandoverRenewalFacts {
		return HandoverRenewalFacts{Leads: true, Reader: Whereabouts(f)}
	}
	present, marked, unread := read(PresenceFacts{Live: true}), read(PresenceFacts{Mark: "standing"}), read(PresenceFacts{Mark: "unknown"})
	for _, tc := range []struct {
		name           string
		f              HandoverRenewalFacts
		written, since int64
		want           HandoverRenewal
	}{
		{"present, 23:59", present, 24*hour - 60000, 100 * hour, HandoverRenewal{}},
		{"present, 24:00", present, 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"marked, 23:59", marked, 24*hour - 60000, 24 * hour, HandoverRenewal{}},
		{"marked, 24:00", marked, 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"its mark is unread, 24:00", unread, 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"its presence is unread, 24:00", read(PresenceFacts{Unread: true}), 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"gone", read(PresenceFacts{}), 60 * hour, 80 * hour, HandoverRenewal{}},
		{"leads nowhere", HandoverRenewalFacts{Reader: "there"}, 60 * hour, 80 * hour, HandoverRenewal{}},
		{"topics just under 72 hours", present, 24 * hour, 72*hour - 1, HandoverRenewal{Write: true}},
		{"topics after 72 hours", present, 24 * hour, 72 * hour, HandoverRenewal{Write: true, DropTopics: true}},
		{"topics of a marked reader's handover", marked, 24 * hour, 96 * hour, HandoverRenewal{Write: true, DropTopics: true}},
		{"written 48 hours ago", present, 48 * hour, 48 * hour, HandoverRenewal{Write: true}},
		{"written more than 48 hours ago", present, 48*hour + 1, 48*hour + 1, HandoverRenewal{Write: true, Old: true}},
		{"more than 48 hours ago, and marked", marked, 48*hour + 1, 48*hour + 1, HandoverRenewal{Write: true, Old: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Now, tc.f.LastWritten, tc.f.Since = now, now-tc.written, now-tc.since
			if got := RenewHandover(tc.f); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
