package mailrules

import "testing"

func TestAHandoverIsRenewedOnceADay(t *testing.T) {
	const minute, hour = int64(60000), int64(3600000)
	now := 1000 * hour
	read := func(f PresenceFacts) HandoverRenewalFacts {
		return HandoverRenewalFacts{Leads: true, Reader: Whereabouts(f), ReaderEntry: now - 2*hour}
	}
	gone := func(entry int64) HandoverRenewalFacts {
		facts := read(PresenceFacts{})
		facts.ReaderEntry = now - entry
		return facts
	}
	present := read(PresenceFacts{Live: true})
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
		{"gone, its entry above the handover and an hour old", gone(hour), 20 * hour, 20 * hour, HandoverRenewal{Write: true}},
		{"gone, its entry above the handover and younger than an hour", gone(hour - minute), 20 * hour, 20 * hour, HandoverRenewal{}},
		{"gone, the handover a minute above its entry", gone(hour), hour - minute, hour - minute, HandoverRenewal{Write: true}},
		{"gone, the handover less than an hour above its entry", gone(30 * hour), 29*hour + 1, 40 * hour, HandoverRenewal{Write: true}},
		{"gone, the handover an hour above its entry", gone(30 * hour), 29 * hour, 40 * hour, HandoverRenewal{}},
		{"gone, a late handover", gone(50 * hour), 60 * hour, 80 * hour, HandoverRenewal{Write: true, DropTopics: true}},
		{"gone without an entry", gone(now), 60 * hour, 80 * hour, HandoverRenewal{}},
		{"leads nowhere", HandoverRenewalFacts{Reader: "there"}, 60 * hour, 80 * hour, HandoverRenewal{}},
		{"topics just under 72 hours", present, 24 * hour, 72*hour - 1, HandoverRenewal{Write: true}},
		{"topics after 72 hours", present, 24 * hour, 72 * hour, HandoverRenewal{Write: true, DropTopics: true}},
		{"written 48 hours ago", present, 48 * hour, 48 * hour, HandoverRenewal{Write: true}},
		{"written more than 48 hours ago", present, 48*hour + 1, 48*hour + 1, HandoverRenewal{Write: true, Late: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.f.Now, tc.f.LastWritten, tc.f.Since = now, now-tc.written, now-tc.since
			if got := RenewHandover(tc.f); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestTheNamesOutliveTheLastEntry(t *testing.T) {
	const minute, hour = int64(60000), int64(3600000)
	now := 1000 * hour
	for _, tc := range []struct {
		name         string
		names, entry int64
		want         bool
	}{
		{"older than the entry, 5:59", 6*hour - minute, 0, false},
		{"older than the entry, 6:00", 6 * hour, 0, true},
		{"a minute above the entry, 6:00", 6 * hour, 6*hour + minute, true},
		{"less than an hour above the entry", 6 * hour, 7*hour - 1, true},
		{"an hour above the entry", 6 * hour, 7 * hour, false},
		{"far above the entry", 20 * hour, 60 * hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := RenewNames(now, now-tc.names, now-tc.entry); got != tc.want {
				t.Fatalf("got %t, want %t", got, tc.want)
			}
		})
	}
}
