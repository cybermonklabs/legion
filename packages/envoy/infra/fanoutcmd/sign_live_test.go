//go:build natslive

package fanoutcmd

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const (
	personsEntry   = `{"by":"person","since":"2026-12-29T09:00:00Z","server":"hub-1"}`
	explainedEntry = `{"by":"person","since":"2026-12-29T09:00:00Z","stores":["KV_envoy_presence"],"explained":{"%s":2}}`
)

var (
	hubServersNamed = []string{"hub-0", "hub-1", "hub-2"}
	nobodyAsked     = []map[string][]string{{}}
)

// requireNamed requires that the record holds the entries of want alone, by server, and that no comparison
// which finds the servers equal ends one.
func requireNamed(t *testing.T, kube *kubeAPI, servers []string, want map[string]topology.LackingEntry) {
	t.Helper()
	data, _ := kube.record()
	named := map[string]topology.LackingEntry{}
	for key, value := range data {
		entry, err := topology.ReadLackingEntry(value, servers)
		require.NoError(t, err)
		require.Equal(t, "person.fanout-sign."+entry.Server, key)
		require.False(t, topology.ComparisonMayEnd(entry), "a comparison of counts may end the entry of a server with a wrong message")
		named[entry.Server] = entry
	}
	require.Equal(t, want, named)
}

