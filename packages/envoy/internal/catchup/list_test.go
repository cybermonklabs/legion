package catchup_test

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/internal/catchup/duties"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/search"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolecaller"
	"github.com/sjawhar/envoy/topology"
)

const (
	benchToken   = "a-bench-token"
	benchSession = "ses_c"

	callLimit = 9 * time.Second
	mailLimit = 4 * time.Second
)

var benchScope = native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"ALPHA"}, BindingGeneration: 1, OnBehalfOf: "person:alex@example.com"}

type fakeCalls struct {
	queue   func(waiting context.Context, session string) (awaitGroup func(context.Context) error, err error)
	list    func(caller calls.Caller, request native.SessionListRequest, writePresence func() error) (native.SessionListResult, error)
	mail    func(caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error)
	receipt func(caller calls.Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error)
	refuse  func(caller calls.Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error)
	page    func(ctx context.Context, request native.SessionReadRequest) (calls.StoredPage, search.Cleanup, error)
	one     func(asked native.SessionReadOneRequest) (calls.StoredOne, error)
	stands  func(session string) (native.HeartbeatMail, error)
	follows func()
	owed    func(session string, programs []map[string]uint64) (*calls.Owed, error)
	report  func(session string, stopped lists.Case) (calls.Report, error)
	again   func(request calls.GiveAgainRequest) (calls.Given, error)
	place   func(session string) (calls.PlaceSet, error)
	ends    func(session string, request native.MoveEndRequest) (native.MoveEndResult, error)
	asked   atomic.Int64
}

func (f *fakeCalls) Queue(waiting context.Context, _ stores.Conns, session string) (awaitGroup func(context.Context) error, err error) {
	if f.queue == nil {
		return nil, nil
	}
	return f.queue(waiting, session)
}

func (f *fakeCalls) List(ctx context.Context, _ stores.Conns, caller calls.Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error) {
	f.asked.Add(1)
	return f.list(caller, request, func() error { return writePresence(ctx) })
}

func (f *fakeCalls) Mail(_ context.Context, _ stores.Conns, caller calls.Caller, request native.SessionMailRequest) (native.SessionMailPage, error) {
	f.asked.Add(1)
	return f.mail(caller, request)
}

func (f *fakeCalls) Receipt(_ context.Context, _ stores.Conns, caller calls.Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
	f.asked.Add(1)
	return f.receipt(caller, request)
}

func (f *fakeCalls) Refuse(_ context.Context, _ stores.Conns, caller calls.Caller, request native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
	f.asked.Add(1)
	return f.refuse(caller, request)
}

func (f *fakeCalls) ReadPage(ctx context.Context, _ stores.Conns, _ calls.Searcher, _ calls.Caller, request native.SessionReadRequest) (calls.StoredPage, search.Cleanup, error) {
	f.asked.Add(1)
	return f.page(ctx, request)
}

func (f *fakeCalls) ReadOne(_ context.Context, _ stores.Conns, _ calls.Caller, asked native.SessionReadOneRequest) (calls.StoredOne, error) {
	f.asked.Add(1)
	return f.one(asked)
}

func (f *fakeCalls) MailStands(_ context.Context, _ stores.Conns, session string) (native.HeartbeatMail, *calls.Followed, error) {
	f.asked.Add(1)
	mail, err := f.stands(session)
	if f.follows == nil {
		return mail, nil, err
	}
	return mail, &calls.Followed{}, err
}

func (f *fakeCalls) FollowUp(context.Context, stores.Conns, *calls.Followed) error {
	f.follows()
	return nil
}

func (f *fakeCalls) NamesStand(context.Context, *stores.Store, string) error { return nil }

func (f *fakeCalls) GoThrough(context.Context, *stores.Store, string) error { return nil }

func (f *fakeCalls) OldestOwed(_ context.Context, _ stores.Conns, session string, programs []map[string]uint64) (*calls.Owed, error) {
	return f.owed(session, programs)
}

func (f *fakeCalls) Report(_ context.Context, _ stores.Conns, session string, stopped lists.Case) (calls.Report, error) {
	f.asked.Add(1)
	return f.report(session, stopped)
}

