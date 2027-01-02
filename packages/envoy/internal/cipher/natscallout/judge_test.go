//go:build unix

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
	judge, err := StartJudge(t.Context(), settings, loggingDeps(t, "example-judge", log, sessions), Decide)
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