func TestSignOnAHubWhoseServersHoldTheSame(t *testing.T) {
	t.Parallel()
	r := startRig(t, "hub")
	for i := range 3 {
		r.message(t, fmt.Sprintf("gone %d", i))
	}
	require.NoError(t, r.jetStream(t, bus.Stream).PurgeStream(bus.Stream, &nats.StreamPurgeRequest{Sequence: 4}))
	r.mail(t, "first")

	t.Run("no-note", func(t *testing.T) {
		r.kube.set(map[string]string{})
		got := r.run(t, byNight)
		require.Equal(t, 0, got.code)
		require.Equal(t, nobodyAsked, got.asked, "a lead moved without a note")
		_, written := r.kube.record()
		require.Empty(t, written)
	})

	t.Run("all-right", func(t *testing.T) {
		r.kube.set(map[string]string{"person.note": fmt.Sprintf(explainedEntry, "hub-1")})
		kept, _ := r.kube.record()
		message, entry, place := r.message(t, "right"), r.listEntry(t, strings.Repeat("a", 32)), r.place(t, "stretch")
		mail, _ := r.mail(t, "right")
		for slice, sign := range []native.FanoutSign{message, entry, place, mail} {
			r.note(t, slice, sign)
		}
		got := r.run(t, byDay)
		require.Equal(t, 0, got.code)
		for slice := range 4 {
			require.Zero(t, r.standing(t, slice), "slice %d's note stands after all servers showed the right messages", slice)
		}
		require.Len(t, got.asked, 1)
		require.ElementsMatch(t, hubServersNamed, got.asked[0][bus.Stream])
		require.ElementsMatch(t, hubServersNamed, got.asked[0][native.MailboxStream])
		require.Contains(t, got.stdout, fmt.Sprintf("sign.0: number %d, digest %s, stored %s, store %s\n", message.Seq, message.PublicationDigest, time.UnixMilli(int64(message.StoredAt)).UTC().Format(time.RFC3339Nano), logID))
		require.Contains(t, got.stdout, "writer id "+entry.WriteID)
		require.Contains(t, got.stdout, fmt.Sprintf("sum %s above number %d", place.LookSum, place.LookSeq))
		require.Contains(t, got.stdout, "sign.3: hub-2 shows the right message\n")
		data, written := r.kube.record()
		require.Equal(t, kept, data, "the command changed another's entry, or left its own")
		require.Len(t, written, 2)
		own, err := topology.ReadLackingEntry(written[0][ownEntry], hubServersNamed)
		require.NoError(t, err)
		require.Equal(t, topology.ByCompare, own.By)
		require.False(t, topology.ComparisonMayEnd(own), "a comparison may end the entry of a run that is not over")
	})

	t.Run("all-ended-by-age", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, native.FanoutSign{Store: logID, Bucket: "bucket", Seq: 2, PublicationDigest: digestOf(t, "gone 1"), StoredAt: uint64(time.Now().Add(-80 * time.Hour).UnixMilli())})
		got := r.run(t, byDay)
		require.Equal(t, 0, got.code)
		require.Zero(t, r.standing(t, 0), "the note stands after all servers showed that its message ended by age")
		require.Contains(t, got.stdout, "sign.0: removed, since all 3 servers show ended by age\n")
	})

	t.Run("written-anew", func(t *testing.T) {
		r.kube.set(map[string]string{})
		first, second := r.message(t, "noted first"), r.message(t, "noted second")
		r.note(t, 0, first)
		var anew uint64
		got := r.runActing(t, " leads", func(func()) { anew = r.note(t, 0, second) }, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, anew)
		require.Equal(t, anew, r.standing(t, 0), "the command removed a note that it had not checked")
		require.Contains(t, got.stderr, "sign.0 stays: run the command again: it was written anew")
		r.endNote(t, 0)
	})

	t.Run("a-note-that-one-server-lacks", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, r.message(t, "behind"))
		got := r.behindOn(t, 0, 0, noteAsks).run(t, byDay)
		require.Equal(t, 0, got.code)
		require.Zero(t, r.standing(t, 0), "the command took the word of a server that is behind, and passed a note over")
		require.Contains(t, got.stdout, "sign.0: removed, since all 3 servers show the right message\n")
	})

	t.Run("named-server", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.kube.between = func(data map[string]string) { data["person.hub-1"] = personsEntry }
		r.note(t, 0, r.message(t, "named"))
		r.on(bus.Stream).MoveStreamLeader(t, bus.Stream, 1)
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.ElementsMatch(t, []string{"hub-0", "hub-2"}, got.asked[0][bus.Stream], "the servers that were asked to lead while the record names hub-1")
		require.NotEqual(t, "hub-1", r.leader(t, bus.Stream), "a server that the record names leads")
		require.NotZero(t, r.standing(t, 0), "the note ended while the record names a server")
		require.Contains(t, got.stderr, "sign.0 stays: envoy-lacking-servers has the entry person.hub-1")
		data, _ := r.kube.record()
		require.Equal(t, map[string]string{"person.hub-1": personsEntry}, data)
		r.endNote(t, 0)
	})

	for name, data := range map[string]map[string]string{
		"malformed-record": {"person.hub-1": `{"by":"person","server":"hub-1"}`},
		"damaged-marker":   {topology.LackingPresenceKey: "another"},
		"missing-record":   nil,
	} {
		t.Run(name, func(t *testing.T) {
			r.kube.set(data)
			r.note(t, 0, r.message(t, name))
			got := r.run(t, byDay)
			require.Equal(t, 1, got.code)
			require.Equal(t, nobodyAsked, got.asked, "a lead moved under a record that nobody understands")
			require.NotZero(t, r.standing(t, 0))
			require.Contains(t, got.stderr, "it is unknown which servers lack messages")
			left, written := r.kube.record()
			require.Equal(t, data, left)
			require.Empty(t, written)
			r.endNote(t, 0)
		})
	}

	t.Run("interruption-and-resume", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, r.message(t, "interrupted"))
		got := r.runActing(t, " shows ", func(interrupt func()) { interrupt() }, byDay)
		require.Equal(t, 1, got.code)
		require.Len(t, got.asked[0][bus.Stream], 1)
		require.NotZero(t, r.standing(t, 0))
		interrupted, _ := r.kube.record()
		require.Contains(t, interrupted, ownEntry)

		got = r.run(t, "2026-12-30T11:00:00Z")
		require.Equal(t, 0, got.code)
		require.ElementsMatch(t, hubServersNamed, got.asked[0][bus.Stream])
		require.Zero(t, r.standing(t, 0))
		data, written := r.kube.record()
		require.Empty(t, data)
		require.Equal(t, []map[string]string{interrupted, {}}, written, "the later run wrote over the interrupted run's entry")
	})

	t.Run("earlier-identity", func(t *testing.T) {
		r.kube.set(map[string]string{})
		sign := r.message(t, "earlier")
		sign.Store = "log.before"
		r.note(t, 0, sign)
		r.mail(t, "after the recovery")
		got := r.run(t, byNight)
		require.Equal(t, 0, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.NotZero(t, r.standing(t, 0))
		require.Contains(t, got.stdout, "sign.0: counts for nothing")
		r.endNote(t, 0)
	})

	t.Run("hours", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, r.message(t, "at night"))
		got := r.run(t, byNight)
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked, "a lead moved outside the permitted hours")
		require.Contains(t, got.stderr, "only between 08:00Z and 01:30Z")
		_, written := r.kube.record()
		require.Empty(t, written)

		got = r.run(t, byNight, "--freeze-ends", "2026-12-30T05:00:00Z")
		require.Equal(t, 0, got.code)
		require.Contains(t, got.stdout, "a freeze that ends at 2026-12-30T05:00:00Z")
		_, written = r.kube.record()
		require.Contains(t, written[0][ownEntry], "2026-12-30T05:00:00Z")
	})

	t.Run("no-server-has-it", func(t *testing.T) {
		r.kube.set(map[string]string{})
		sign := r.message(t, "above")
		sign.Seq += 100
		r.note(t, 0, sign)
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0))
		require.Contains(t, got.stderr, "sign.0 stays: no server has the noted messages, so the way on is a recovery without a restore, under new identities")
		left, _ := r.kube.record()
		require.Contains(t, left, ownEntry, "the entry went although no server that lacks nothing leads")
		require.Len(t, left, 1, "the command named a server although none is better")

		r.endNote(t, 0)
		got = r.run(t, "2026-12-30T10:30:00Z")
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.Contains(t, got.stderr, "has the entry compare.fanout-sign since "+byDay+", so another run can still be going")
		data, _ := r.kube.record()
		require.Equal(t, left, data, "the command took out an entry that another run can still need")

		got = r.run(t, "2026-12-30T10:30:01Z")
		require.Equal(t, 0, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		data, _ = r.kube.record()
		require.Empty(t, data, "the entry of a killed run stays although no note counts")
	})

	t.Run("outside-kubernetes", func(t *testing.T) {
		r.kube.set(nil)
		r.note(t, 0, r.message(t, "outside"))
		got := r.outsideKubernetes(hubServersNamed...).run(t, byNight)
		require.Equal(t, 0, got.code)
		require.ElementsMatch(t, hubServersNamed, got.asked[0][bus.Stream])
		require.Zero(t, r.standing(t, 0), "the note stands after all servers that --servers names showed the right message")
	})

	t.Run("one-name-for-three-servers", func(t *testing.T) {
		r.note(t, 0, r.message(t, "one of three"))
		got := r.outsideKubernetes("hub-0").run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.NotZero(t, r.standing(t, 0), "the note ended although nobody asked two of the servers")
		require.Contains(t, got.stderr, "every note stays: --servers names one server, and that is one of a cluster")
		r.endNote(t, 0)
	})

	t.Run("a-name-with-a-typing-error", func(t *testing.T) {
		r.note(t, 0, r.message(t, "misspelt"))
		got := r.outsideKubernetes("hub-0", "hub-1", "hub-3").run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.NotZero(t, r.standing(t, 0), "the note ended although nobody asked hub-2")
		require.Contains(t, got.stderr, "every note stays: the log also stands on hub-2, and the command was told of hub-0, hub-1, hub-3 alone")
		r.endNote(t, 0)
	})

	t.Run("ended-right-after-the-last-turn", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, r.message(t, "ended early"))
		got := r.runActing(t, bus.Stream+": hub-2 leads", func(interrupt func()) { interrupt() }, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0), "the note ended although the run did not come to its end")
		require.Contains(t, got.stderr, "so run the command again: the entry "+ownEntry+" stays in ")
		require.Contains(t, got.stderr, ": context canceled\n")
		r.endNote(t, 0)
	})

	t.Run("the-address-of-a-server-that-stands-alone", func(t *testing.T) {
		r.kube.set(map[string]string{})
		lone := startLoneRig(t, "one")
		lone.args = r.args
		lone.note(t, 0, lone.message(t, "alone"))
		got := lone.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, lone.standing(t, 0), "the note ended although nobody asked the StatefulSet's servers")
		require.Contains(t, got.stderr, "every note stays: the server one stands alone, and in Kubernetes the check needs a cluster of three servers, so correct the addresses in NATS_URLS\n")
	})

	t.Run("hub-of-one-server", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, r.message(t, "one server"))
		got := r.run(t, byDay, "--statefulset", "lone")
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.Contains(t, got.stderr, "every note stays: the check needs 3 servers, and the hub declares 1")
		r.endNote(t, 0)
	})
}

