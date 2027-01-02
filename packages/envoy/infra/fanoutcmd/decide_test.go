package fanoutcmd

import (
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/signkey"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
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
			require.Equal(t, c.stays, n.stays(hubServers, hubNames, c.lacking))
		})
	}

	two := note{answers: map[string]signkey.Answer{"n1": signkey.Right, "n2": signkey.Right}}
	require.Equal(t, "the check needs 3 servers, and the hub declares 2", two.stays(hubServers, hubNames[:2], nil))
}

func TestWhatOneServerProvesOfANote(t *testing.T) {
	t.Parallel()
	for answer, stays := range map[signkey.Answer]string{
		signkey.Right:      "",
		signkey.EndedByAge: "",
		signkey.Wrong:      "no server has the noted messages, so the way on is a recovery without a restore, under new identities",
		signkey.Unknown:    "nothing is known of n1",
	} {
		alone := note{answers: map[string]signkey.Answer{"n1": answer}}
		require.Equal(t, stays, alone.stays(1, hubNames[:1], nil), "of a server that stands alone and shows %s", answer)
	}
}

func TestWhichWrongServersGetAnEntry(t *testing.T) {
	t.Parallel()
	const right, wrong, aged, silent = signkey.Right, signkey.Wrong, signkey.EndedByAge, signkey.Unknown
	now := at(t, "2026-12-30T10:00:00Z")
	const logNumber, mailNumber = "number 9 of ENVOY_NOTIFICATIONS is right at ", "number 3 of ENVOY_MAILBOXES is right at "
	logAlone, both := []string{"ENVOY_NOTIFICATIONS"}, []string{"ENVOY_NOTIFICATIONS", "ENVOY_MAILBOXES"}
	entry := func(server, found string, stores []string) topology.LackingEntry {
		return topology.LackingEntry{By: topology.ByPerson, Since: now, Server: server, Stores: stores, Note: "envoy-infra fanout sign: " + found}
	}
	for _, c := range []struct {
		name      string
		log, mail [3]signkey.Answer
		wrong     []topology.LackingEntry
		unnamed   []string
	}{
		{"none-wrong", [3]signkey.Answer{right, right, right}, [3]signkey.Answer{right, aged, silent}, nil, nil},
		{"one-wrong", [3]signkey.Answer{right, wrong, right}, [3]signkey.Answer{right, right, right}, []topology.LackingEntry{entry("n2", logNumber+"n1, n3", logAlone)}, nil},
		{"one-alone-right", [3]signkey.Answer{wrong, right, wrong}, [3]signkey.Answer{silent, right, silent}, []topology.LackingEntry{entry("n1", logNumber+"n2", logAlone), entry("n3", logNumber+"n2", logAlone)}, nil},
		{"wrong-in-both-stores", [3]signkey.Answer{right, wrong, right}, [3]signkey.Answer{right, wrong, silent}, []topology.LackingEntry{entry("n2", logNumber+"n1, n3; "+mailNumber+"n1", both)}, nil},
		{"all-wrong", [3]signkey.Answer{wrong, wrong, wrong}, [3]signkey.Answer{right, right, right}, nil, []string{"n1", "n2", "n3"}},
		{"nobody-known-to-be-right", [3]signkey.Answer{wrong, silent, silent}, [3]signkey.Answer{}, nil, []string{"n1"}},
		{"ended-by-age-elsewhere", [3]signkey.Answer{aged, wrong, aged}, [3]signkey.Answer{}, nil, []string{"n2"}},
		{"each-wrong-in-one-store", [3]signkey.Answer{right, wrong, right}, [3]signkey.Answer{wrong, right, wrong}, nil, []string{"n1", "n2", "n3"}},
		{"no-answer-for-a-message-that-nobody-showed", [3]signkey.Answer{right, wrong, right}, [3]signkey.Answer{wrong, silent, wrong}, nil, []string{"n1", "n2", "n3"}},
		{"no-answer-for-a-message-that-ended-by-age", [3]signkey.Answer{right, wrong, right}, [3]signkey.Answer{aged, silent, silent}, []topology.LackingEntry{entry("n2", logNumber+"n1, n3", logAlone)}, nil},
		{"alone-with-another-message", [3]signkey.Answer{wrong, right, silent}, [3]signkey.Answer{right, silent, silent}, nil, []string{"n1"}},
		{"each-that-answers-wrong-in-one-store", [3]signkey.Answer{right, wrong, silent}, [3]signkey.Answer{wrong, right, silent}, nil, []string{"n1", "n2"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			log := note{sign: native.FanoutSign{Seq: 9}, store: signkey.Log, answers: map[string]signkey.Answer{}}
			mail := note{sign: native.FanoutSign{Seq: 3}, store: signkey.Mailboxes, answers: map[string]signkey.Answer{}}
			for i, server := range hubNames {
				log.answers[server], mail.answers[server] = c.log[i], c.mail[i]
			}
			wrong, unnamed := wrongServers([]note{log, mail}, true, hubNames, now)
			require.Equal(t, c.wrong, wrong)
			require.Equal(t, c.unnamed, unnamed)

			for _, entry := range c.wrong {
				c.unnamed = append(c.unnamed, entry.Server)
			}
			wrong, unnamed = wrongServers([]note{log, mail}, false, hubNames, now)
			require.Empty(t, wrong, "a server was named although it can hold the last message of a note that nobody could read")
			require.Equal(t, c.unnamed, unnamed)
		})
	}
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
		"backup.log":    {By: topology.ByBackup, Stores: []string{"ENVOY_NOTIFICATIONS"}},
		"backup.mail":   {By: topology.ByBackup, Stores: []string{"KV_envoy_fanout"}},
		"backup.nobody": {By: topology.ByBackup, Stores: []string{"A_STORE_THAT_NOBODY_KNOWS"}},
		"compare.run":   {By: topology.ByCompare},
	}
	for _, c := range []struct {
		name        string
		side        *side
		server      topology.LackingEntry
		keys, named []string
	}{
		{"log", log, topology.LackingEntry{By: topology.ByPerson, Server: "log-1"}, []string{"a.server", "backup.log", "backup.nobody", "compare.run"}, []string{"log-1"}},
		{"mailboxes", mail, topology.LackingEntry{By: topology.ByCompare, Server: "mail-2", Stores: []string{"ENVOY_MAILBOXES"}}, []string{"a.server", "backup.mail", "backup.nobody", "compare.run"}, []string{"mail-2"}},
		{"one-set", one, topology.LackingEntry{By: topology.ByPerson, Server: "log-1", Stores: []string{"ENVOY_MAILBOXES"}}, []string{"a.server", "backup.log", "backup.mail", "backup.nobody", "compare.run"}, []string{"log-1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			standing := maps.Clone(stand)
			standing["a.server"] = c.server
			keys, named := entries{object: &corev1.ConfigMap{}, stand: standing}.against(c.side)
			require.Equal(t, c.keys, keys)
			require.Equal(t, c.named, named)
		})
	}
}
