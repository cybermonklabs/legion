//go:build natslive

package calls

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type searcherWith struct {
	*search.Searcher
	before, after func()
}

func (s searcherWith) Page(ctx context.Context, q search.Question) (search.Page, search.Cleanup, error) {
	if s.before != nil {
		s.before()
	}
	page, cleanup, err := s.Searcher.Page(ctx, q)
	if s.after != nil {
		s.after()
	}
	return page, cleanup, err
}

func (r *rig) searcher() *search.Searcher {
	r.t.Helper()
	conn, err := testnats.AwaitConnectSeed(r.t, r.cluster.URL(), "", nats.ReconnectBufSize(-1))
	require.NoError(r.t, err)
	r.t.Cleanup(conn.Close)
	log, err := stores.New(conn, stores.NewPlaces(), stores.TopicRead)
	require.NoError(r.t, err)
	s, err := search.New(conn, log, slog.New(slog.DiscardHandler), clock.Real())
	require.NoError(r.t, err)
	return s
}

func (r *rig) readPage(s Searcher, session string, request native.SessionReadRequest) (StoredPage, error) {
	r.t.Helper()
	request.RequestID = readNonce
	if request.Limit == 0 {
		request.Limit = 50
	}
	got, cleanup, err := r.calls.ReadPage(r.context(), r.conn, s, callerOf(r.t, session, fullScope), request)
	cleanup(testnats.Context(r.t))
	return got, err
}

func (r *rig) page(s Searcher, request native.SessionReadRequest) StoredPage {
	r.t.Helper()
	got, err := r.readPage(s, readerOf, request)
	require.NoError(r.t, err)
	require.Equal(r.t, native.SessionReadPageStatusPage, got.Result.Status)
	require.Equal(r.t, logIdentity, got.Result.LogID)
	return got
}

func (r *rig) refusesPage(s Searcher, session, why string, request native.SessionReadRequest) {
	r.t.Helper()
	_, err := r.readPage(s, session, request)
	var again *lists.TryAgain
	require.ErrorAs(r.t, err, &again)
	require.Equal(r.t, why, again.Why)
}

func numbersIn(page StoredPage) (numbers []uint64) {
	for _, message := range page.Result.Messages {
		numbers = append(numbers, message.LogSeq)
	}
	return numbers
}

func TestAWildcardBringsNoLaneOfAnother(t *testing.T) {
	r := startRig(t)
	s := r.searcher()
	r.listsPrivate("PRIV")
	stranger, own := "notifications.agent.ses_b", "notifications.agent."+readerOf
	putAs := func(subject, first string, text []byte) uint64 {
		t.Helper()
		ack, err := r.js.PublishMsg(&nats.Msg{Subject: subject, Header: nats.Header{native.HeaderOriginSubject: {first}}, Data: text})
		require.NoError(t, err)
		return ack.Sequence
	}
	event := issueText(t, alphaIssue, "ALPHA", `{}`)
	r.put(stranger, textFrom(t, "agent", alphaIssue, "hello"))
	putAs(stranger, alphaIssue, event)
	onTopic := r.put(alphaIssue, event)
	forwarded := putAs(own, alphaIssue, event)
	end := putAs(own, stranger, textFrom(t, "agent", alphaIssue, "hello"))

	page := r.page(s, native.SessionReadRequest{Topic: "notifications.>"})
	require.Equal(t, []string{"private_projects", "github_events", "no_project", "ci_events", "direct_mail"}, page.Result.LeavesOut)
	require.Equal(t, []uint64{onTopic, forwarded}, numbersIn(page))
	require.Equal(t, end, page.Result.Reached)
	require.Equal(t, map[LeftOut]int{LeftWithheld: 3}, page.LeftOut)
}