// hub-1 alone cannot read the log's message, and hub-0 alone can read the mailbox entry. Then hub-2 is away.
func TestSignOnAHubWithADamagedServer(t *testing.T) {
	t.Parallel()
	r := startRig(t, "hub")
	message := r.message(t, "right")
	r.message(t, "undamaged")
	mail, body := r.mail(t, "right")
	hub := r.clusters[0]
	hub.MoveStreamLeader(t, bus.Stream, 0)
	hub.MoveStreamLeader(t, native.MailboxStream, 0)
	hub.Servers[1].FlipStored(t, bus.Stream, envelope("right"))
	hub.AwaitReady(t)
	for _, i := range []int{1, 2} {
		hub.Servers[i].FlipStored(t, native.MailboxStream, body)
		hub.AwaitReady(t)
	}

	t.Run("one-lacks-it", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, message)
		hub.MoveStreamLeader(t, bus.Stream, 1)
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stdout, "sign.0: hub-1 shows not the right message\n")
		require.Contains(t, got.stderr, "sign.0 stays: the noted messages are not at hub-1")
		require.NotZero(t, r.standing(t, 0), "the note ended although hub-1 lacks the message")
		require.NotEqual(t, "hub-1", r.leader(t, bus.Stream), "the server that lacks the message kept the lead")
		requireNamed(t, r.kube, hubServersNamed, map[string]topology.LackingEntry{"hub-1": {
			By: topology.ByPerson, Since: at(t, byDay), Server: "hub-1", Stores: []string{bus.Stream},
			Note: fmt.Sprintf("envoy-infra fanout sign: number %d of ENVOY_NOTIFICATIONS is right at hub-0, hub-2", message.Seq),
		}})
		_, written := r.kube.record()
		require.Len(t, written, 2, "the command's own entry went in another write than the one that names hub-1")
		r.endNote(t, 0)
	})

	t.Run("one-lacks-it-beside-a-note-that-nobody-can-read", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, message)
		r.store(t, notesStream, &nats.Msg{Subject: noteSubject(5), Data: []byte("{}")})
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stderr, "sign.0 stays: the noted messages are not at hub-1")
		require.Contains(t, got.stderr, "sign.5 stays: its note has a form that this release does not know")
		require.Contains(t, got.stderr, "a wrong message showed at hub-1, and no server is known to be better, or it alone can have another noted message, or the command could not read or place every note")
		data, _ := r.kube.record()
		require.NotContains(t, data, "person.fanout-sign.hub-1", "a server was named although it can hold the last message of the note that nobody can read")
		r.endNote(t, 0)
		r.endNote(t, 5)
	})

	t.Run("one-lacks-it-outside-kubernetes", func(t *testing.T) {
		r.kube.set(nil)
		r.note(t, 0, message)
		hub.MoveStreamLeader(t, bus.Stream, 1)
		got := r.outsideKubernetes(hubServersNamed...).run(t, byNight)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0), "the note ended although hub-1 lacks the message")
		require.NotEqual(t, "hub-1", r.leader(t, bus.Stream), "the server that lacks the message kept the lead")
		require.Contains(t, got.stdout, "hub-1 showed a wrong message where another server shows the right one: repair its store once two runs in a row say so, then run the command again\n")
		require.Contains(t, got.stderr, "sign.0 stays: the noted messages are not at hub-1")
		require.NotContains(t, got.stdout+got.stderr, topology.LackingServers, "the command names a record that nobody keeps there")
		r.endNote(t, 0)
	})

	t.Run("one-alone-has-it", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.note(t, 0, mail)
		got := r.runActing(t, "hub-1 shows not", func(func()) {
			r.kube.between = func(data map[string]string) {
				data["person.fanout-sign.hub-1"] = `{"by":"person","since":"2026-12-29T09:00:00Z","server":"hub-1","stores":["KV_envoy_fanout"],"note":"found before"}`
			}
		}, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0), "the note ended although one server alone has the message")
		require.Contains(t, got.stderr, "sign.0 stays: the noted messages are not at hub-1, hub-2")
		require.Equal(t, "hub-0", r.leader(t, native.MailboxStream), "the one server with the message does not lead")
		found := fmt.Sprintf("envoy-infra fanout sign: number %d of ENVOY_MAILBOXES is right at hub-0", mail.Seq)
		requireNamed(t, r.kube, hubServersNamed, map[string]topology.LackingEntry{
			"hub-1": {By: topology.ByPerson, Since: at(t, "2026-12-29T09:00:00Z"), Server: "hub-1", Stores: []string{"KV_envoy_fanout", native.MailboxStream}, Note: "found before; " + found},
			"hub-2": {By: topology.ByPerson, Since: at(t, byDay), Server: "hub-2", Stores: []string{native.MailboxStream}, Note: found},
		})
		r.endNote(t, 0)
	})
}