func (f *fakeCalls) GiveAgain(_ context.Context, _ stores.Conns, request calls.GiveAgainRequest) (calls.Given, error) {
	f.asked.Add(1)
	return f.again(request)
}

func (f *fakeCalls) SetPlace(_ context.Context, _ stores.Conns, session string) (calls.PlaceSet, error) {
	f.asked.Add(1)
	return f.place(session)
}

func (f *fakeCalls) EndByMove(_ context.Context, _ stores.Conns, session string, request native.MoveEndRequest) (native.MoveEndResult, error) {
	f.asked.Add(1)
	return f.ends(session, request)
}

type waveClock struct{ *clocktest.Fake }

func (waveClock) AfterFunc(d time.Duration, end func()) clock.Timer {
	return clock.Real().AfterFunc(d, end)
}

const benchOldMailBytes = 2 << 30

type benchWith struct {
	calls     *fakeCalls
	grant     *natsgrant.Permissions
	prepare   func(*catchup.Service)
	notReady  string
	asksEnd   bool
	noOldMail bool
	twoSets   bool
	dials     func(set topology.ServerSet, url string) string
}

type bench struct {
	service   *catchup.Service
	clock     *clocktest.Fake
	logs      *logtest.Buffer
	calls     *fakeCalls
	conn      *natsgo.Conn
	js        jetstream.JetStream
	contextID string
	replies   string
	answers   chan *natsgo.Msg
	stop      func() error
}

func startBench(t *testing.T, with benchWith) *bench {
	t.Helper()
	answer := natsgrant.CatchupAnswer()
	if with.grant != nil {
		answer = *with.grant
	}
	entry := func(user string, grant natsgrant.Permissions) string {
		list := func(subjects []string) string { return `[ "` + strings.Join(subjects, `", "`) + `" ]` }
		return fmt.Sprintf("{ user: %q, password: %q, permissions: { publish: { allow: %s }, subscribe: { allow: %s } } }",
			user, benchToken, list(grant.Publish), list(grant.Subscribe))
	}
	config := fmt.Sprintf("authorization { users = [\n{ user: admin, password: admin }\n%s\n%s\n] }\nno_auth_user: admin\n",
		entry(natsgrant.KindCatchupAnswer, answer), entry(natsgrant.KindCatchupStore, natsgrant.CatchupStore()))
	start := func(set topology.ServerSet) (string, *natsgo.Conn) {
		_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
		conn := testnats.Connect(t, url)
		if with.dials != nil {
			url = with.dials(set, url)
		}
		return url, conn
	}
	url, stored := start(topology.LogServers)
	values := catchup.Values{NATSURLs: []string{url}, TokenFile: tokenFile(t, benchToken), OldMailBytes: benchOldMailBytes}
	if with.noOldMail {
		values.OldMailBytes = 0
	}
	b := &bench{
		clock: clocktest.New(time.Now()), logs: &logtest.Buffer{}, calls: cmp.Or(with.calls, &fakeCalls{}),
		conn: stored, answers: make(chan *natsgo.Msg, 64),
	}
	if with.twoSets {
		url, b.conn = start(topology.NativeServers)
		values.NativeNATSURLs = []string{url}
	}
	testnats.CreateStreamOn(t, stored, natsgo.StreamConfig{
		Name: "KV_" + native.PresenceBucket, Subjects: []string{"$KV." + native.PresenceBucket + ".>"}, Storage: natsgo.FileStorage, Replicas: 1,
		MaxMsgsPerSubject: 1, MaxAge: time.Hour, Discard: natsgo.DiscardNew, DenyDelete: true, AllowDirect: true,
	})
	var err error
	b.js, err = jetstream.New(stored, testnats.RequestTimeout(t))
	require.NoError(t, err)
	b.contextID, err = benchScope.ContextID(benchSession)
	require.NoError(t, err)
	b.replies, err = native.SessionServiceReplyPrefix(benchSession, b.contextID)
	require.NoError(t, err)
	_, err = b.conn.ChanSubscribe(b.replies+".>", b.answers)
	require.NoError(t, err)

	b.service = catchup.New(values, slog.New(slog.NewJSONHandler(b.logs, nil)), waveClock{b.clock})
	b.service.AnswerBy(b.calls)
	b.service.ListPrivateBy(clocktest.New(time.Now()))
	if !with.asksEnd {
		b.service.EndsBy(func() (time.Duration, error) { return natsgrant.MailLoginLife, nil })
	}
	b.service.KeepDutiesBy(func(ctx context.Context, _ duties.Settings, _ string, _ duties.Work) { <-ctx.Done() })
	if with.prepare != nil {
		with.prepare(b.service)
	}
	ctx, end := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- b.service.Run(ctx) }()
	b.stop = func() error {
		end()
		err := testwait.Receive(t, "the replica to stop", ended)
		ended <- err
		return err
	}
	t.Cleanup(func() {
		end()
		testwait.ReceiveInCleanup(t, "the replica to end", ended)
		if t.Failed() {
			t.Logf("the replica's log:\n%s", b.logs)
		}
	})
	testwait.Until(t, "the replica to take calls", func() (string, bool) {
		status, body := b.get("/readyz")
		if with.notReady != "" {
			return body, status == http.StatusServiceUnavailable && strings.Contains(body, with.notReady)
		}
		return body, status == http.StatusOK
	})
	return b
}

