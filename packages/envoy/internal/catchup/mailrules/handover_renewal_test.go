package mailrules

import "testing"

func TestAHandoverIsRenewedOnceADay(t *testing.T) {
	t.Parallel()
	const minute, hour = int64(60000), int64(3600000)
	now := 1000 * hour
	read := func(f PresenceFacts) HandoverRenewalFacts {
		return HandoverRenewalFacts{Leads: true, Reader: Whereabouts(f)}
	}
	present, stands := read(PresenceFacts{Live: true}), read(PresenceFacts{})
	stands.ReaderStands = true
	for _, tc := range []struct {
		name           string
		f              HandoverRenewalFacts
		written, since int64
		want           HandoverRenewal
	}{
		{"present, 23:59", present, 24*hour - minute, 100 * hour, HandoverRenewal{}},
		{"present, 24:00", present, 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"its presence is unread, 23:59", read(PresenceFacts{Unread: true}), 24*hour - minute, 100 * hour, HandoverRenewal{}},
		{"its presence is unread, 24:00", read(PresenceFacts{Unread: true}), 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"gone, its entry stands, 23:59", stands, 24*hour - minute, 100 * hour, HandoverRenewal{}},
		{"gone, its entry stands, 24:00", stands, 24 * hour, 24 * hour, HandoverRenewal{Write: true}},
		{"gone, its entry stands, more than 48 hours ago", stands, 48*hour + 1, 48*hour + 1, HandoverRenewal{Write: true, Old: true}},
		{"gone, its entry has ended", read(PresenceFacts{}), 60 * hour, 80 * hour, HandoverRenewal{}},
		{"leads nowhere", HandoverRenewalFacts{Reader: "there"}, 60 * hour, 80 * hour, HandoverRenewal{}},
		{"topics just under 72 hours", present, 24 * hour, 72*hour - 1, HandoverRenewal{Write: true}},
		{"topics after 72 hours", present, 24 * hour, 72 * hour, HandoverRenewal{Write: true, DropTopics: true}},
		{"written 48 hours ago", present, 48 * hour, 48 * hour, HandoverRenewal{Write: true}},
		{"written more than 48 hours ago", present, 48*hour + 1, 48*hour + 1, HandoverRenewal{Write: true, Old: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Now, tc.f.LastWritten, tc.f.Since = now, now-tc.written, now-tc.since
			if got := RenewHandover(tc.f); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
