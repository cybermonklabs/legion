package acprelay

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/nats-io/nats.go"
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
	const beat = 500 * time.Millisecond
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
	}{{"the other side is silent", "silent", 100 * time.Millisecond, 2}, {"the other side sends more than it may", "more than it may", time.Minute, 1 + roomEach/pieceMost}} {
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

// NATS can hold a write for a while, and a viewer that leaves must not hold the agent's connection for
// so long.
func TestAViewerEndsWhileNATSTakesNothing(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	stalled := testnats.StartHandshakeHold(t, url)
	nc := testnats.Connect(t, stalled.URL())
	in, err := nc.SubscribeSync(Subject(session, "down.a"))
	require.NoError(t, err)
	c := start(nc, in, Subject(session, "up.a"), time.Minute)
	release := stalled.HoldWriteLock(t, nc)
	wrote := make(chan struct{})
	go func() {
		_, _ = c.Write([]byte("{}\n"))
		close(wrote)
	}()
	require.Eventually(t, func() bool {
		if c.sending.TryLock() {
			c.sending.Unlock()
			return false
		}
		return true
	}, 10*time.Second, time.Millisecond, "the write does not reach NATS")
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
	release()
	<-wrote
	_, err = c.Write([]byte("{}\n"))
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

// pair is both ends of one connection.
func pair(t *testing.T, beat time.Duration) (a, b *conn) {
	t.Helper()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	atA, err := nc.SubscribeSync(Subject(session, "up.a"))
	require.NoError(t, err)
	atB, err := nc.SubscribeSync(Subject(session, "down.b"))
	require.NoError(t, err)
	a, b = start(nc, atA, atB.Subject, beat), start(nc, atB, atA.Subject, beat)
	t.Cleanup(func() { _, _ = a.Close(), b.Close() })
	return a, b
}

func (c *conn) unread() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.came - c.took
}

// All viewers of all agents share Dispatch's one connection, and NATS cuts it when too much waits there.
// So a side sends only what the reader of the other one has room for, however short the lines are.
func TestAWriterWaitsForTheOtherSidesReader(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"one long line":    strings.Repeat("x", 1<<20) + "\n",
		"many short lines": strings.Repeat("x\n", 200_000),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, b := pair(t, time.Minute)
			wrote := make(chan error, 1)
			go func() {
				_, err := a.Write([]byte(text))
				wrote <- err
			}()
			select {
			case <-wrote:
				require.Fail(t, "nobody reads, and the writer does not wait")
			case <-time.After(500 * time.Millisecond):
			}
			require.Positive(t, b.unread())
			require.LessOrEqual(t, b.unread(), roomEach)
			got := make([]byte, len(text))
			_, err := io.ReadFull(b, got)
			require.NoError(t, err)
			require.True(t, string(got) == text, "the text came otherwise than it was sent")
			require.NoError(t, <-wrote)
		})
	}
}

func TestBothSidesWriteMuchAtTheSameTime(t *testing.T) {
	t.Parallel()
	a, b := pair(t, time.Minute)
	text := strings.Repeat(strings.Repeat("x", 100_000)+"\n", 40)
	ended := make(chan error, 4)
	for _, c := range []*conn{a, b} {
		go func() {
			_, err := c.Write([]byte(text))
			ended <- err
		}()
		go func() {
			_, err := io.ReadFull(c, make([]byte, len(text)))
			ended <- err
		}()
	}
	for range 4 {
		select {
		case err := <-ended:
			require.NoError(t, err)
		case <-time.After(20 * time.Second):
			require.Fail(t, "both sides wait for each other")
		}
	}
}

func TestASideThatTakesNothingIsLeft(t *testing.T) {
	t.Parallel()
	a, b := pair(t, 500*time.Millisecond)
	_, err := a.Write(append(make([]byte, 1<<20), '\n'))
	require.ErrorIs(t, err, io.ErrClosedPipe)
	_, err = a.Read(make([]byte, 1))
	require.ErrorContains(t, err, "takes nothing")
	_, err = io.Copy(io.Discard, b)
	require.ErrorContains(t, err, "lost")
	require.NotErrorIs(t, err, io.EOF, "a cut text does not end as a whole one")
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
	require.NoError(t, launcher.SetReadDeadline(time.Now().Add(restWait)))
	end()
	_, err := launcher.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF, "the connection to the launcher waits for NATS")
	release()
	<-left
}

