//go:build natslive

package calls

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func ending(list *native.SessionList) native.SessionListRequest {
	return native.SessionListRequest{End: list.ListID}
}

func TestAnEndNamesItsList(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	older := r.signIn(session, ownTopic)
	newer := r.ask(session, native.SessionListStatusStored, startOn(&older.SessionListBase)).List
	require.Equal(t, native.SessionListResult{Status: native.SessionListStatusEnded}, r.ask(session, native.SessionListStatusEnded, ending(older)))
	seq, _ := r.entry(session)
	require.Equal(t, newer.ListSeq, seq, "the end of an earlier program ends nothing of a later one")

	r.advance(7 * time.Hour)
	renewed := r.renews(session)
	require.Greater(t, renewed, newer.ListSeq)
	require.Equal(t, native.SessionListResult{Status: native.SessionListStatusEnded}, r.ask(session, native.SessionListStatusEnded, ending(newer)))
	ended, end := r.entry(session)
	require.Greater(t, ended, renewed)
	require.Equal(t, listentry.OwnEnd, end.Kind())
	require.Equal(t, renewed, end.Before)
	require.Empty(t, end.List.Topics)
	require.Equal(t, newer.ListID, end.List.ListID)
	require.Empty(t, end.List.FirstWrite, "an end is an entry of its own")
	require.Nil(t, end.List.FirstSeq)
	stands := r.stands(session)
	require.Nil(t, stands.ListSeq)
	require.Empty(t, stands.ListWrite)

	r.ask(session, native.SessionListStatusEnded, ending(newer))
	seq, _ = r.entry(session)
	require.Equal(t, ended, seq, "an end that stands is not written again")
	r.ask(session, native.SessionListStatusNoList, native.SessionListRequest{Base: &newer.SessionListBase, Add: []string{otherTopic}})

	none := r.ask(session, native.SessionListStatusNoList, startOn(&newer.SessionListBase))
	again := r.ask(session, native.SessionListStatusStored, wholeAfter(none, &newer.SessionListBase, ownTopic)).List
	r.ask(session, native.SessionListStatusEnded, ending(newer))
	require.Equal(t, again.ListSeq, *r.stands(session).ListSeq)
}

func TestAnEndReadsBesideTheSignIns(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.signIn(session, ownTopic)
	r.takesEachRead(stores.SignIn)
	r.ask(session, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{otherTopic}})
	r.ask(session, native.SessionListStatusEnded, ending(list))
	_, end := r.entry(session)
	require.Equal(t, listentry.OwnEnd, end.Kind())

	r.takesEachRead(stores.Change)
	require.False(t, r.refuses(session, ending(list)).Crowded, "an end waits as a change does")
}

func TestAProjectThatTurnsPrivateCountsBesideTheSignIns(t *testing.T) {
	r := startRig(t)
	const changes, beats = "ses_changes", "ses_beats"
	r.listsPrivate()
	list := r.signIn(changes, ownTopic)
	r.signIn(beats, ownTopic, publicTopic)
	r.takesEachRead(stores.SignIn)
	r.put("$KV."+bus.PrivateProjectsBucket+".BETA", []byte("123 committed"))
	for range 3 {
		r.listClock.AwaitArmedAt(t, "the next question", r.listClock.Now().Add(time.Second))
		r.listClock.Advance(time.Second)
	}
	testwait.Until(t, "the key to show three seconds later", func() (visible.PrivateList, bool) {
		got := r.calls.settings.Private.List(testnats.Context(t), r.conn)
		return got, slices.Equal(got.Projects, []string{"BETA"})
	})
	got := r.ask(changes, native.SessionListStatusStored, native.SessionListRequest{Base: &list.SessionListBase, Add: []string{publicTopic}})
	require.Equal(t, []native.SessionTopicRefusal{{Topic: publicTopic, Reason: native.SessionTopicReasonPrivateProject}}, got.Refused)
	require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}, r.stands(beats).TakenOff)
}