func (b *bench) get(path string) (int, string) {
	recorder := httptest.NewRecorder()
	b.service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder.Code, recorder.Body.String()
}

func (b *bench) metric(t *testing.T, series string) float64 {
	t.Helper()
	_, body := b.get("/metrics")
	return sampled(t, body, series)
}

func sampled(t *testing.T, body, series string) (sum float64) {
	t.Helper()
	pattern := regexp.QuoteMeta(series)
	if open, labelled := strings.CutSuffix(series, "}"); labelled {
		pattern = regexp.QuoteMeta(open) + `(?:,cause="[a-z_]+")?}`
	}
	samples := regexp.MustCompile(`(?m)^`+pattern+` (\S+)$`).FindAllStringSubmatch(body, -1)
	require.NotEmpty(t, samples, "no sample of %s in\n%s", series, body)
	for _, sample := range samples {
		value, err := strconv.ParseFloat(sample[1], 64)
		require.NoError(t, err)
		sum += value
	}
	return sum
}

func (b *bench) awaitMetric(t *testing.T, series string, want float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to be %g", series, want), func() (float64, bool) {
		got := b.metric(t, series)
		return got, got == want
	})
}

func TestTheWordOfARefusalIsThatOfItsError(t *testing.T) {
	t.Parallel()
	for err, word := range map[error]lists.Cause{
		lists.ErrOtherStore: lists.CauseOtherIdentity, calls.ErrTwoLogs: lists.CauseOtherIdentity, calls.ErrCopyUnanswered: "no_answer",
	} {
		require.Equal(t, word, catchup.CauseOf(t.Context(), err), err)
	}
}

func (b *bench) listed(t *testing.T, outcome string) float64 {
	t.Helper()
	return b.metric(t, fmt.Sprintf("envoy_catchup_calls_total{call=%q,outcome=%q}", native.SessionCallVerbList, outcome))
}

func (b *bench) subject(t *testing.T, verb string) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(verb, benchSession, b.contextID)
	require.NoError(t, err)
	return subject
}

func (b *bench) answer(t *testing.T, id string) []byte {
	t.Helper()
	msg := testwait.Receive(t, "the answer to the request "+id, b.answers)
	require.Equal(t, b.replies+"."+id, msg.Subject)
	return msg.Data
}

func benchID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

func stating(t *testing.T, authority native.RoleRequestAuthority) string {
	t.Helper()
	header, err := native.EncodeRoleRequestAuthority(authority)
	require.NoError(t, err)
	return string(header)
}

func (b *bench) callList(t *testing.T, request native.SessionListRequest, stated ...string) (id string) {
	t.Helper()
	request.RequestID = benchID()
	body, err := native.EncodeSessionListRequest(request)
	require.NoError(t, err)
	require.NoError(t, b.conn.PublishMsg(&natsgo.Msg{Subject: b.subject(t, native.SessionCallVerbList), Header: natsgo.Header{rolecaller.AuthorityHeader: stated}, Data: body}))
	return request.RequestID
}