func TestASideThatTakesLittleIsNotLeft(t *testing.T) {
	t.Parallel()
	a, b := pair(t, 500*time.Millisecond)
	go func() { _, _ = a.Write(make([]byte, 2*roomEach)) }()
	for range 40 {
		_, err := io.ReadFull(b, make([]byte, 1<<10))
		require.NoError(t, err)
		time.Sleep(100 * time.Millisecond)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	require.NoError(t, a.cause, "the reader is slower than the patience for the room of one piece, but it reads")
}

// gone is the socket of an agent that left: what it said is still there to read, and nothing can be sent.
type gone struct{ io.Reader }

func (gone) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }
func (gone) Close() error              { return nil }

func TestWhatTheAgentSaidLastComesBeforeTheEnd(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	last := strings.Repeat("0123456789abcdef", 3*roomEach/16)
	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) { return gone{strings.NewReader(last)}, nil })
	viewer, _ := dialed(t, testnats.Connect(t, url))
	_, err := io.WriteString(viewer, "{}\n")
	require.NoError(t, err)
	time.Sleep(300 * time.Millisecond)
	got, err := io.ReadAll(viewer)
	require.ErrorIs(t, err, io.EOF)
	require.True(t, string(got) == last, "%d of %d bytes came", len(got), len(last))
}

// The program ends with the agent, and closes its connection to NATS then. What NATS has not read by then
// is lost: the kernel resets a connection that is closed while it holds lines for the program.
func TestWhatTheAgentSaidLastComesWhenTheProgramEndsWithIt(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url, testnats.ProxyLatency(100*time.Millisecond))
	last := strings.Repeat("0123456789abcdef", 3*roomEach/16)
	ending := make(chan struct{})
	ctx, end := context.WithCancel(t.Context())
	nc := testnats.Connect(t, proxy.URL())
	ended, before := make(chan error, 1), nc.NumSubscriptions()
	go func() {
		err := Serve(ctx, nc, session, func(context.Context) (io.ReadWriteCloser, error) {
			return gone{waiting{ending, strings.NewReader(last)}}, nil
		}, slog.New(slog.DiscardHandler))
		proxy.Cut()
		nc.Close()
		ended <- err
	}()
	require.Eventually(t, func() bool { return nc.NumSubscriptions() > before }, 5*time.Second, time.Millisecond)
	require.NoError(t, nc.Flush())
	dispatch := testnats.Connect(t, url)
	read := make(chan error)
	for range 5 {
		viewer, _ := dialed(t, dispatch)
		go func() {
			got, err := io.ReadAll(viewer)
			if string(got) != last || !errors.Is(err, io.EOF) {
				read <- fmt.Errorf("%d of %d bytes came: %w", len(got), len(last), err)
				return
			}
			read <- nil
		}()
	}
	end()
	close(ending)
	for range 5 {
		require.NoError(t, <-read)
	}
	require.ErrorIs(t, <-ended, context.Canceled)
}

func TestAProgramThatIsStoppedDoesNotEndTheViewAsAWholeOne(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	nc := testnats.Connect(t, url)
	ctx, end := context.WithCancel(t.Context())
	agent, launcher := net.Pipe()
	left := make(chan struct{})
	in, err := nc.SubscribeSync(Subject(session, "up.a"))
	require.NoError(t, err)
	go func() {
		defer close(left)
		_ = view(ctx, nc, session, in.Subject, func(context.Context) (io.ReadWriteCloser, error) { return agent, nil })
	}()
	answer, err := in.NextMsg(5 * time.Second)
	require.NoError(t, err)
	viewer := start(nc, in, string(answer.Data), aliveEvery)
	says(t, launcher, bufio.NewReader(viewer), "the agent goes on")
	end()
	_, err = viewer.Read(make([]byte, 1))
	require.ErrorContains(t, err, "stopped")
	require.NotErrorIs(t, err, io.EOF)
	_, err = launcher.Read(make([]byte, 1))
	require.ErrorIs(t, err, io.EOF)
	<-left
}