func TestNoOtherCallWaitsBehindTheSignIns(t *testing.T) {
	const signsIn, signIns = "ses_in", 5
	for _, row := range []struct {
		name  string
		relay func(t *testing.T, url string) *testnats.UnansweredRelay
	}{
		{"that look at the store of the records", func(t *testing.T, url string) *testnats.UnansweredRelay {
			return testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+recordsStream)
		}},
		{"that ask for the index of the moves", func(t *testing.T, url string) *testnats.UnansweredRelay {
			return testnats.StartUnansweredSubjectInfoRelayOn(t, url, "KV_"+native.TransfersBucket, moveOfSession(t, signsIn))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := startRig(t)
			changes, ends := r.signIn("ses_changes", ownTopic), r.signIn("ses_ends", ownTopic)
			r.signIn("ses_beats", ownTopic)
			relay := row.relay(t, r.cluster.URLs()[1])
			p := r.startReplica(relay.URL())
			p.takes(stores.ReadShares()[stores.SignIn]-1, stores.SignIn, p.calls.settings.Places.Take)
			p.takes(512, stores.SignIn, p.calls.settings.Places.TakeWrite)
			release := make(chan struct{})
			relay.HoldNext(release)
			signedIn := make(chan error, signIns)
			for range signIns {
				go func() { _, err := p.try(signsIn, startOn(nil)); signedIn <- err }()
			}
			defer func() {
				close(release)
				for range signIns {
					testwait.Receive(t, "a sign-in to end", signedIn)
				}
			}()
			testnats.AwaitSent(t, relay, 1, "a sign-in", signedIn)

			type answer struct {
				call string
				took time.Duration
				err  error
			}
			answers := make(chan answer, 3)
			for call, ask := range map[string]func() error{
				"a change": func() error {
					_, err := p.try("ses_changes", native.SessionListRequest{Base: &changes.SessionListBase, Add: []string{otherTopic}})
					return err
				},
				"an end":      func() error { _, err := p.try("ses_ends", ending(ends)); return err },
				"a heartbeat": func() error { _, _, err := p.calls.MailStands(r.context(), p.conn, "ses_beats"); return err },
			} {
				go func() {
					began := time.Now()
					err := ask()
					answers <- answer{call, time.Since(began), err}
				}()
			}
			for range cap(answers) {
				got := testwait.Receive(t, "an answer beside the sign-ins", answers)
				t.Logf("%s took %s", got.call, got.took)
				require.NoError(t, got.err, got.call)
				require.Less(t, got.took, time.Second, got.call)
			}
		})
	}
}

func TestARenewalThatComesBetweenDoesNotStopAnEnd(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.signIn(session, ownTopic)
	r.advance(7 * time.Hour)
	relay := testnats.StartUnansweredRelayOn(t, r.cluster.URLs()[1], recordsBucket+"list."+session)
	release := make(chan struct{})
	relay.HoldNext(release)
	held := r.startReplica(relay.URL())
	ended := make(chan error, 1)
	go func() {
		_, err := held.try(session, ending(list))
		ended <- err
	}()
	testnats.AwaitSent(t, relay, 1, "the end", ended)
	renewed := r.renews(session)
	close(release)
	require.NoError(t, testwait.Receive(t, "the answer to the end", ended))
	seq, end := r.entry(session)
	require.Greater(t, seq, renewed)
	require.Equal(t, listentry.OwnEnd, end.Kind())
}

func TestALateEndTakesNoMailBackFromASuccessor(t *testing.T) {
	r := startRig(t)
	const session = "ses_a"
	list := r.handover(session, "ses_b", 0)
	seq := r.plant(session, list)
	r.ask(session, native.SessionListStatusEnded, native.SessionListRequest{End: list.ListID})
	last, entry := r.entry(session)
	require.Equal(t, seq, last)
	require.Equal(t, listentry.Handover, entry.Kind())
}