func (b *bench) list(t *testing.T, request native.SessionListRequest, stated ...string) native.SessionCallAnswer[native.SessionListResult] {
	t.Helper()
	id := b.callList(t, request, stated...)
	answer, err := native.DecodeSessionListAnswer(b.answer(t, id))
	require.NoError(t, err)
	require.Equal(t, id, answer.RequestID)
	return answer
}

func requireWait(t *testing.T, ms uint64, least, most time.Duration) {
	t.Helper()
	require.GreaterOrEqual(t, ms, uint64(least.Milliseconds()))
	require.LessOrEqual(t, ms, uint64(most.Milliseconds()))
}

var (
	endsItsList    = native.SessionListRequest{End: strings.Repeat("e", 32)}
	changesItsList = native.SessionListRequest{Base: &native.SessionListBase{LogID: "log-1", ListSeq: 7, Write: strings.Repeat("a", 32)}, Add: []string{"notifications.agent.x"}}
	listEnded      = native.SessionListResult{Status: native.SessionListStatusEnded}
)

func signsIn(session string) native.SessionListRequest {
	return native.SessionListRequest{Start: true, NewSession: true, Presence: &native.Presence{SessionID: session, ClientInstanceID: "c1", Host: "devbox"}}
}

func TestTheRightsOfACallMustFitItsSubject(t *testing.T) {
	t.Parallel()
	callers := make(chan calls.Caller, 1)
	b := startBench(t, benchWith{calls: &fakeCalls{list: func(caller calls.Caller, _ native.SessionListRequest, _ func() error) (native.SessionListResult, error) {
		callers <- caller
		return listEnded, nil
	}}})
	scoped := func(change func(*native.CanonicalScope)) string {
		scope := benchScope
		change(&scope)
		return stating(t, native.RoleRequestAuthority{Scope: &scope})
	}
	own := scoped(func(*native.CanonicalScope) {})
	require.Equal(t, &listEnded, b.list(t, endsItsList, own).Result)
	require.Equal(t, calls.Caller{Session: benchSession, ContextID: b.contextID, Scope: benchScope}, testwait.Receive(t, "the caller", callers))

	for name, stated := range map[string][]string{
		"no header":         nil,
		"two headers":       {own, own},
		"another person":    {scoped(func(s *native.CanonicalScope) { s.OnBehalfOf = "person:sam@example.com" })},
		"one project more":  {scoped(func(s *native.CanonicalScope) { s.Projects = []string{"ALPHA", "BETA"} })},
		"a listener's form": {stating(t, native.RoleRequestAuthority{Ceiling: &benchScope})},
		"no rights at all":  {`{"scope":"person:alex@example.com"`},
	} {
		answer := b.list(t, endsItsList, stated...)
		require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 60_000}, answer.Refusal, name)
	}
	require.EqualValues(t, 1, b.calls.asked.Load(), "a call whose rights do not fit was carried out")
	b.awaitMetric(t, `envoy_catchup_calls_total{call="list",outcome="end_unavailable"}`, 6)
	require.Equal(t, 1, strings.Count(b.logs.String(), "cannot go by the rights that a call states"), "lines within one minute")
	require.NotContains(t, b.logs.String(), "example.com")
}

func TestACallWithoutAnIDGetsNoAnswer(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	subject := b.subject(t, native.SessionCallVerbList)
	id := benchID()
	whole := fmt.Sprintf(`{"request_id":%q,"end":true,"list_id":"l1"}`, id)
	for _, wrong := range []struct{ subject, body string }{
		{subject, `no object`},
		{subject, `{}`},
		{subject, `{"request_id":"short","end":true,"list_id":"l1"}`},
		{strings.TrimSuffix(subject, b.contextID) + "x", whole},
	} {
		require.NoError(t, b.conn.Publish(wrong.subject, []byte(wrong.body)))
	}
	b.awaitMetric(t, `envoy_catchup_calls_total{call="list",outcome="no_request_id"}`, 4)

	require.NoError(t, b.conn.Publish(subject, fmt.Appendf(nil, `{"request_id":%q,"start":true}`, id)))
	answer, err := native.DecodeSessionListAnswer(b.answer(t, id))
	require.NoError(t, err)
	require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}, answer.Refusal)
	require.Empty(t, b.answers)
	b.awaitMetric(t, `envoy_catchup_calls_total{call="list",outcome="bad_request"}`, 1)
	require.Zero(t, b.calls.asked.Load())
}