func TestAReaderGetsWhatItMaySeeOfATopic(t *testing.T) {
	r := startRig(t)
	s := r.searcher()
	all := native.SessionReadRequest{Topic: readTopic}
	r.refusesPage(s, readerOf, "the private projects are unread", native.SessionReadRequest{Topic: "notifications.dispatch.issue.BETA.>"})
	r.listsPrivate("PRIV")
	r.fill(1)
	whole := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{"text":"hello"}`))
	r.put("notifications.dispatch.issue.PRIV.PRIV-1.issue.updated", issueText(t, "notifications.dispatch.issue.PRIV.PRIV-1.issue.updated", "PRIV", `{}`))
	r.put("notifications.team.alpha", textFrom(t, "agent", "notifications.team.alpha", "hello"))
	stored, err := r.js.GetMsg(bus.Stream, whole)
	require.NoError(t, err)
	testwait.Until(t, "a later millisecond than that of the first message", func() (time.Time, bool) {
		now := testwait.Now()
		return now, now.UnixMilli() > stored.Time.UnixMilli()
	})
	cut := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{"blocked_by":["PRIV-2","ALPHA-2"]}`))
	end := r.put("notifications.dispatch.issue.BETA.BETA-1.issue.updated", []byte("no envelope"))

	first := r.page(s, native.SessionReadRequest{Topic: readTopic, Limit: 1})
	require.Equal(t, []uint64{whole}, numbersIn(first))
	require.Equal(t, whole, first.Result.Reached)
	require.True(t, first.Result.More)
	require.Contains(t, first.Result.Messages[0].Body, "hello")

	rest := r.page(s, native.SessionReadRequest{Topic: readTopic, After: &native.SessionLogPlace{LogID: logIdentity, LogSeq: whole}})
	require.Equal(t, []uint64{cut}, numbersIn(rest))
	require.Equal(t, end, rest.Result.Reached)
	require.False(t, rest.Result.More)
	require.Equal(t, map[LeftOut]int{LeftWithheld: 2}, rest.LeftOut)
	require.Contains(t, rest.Result.Messages[0].Body, "ALPHA-2")
	require.NotContains(t, rest.Result.Messages[0].Body, "PRIV-2")
	require.Len(t, rest.Texts, 1)

	late := r.page(s, native.SessionReadRequest{Topic: readTopic, Since: rest.Result.Messages[0].FirstAt})
	require.Equal(t, []uint64{cut}, numbersIn(late))

	other, err := r.readPage(s, readerOf, native.SessionReadRequest{Topic: readTopic, After: &native.SessionLogPlace{LogID: "log-b." + lossValue, LogSeq: 1}})
	require.NoError(t, err)
	require.Equal(t, native.SessionReadPageResult{Status: "other_log"}, other.Result)
	for topic, want := range map[string]native.SessionReadPageResult{
		"notifications.agent.ses_b":                    {Status: "refused", Reason: "name_of_another_session"},
		"notifications.ci.acme":                        {Status: "refused", Reason: "raw_ci", Instead: "notifications.github.<owner>.<repo>.ci.>"},
		"notifications.dispatch.issue.PRIV.>":          {Status: "refused", Reason: "private_project"},
		"notifications.envoy.notice.ALPHA." + readerOf: {Status: "refused", Reason: "private_lane"},
	} {
		refused, err := r.readPage(s, readerOf, native.SessionReadRequest{Topic: topic})
		require.NoError(t, err)
		require.Equal(t, want, refused.Result, topic)
	}

	busy := searcherWith{Searcher: s, before: func() {
		r.refusesPage(s, readerOf, "another search of the session is under way", all)
		_, err := r.readPage(s, "ses_b", all)
		require.NoError(t, err)
	}}
	require.Equal(t, []uint64{whole, cut}, numbersIn(r.page(busy, all)))
	require.Equal(t, []uint64{whole, cut}, numbersIn(r.page(s, all)))

	unsynced := searcherWith{Searcher: s, after: func() {
		require.NoError(t, r.js.PurgeStream("KV_"+bus.PrivateProjectsBucket, &nats.StreamPurgeRequest{Subject: "$KV." + bus.PrivateProjectsBucket + "." + bus.PrivateProjectsSyncedKey}))
		r.advance(topics.PrivateFor + time.Second)
	}}
	waits := r.page(unsynced, all)
	require.Empty(t, waits.Result.Messages)
	require.Equal(t, whole-1, waits.Result.Reached)
	require.True(t, waits.Result.More)
}