func TestSignOnAHubWithAServerAway(t *testing.T) {
	t.Parallel()
	r := startRig(t, "hub")
	hub := r.clusters[0]
	r.kube.set(map[string]string{})
	r.note(t, 0, r.message(t, "away"))
	hub.Servers[2].Stop(t)
	r.awaitLead(t, bus.Stream)
	r.awaitLead(t, native.MailboxStream)
	got := r.run(t, byDay)
	require.Equal(t, 1, got.code)
	require.Contains(t, got.stderr, "sign.0 stays: nothing is known of hub-2")

	for _, server := range hub.Servers[:2] {
		server.Stop(t)
	}
	for _, server := range hub.Servers[:2] {
		server.Start(t)
	}
	r.awaitLead(t, bus.Stream)
	r.awaitLead(t, native.MailboxStream)
	r.kube.set(map[string]string{})
	got = r.run(t, byDay)
	require.Equal(t, 1, got.code)
	require.Contains(t, got.stderr, "sign.0 stays: nothing is known of hub-2", "the servers that are back were not asked, since they cannot name the one that is away")
	got = r.outsideKubernetes(hubServersNamed...).run(t, byDay)
	require.Equal(t, 1, got.code)
	require.Contains(t, got.stderr, "every note stays: the log also stands on Server name unknown at this time")
	require.Contains(t, got.stderr, "so correct the names in --servers, or bring back the server that is away")
}