func TestEachOutcomeOfAListIsAnsweredAndCounted(t *testing.T) {
	t.Parallel()
	type outcome struct {
		result native.SessionListResult
		err    error
	}
	next := make(chan outcome, 1)
	b := startBench(t, benchWith{calls: &fakeCalls{list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
		o := <-next
		return o.result, o.err
	}}})
	own := stating(t, native.RoleRequestAuthority{Scope: &benchScope})
	list := &native.SessionList{
		SessionListBase: native.SessionListBase{LogID: "log-1", ListSeq: 7, Write: strings.Repeat("a", 32)},
		ListID:          "list-1", Topics: []string{"notifications.agent.x"}, TakenOff: map[string][]string{},
	}
	for want, result := range map[string]native.SessionListResult{
		native.SessionListStatusStored:  {Status: native.SessionListStatusStored, List: list, Added: []string{}},
		native.SessionListStatusChanged: {Status: native.SessionListStatusChanged, List: list, ContextID: b.contextID},
		native.SessionListStatusNoList:  {Status: native.SessionListStatusNoList},
		native.SessionListStatusEnded:   listEnded,
	} {
		next <- outcome{result: result}
		answer := b.list(t, endsItsList, own)
		require.Nil(t, answer.Refusal, want)
		require.Equal(t, &result, answer.Result, want)
		b.awaitMetric(t, fmt.Sprintf("envoy_catchup_calls_total{call=\"list\",outcome=%q}", want), 1)
	}

	next <- outcome{err: fmt.Errorf("a list: %w", &calls.Refused{Code: native.SessionCallRefusalListTooLarge})}
	require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}, b.list(t, endsItsList, own).Refusal)
	b.awaitMetric(t, `envoy_catchup_calls_total{call="list",outcome="list_too_large"}`, 1)

	fault, gapsFull := errors.New("a fault"), &lists.TryAgain{Why: "a test", GapsFull: true}
	for name, row := range map[string]struct {
		request     native.SessionListRequest
		err         error
		gapsFull    bool
		least, most time.Duration
	}{
		"a fault in an end":                {endsItsList, fault, false, calls.RetryMin, calls.RetryMax},
		"a fault in a change":              {changesItsList, gapsFull, true, calls.RetryMin, calls.RetryMax},
		"a fault in a sign-in":             {signsIn(benchSession), &lists.TryAgain{Why: "a test", Group: true}, false, calls.RetryMin, calls.RetryMax},
		"a sign-in behind others":          {signsIn(benchSession), &lists.TryAgain{Why: "a test", Crowded: true}, false, calls.SignInRetryMin, calls.SignInRetryMax},
		"a sign-in that waits for a group": {signsIn(benchSession), &lists.TryAgain{Why: "a test", Crowded: true, Group: true}, false, calls.SignInRetryMin, calls.SignInRetryMax},
	} {
		next <- outcome{err: row.err}
		refusal := b.list(t, row.request, own).Refusal
		require.NotNil(t, refusal, name)
		require.Equal(t, native.SessionCallRefusalUnavailable, refusal.Code, name)
		require.Equal(t, row.gapsFull, refusal.GapsFull, name)
		requireWait(t, refusal.RetryAfterMs, row.least, row.most)
	}
	for counted, times := range map[string]float64{"end_unavailable": 1, "unavailable": 2, "no_place": 1, "no_group": 1} {
		b.awaitMetric(t, calledWith(native.SessionCallVerbList, counted), times)
	}

	next <- outcome{result: native.SessionListResult{Status: native.SessionListStatusEnded, CameBy: 1}}
	b.callList(t, endsItsList, own)
	b.awaitMetric(t, `envoy_catchup_calls_total{call="list",outcome="not_sent"}`, 1)
}

