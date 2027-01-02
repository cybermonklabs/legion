//go:build natslive

package calls

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/search"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type searcherWith struct {
	Searcher
	before, after func()
}

func (s searcherWith) Page(ctx context.Context, conn *nats.Conn, log search.Log, q search.Question) (search.Page, search.Cleanup, error) {
	if s.before != nil {
		s.before()
	}
	page, cleanup, err := s.Searcher.Page(ctx, conn, log, q)
	if s.after != nil {
		s.after()
	}
	return page, cleanup, err
}

func newSearcher() Searcher { return search.New(slog.New(slog.DiscardHandler), clock.Real()) }

func (r *rig) readPage(s Searcher, session string, request native.SessionReadRequest) (StoredPage, error) {
	r.t.Helper()
	return r.readPageAs(s, callerOf(r.t, session, fullScope), request)
}

func (r *rig) readPageAs(s Searcher, caller Caller, request native.SessionReadRequest) (StoredPage, error) {
	r.t.Helper()
	request.RequestID = readNonce
	if request.Limit == 0 {
		request.Limit = 50
	}
	got, cleanup, err := r.calls.ReadPage(r.context(), r.conn, s, caller, request)
	cleanup(testnats.Context(r.t))
	return got, err
}

func (r *rig) pageForFullMember(s Searcher, request native.SessionReadRequest) StoredPage {
	r.t.Helper()
	got, err := r.readPageAs(s, callerOf(r.t, pageReader, fullMember()), request)
	require.NoError(r.t, err)
	require.Equal(r.t, native.SessionReadPageStatusPage, got.Result.Status)
	return got
}

func (r *rig) page(s Searcher, request native.SessionReadRequest) StoredPage {
	r.t.Helper()
	got, err := r.readPage(s, pageReader, request)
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

func TestHiddenTextsTakeNoPlaceInTheLimit(t *testing.T) {
	r := startRig(t)
	r.listsPrivate("PRIV")
	r.calls.settings.SourceCheck = true
	start := r.put("notifications.deploy.finished", []byte("before the topic"))
	r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{},"protected_projects":["PRIV"]`))
	r.put(alphaIssue, textFrom(t, "whatsapp", alphaIssue, `{}`))
	visible := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{}`))
	s := newSearcher()
	for _, after := range []*native.SessionLogPlace{nil, {LogID: logIdentity, LogSeq: start}} {
		page := r.pageForFullMember(s, native.SessionReadRequest{Topic: readTopic, After: after, Limit: 1})
		require.Equal(t, []uint64{visible}, numbersIn(page))
		require.Equal(t, visible, page.Result.Reached)
		require.Equal(t, map[LeftOut]int{LeftWithheld: 1, LeftForged: 1}, page.LeftOut)
	}
}

func TestAPageOfHiddenTextsReachesTheEnd(t *testing.T) {
	r := startRig(t)
	r.listsPrivate("PRIV")
	r.calls.settings.SourceCheck = true
	start := r.put("notifications.deploy.finished", []byte("before the topic"))
	r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{},"protected_projects":["PRIV"]`))
	end := r.put(alphaIssue, textFrom(t, "whatsapp", alphaIssue, `{}`))
	s := newSearcher()
	for _, after := range []*native.SessionLogPlace{nil, {LogID: logIdentity, LogSeq: start}} {
		page := r.pageForFullMember(s, native.SessionReadRequest{Topic: readTopic, After: after, Limit: 1})
		require.Empty(t, page.Result.Messages)
		require.Empty(t, page.Result.Unreadable)
		require.Equal(t, end, page.Result.Reached)
		require.False(t, page.Result.More)
		require.Equal(t, map[LeftOut]int{LeftWithheld: 1, LeftForged: 1}, page.LeftOut)
	}
}

func TestAWildcardBringsNoLaneOfAnother(t *testing.T) {
	r := startRig(t)
	s := newSearcher()
	r.listsPrivate("PRIV")
	stranger, own := "notifications.agent.ses_b", "notifications.agent."+pageReader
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

func TestAPageOfATopicThatTheLogDoesNotStoreEndsAtOnce(t *testing.T) {
	r := startRig(t)
	r.listsPrivate()
	stored, err := r.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	stored.Config.Subjects = bus.StreamCarriedSubjects()
	_, err = r.js.UpdateStream(&stored.Config)
	require.NoError(t, err)
	end := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{}`))

	page := r.pageForFullMember(newSearcher(), native.SessionReadRequest{Topic: "notifications.tem.standup"})
	require.Equal(t, native.SessionReadPageResult{
		Status: native.SessionReadPageStatusPage, LogID: logIdentity, Reached: end, LeavesOut: []string{native.SessionTopicGapNotStored},
	}, page.Result)
}

