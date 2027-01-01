package fanoutcmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/envoy/internal/fanout/signkey"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

var hubNames = []string{"n1", "n2", "n3"}

func at(t *testing.T, value string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value)
	require.NoError(t, err)
	return parsed
}

func TestWhatThreeServersProveOfANote(t *testing.T) {
	t.Parallel()
	hubTime := at(t, "2026-12-30T10:00:00Z")
	stored, old := hubTime.Add(-time.Hour), hubTime.Add(-80*time.Hour)
	present := signkey.Identities{LogStream: "log", LogID: "log.one", MailboxID: "mail.one", CopiedAt: hubTime}
	const noServer = "no server has the noted messages, so the way on is a recovery without a restore, under new identities"

	message := native.FanoutSign{Store: "log.one", Seq: 9, StoredAt: uint64(stored.UnixMilli())}
	right := signkey.Shown{First: 1, Standing: &signkey.Message{StoredAt: stored}}
	other := signkey.Shown{First: 1, Standing: &signkey.Message{StoredAt: stored.Add(time.Second)}}
	none := signkey.Shown{First: 1}

	aged := native.FanoutSign{Store: "log.one", Seq: 9, StoredAt: uint64(old.UnixMilli())}
	passed := signkey.Shown{First: 20}
	stands := signkey.Shown{First: 9, Standing: &signkey.Message{StoredAt: old}}

	sum := signkey.Sum(0).With(8, stored.UnixNano()).With(9, stored.UnixNano())
	place := native.FanoutSign{Store: "log.one", Seq: 9, StoredAt: uint64(stored.UnixMilli()), LookSum: sum.String(), LookSeq: 7, LookAt: uint64(stored.UnixMilli())}
	stretch := right
	stretch.Start, stretch.Sum = right.Standing, sum
	gap := stretch
	gap.Sum = signkey.Sum(0).With(9, stored.UnixNano())

	entry := native.FanoutSign{Store: "mail.one", Seq: 3, PublicationDigest: "the id", StoredAt: uint64(stored.UnixMilli())}
	entryShown := signkey.Shown{First: 1, Standing: &signkey.Message{Header: map[string][]string{native.HeaderMessageID: {"the id"}}, StoredAt: stored.Add(time.Minute)}}
	otherEntry := signkey.Shown{First: 1, Standing: &signkey.Message{Header: map[string][]string{native.HeaderMessageID: {"another"}}, StoredAt: stored}}

	earlier := message
	earlier.Store = "log.before"

	for _, c := range []struct {
		name    string
		sign    native.FanoutSign
		shown   map[string]signkey.Shown
		lacking []string
		store   signkey.Store
		stays   string
	}{
		{"all-right", message, map[string]signkey.Shown{"n1": right, "n2": right, "n3": right}, nil, signkey.Log, ""},
		{"all-ended-by-age", aged, map[string]signkey.Shown{"n1": passed, "n2": passed, "n3": passed}, nil, signkey.Log, ""},
		{"one-wrong", message, map[string]signkey.Shown{"n1": right, "n2": other, "n3": right}, nil, signkey.Log, "the noted messages are not at n2"},
		{"one-without-a-message", message, map[string]signkey.Shown{"n1": right, "n2": right, "n3": none}, nil, signkey.Log, "the noted messages are not at n3"},
		{"one-silent", message, map[string]signkey.Shown{"n1": right, "n3": right}, nil, signkey.Log, "nothing is known of n2"},
		{"one-wrong-and-one-silent", message, map[string]signkey.Shown{"n1": right, "n3": other}, nil, signkey.Log, "the noted messages are not at n3, and nothing is known of n2"},
		{"right-and-ended-mixed", aged, map[string]signkey.Shown{"n1": stands, "n2": passed, "n3": passed}, nil, signkey.Log, "its messages ended by age at some servers alone, so run the command again"},
		{"all-wrong", message, map[string]signkey.Shown{"n1": other, "n2": none, "n3": other}, nil, signkey.Log, noServer},
		{"all-silent", message, nil, nil, signkey.Log, "nothing is known of n1, n2, n3"},
		{"earlier-identity", earlier, nil, nil, signkey.Earlier, "nothing is known of n1, n2, n3"},
		{"stored-place", place, map[string]signkey.Shown{"n1": stretch, "n2": stretch, "n3": stretch}, nil, signkey.Log, ""},
		{"stored-place-with-a-gap", place, map[string]signkey.Shown{"n1": stretch, "n2": gap, "n3": stretch}, nil, signkey.Log, "the noted messages are not at n2"},
		{"mailbox-entry", entry, map[string]signkey.Shown{"n1": entryShown, "n2": entryShown, "n3": entryShown}, nil, signkey.Mailboxes, ""},
		{"another-mailbox-entry", entry, map[string]signkey.Shown{"n1": entryShown, "n2": entryShown, "n3": otherEntry}, nil, signkey.Mailboxes, "the noted messages are not at n3"},
		{"server-named-in-an-entry", message, map[string]signkey.Shown{"n1": right, "n3": right}, []string{"person.n2"}, signkey.Log, "envoy-lacking-servers has the entry person.n2"},
		{"entry-without-a-server", message, map[string]signkey.Shown{"n1": right, "n2": right, "n3": right}, []string{"backup.log"}, signkey.Log, "envoy-lacking-servers has the entry backup.log"},
	} {
		t.Run(c.name, func(t *testing.T) {
			n := note{sign: c.sign, store: present.StoreOf(c.sign, hubTime.Add(-time.Minute)), answers: map[string]signkey.Answer{}}
			require.Equal(t, c.store, n.store)
			for server, shown := range c.shown {
				shown.At = hubTime
				n.answers[server] = signkey.Judge(n.store, n.sign, shown)
			}
			require.Equal(t, c.stays, n.stays(hubNames, c.lacking))
		})
	}

	two := note{answers: map[string]signkey.Answer{"n1": signkey.Right, "n2": signkey.Right}}
	require.Equal(t, "the check needs 3 servers, and the hub declares 2", two.stays(hubNames[:2], nil))
}