func TestTheSignInOfAListWritesItsPresence(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{calls: &fakeCalls{list: func(_ calls.Caller, _ native.SessionListRequest, writePresence func() error) (native.SessionListResult, error) {
		return listEnded, writePresence()
	}}})
	own := stating(t, native.RoleRequestAuthority{Scope: &benchScope})
	require.Equal(t, native.SessionCallRefusalBadRequest, b.list(t, signsIn("ses_other"), own).Refusal.Code)
	require.Zero(t, b.calls.asked.Load())
	require.NotNil(t, b.list(t, signsIn(benchSession), own).Result)
	require.Equal(t, "devbox", b.presence(t, "c1").Host)
	require.EqualValues(t, 1, b.metric(t, "envoy_catchup_write_seconds_count"))
}

func (b *bench) presence(t *testing.T, instance string) native.Presence {
	t.Helper()
	kv, err := b.js.KeyValue(testnats.Context(t), native.PresenceBucket)
	require.NoError(t, err)
	key, err := native.PresenceKey(benchSession, instance)
	require.NoError(t, err)
	stored, err := kv.Get(testnats.Context(t), key)
	require.NoError(t, err)
	record, err := native.DecodePresence(stored.Value())
	require.NoError(t, err)
	return record
}

func TestAListThatHangsIsAnsweredInTime(t *testing.T) {
	t.Parallel()
	entered, hung := make(chan struct{}), make(chan struct{})
	b := startBench(t, benchWith{calls: &fakeCalls{list: func(calls.Caller, native.SessionListRequest, func() error) (native.SessionListResult, error) {
		close(entered)
		<-hung
		return listEnded, nil
	}}})
	defer close(hung)
	until := b.clock.Now().Add(callLimit)
	id := b.callList(t, endsItsList, stating(t, native.RoleRequestAuthority{Scope: &benchScope}))
	b.clock.AwaitArmedAt(t, "the call's limit", until)
	testwait.Receive(t, "the call to be carried out", entered)
	b.clock.Advance(callLimit)
	answer, err := native.DecodeSessionListAnswer(b.answer(t, id))
	require.NoError(t, err)
	require.NotNil(t, answer.Refusal)
	require.Equal(t, native.SessionCallRefusalUnavailable, answer.Refusal.Code)
	requireWait(t, answer.Refusal.RetryAfterMs, calls.RetryMin, calls.RetryMax)
	require.Zero(t, b.metric(t, `envoy_catchup_cases_total{case="build_refused"}`))
}

func TestCallsThatTheClientDropsAreCounted(t *testing.T) {
	t.Parallel()
	const verb, atOnce, sent = native.SessionCallVerbRefuse, 256, 8
	hung := make(chan struct{})
	b := startBench(t, benchWith{calls: &fakeCalls{refuse: func(calls.Caller, native.SessionRefuseRequest) (native.SessionRefuseResult, error) {
		<-hung
		return benchRefused, nil
	}}})
	for range atOnce {
		b.call(t, verb, "ses_hangs")
	}
	testwait.Until(t, "each place of the calls to be taken", func() (int64, bool) {
		taken := b.calls.asked.Load()
		return taken, taken == atOnce
	})
	dropped, err := b.service.CallsPending(verb, 1)
	require.NoError(t, err)
	for range sent {
		b.call(t, verb, "ses_hangs")
	}
	testwait.Until(t, "the client to drop calls", func() (int, bool) {
		n := dropped()
		return n, n >= sent-2
	})
	close(hung)
	testwait.Until(t, "the dropped calls to be counted", func() (string, bool) {
		b.call(t, verb, "ses_hangs")
		return "", b.metric(t, "envoy_catchup_calls_dropped_total") >= sent-2
	})
	require.Equal(t, 1, strings.Count(b.logs.String(), "could not take calls as fast as they came"), "lines within one minute")
}

