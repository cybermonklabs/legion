import sys; sys.path.insert(0,'/legion/scratch/tmp/impl/judge-prog/tools')
from lib import *
C='packages/envoy/internal/cipher/natscallout/'
edit(C+'callout.go',
('''func Start(ctx context.Context, settings Settings, deps Deps) (*Service, error) {
	return start(ctx, settings, deps, Decide)
}
''','''// part is how a service takes part in the hub's login: the name of its connection, the function that sends its
// answers, nil in a service that has none, and the loop that joins the hub's queue.
type part struct {
	connection string
	reply      func(*nats.Msg, []byte) error
	join       func(hub levelHub, offered []int, now func() time.Time, report func(loginAnswer)) loop
}

type loop interface{ run(ctx context.Context) }

var answers = part{connectionName, (*nats.Msg).Respond, func(hub levelHub, offered []int, now func() time.Time, report func(loginAnswer)) loop {
	return &loginLoop{hub: hub, offered: offered, now: now, report: report}
}}

func Start(ctx context.Context, settings Settings, deps Deps) (*Service, error) {
	return start(ctx, settings, deps, Decide)
}
'''),
('''func start(_ context.Context, settings Settings, deps Deps, decide DecideFunc) (*Service, error) {
''','''func start(_ context.Context, settings Settings, deps Deps, decide DecideFunc) (*Service, error) {
	return startAs(answers, settings, deps, decide)
}

func startAs(as part, settings Settings, deps Deps, decide DecideFunc) (*Service, error) {
'''),
('bus.PrepareDial(loginName(offered), ','bus.PrepareDial(loginName(as.connection, offered), '),
('deps: deps, services: settings.Services, decide: decide,\n','deps: deps, services: settings.Services, decide: decide, reply: as.reply,\n'),
('		(&loginLoop{hub: hub, offered: offered, now: clk.Now, report: s.takeLoginAnswer}).run(ctx)\n','		as.join(hub, offered, clk.Now, s.takeLoginAnswer).run(ctx)\n'),
('''func (s *Service) deliver(msg *nats.Msg) {
''','''func (s *Service) deliver(msg *nats.Msg) {
	if s.answer.reply == nil {
		msg.Reply = ""
	}
'''),
('	decide                      DecideFunc\n','	decide                      DecideFunc\n	reply                       func(*nats.Msg, []byte) error\n'),
('''refused *Refusal, serverXKey string) bool {
	encoded, err''','''refused *Refusal, serverXKey string) bool {
	if a.reply == nil {
		return true
	}
	encoded, err'''),
('	if err := msg.Respond(out); err != nil {','	if err := a.reply(msg, out); err != nil {'),
)
edit(C+'level.go',('''func loginName(levels []int) string {
	return natslevel.OfferName(connectionName, ''','''func loginName(service string, levels []int) string {
	return natslevel.OfferName(service, '''))