func TestWhenTurnsOfTheLeadMayStart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, now, freezeEnds string
		fit                   bool
	}{
		{"as-the-day-begins", "2026-12-30T08:00:00Z", "", true},
		{"before-it-begins", "2026-12-30T07:59:59Z", "", false},
		{"ends-in-time", "2026-12-30T01:29:59Z", "", true},
		{"ends-too-late", "2026-12-30T01:30:00Z", "", false},
		{"across-midnight", "2026-12-29T23:50:00Z", "", true},
		{"in-another-zone", "2026-12-30T03:00:00-08:00", "", true},
		{"at-night", "2026-12-30T04:00:00Z", "", false},
		{"at-night-in-a-freeze", "2026-12-30T04:00:00Z", "2026-12-30T04:30:01Z", true},
		{"at-night-as-a-freeze-ends", "2026-12-30T04:00:00Z", "2026-12-30T04:30:00Z", false},
		{"at-night-after-a-freeze", "2026-12-30T04:00:00Z", "2026-12-30T03:00:00Z", false},
		{"freeze-ends-by-day", "2026-12-30T07:50:00Z", "2026-12-30T08:05:00Z", true},
		{"freeze-ends-before-the-day", "2026-12-30T07:40:00Z", "2026-12-30T07:55:00Z", false},
		{"freeze-ends-as-the-night-begins", "2026-12-30T01:45:00Z", "2026-12-30T01:55:00Z", false},
		{"by-day-after-a-freeze", "2026-12-30T10:00:00Z", "2026-12-30T03:00:00Z", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			var freezeEnds time.Time
			if c.freezeEnds != "" {
				freezeEnds = at(t, c.freezeEnds)
			}
			require.Equal(t, c.fit, turnsFit(at(t, c.now), freezeEnds))
		})
	}
}

func TestWhichEntriesCountForWhichServers(t *testing.T) {
	t.Parallel()
	log := &side{servers: []string{"log-0", "log-1", "log-2"}, sets: []topology.ServerSet{topology.LogServers}}
	mail := &side{servers: []string{"mail-0", "mail-1", "mail-2"}, sets: []topology.ServerSet{topology.NativeServers}}
	one := &side{servers: log.servers, sets: []topology.ServerSet{topology.LogServers, topology.NativeServers}}
	stand := map[string]topology.LackingEntry{
		ownEntry:        {By: topology.ByCompare},
		"person.log-1":  {By: topology.ByPerson, Server: "log-1"},
		"compare.mail":  {By: topology.ByCompare, Server: "mail-2", Stores: []string{"ENVOY_MAILBOXES"}},
		"backup.log":    {By: topology.ByBackup, Stores: []string{"ENVOY_NOTIFICATIONS"}},
		"backup.mail":   {By: topology.ByBackup, Stores: []string{"KV_envoy_fanout"}},
		"backup.nobody": {By: topology.ByBackup, Stores: []string{"A_STORE_THAT_NOBODY_KNOWS"}},
		"compare.run":   {By: topology.ByCompare},
	}
	for _, c := range []struct {
		name        string
		side        *side
		keys, named []string
	}{
		{"log", log, []string{"backup.log", "backup.nobody", "compare.run", "person.log-1"}, []string{"log-1"}},
		{"mailboxes", mail, []string{"backup.mail", "backup.nobody", "compare.mail", "compare.run"}, []string{"mail-2"}},
		{"one-set", one, []string{"backup.log", "backup.mail", "backup.nobody", "compare.run", "person.log-1"}, []string{"log-1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			keys, named := entries{object: &corev1.ConfigMap{}, stand: stand}.against(c.side)
			require.Equal(t, c.keys, keys)
			require.Equal(t, c.named, named)
		})
	}
}