func TestEachCaseIsCountedAndWritesOneLineAMinute(t *testing.T) {
	t.Parallel()
	c, logs := clocktest.New(time.Now()), &logtest.Buffer{}
	b := &bench{service: catchup.New(catchup.Values{}, slog.New(slog.NewJSONHandler(logs, nil)), c)}
	type line struct {
		Case    string
		Session string
		LeftOut *int `json:"left_out"`
	}
	var want []line
	finds := func(what lists.Case, session string, writes ...line) {
		t.Helper()
		b.service.Found(what, session)
		want = append(want, writes...)
		var got []line
		for text := range strings.Lines(logs.String()) {
			var l line
			require.NoError(t, json.Unmarshal([]byte(text), &l))
			got = append(got, l)
		}
		require.Equal(t, want, got)
	}
	counted := func(what lists.Case) float64 {
		return b.metric(t, fmt.Sprintf("envoy_catchup_cases_total{case=%q}", what))
	}

	finds(lists.StoreSettings, "ses_a", line{Case: "store_settings", Session: "ses_a"})
	finds(lists.StoreSettings, "ses_b")
	require.EqualValues(t, 2, counted(lists.StoreSettings))
	c.Advance(time.Minute - time.Millisecond)
	finds(lists.NumberWentBack, "ses_b", line{Case: "number_went_back", Session: "ses_b"})
	c.Advance(time.Millisecond)
	finds(lists.StoreSettings, "ses_c", line{Case: "store_settings", Session: "ses_c", LeftOut: new(1)})
	finds(lists.NumberWentBack, "ses_c")
	c.Advance(time.Minute)
	finds(lists.StoreSettings, "ses_a", line{Case: "store_settings", Session: "ses_a"})
	finds(lists.ListOld, "ses_d", line{Case: "list_old", Session: "ses_d"})
	require.EqualValues(t, 4, counted(lists.StoreSettings))
	require.EqualValues(t, 2, counted(lists.NumberWentBack))
	require.EqualValues(t, 1, counted(lists.ListOld))
	finds(lists.HandoverOld, "ses_a", line{Case: "handover_old", Session: "ses_a"})
	require.EqualValues(t, 1, counted(lists.HandoverOld))
}

func TestARecordsStoreWithOtherSettingsIsNotReady(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	_, err := b.js.CreateKeyValue(testnats.Context(t), jetstream.KeyValueConfig{Bucket: topology.SessionRecordsBucket, Metadata: map[string]string{bus.StreamIDMetadataKey: "records-a"}})
	require.NoError(t, err)
	testwait.Until(t, "/readyz to name the store", func() (string, bool) {
		status, body := b.get("/readyz")
		return body, status == http.StatusServiceUnavailable && strings.Contains(body, "session records have unsafe settings")
	})
}

func withoutTheList() natsgrant.Permissions {
	grant := natsgrant.CatchupAnswer()
	grant.Subscribe = slices.DeleteFunc(slices.Clone(grant.Subscribe), func(subject string) bool { return strings.Contains(subject, ".list.") })
	return grant
}

func TestAServerThatRefusesTheListLeavesTheHeartbeats(t *testing.T) {
	t.Parallel()
	grant := withoutTheList()
	b := startBench(t, benchWith{grant: &grant})
	require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
	logtest.AwaitLogged(t, b.logs, "the refused subscription to be logged", "refuses catch-up the calls of list")
}