func TestSignOnAHubOfOneServer(t *testing.T) {
	t.Parallel()
	r := startLoneRig(t, "one")
	message := r.message(t, "right")
	mail, _ := r.mail(t, "right")

	t.Run("right", func(t *testing.T) {
		r.note(t, 0, message)
		r.note(t, 1, mail)
		got := r.run(t, byNight)
		require.Equal(t, 0, got.code)
		require.Equal(t, nobodyAsked, got.asked, "a server that stands alone was asked to hand over its lead")
		require.Zero(t, r.standing(t, 0), "the log's note stands after the one server showed the right message")
		require.Zero(t, r.standing(t, 1), "the mailboxes' note stands after the one server showed the right message")
		require.Contains(t, got.stdout, "sign.0: removed, since one shows the right message\n")
	})

	t.Run("wrong", func(t *testing.T) {
		other := message
		other.PublicationDigest = digestOf(t, "another")
		r.note(t, 0, other)
		got := r.run(t, byNight)
		require.Equal(t, 1, got.code)
		require.Equal(t, nobodyAsked, got.asked)
		require.NotZero(t, r.standing(t, 0), "the note ended although the one server has another message")
		require.Contains(t, got.stderr, "sign.0 stays: no server has the noted messages, so the way on is a recovery without a restore, under new identities")
		require.NotContains(t, got.stdout+got.stderr, topology.LackingServers, "the command names a record that nobody keeps there")
		r.endNote(t, 0)
	})

	t.Run("another-name", func(t *testing.T) {
		r.note(t, 0, message)
		got := r.outsideKubernetes("two").run(t, byNight)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0), "the note ended by what a server of another name showed")
		require.Contains(t, got.stderr, "every note stays: the log also stands on one, and the command was told of two alone")
		r.endNote(t, 0)
	})

	t.Run("three-names", func(t *testing.T) {
		r.note(t, 0, message)
		got := r.outsideKubernetes("one", "two", "three").run(t, byNight)
		require.Equal(t, 1, got.code)
		require.NotZero(t, r.standing(t, 0), "the note ended although two of the named servers were not asked")
		require.Contains(t, got.stderr, "every note stays: the server one stands alone, so give --servers this name and no other")
		r.endNote(t, 0)
	})
}