edit(C+'login.go',
('''type loginAnswer struct {
	epoch  uint64
	level  int
	refuse string
	at     time.Time
}
''','''type loginAnswer struct {
	epoch   uint64
	level   int
	refuse  string
	at      time.Time
	judging bool
}
'''),
('''	// accepted queue.
	Refused bool
}
''','''	// accepted queue.
	Refused bool
	// Judging is true while a judge (StartJudge) holds the hub's second queue. Its Level is always -1.
	Judging bool
}
'''),
('''	s.epoch, s.state.Level = answer.epoch, answer.level
	said := answer.refuse
	if answer.level != noLevel {
		said, s.healthy = natslevel.Queue(answer.level), true
	}
''','''	s.epoch, s.state.Level, s.state.Judging = answer.epoch, answer.level, answer.judging
	said := answer.refuse
	switch {
	case answer.judging:
		said, s.healthy = natslevel.JudgeQueue, true
	case answer.level != noLevel:
		said, s.healthy = natslevel.Queue(answer.level), true
	}
'''),
('''// Answering returns the level once the hub that the service is connected to has accepted its queue and
// gives the service each request once: it holds no other queue then. It returns the error of a connection
// that cannot be set up at all, which no later try mends.
''','''// Answering returns the level once the hub that the service is connected to has accepted its queue and
// gives the service each request once: it holds no other queue then. A judge's level is -1. It returns the
// error of a connection that cannot be set up at all, which no later try mends.
'''),
('connected, _ := s.hub.Connection(); state.Level != noLevel && connected','connected, _ := s.hub.Connection(); (state.Level != noLevel || state.Judging) && connected'),
('''	for _, answer := range s.login.takeUnlogged() {
		if answer.refuse != "" {
			s.answer.logAt(slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it",
				"detail", answer.refuse, "levels", levelList(s.offered))
		} else {
			s.answer.logAt(''','''	for _, answer := range s.login.takeUnlogged() {
		switch silent := s.answer.reply == nil; {
		case silent && answer.refuse != "":
			s.answer.logAt(slog.LevelWarn, "natscallout: the hub refused the judge, which sees no sign-in until the hub accepts it", "detail", answer.refuse)
		case silent:
			s.answer.logAt(slog.LevelInfo, "natscallout: the hub shows the judge each sign-in", "queue", natslevel.JudgeQueue)
		case answer.refuse != "":
			s.answer.logAt(slog.LevelError, "natscallout: the hub refused the NATS auth service, which answers no client until the hub accepts it",
				"detail", answer.refuse, "levels", levelList(s.offered))
		default:
			s.answer.logAt('''),
)
put(C+'judge.go','''package natscallout

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/natslevel"
)

const (
	judgeName     = "envoy-login-judge"
	noSecondQueue = "the hub's file names no second queue"
)

var (
	// ErrJudgePending is why a judge sees no sign-in while the hub has not answered it or is away.
	ErrJudgePending = errors.New("the hub has not answered the judge, or is away")
	// ErrNoSecondQueue is why a judge sees no sign-in of a hub whose file has no queue for it.
	ErrNoSecondQueue = errors.New(noSecondQueue)
	// ErrJudgeKeyRefused is why a judge sees no sign-in of a hub that does not know its key.
	ErrJudgeKeyRefused = errors.New(refusedKey)
)

var judges = part{judgeName, nil, func(hub levelHub, _ []int, now func() time.Time, report func(loginAnswer)) loop {
	return &judgeLoop{hub: hub, now: now, report: report}
}}

// StartJudge starts a service that decides each sign-in as the one of Start does, and answers nobody: it has no
// function that sends. It listens in the hub's second queue alone (natslevel.JudgeQueue), where it sees each
// question beside the service that answers it.
func StartJudge(_ context.Context, settings Settings, deps Deps) (*Service, error) {
	return startAs(judges, settings, deps, Decide)
}

// JudgeReady is nil while the judge holds the second queue of the hub, and else why it does not.
func (s *Service) JudgeReady() error {
	switch state := s.LoginState(); {
	case state.Judging:
		return nil
	case !s.hub.refusedKey().IsZero():
		return ErrJudgeKeyRefused
	case state.Refused:
		return ErrNoSecondQueue
	}
	return ErrJudgePending
}

type judgeLoop struct {
	hub    levelHub
	now    func() time.Time
	report func(loginAnswer)

	held   levelSub
	asked  bool
	answer loginAnswer
}

func (l *judgeLoop) run(ctx context.Context) {
	defer func() {
		if l.held != nil {
			l.held.Leave()
		}
	}()
	for {
		l.settle(ctx)
		select {
		case <-ctx.Done():
			return
		case <-l.hub.Changed():
		}
	}
}

func (l *judgeLoop) settle(ctx context.Context) {
	for ctx.Err() == nil {
		epoch, connected, keyRefused := l.hub.Connection()
		switch {
		case !keyRefused.IsZero():
			l.report(loginAnswer{epoch: epoch, level: noLevel, refuse: refusedKey, at: keyRefused})
			return
		case !connected:
			l.report(loginAnswer{epoch: epoch, level: noLevel})
			return
		case l.asked && epoch == l.answer.epoch, l.ask(ctx, epoch):
			l.report(l.answer)
			return
		}
	}
}

// ask subscribes only where no subscription is held: nats.go sends a held one again on each new connection, and a
// second one would give the judge each question twice.
func (l *judgeLoop) ask(ctx context.Context, epoch uint64) (answered bool) {
	if l.held == nil {
		sub, err := l.hub.Subscribe(natslevel.JudgeQueue)
		if err != nil {
			return false
		}
		l.held = sub
	}
	settled := l.hub.RoundTrip(ctx, func() bool { return l.held.Refused() != nil }) == nil
	if l.held.Refused() != nil {
		l.held.Leave()
		l.asked, l.held, l.answer = true, nil, loginAnswer{epoch: epoch, level: noLevel, refuse: noSecondQueue, at: l.now()}
		return true
	}
	if now, connected, _ := l.hub.Connection(); !settled || !connected || now != epoch {
		return false
	}
	l.asked, l.answer = true, loginAnswer{epoch: epoch, level: noLevel, judging: true, at: l.now()}
	return true
}
''')
s=take(C+'level_hub_test.go'); assert s.count('loginName(offered(')==2; put(C+'level_hub_test.go',s.replace('loginName(offered(','loginName(connectionName, offered('))
edit(C+'decision_log_test.go',('		clock: clk, drops: &drops{}, hub: newHubClock(),\n','		reply: (*nats.Msg).Respond, clock: clk, drops: &drops{}, hub: newHubClock(),\n'))
edit(C+'BUILD.bazel',('        "hubclock.go",\n','        "hubclock.go",\n        "judge.go",\n'),('        "jsread_test.go",\n','        "jsread_test.go",\n        "judge_test.go",\n'))
put(C+'judge_test.go','''//go:build unix

package natscallout

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/logmask"
	"github.com/sjawhar/envoy/internal/cipher/signinlog"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslevel"
)

func configWithQueues(t *testing.T, keys testnats.CalloutKeys, queues ...string) string {
	t.Helper()
	const anyQueue = `subscribe: { allow: ["` + authSubject + `"] }`
	config := testnats.CalloutConfig(keys)
	require.Equal(t, 1, strings.Count(config, anyQueue), config)
	allowed := make([]string, len(queues))
	for index, queue := range queues {
		allowed[index] = fmt.Sprintf("%q", authSubject+" "+queue)
	}
	return strings.Replace(config, anyQueue, `subscribe: { allow: [`+strings.Join(allowed, ", ")+`] }`, 1)
}

func startHubWithQueues(t *testing.T, keys testnats.CalloutKeys, queues ...string) (*testnats.Server, string) {
	t.Helper()
	return testnats.StartConfig(t, configWithQueues(t, keys, queues...), []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
}

func loggingDeps(t *testing.T, program string, log io.Writer, sessions []*session) Deps {
	t.Helper()
	label, err := NewLabel(bytes.Repeat([]byte{1}, labelKeyBytes))
	require.NoError(t, err)
	return Deps{
		Introspect: introspector(sessions...), Program: program, Metrics: NewMetrics(metrics.New()),
		Label: func() (func(kind, id string) string, ReadResult) { return label, "" },
		Log:   slog.New(logging.NewCloudHandlerThrough(log, logmask.Writer)),
	}
}

func startJudge(t *testing.T, url string, keys testnats.CalloutKeys, sessions []*session) (*Service, *logtest.Buffer) {
	t.Helper()
	log := &logtest.Buffer{}
	settings := serviceSettings(t, url, keys).withReplica(replicaLiveness(10*time.Millisecond, 10*time.Second))
	judge, err := StartJudge(t.Context(), settings, loggingDeps(t, "example-judge", log, sessions))
	require.NoError(t, err)
	t.Cleanup(judge.Close)
	return judge, log
}

func awaitJudge(t *testing.T, judge *Service, want error) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the judge's state to be %v", want), func() (error, bool) {
		err := judge.JudgeReady()
		return err, errors.Is(err, want)
	})
}

func awaitLines(t *testing.T, log *logtest.Buffer, count int) map[string]signinlog.Line {
	t.Helper()
	lines := testwait.Until(t, fmt.Sprintf("%d lines of sign-ins", count), func() ([]signinlog.Line, bool) {
		lines := linesIn(t, log.String())
		return lines, len(lines) >= count
	})
	require.Len(t, lines, count)
	byConnection := make(map[string]signinlog.Line, count)
	for _, line := range lines {
		byConnection[line.Connection] = line
	}
	require.Len(t, byConnection, count, "each connection has one line")
	return byConnection
}

func queuesHeld(t *testing.T, server *testnats.Server, service *Service) (queues []string, connection *natsserver.ConnInfo) {
	t.Helper()
	cid, err := hubConn(t, service).GetClientID()
	require.NoError(t, err)
	var connz natsserver.Connz
	readMonitor(t, server, fmt.Sprintf("/connz?subs=detail&cid=%d", cid), &connz)
	require.Len(t, connz.Conns, 1)
	for _, sub := range connz.Conns[0].SubsDetail {
		if sub.Subject == authSubject {
			queues = append(queues, sub.Queue)
		}
	}
	return queues, connz.Conns[0]
}

func TestAJudgeAnswersNobody(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startHubWithQueues(t, keys, natslevel.Queue(0), natslevel.JudgeQueue)
	sessions := sessionsNamed(t, "ses_judged", 50)
	judge, log := startJudge(t, url, keys, sessions)
	awaitJudge(t, judge, nil)
	for index, err := range connectAll(t, url, sessions) {
		require.ErrorIs(t, err, nats.ErrAuthorization, "sign-in %d at a hub with a judge alone", index)
	}
	for _, line := range awaitLines(t, log, len(sessions)) {
		require.Equal(t, signinlog.Yes, line.Answer)
	}
	_, connection := queuesHeld(t, server, judge)
	require.Equal(t, loginName(judgeName, judge.offered), connection.Name)
	require.Zero(t, connection.InMsgs, "the messages that the hub got from the judge")
}

func TestAJudgeSeesEachQuestionOnce(t *testing.T) {
	t.Parallel()
	const atOnce, rounds = 25, 8
	keys := testnats.NewCalloutKeys(t)
	_, url := startHubWithQueues(t, keys, natslevel.Queue(0), natslevel.JudgeQueue)
	sessions := sessionsNamed(t, "ses_seen", atOnce*rounds)
	answered := &logtest.Buffer{}
	startTuned(t, url, keys, loggingDeps(t, "example-login", answered, sessions), Decide, replicaLiveness(10*time.Millisecond, 10*time.Second))
	judge, judged := startJudge(t, url, keys, sessions)
	awaitJudge(t, judge, nil)
	for round := range rounds {
		for index, err := range connectAll(t, url, sessions[round*atOnce:(round+1)*atOnce]) {
			require.NoError(t, err, "sign-in %d of round %d", index, round)
		}
	}
	lines := awaitLines(t, judged, len(sessions))
	for connection, want := range awaitLines(t, answered, len(sessions)) {
		line := lines[connection]
		require.NotEmpty(t, line.Rights)
		require.NotEmpty(t, line.Labels)
		line.At, line.Took, line.Program = want.At, want.Took, want.Program
		require.Equal(t, want, line)
	}
}

func TestAJudgeWaitsForItsQueue(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := startHubWithQueues(t, keys, natslevel.Queue(0))
	sessions := sessionsNamed(t, "ses_beside", 2)
	service := startService(t, url, keys, loggingDeps(t, "", io.Discard, sessions), Decide)
	judge, log := startJudge(t, url, keys, sessions)
	awaitJudge(t, judge, ErrNoSecondQueue)
	require.Equal(t, []error{nil}, connectAll(t, url, sessions[:1]), "a sign-in beside a judge that the hub refuses")

	server.Restart(t, configWithQueues(t, keys, natslevel.Queue(0), natslevel.JudgeQueue))
	awaitJudge(t, judge, nil)
	require.NoError(t, service.Ready(testwait.Context(t)))
	require.Equal(t, []error{nil}, connectAll(t, url, sessions[1:]))
	awaitLines(t, log, 1)
	queues, _ := queuesHeld(t, server, judge)
	require.Equal(t, []string{natslevel.JudgeQueue}, queues)
}

func TestAJudgeAsksForNoOtherQueue(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	judge, _ := startJudge(t, url, keys, nil)
	for _, when := range []string{"at its start", "after a lost connection"} {
		_, err := judge.Answering(testwait.Context(t))
		require.NoError(t, err)
		queues, _ := queuesHeld(t, server, judge)
		require.Equal(t, []string{natslevel.JudgeQueue}, queues, when)
		reconnect(t, hubConn(t, judge))
	}
}
''')