func TestAPageTellsOfAReplacedSessionOnlyByItsHandover(t *testing.T) {
	r := startRig(t)
	s := newSearcher()
	r.listsPrivate()
	const led, stated = "ses_led", "ses_stated"
	numbers := []uint64{r.put(namingTopic, []byte(eventNaming(led))), r.put(namingTopic, []byte(eventNaming(stated)))}
	r.put("notifications.agent."+led, textFrom(t, "agent", "notifications.agent."+led, "hello"))
	all := native.SessionReadRequest{Topic: "notifications.>"}
	bodies := func() (texts []string) {
		page := r.page(s, all)
		require.Equal(t, numbers, numbersIn(page))
		for _, message := range page.Result.Messages {
			texts = append(texts, message.Body)
		}
		return texts
	}
	before := bodies()
	require.NotContains(t, before[0], led)
	require.NotContains(t, before[1], stated)
	names := recordsBucket + "replaced." + pageReader
	r.put(names, []byte(`{"v":1,"sessions":[{"session":"ses_led","since":1,"led":true},{"session":"ses_stated","since":1}],"left_out":0}`))
	after := bodies()
	require.Contains(t, after[0], "title of "+led)
	require.NotContains(t, after[1], stated)
	r.put(names, []byte("no names"))
	r.refusesPage(s, pageReader, "the names of the replaced sessions were not read", all)
}

func TestAWildcardBringsTheRateReportsAndTheOwnLanes(t *testing.T) {
	r := startRig(t)
	s := newSearcher()
	r.listsPrivate("PRIV")
	report := r.put(rateReport, textFrom(t, "legion-daemon", rateReport, `{"calls":3}`))
	r.put(dispatchRate, textFrom(t, "dispatch", dispatchRate, `{"calls":3}`))
	for _, closed := range []string{
		"notifications.envoy.kept.role.reviewer", "notifications.envoy.exceptions.notifications.agent.ses_b", "notifications.envoy.takeover.role.reviewer",
		"notifications.envoy.list.ses_b", "notifications.role.reviewer", "notifications.dispatch.agent.ALPHA.ses_b", "notifications.github._._.merge_state.ses_b.acme.widgets.7",
	} {
		r.put(closed, textFrom(t, "agent", closed, "hello"))
	}
	const fromDispatch, merged = "notifications.dispatch.agent.ALPHA." + pageReader, "notifications.github._._.merge_state." + pageReader + ".acme.widgets.7"
	mail := r.put(fromDispatch, textFrom(t, "agent", fromDispatch, "hello"))
	merge := r.put(merged, textFrom(t, "github", merged, `{"state":"clean"}`))

	page := r.pageForFullMember(s, native.SessionReadRequest{Topic: "notifications.>"})
	require.Equal(t, []uint64{report, mail, merge}, numbersIn(page))
	require.Equal(t, "legion-daemon", page.Result.Messages[0].Publisher)
	require.Equal(t, map[LeftOut]int{LeftWithheld: 8}, page.LeftOut)
}