func TestAReadAtALoneServerEndsWithItsConnection(t *testing.T) {
	t.Parallel()
	one, url := testnats.StartConfig(t, `server_name: "one"`, nil, true)
	_, otherURL := testnats.StartConfig(t, `server_name: "two"`, nil, true)
	conn, err := nats.Connect(url+","+otherURL, nats.DontRandomize(), nats.ReconnectWait(10*time.Millisecond))
	require.NoError(t, err)
	defer conn.Close()
	s := &side{conn: conn, alone: true}
	held, err := s.lead(testwait.Context(t), bus.Stream, "one")
	require.NoError(t, err)
	require.NoError(t, held.prove(testwait.Context(t)))
	one.Stop(t)
	testwait.Until(t, "the connection to move to the other server", func() (string, bool) {
		name := conn.ConnectedServerName()
		return name, name == "two"
	})
	require.ErrorIs(t, held.prove(testwait.Context(t)), errElsewhere)
}

func TestANoteThatTheLeaderAloneShowsIsUnknown(t *testing.T) {
	t.Parallel()
	r := startLoneRig(t, "one")
	number := r.note(t, 5, r.message(t, "hidden"))
	err := r.behindOn(t, 5, 0, math.MaxInt).unknownNote(t, 5)
	require.Equal(t, number, bus.NamedLastSequence(err), "the line does not say which number the leader has: %v", err)
}

func TestANoteThatTheLeaderLacksIsUnknown(t *testing.T) {
	t.Parallel()
	r := startLoneRig(t, "one")
	r.note(t, 5, r.message(t, "lost to the leader"))
	for name, reads := range map[string]struct{ shown, lacking int }{
		"shown-before-the-leader-answers-a-read": {1, math.MaxInt},
		"shown-after-the-leader-answered-a-read": {0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			err := r.behindOn(t, 5, reads.shown, reads.lacking).lostToLeader(t, 5).unknownNote(t, 5)
			require.True(t, bus.WrongLastSequenceAtZero(err), "the line does not say what the leader answered: %v", err)
		})
	}
}

// unknownNote is the error of a read of slice's note that nothing settles in the time it has.
func (r *rig) unknownNote(t *testing.T, slice int) error {
	t.Helper()
	conn := testnats.Connect(t, r.env[logURLsSetting])
	defer conn.Close()
	js, err := conn.JetStream()
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
	defer cancel()
	_, _, err = (&side{conn: conn, js: js}).note(ctx, slice)
	require.ErrorContains(t, err, fmt.Sprintf("it is unknown whether sign.%d holds a note: ", slice), "a note was passed over, so the command could name a server that holds its last message")
	return err
}

