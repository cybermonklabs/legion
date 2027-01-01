//go:build natslive

package calls

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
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
