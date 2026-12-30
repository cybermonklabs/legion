package acprelay

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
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

func TestALostPieceClosesOnlyItsViewer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc, other := serve(t, url), testnats.Connect(t, url), testnats.Connect(t, url)
	ups, err := other.SubscribeSync(Subject(session, "up.*"))
	require.NoError(t, err)
	require.NoError(t, other.Flush())

	_, fromBroken := dialed(t, nc)
	<-agents
	stays, _ := dialed(t, nc)
	agent := <-agents

	answer, err := ups.NextMsg(5 * time.Second)
	require.NoError(t, err)
	require.NoError(t, other.PublishMsg(&nats.Msg{Subject: answer.Subject, Reply: string(answer.Data), Header: nats.Header{kind: {data}, number: {"7"}}, Data: []byte("x")}))
	_, err = fromBroken.ReadByte()
	require.ErrorContains(t, err, "a piece is lost")
	says(t, stays, bufio.NewReader(agent), "still here")
}

func TestASecondProgramOfTheSessionDoesNotTouchTheView(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		dial func() (io.ReadWriteCloser, error)
		last string
	}{
		{"it refuses", func() (io.ReadWriteCloser, error) { return nil, errors.New("too late") }, refused},
		{"it opens and its agent speaks", func() (io.ReadWriteCloser, error) {
			ours, theirs := net.Pipe()
			go func() { _, _ = io.WriteString(theirs, "from the second\n") }()
			return ours, nil
		}, data},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			agents := serve(t, url)
			late := make(chan struct{})
			serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) {
				<-late
				return row.dial()
			})
			nc, other := testnats.Connect(t, url), testnats.Connect(t, url)
			ups, err := other.SubscribeSync(Subject(session, "up.*"))
			require.NoError(t, err)
			require.NoError(t, other.Flush())

			_, from := dialed(t, nc)
			agent := <-agents
			says(t, agent, from, "before")
			first, err := ups.NextMsg(5 * time.Second)
			require.NoError(t, err)
			require.Equal(t, opened, first.Header.Get(kind))
			_, err = ups.NextMsg(5 * time.Second)
			require.NoError(t, err)
			close(late)
			for {
				msg, err := ups.NextMsg(5 * time.Second)
				require.NoError(t, err)
				if msg.Header.Get(kind) == row.last {
					break
				}
			}
			says(t, agent, from, "after")
		})
	}
}