func TestSignOnTwoSetsOfServers(t *testing.T) {
	t.Parallel()
	r := startRig(t, "log", "mail")
	logServers, mailServers := []string{"log-0", "log-1", "log-2"}, []string{"mail-0", "mail-1", "mail-2"}

	t.Run("each-on-its-own-servers", func(t *testing.T) {
		mail, _ := r.mail(t, "right")
		r.note(t, 0, r.message(t, "right"))
		r.note(t, 1, mail)
		got := r.run(t, byDay)
		require.Equal(t, 0, got.code)
		require.Zero(t, r.standing(t, 0))
		require.Zero(t, r.standing(t, 1))
		require.Len(t, got.asked, 2)
		require.Len(t, got.asked[0], 1)
		require.ElementsMatch(t, logServers, got.asked[0][bus.Stream])
		require.Len(t, got.asked[1], 1)
		require.ElementsMatch(t, mailServers, got.asked[1][native.MailboxStream])
	})

	t.Run("a-name-counts-for-its-own-set", func(t *testing.T) {
		named := map[string]string{"person.mail-1": strings.ReplaceAll(personsEntry, "hub-1", "mail-1")}
		r.kube.set(map[string]string{})
		r.mailKube.set(named)
		mail, _ := r.mail(t, "named")
		r.note(t, 0, r.message(t, "named"))
		r.note(t, 1, mail)
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Zero(t, r.standing(t, 0), "the log's note stays for a server that does not hold the log")
		require.NotZero(t, r.standing(t, 1), "the mailboxes' note ended while the record names one of their servers")
		require.ElementsMatch(t, []string{"mail-0", "mail-2"}, got.asked[1][native.MailboxStream])
		data, _ := r.mailKube.record()
		require.Equal(t, named, data)
		r.endNote(t, 1)
	})

	t.Run("a-wrong-server-of-the-mailboxes", func(t *testing.T) {
		before := map[string]string{"person.note": fmt.Sprintf(explainedEntry, "log-1")}
		r.kube.set(before)
		r.mailKube.set(map[string]string{})
		mail, body := r.mail(t, "damaged")
		r.mail(t, "undamaged")
		r.note(t, 0, r.message(t, "undamaged"))
		r.note(t, 1, mail)
		servers := r.on(native.MailboxStream)
		servers.MoveStreamLeader(t, native.MailboxStream, 0)
		servers.Servers[1].FlipStored(t, native.MailboxStream, body)
		servers.AwaitReady(t)
		got := r.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.Zero(t, r.standing(t, 0), "the log's note stays for a wrong server that does not hold the log")
		require.NotZero(t, r.standing(t, 1))
		require.Contains(t, got.stderr, "sign.1 stays: the noted messages are not at mail-1")
		requireNamed(t, r.mailKube, mailServers, map[string]topology.LackingEntry{"mail-1": {
			By: topology.ByPerson, Since: at(t, byDay), Server: "mail-1", Stores: []string{native.MailboxStream},
			Note: fmt.Sprintf("envoy-infra fanout sign: number %d of ENVOY_MAILBOXES is right at mail-0, mail-2", mail.Seq),
		}})
		data, _ := r.kube.record()
		require.Equal(t, before, data, "the record of the log's servers changed for a server of the mailboxes")
		r.endNote(t, 1)
	})

	t.Run("the-address-of-a-mailbox-server-that-stands-alone", func(t *testing.T) {
		r.kube.set(map[string]string{})
		r.mailKube.set(map[string]string{})
		lone := startLoneRig(t, "one")
		mixed := &rig{
			clusters: []*testnats.Cluster{r.clusters[0], lone.clusters[0]},
			env:      map[string]string{logURLsSetting: r.env[logURLsSetting], nativeURLsSetting: lone.env[logURLsSetting]},
			args:     r.args[:slices.Index(r.args, "--native-stepdown-token-file")],
		}
		mail, _ := mixed.mail(t, "alone")
		mixed.note(t, 1, mail)
		got := mixed.run(t, byDay)
		require.Equal(t, 1, got.code)
		require.NotZero(t, mixed.standing(t, 1), "the note ended although nobody asked the StatefulSet's servers")
		require.Contains(t, got.stderr, "so correct the addresses in NATIVE_NATS_URLS\n")
	})

	t.Run("entries-of-killed-runs", func(t *testing.T) {
		killed := map[string]string{ownEntry: `{"by":"compare","since":"2026-12-29T09:00:00Z"}`}
		r.kube.set(killed)
		r.mailKube.set(killed)
		got := r.run(t, byNight)
		require.Equal(t, 0, got.code)
		for _, kube := range []*kubeAPI{r.kube, r.mailKube} {
			data, _ := kube.record()
			require.Empty(t, data, "the entry of a killed run stays in the namespace %s", kube.namespace)
		}

		r.kube.set(map[string]string{"person.mail-1": strings.ReplaceAll(personsEntry, "hub-1", "mail-1")})
		r.mailKube.set(killed)
		got = r.run(t, byNight)
		require.Equal(t, 1, got.code)
		require.Contains(t, got.stderr, "by envoy-lacking-servers in the namespace log: ", "the log's record may name a server of the mailboxes")
		data, _ := r.mailKube.record()
		require.Empty(t, data, "the log's record held back the mailboxes'")
	})
}

func TestSignNamesAMissingRight(t *testing.T) {
	t.Parallel()
	server := testnats.StartGrantedAnonymously(t, testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"$JS.API.INFO"}},
		Subscribe: testnats.GrantRules{Allow: []string{natsgrant.OperatorInbox + ".>"}},
	})
	conn, err := nats.Connect(server.URL(), nats.CustomInboxPrefix(natsgrant.OperatorInbox))
	require.NoError(t, err)
	js, err := conn.JetStream()
	require.NoError(t, err)
	one := hub{topology.NativeServers: {conn: conn, js: js}}
	defer one.close()
	_, err = one.notes(testwait.Context(t))
	require.ErrorIs(t, err, nats.ErrPermissionViolation)
	require.Contains(t, err.Error(), "sign.0")
	require.NotContains(t, err.Error(), "sign.1", "it asked for the next note after the hub refused the first")
}
