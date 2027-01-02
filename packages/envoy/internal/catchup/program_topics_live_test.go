//go:build natslive

package catchup_test

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/programrecords"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	programname "github.com/sjawhar/envoy/program"
)

func TestSettingsCloseATopicAtTheNextHeartbeat(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	before := h.run(runsAs{})
	program := h.session(session)
	list := program.signIn(ownTopic, publicTopic)
	h.fanoutReads(session)
	require.Empty(t, program.stands().TakenOff)
	first := h.says("notifications.dispatch.issue.BETA.7")
	require.NoError(t, before.stop(t))

	h.run(runsAs{mayFollow: []string{ownTopic}})
	closed := map[string][]string{native.SessionTopicReasonNoRight: {publicTopic}}
	told := program.stands()
	require.Equal(t, closed, told.TakenOff, "the program has asked for no change of its list")
	require.Greater(t, *told.ListSeq, list.ListSeq)
	entry := h.lastEntry(session)
	require.Equal(t, listentry.OwnList, entry.Kind())
	require.Equal(t, *told.ListSeq, entry.seq)
	require.Equal(t, []string{ownTopic}, entry.List.Topics)
	require.Equal(t, list.ListID, entry.List.ListID)
	require.False(t, told.ListRead, "fan-out has not read the list without the topic")
	h.fanoutReads(session)
	require.True(t, program.stands().ListRead)

	h.says("notifications.dispatch.issue.BETA.7")
	goesOn := h.says("notifications.dispatch.issue.ALPHA.7")
	require.Equal(t, []uint64{first, goesOn}, h.delivers(session))
	require.Equal(t, told.ListSeq, program.stands().ListSeq, "a topic is taken off once")

	saved := follows(&native.SessionListBase{LogID: told.LogID, ListSeq: *told.ListSeq, Write: told.ListWrite})
	saved.Saved = []string{publicTopic}
	require.Empty(t, program.ask(native.SessionListStatusStored, saved).List.TakenOff)
	again := program.ask(native.SessionListStatusStored, follows(&native.SessionListBase{LogID: h.logName(), ListSeq: h.lastEntry(session).seq, Write: h.lastEntry(session).Write}, publicTopic))
	require.Equal(t, []native.SessionTopicRefusal{{Topic: publicTopic, Reason: native.SessionTopicReasonNoRight}}, again.Refused)
	require.Equal(t, []string{ownTopic}, again.List.Topics)
}

const aLaterDispatch = `"dispatch":{"publish":{"allow":["example.later.>"],"deny":[]},"subscribe":{"allow":["example.later.>"],"deny":[]}}`

func TestEachProgramFollowsWhatItsRecordGives(t *testing.T) {
	const agent, issuer = "ses_a", "https://cluster.example"
	const recordedAccount, otherAccount = "system:serviceaccount:billing:watch", "system:serviceaccount:billing:other"
	recorded, err := programname.Name(issuer, recordedAccount)
	require.NoError(t, err)
	other, err := programname.Name(issuer, otherAccount)
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "program-records.json")
	gives := func(everyone, recordedOnes string) {
		t.Helper()
		require.NoError(t, os.WriteFile(file, []byte(`{"everyone":{"follow":[`+everyone+`]},"programs":[{"issuer":"`+issuer+`","account":"`+recordedAccount+`","follow":[`+recordedOnes+`]}],`+aLaterDispatch+`}`), 0o600))
	}
	const own, public = `"` + ownTopic + `"`, `"` + publicTopic + `"`
	gives(own, public)

	h := startMailHub(t, agent, recorded, other)
	r := h.run(runsAs{records: file})
	signsIn := func(session string, want ...string) (*mailSession, *native.SessionList) {
		t.Helper()
		s := h.session(session)
		request := wholeAfter(s.ask(native.SessionListStatusNoList, startOn(nil)), nil, ownTopic, publicTopic)
		request.NewSession = true
		got := s.ask(native.SessionListStatusStored, request)
		require.Equal(t, want, got.List.Topics, session)
		require.Len(t, got.Refused, 2-len(want), session)
		h.fanoutReads(session)
		return s, got.List
	}
	signsIn(agent, ownTopic, publicTopic)
	signsIn(other, ownTopic)
	asked, _ := signsIn(recorded, publicTopic)
	readsTheFile := func(what string, done func() bool) {
		t.Helper()
		testwait.Eventually(t, what, func() bool {
			r.clock.Advance(programrecords.Every)
			return done()
		})
	}

	gives(own, own+","+public)
	now := func() *native.SessionListBase {
		entry := h.lastEntry(recorded)
		return &native.SessionListBase{LogID: h.logName(), ListSeq: entry.seq, Write: entry.Write}
	}
	readsTheFile("the program to be given a second topic", func() bool {
		got := asked.ask(native.SessionListStatusStored, follows(now(), ownTopic))
		return len(got.Refused) == 0
	})
	h.fanoutReads(recorded)

	require.NoError(t, os.Remove(file))
	readsTheFile("a new topic to wait for the file", func() bool {
		got := asked.call(follows(now(), otherTopic))
		return got.Refusal != nil && got.Refusal.Code == native.SessionCallRefusalUnavailable
	})
	require.Empty(t, asked.stands().TakenOff, "a file that is away takes no topic")
	require.ElementsMatch(t, []string{ownTopic, publicTopic}, h.lastEntry(recorded).List.Topics)

	gives(own, own)
	readsTheFile("the topic that the file takes back to end", func() bool { return len(asked.stands().TakenOff) != 0 })
	require.Equal(t, map[string][]string{native.SessionTopicReasonNoRight: {publicTopic}}, asked.stands().TakenOff)
	require.Equal(t, []string{ownTopic, publicTopic}, h.lastEntry(agent).List.Topics, "an agent follows by no record")
}

func TestNoReadServiceRunsWithRecordsThatItMayNotUse(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "program-records.json")
	service := func() *catchup.Service {
		return catchup.New(catchup.Values{NATSURLs: []string{"nats://127.0.0.1:1"}, TokenFile: tokenFile(t, serviceToken), ProgramRecordsFile: file}, slog.New(slog.DiscardHandler), clock.Real())
	}
	require.ErrorIs(t, service().Run(testnats.Context(t)), os.ErrNotExist)
	require.NoError(t, os.WriteFile(file, []byte(`{"everyone":{"follow":["private.ALPHA.>"]}}`), 0o600))
	require.ErrorContains(t, service().Run(testnats.Context(t)), "it belongs to a private project")
}