func TestAnAgentWhoseConnectionBreaksDoesNotEndAsAWholeOne(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	serveWith(t, url, func(context.Context) (io.ReadWriteCloser, error) {
		return gone{io.MultiReader(strings.NewReader(`{"half":`), iotest.ErrReader(syscall.ECONNRESET))}, nil
	})
	viewer, _ := dialed(t, testnats.Connect(t, url))
	got, err := io.ReadAll(viewer)
	require.Equal(t, `{"half":`, string(got))
	require.ErrorContains(t, err, "lost")
	require.NotErrorIs(t, err, io.EOF)
}

// Dispatch's connection stands still while a hundred agents answer their viewers, and then goes on. NATS
// keeps it. NATS counts the most while it writes and the readers give new room. So each answer is much
// longer than the room, and the link has 1 Gbit/s. NATS slows down who sends too much, so each agent has a
// connection of its own, as in a pod.
func TestAHundredViewersFitOnOneConnection(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url, testnats.ProxyRate(125_000_000))
	dispatch := testnats.Connect(t, proxy.URL())
	answer := strings.Repeat("0123456789abcdef", 6*roomEach/16)
	answering := make(chan struct{})
	var viewers []io.ReadWriteCloser
	for i := range 100 {
		nc, name := testnats.Connect(t, url), fmt.Sprint(session, "-", i)
		before := nc.NumSubscriptions()
		go func() {
			_ = Serve(t.Context(), nc, name, func(context.Context) (io.ReadWriteCloser, error) {
				return gone{waiting{answering, strings.NewReader(answer)}}, nil
			}, slog.New(slog.DiscardHandler))
		}()
		require.Eventually(t, func() bool { return nc.NumSubscriptions() > before }, 5*time.Second, time.Millisecond)
		require.NoError(t, nc.Flush())
		viewer, err := Dial(t.Context(), dispatch, name)
		require.NoError(t, err)
		viewers = append(viewers, viewer)
	}
	proxy.FreezeServerReplies()
	close(answering)
	time.Sleep(2 * time.Second)
	proxy.Restore()
	read := make(chan error, len(viewers))
	for _, viewer := range viewers {
		go func() {
			got, err := io.ReadAll(viewer)
			if string(got) == answer && errors.Is(err, io.EOF) {
				err = nil
			} else {
				err = fmt.Errorf("%d of %d bytes came: %w", len(got), len(answer), err)
			}
			read <- err
		}()
	}
	for range viewers {
		require.NoError(t, <-read)
	}
	require.Zero(t, dispatch.Stats().Reconnects, "NATS cut the connection")
}

// waiting is what an agent says once it may.
type waiting struct {
	may chan struct{}
	io.Reader
}

func (w waiting) Read(p []byte) (int, error) {
	<-w.may
	return w.Reader.Read(p)
}

// A server that takes the connection and says nothing holds nats.go in its handshake, and with it every
// other call.
func TestTheProgramEndsInTimeWhileNATSStalls(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	taken := make(chan net.Conn, 1)
	go func() {
		conn, err := silent.Accept()
		_ = silent.Close()
		if err == nil {
			taken <- conn
		}
	}()
	nc := testnats.Connect(t, proxy.URL()+",nats://"+silent.Addr().String(), nats.DontRandomize(), nats.Timeout(time.Minute),
		func(o *nats.Options) error { o.AllowReconnect = true; return nil })
	ctx, end := context.WithCancel(t.Context())
	ended, before := make(chan error, 1), nc.NumSubscriptions()
	go func() { ended <- Serve(ctx, nc, session, nil, slog.New(slog.DiscardHandler)) }()
	require.Eventually(t, func() bool { return nc.NumSubscriptions() > before }, 5*time.Second, time.Millisecond)
	proxy.Cut()
	conn := <-taken
	t.Cleanup(func() { _ = conn.Close() })
	end()
	select {
	case err := <-ended:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the program did not end within 5 seconds")
	}
}