func TestAPageNamesAMessageOfWhichNobodyGetsACopy(t *testing.T) {
	r := startRig(t)
	s := newSearcher()
	r.listsPrivate("ALPHA")
	all := native.SessionReadRequest{Topic: "notifications.>"}
	broken := r.put(alphaIssue, []byte("no envelope"))
	whole := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{}`))
	odd := r.put(oddSubject, textFrom(t, "agent", alphaIssue, "hello"))
	private := r.put(oddSubject, textFrom(t, "agent", privIssue, "hello"))
	end := r.put("notifications.team.alpha", []byte("no envelope"))

	page := r.pageForFullMember(s, all)
	require.Equal(t, []uint64{whole}, numbersIn(page))
	require.Equal(t, []native.SessionLogRange{{From: broken, To: broken}, {From: odd, To: odd}, {From: private, To: private}}, page.Result.Unreadable)
	require.Equal(t, end, page.Result.Reached)
	require.Equal(t, map[LeftOut]int{LeftUnreadable: 3, LeftForged: 1}, page.LeftOut)

	r.listsPrivate("PRIV")
	page = r.pageForFullMember(s, all)
	require.Equal(t, []uint64{whole}, numbersIn(page))
	require.Equal(t, []native.SessionLogRange{{From: broken, To: broken}, {From: odd, To: odd}}, page.Result.Unreadable, "the last one is of PRIV")
	require.Equal(t, map[LeftOut]int{LeftWithheld: 1, LeftUnreadable: 2, LeftForged: 1}, page.LeftOut)
}

func TestAReaderGetsWhatItMaySeeOfATopic(t *testing.T) {
	r := startRig(t)
	s := newSearcher()
	all := native.SessionReadRequest{Topic: readTopic}
	r.refusesPage(s, pageReader, "the private projects are unread", native.SessionReadRequest{Topic: "notifications.dispatch.issue.BETA.>"})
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
	text := issueText(t, alphaIssue, "ALPHA", `{"blocked_by":["PRIV-2","ALPHA-2"]}`)
	cut := r.put(alphaIssue, text)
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

	other, err := r.readPage(s, pageReader, native.SessionReadRequest{Topic: readTopic, After: &native.SessionLogPlace{LogID: "log-b." + lossValue, LogSeq: 1}})
	require.NoError(t, err)
	require.Equal(t, native.SessionReadPageResult{Status: "other_log"}, other.Result)
	for topic, want := range map[string]native.SessionReadPageResult{
		"notifications.agent.ses_b":                                 {Status: "refused", Reason: "name_of_another_session"},
		"notifications.ci.acme":                                     {Status: "refused", Reason: "raw_ci", Instead: "notifications.github.<owner>.<repo>.ci.>"},
		"notifications.dispatch.issue.PRIV.>":                       {Status: "refused", Reason: "private_project"},
		"notifications.envoy.notice.ALPHA." + pageReader:            {Status: "refused", Reason: "private_lane"},
		"notifications.envoy.brokerwake." + pageReader:              {Status: "refused", Reason: "private_lane"},
		"notifications.envoy.list." + pageReader:                    {Status: "refused", Reason: "private_lane"},
		"notifications.envoy.>":                                     {Status: "refused", Reason: "private_lane"},
		"notifications.envoy.github_rate.>":                         {Status: "refused", Reason: "limited_member"},
		"notifications.github._._.merge_state.ses_b.>":              {Status: "refused", Reason: "private_lane"},
		"notifications.github._._.merge_state." + pageReader + ".>": {Status: "refused", Reason: "limited_member"},
	} {
		refused, err := r.readPage(s, pageReader, native.SessionReadRequest{Topic: topic})
		require.NoError(t, err)
		require.Equal(t, want, refused.Result, topic)
	}

	busy := searcherWith{Searcher: s, before: func() {
		r.refusesPage(s, pageReader, "another search of the session is under way", all)
		_, err := r.readPage(s, "ses_b", all)
		require.NoError(t, err)
	}}
	require.Equal(t, []uint64{whole, cut}, numbersIn(r.page(busy, all)))
	require.Equal(t, []uint64{whole, cut}, numbersIn(r.page(s, all)))

	waits := r.page(searcherWith{Searcher: s, after: r.unfinishesList}, all)
	require.Empty(t, waits.Result.Messages)
	require.Equal(t, whole-1, waits.Result.Reached)
	require.True(t, waits.Result.More)

	r.damages(text)
	r.listsPrivate("PRIV")
	first = r.page(s, native.SessionReadRequest{Topic: readTopic, Limit: 1})
	require.Equal(t, []uint64{whole}, numbersIn(first))
	came := r.put(alphaIssue, issueText(t, alphaIssue, "ALPHA", `{}`))
	end = r.put(privIssue, issueText(t, privIssue, "PRIV", `{}`))
	rest = r.page(s, native.SessionReadRequest{Topic: readTopic, After: &native.SessionLogPlace{LogID: logIdentity, LogSeq: first.Result.Reached}})
	require.Equal(t, []uint64{came}, numbersIn(rest))
	require.Equal(t, []native.SessionLogRange{{From: cut, To: cut}}, rest.Result.Unreadable)
	require.Equal(t, map[LeftOut]int{LeftWithheld: 3}, rest.LeftOut)
	require.Equal(t, end, rest.Result.Reached)
	require.False(t, rest.Result.More)
}