func TestAReplicaKeepsItsDutiesUntilItStops(t *testing.T) {
	t.Parallel()
	type kept struct {
		settings duties.Settings
		name     string
		work     duties.Work
		ctx      context.Context
	}
	begun := make(chan kept, 4)
	b := startBench(t, benchWith{prepare: func(s *catchup.Service) {
		s.KeepDutiesBy(func(ctx context.Context, settings duties.Settings, name string, work duties.Work) {
			begun <- kept{settings, name, work, ctx}
			<-ctx.Done()
		})
	}})
	first, second := testwait.Receive(t, "the first duty", begun), testwait.Receive(t, "the second duty", begun)
	third, fourth := testwait.Receive(t, "the third duty", begun), testwait.Receive(t, "the fourth duty", begun)
	require.ElementsMatch(t, []string{"renewal", "lists", "looks", "backlog"}, []string{first.name, second.name, third.name, fourth.name})
	require.Regexp(t, `^[0-9a-f]{32}$`, first.settings.Holder)
	require.Equal(t, first.settings.Holder, second.settings.Holder)
	require.Equal(t, first.settings.Holder, third.settings.Holder)
	require.Equal(t, first.settings.Holder, fourth.settings.Holder)
	require.NotNil(t, first.work)
	require.NotNil(t, second.work)
	require.NotNil(t, third.work)
	require.NotNil(t, fourth.work)

	conns, release := first.settings.Hold()
	require.Same(t, b.service.StorageLogin(), conns.Log)
	require.Same(t, b.service.StorageLogin(), conns.Native)
	release()
	first.settings.Holds("lists", true)
	require.EqualValues(t, 1, b.metric(t, `envoy_catchup_duty_held{duty="lists"}`))
	require.Zero(t, b.metric(t, `envoy_catchup_duty_held{duty="renewal"}`))
	first.settings.Open(3)
	first.settings.Holds("renewal", false)
	require.EqualValues(t, 3, b.metric(t, "envoy_catchup_lists_uncompared"))
	first.settings.Holds("lists", false)
	require.Zero(t, b.metric(t, `envoy_catchup_duty_held{duty="lists"}`))
	require.Zero(t, b.metric(t, "envoy_catchup_lists_uncompared"), "a replica that lost the duty still tells of open lists")
	first.settings.Ran("renewal")
	require.EqualValues(t, b.clock.Now().Unix(), b.metric(t, `envoy_catchup_duty_last_run_timestamp_seconds{duty="renewal"}`))
	first.settings.Holds("looks", true)
	require.EqualValues(t, 1, b.metric(t, `envoy_catchup_duty_held{duty="looks"}`))
	require.Zero(t, b.metric(t, `envoy_catchup_lists_total{what="handed_over"}`))

	require.NoError(t, b.stop())
	require.Error(t, first.ctx.Err())
	require.Error(t, second.ctx.Err())
	require.Error(t, third.ctx.Err())
	require.Error(t, fourth.ctx.Err())
	require.Empty(t, begun)
	require.NotContains(t, b.logs.String(), "ENVOY_CATCHUP_OLD_MAIL_GIB")
}

func TestAReplicaWithoutMemoryForOldMailLeavesItToTheOthers(t *testing.T) {
	t.Parallel()
	begun := make(chan string, 4)
	b := startBench(t, benchWith{noOldMail: true, prepare: func(s *catchup.Service) {
		s.KeepDutiesBy(func(ctx context.Context, _ duties.Settings, name string, _ duties.Work) {
			begun <- name
			<-ctx.Done()
		})
	}})
	first, second, third := testwait.Receive(t, "the first duty", begun), testwait.Receive(t, "the second duty", begun), testwait.Receive(t, "the third duty", begun)
	require.ElementsMatch(t, []string{"renewal", "lists", "looks"}, []string{first, second, third})
	require.NoError(t, b.stop())
	require.Empty(t, begun)
	require.Equal(t, 1, strings.Count(b.logs.String(), "ENVOY_CATCHUP_OLD_MAIL_GIB is not set"))
}

func TestASessionCountsAsPresentUntilItsAbsenceIsKnown(t *testing.T) {
	t.Parallel()
	b := startBench(t, benchWith{})
	seen := func(session string) lists.Attendance {
		attendance, err := b.service.Seen(testwait.Context(t), session)
		require.NoError(t, err)
		return attendance
	}
	require.Equal(t, lists.Attendance{Present: true}, seen("ses_gone"), "the service itself has not been back for long enough")

	record, err := native.EncodeReadServiceRecord(native.ReadServiceRecord{Since: time.Now().Add(-time.Hour), Previous: time.Now().Add(-time.Second)})
	require.NoError(t, err)
	_, err = b.js.Publish(testnats.Context(t), "$KV."+native.PresenceBucket+"."+native.ReadServiceKey, record)
	require.NoError(t, err)
	require.Equal(t, lists.Attendance{}, seen("ses_gone"))
	require.Equal(t, native.HeartbeatPresenceStands, b.beat(t, "c1", nil).Presence)
	attendance := seen(benchSession)
	require.True(t, attendance.Present)
	require.WithinDuration(t, time.Now(), attendance.Last, time.Minute)
}
