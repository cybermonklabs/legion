package acprelay

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/stretchr/testify/require"
)

const session = "session-1"

// serve runs the program's side until the test ends. The test holds the agent's end of each viewer.
func serve(t *testing.T, url string) (agents chan net.Conn) {
	t.Helper()
	agents = make(chan net.Conn, viewersMost+1)
	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) {
		ours, theirs := net.Pipe()
		agents <- theirs
		return ours, nil
	})
	return agents
}

func serveWith(t *testing.T, url string, dial func(context.Context) (io.ReadWriteCloser, error)) {
	t.Helper()
	nc := testnats.Connect(t, url)
	ctx, stop := context.WithCancel(t.Context())
	ended, before := make(chan error, 1), nc.NumSubscriptions()
	go func() { ended <- Serve(ctx, nc, session, dial, slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		stop()
		require.ErrorIs(t, <-ended, context.Canceled)
	})
	require.Eventually(t, func() bool { return nc.NumSubscriptions() > before }, 5*time.Second, time.Millisecond)
	require.NoError(t, nc.Flush())
}

func dialed(t *testing.T, nc *nats.Conn) (io.ReadWriteCloser, *bufio.Reader) {
	t.Helper()
	viewer, err := Dial(t.Context(), nc, session)
	require.NoError(t, err)
	t.Cleanup(func() { _ = viewer.Close() })
	return viewer, bufio.NewReader(viewer)
}

func says(t *testing.T, to io.Writer, from *bufio.Reader, lines ...string) {
	t.Helper()
	sent := make(chan error, 1)
	go func() {
		_, err := io.WriteString(to, strings.Join(lines, "\n")+"\n")
		sent <- err
	}()
	for _, want := range lines {
		got, err := from.ReadString('\n')
		require.NoError(t, err)
		require.True(t, got == want+"\n", "a line of %d bytes came as one of %d", len(want), len(got)-1)
	}
	require.NoError(t, <-sent)
}

func TestLinesGoWholeAndInOrderInBothDirections(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc := serve(t, url), testnats.Connect(t, url)
	long := `{"long":"` + strings.Repeat("0123456789abcdef", 200_000) + `"}`
	exact := strings.Repeat("x", 2*pieceMost)

	first, fromFirst := dialed(t, nc)
	firstAgent := <-agents
	second, fromSecond := dialed(t, nc)
	secondAgent := <-agents

	says(t, first, bufio.NewReader(firstAgent), `{"id":1}`, long, `{"id":2}`, exact, `{"id":3}`)
	says(t, firstAgent, fromFirst, `{"id":1}`, long, `{"id":2}`, exact, `{"id":3}`)
	says(t, second, bufio.NewReader(secondAgent), "only the second")
	says(t, secondAgent, fromSecond, "only the second viewer")

	require.NoError(t, first.Close())
	_, err := firstAgent.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF, "the agent's end of a viewer that left")
	says(t, secondAgent, fromSecond, "the other viewer stays")

	require.NoError(t, secondAgent.Close())
	_, err = fromSecond.ReadByte()
	require.ErrorIs(t, err, io.EOF)
}

func TestDialSaysWhyItFails(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	began := time.Now()
	_, err := Dial(t.Context(), nc, session)
	require.ErrorIs(t, err, ErrNobody)
	require.Less(t, time.Since(began), answerWait/2, "it comes at once")

	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) { return nil, errors.New("no socket yet") })
	_, err = Dial(t.Context(), nc, session)
	require.ErrorIs(t, err, ErrRefused)
	require.ErrorContains(t, err, "no socket yet")
}

func TestOneViewerTooManyIsRefused(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	serve(t, url)
	nc := testnats.Connect(t, url)
	for range viewersMost {
		dialed(t, nc)
	}
	_, err := Dial(t.Context(), nc, session)
	require.ErrorIs(t, err, ErrRefused)
}

func TestALostOrForeignPieceClosesOnlyItsViewer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc, other := serve(t, url), testnats.Connect(t, url), testnats.Connect(t, url)
	ups, err := other.SubscribeSync(subject(session, "up.*"))
	require.NoError(t, err)
	require.NoError(t, other.Flush())

	_, fromBroken := dialed(t, nc)
	<-agents
	stays, _ := dialed(t, nc)
	agent := <-agents

	answer, err := ups.NextMsg(5 * time.Second)
	require.NoError(t, err)
	require.NoError(t, other.PublishMsg(&nats.Msg{Subject: answer.Subject, Header: nats.Header{kind: {data}, number: {"7"}}, Data: []byte("x")}))
	_, err = fromBroken.ReadByte()
	require.ErrorContains(t, err, "a piece is lost")
	says(t, stays, bufio.NewReader(agent), "still here")
}

func TestASecondProgramOfTheSessionDoesNotTouchTheView(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents := serve(t, url)
	late := make(chan struct{})
	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) {
		<-late
		return nil, errors.New("too late")
	})
	nc, other := testnats.Connect(t, url), testnats.Connect(t, url)
	ups, err := other.SubscribeSync(subject(session, "up.*"))
	require.NoError(t, err)
	require.NoError(t, other.Flush())

	_, from := dialed(t, nc)
	agent := <-agents
	says(t, agent, from, "before")
	close(late)
	for {
		msg, err := ups.NextMsg(5 * time.Second)
		require.NoError(t, err)
		if msg.Header.Get(kind) == refused {
			break
		}
	}
	says(t, agent, from, "after")
}

func TestOnlyAReplySubjectOfTheSessionIsAnswered(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc := serve(t, url), testnats.Connect(t, url)
	for _, reply := range []string{"_INBOX.a.1", subject("session-2", "up.a"), subject(session, "up.a.b")} {
		in, err := nc.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, nc.PublishMsg(&nats.Msg{Subject: subject(session, "open"), Reply: reply}))
		_, err = in.NextMsg(200 * time.Millisecond)
		require.ErrorIs(t, err, nats.ErrTimeout, reply)
	}
	require.Empty(t, agents)
	dialed(t, nc)
	require.Len(t, agents, 1, "the same program answers a right one")
}

func TestASilentSideEndsAndAQuietOneStays(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	const beat = 100 * time.Millisecond
	ends := func(name string) *nats.Subscription {
		in, err := listen(nc, subject(session, "up."+name))
		require.NoError(t, err)
		return in
	}
	a, b := start(nc, ends("a"), subject(session, "up.b"), beat), start(nc, ends("b"), subject(session, "up.a"), beat)
	defer func() { _, _ = a.Close(), b.Close() }()
	alone := start(nc, ends("alone"), subject(session, "up.nobody"), beat)

	_, err := alone.Read(make([]byte, 1))
	require.ErrorContains(t, err, "silent")
	time.Sleep(3 * beat)
	says(t, a, bufio.NewReader(b), "quiet, and still here")
}

func TestALineThatIsTooLargeEndsTheConnection(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc := serve(t, url), testnats.Connect(t, url)
	viewer, _ := dialed(t, nc)
	agent := <-agents
	_, err := viewer.Write(make([]byte, lineMost+1))
	require.Error(t, err)
	_, err = agent.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
}