func TestOnlyAReplySubjectOfTheSessionIsAnswered(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents, nc := serve(t, url), testnats.Connect(t, url)
	for _, reply := range []string{"_INBOX.a.1", Subject("session-2", "up.a"), Subject(session, "up.a.b")} {
		in, err := nc.SubscribeSync(reply)
		require.NoError(t, err)
		require.NoError(t, nc.PublishMsg(&nats.Msg{Subject: Subject(session, "open"), Reply: reply}))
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
		in, err := nc.SubscribeSync(Subject(session, "up."+name))
		require.NoError(t, err)
		return in
	}
	a, b := start(nc, ends("a"), Subject(session, "up.b"), beat), start(nc, ends("b"), Subject(session, "up.a"), beat)
	defer func() { _, _ = a.Close(), b.Close() }()
	ends("mute")
	facesMute := start(nc, ends("c"), Subject(session, "up.mute"), beat)
	facesNobody := start(nc, ends("d"), Subject(session, "up.nobody"), beat)

	_, err := facesMute.Read(make([]byte, 1))
	require.ErrorContains(t, err, "silent")
	_, err = facesNobody.Read(make([]byte, 1))
	require.ErrorIs(t, err, nats.ErrNoResponders)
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

// Nobody reads what came, and the end is noticed all the same.
func TestASideThatReadsNothingStillEnds(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	at, from := Subject(session, "up.a"), Subject(session, "down.a")
	_, err := nc.SubscribeSync(from)
	require.NoError(t, err)
	send := func(n int, body []byte) {
		require.NoError(t, nc.PublishMsg(&nats.Msg{Subject: at, Reply: from, Header: nats.Header{kind: {data}, number: {strconv.Itoa(n)}}, Data: body}))
	}
	ended := func(c *conn) {
		select {
		case <-c.done:
		case <-time.After(10 * time.Second):
			require.Fail(t, "the connection stays open")
		}
	}
	for _, row := range []struct {
		name, why string
		beat      time.Duration
		pieces    int
	}{{"the other side is silent", "silent", 100 * time.Millisecond, 2}, {"too much is unread", "took too little", time.Minute, unreadMost/pieceMost + 1}} {
		t.Run(row.name, func(t *testing.T) {
			in, err := nc.SubscribeSync(at)
			require.NoError(t, err)
			c := start(nc, in, from, row.beat)
			for n := range row.pieces {
				send(n+1, make([]byte, pieceMost))
			}
			ended(c)
			_, err = io.Copy(io.Discard, c)
			require.ErrorContains(t, err, row.why)
		})
	}
}

func TestAWriteThatFailsEndsTheConnection(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	in, err := nc.SubscribeSync(Subject(session, "up.a"))
	require.NoError(t, err)
	c := start(nc, in, "", time.Minute)
	defer func() { _ = c.Close() }()
	_, err = c.Write([]byte("{}\n"))
	require.ErrorIs(t, err, nats.ErrBadSubject)
	_, err = c.Write([]byte("{}\n"))
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

// stuck is an agent that takes nothing.
type stuck struct {
	writes chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (s *stuck) Read([]byte) (int, error) { <-s.closed; return 0, io.EOF }

func (s *stuck) Write([]byte) (int, error) {
	s.writes <- struct{}{}
	<-s.closed
	return 0, io.ErrClosedPipe
}

func (s *stuck) Close() error { s.once.Do(func() { close(s.closed) }); return nil }

func TestAnAgentThatTakesNothingIsLeftWhenItsViewerLeaves(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agent := &stuck{writes: make(chan struct{}, 1), closed: make(chan struct{})}
	defer func() { _ = agent.Close() }()
	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) { return agent, nil })
	viewer, _ := dialed(t, testnats.Connect(t, url))
	_, err := io.WriteString(viewer, "{}\n")
	require.NoError(t, err)
	<-agent.writes
	require.NoError(t, viewer.Close())
	select {
	case <-agent.closed:
	case <-time.After(10 * time.Second):
		require.Fail(t, "the connection to the agent stays open")
	}
}

// The other side may take nothing at all for a while: NATS then holds a write, and a viewer that leaves
// must not hold the agent's connection for so long.
func TestAViewerEndsWhileNATSTakesNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	stalled := testnats.StartStallRelay(t, url)
	nc, other := testnats.Connect(t, stalled.URL()), testnats.Connect(t, url)
	to, from := Subject(session, "up.a"), Subject(session, "down.a")
	heard, err := other.SubscribeSync(to)
	require.NoError(t, err)
	require.NoError(t, other.Flush())
	in, err := nc.SubscribeSync(from)
	require.NoError(t, err)
	c := start(nc, in, to, time.Minute)
	_, err = c.Write([]byte("{}\n"))
	require.NoError(t, err)
	_, err = heard.NextMsg(10 * time.Second)
	require.NoError(t, err)

	stalled.Freeze()
	wrote := make(chan error, 1)
	go func() {
		line := append(bytes.Repeat([]byte("x"), lineMost), '\n')
		for {
			if _, err := c.Write(line); err != nil {
				wrote <- err
				return
			}
		}
	}()
	stalled.AwaitParked(t)
	testnats.AwaitLockHeld(t, nc)
	read := make(chan error, 1)
	go func() {
		_, err := c.Read(make([]byte, 1))
		read <- err
	}()
	left := make(chan struct{})
	go func() {
		_ = c.Close()
		close(left)
	}()
	for name, ended := range map[string]<-chan struct{}{"Close": left, "the viewer": c.done} {
		select {
		case <-ended:
		case <-time.After(restWait):
			require.Fail(t, name+" waits for NATS")
		}
	}
	select {
	case err := <-read:
		require.ErrorIs(t, err, io.ErrClosedPipe)
	case <-time.After(restWait):
		require.Fail(t, "Read waits for NATS")
	}
	stalled.Move()
	select {
	case err := <-wrote:
		require.ErrorIs(t, err, io.ErrClosedPipe)
	case <-time.After(30 * time.Second):
		require.Fail(t, "Write goes on after the end")
	}
}

// The program can end while a viewer comes and NATS takes nothing. The launcher must not keep the
// connection of that viewer until NATS goes on.
func TestAViewerThatComesWhileNATSTakesNothingEndsWithTheProgram(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	stalled := testnats.StartHandshakeHold(t, url)
	nc := testnats.Connect(t, stalled.URL())
	release := stalled.HoldWriteLock(t, nc)
	ctx, end := context.WithCancel(t.Context())
	agent, launcher := net.Pipe()
	dialled, left := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(left)
		_ = view(ctx, nc, session, Subject(session, "up.a"), func(context.Context) (io.ReadWriteCloser, error) {
			close(dialled)
			return agent, nil
		})
	}()
	<-dialled
	end()
	require.NoError(t, launcher.SetReadDeadline(time.Now().Add(restWait)))
	_, err := launcher.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF, "the connection to the launcher waits for NATS")
	release()
	<-left
}
