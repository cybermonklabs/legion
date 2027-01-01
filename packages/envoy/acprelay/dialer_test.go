package acprelay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// dialer opens its connections to url and counts them.
func dialer(t *testing.T, url string) (*Dialer, *atomic.Int32) {
	t.Helper()
	opened := new(atomic.Int32)
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		opened.Add(1)
		return nats.Connect(url)
	}}
	t.Cleanup(d.Close)
	return d, opened
}

// agents serves n sessions. Each agent sends back what its viewer says.
func agents(t *testing.T, url string, n int) {
	t.Helper()
	nc := testnats.Connect(t, url)
	for i := range n {
		go func() {
			_ = Serve(t.Context(), nc, fmt.Sprint(session, "-", i), func(context.Context) (io.ReadWriteCloser, error) {
				return newEcho(), nil
			}, slog.New(slog.DiscardHandler))
		}()
	}
	require.Eventually(t, func() bool { return nc.NumSubscriptions() >= n }, 5*time.Second, time.Millisecond)
	require.NoError(t, nc.Flush())
}

type echo struct {
	*io.PipeReader
	*io.PipeWriter
}

func newEcho() echo {
	r, w := io.Pipe()
	return echo{r, w}
}

func (e echo) Close() error { return errors.Join(e.PipeReader.Close(), e.PipeWriter.Close()) }

// Each of 2,000 viewers gets its own answer while all are there, and the next one is told at once. It is not
// parallel: beside so many the tests that measure a time fail.
func TestTwoThousandViewersOfOneProcess(t *testing.T) {
	const all, sessions = viewersEach * connectionsMost, 40
	_, url := testnats.Start(t)
	agents(t, url, sessions)
	d, opened := dialer(t, url)
	viewers := make([]io.ReadWriteCloser, all)
	each := func(act func(i int) error) {
		t.Helper()
		answers := make(chan error, all)
		for i := range all {
			go func() { answers <- act(i) }()
		}
		for range all {
			require.NoError(t, <-answers)
		}
	}
	each(func(i int) (err error) {
		viewers[i], err = d.Dial(t.Context(), fmt.Sprint(session, "-", i%sessions))
		return err
	})
	require.EqualValues(t, connectionsMost, opened.Load())
	for range 2 {
		each(func(i int) error {
			said, got := fmt.Sprintf("viewer %04d", i), make([]byte, len("viewer 0000"))
			if _, err := io.WriteString(viewers[i], said); err != nil {
				return err
			}
			if _, err := io.ReadFull(viewers[i], got); err != nil || string(got) != said {
				return fmt.Errorf("%q came for %q: %w", got, said, err)
			}
			return nil
		})
	}

	heard := testnats.Connect(t, url)
	asked, err := heard.SubscribeSync(Subject("*", "open"))
	require.NoError(t, err)
	require.NoError(t, heard.Flush())
	_, err = d.Dial(t.Context(), session+"-0")
	require.ErrorIs(t, err, ErrTooManyViewers)
	_, err = asked.NextMsg(100 * time.Millisecond)
	require.ErrorIs(t, err, nats.ErrTimeout, "the agent was asked")

	require.NoError(t, viewers[7].Close())
	require.Eventually(t, func() bool {
		viewers[7], err = d.Dial(t.Context(), session+"-7")
		return err == nil
	}, 5*time.Second, time.Millisecond)
	_, err = d.Dial(t.Context(), session+"-0")
	require.ErrorIs(t, err, ErrTooManyViewers)
	require.EqualValues(t, connectionsMost, opened.Load())
}

// A viewer that finds nobody takes no place.
func TestAFailedDialTakesNoPlace(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	d, opened := dialer(t, url)
	for range viewersEach + 1 {
		_, err := d.Dial(t.Context(), session)
		require.ErrorIs(t, err, ErrNobody)
	}
	require.EqualValues(t, 1, opened.Load())
}

func TestADialerConnectsAgain(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	away, conns := errors.New("no hub"), []*nats.Conn{}
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		if len(conns) == 0 {
			conns = append(conns, nil)
			return nil, away
		}
		nc, err := nats.Connect(url)
		conns = append(conns, nc)
		return nc, err
	}}
	defer d.Close()
	_, err := d.Dial(t.Context(), session+"-0")
	require.ErrorIs(t, err, away)
	viewer, err := d.Dial(t.Context(), session+"-0")
	require.NoError(t, err)
	conns[1].Close()
	_, err = io.ReadAll(viewer)
	require.Error(t, err)
	require.Eventually(t, func() bool {
		_, err = d.Dial(t.Context(), session+"-0")
		return err == nil
	}, 5*time.Second, time.Millisecond)
	require.Len(t, conns, 3)
}

func TestTheEndOfADialerDoesNotWaitForAConnectionThatComes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	may, asked := make(chan struct{}), make(chan struct{})
	var opened atomic.Int32
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		if opened.Add(1) == 1 {
			close(asked)
			<-may
		}
		return nats.Connect(url)
	}}
	dials := make(chan error, viewersEach)
	for range viewersEach {
		go func() {
			_, err := d.Dial(t.Context(), session+"-0")
			dials <- err
		}()
	}
	<-asked
	require.Eventually(t, func() bool { return d.of(0).viewers == viewersEach }, 10*time.Second, time.Millisecond)
	viewer, err := d.Dial(t.Context(), session+"-0")
	require.NoError(t, err)

	closed := make(chan struct{}, 2)
	for range 2 {
		go func() {
			d.Close()
			closed <- struct{}{}
		}()
	}
	go func() {
		_, err := io.ReadAll(viewer)
		dials <- err
	}()
	for range viewersEach + 1 {
		select {
		case err := <-dials:
			require.Error(t, err)
		case <-time.After(5 * time.Second):
			close(may)
			t.Fatal("a viewer or a dial waits for the connection that comes")
		}
	}
	select {
	case <-closed:
		close(may)
		t.Fatal("the end of the dialer is told before its connections are closed")
	case <-time.After(50 * time.Millisecond):
	}
	close(may)
	<-closed
	<-closed
}

// While one connection stalls, nats.go holds its lock. Each dial on it ends at its time and keeps its place,
// and the next viewer gets another connection.
func TestAConnectionThatStallsHoldsNoOtherViewer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	stalled := testnats.StartHandshakeHold(t, url)
	var opened atomic.Int32
	first := make(chan *nats.Conn, 1)
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		if opened.Add(1) > 1 {
			return nats.Connect(url)
		}
		nc, err := nats.Connect(stalled.URL())
		first <- nc
		return nc, err
	}}
	t.Cleanup(d.Close)
	_, err := d.Dial(t.Context(), session+"-0")
	require.NoError(t, err)
	nc := <-first
	release := stalled.HoldWriteLock(t, nc)
	const held = 5
	short, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, held+1)
	for range held {
		go func() {
			_, err := d.Dial(short, session+"-0")
			ended <- err
		}()
	}
	go func() {
		_, err := Dial(short, nc, session+"-0")
		ended <- err
	}()
	require.Eventually(t, func() bool { return d.of(0).viewers == 1+held }, 10*time.Second, time.Millisecond, "a dial waits for the connection that stalls")
	stop()
	for range held + 1 {
		select {
		case err := <-ended:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(5 * time.Second):
			t.Fatal("a dial goes on after its time")
		}
	}
	require.Eventually(t, func() bool {
		l := d.of(0)
		return l.held > 0 && l.viewers == 1+l.held
	}, 10*time.Second, time.Millisecond, "the dials that the connection holds do not keep their places")

	soon, end := context.WithTimeout(t.Context(), 5*time.Second)
	defer end()
	_, err = d.Dial(soon, session+"-0")
	require.NoError(t, err)
	require.EqualValues(t, 2, opened.Load())

	release()
	require.Eventually(t, func() bool { return d.of(0).viewers == 1 && d.of(0).held == 0 }, 10*time.Second, time.Millisecond, "the late dials keep their places")
	_, err = d.Dial(t.Context(), session+"-0")
	require.NoError(t, err)
	require.Equal(t, 2, d.of(0).viewers)
	require.EqualValues(t, 2, opened.Load())
}

// While one connection is lost, the next viewers get another one. Once it is back, it takes viewers again.
func TestAConnectionThatIsAwayGetsNoViewer(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	proxy := testnats.StartProxy(t, url)
	var opened atomic.Int32
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		if opened.Add(1) > 1 {
			return nats.Connect(url)
		}
		return nats.Connect(proxy.URL(), nats.ReconnectWait(10*time.Millisecond), nats.MaxReconnects(-1))
	}}
	t.Cleanup(d.Close)
	soon, end := context.WithTimeout(t.Context(), 20*time.Second)
	defer end()
	view := func() {
		t.Helper()
		_, err := d.Dial(soon, session+"-0")
		require.NoError(t, err)
	}
	view()
	proxy.Cut()
	require.Eventually(t, func() bool { return d.of(0).away }, 10*time.Second, time.Millisecond, "nobody notices that the connection is lost")
	view()
	view()
	require.Equal(t, 2, d.of(1).viewers)

	proxy.Restore()
	require.Eventually(t, func() bool { return !d.of(0).away }, 10*time.Second, time.Millisecond, "the connection that is back stays away")
	view()
	require.Equal(t, 2, d.of(1).viewers)
	require.EqualValues(t, 2, opened.Load())
}

// nats.go forgets a change of a connection when ten wait to be read. The dialer still learns how it ended.
func TestAConnectionThatChangesFasterThanItIsWatchedIsSeenAsItIs(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		return nats.Connect(url, nats.ReconnectWait(time.Millisecond), nats.ReconnectJitter(0, 0))
	}}
	t.Cleanup(d.Close)
	soon, end := context.WithTimeout(t.Context(), 20*time.Second)
	defer end()
	_, err := d.Dial(soon, session+"-0")
	require.NoError(t, err)
	nc := d.of(0).nc
	// changes makes more changes than nats.go keeps, while the one who watches waits.
	changes := func(last func()) bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		for range 6 {
			before := nc.Stats().Reconnects
			if nc.ForceReconnect() != nil {
				return false
			}
			for nc.Stats().Reconnects == before || !nc.IsConnected() {
				if soon.Err() != nil {
					return false
				}
				time.Sleep(time.Millisecond)
			}
		}
		last()
		return true
	}
	require.True(t, changes(func() {}), "the connection does not come back")
	require.Eventually(t, func() bool { return !d.of(0).away }, 10*time.Second, time.Millisecond, "the connection is back and gets no viewer")
	require.True(t, changes(nc.Close), "the connection does not come back")
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return len(d.links) == 0
	}, 10*time.Second, time.Millisecond, "the dialer keeps a connection that is closed")
}

// A dial that ends with its time is never counted as back before it is counted as held. Otherwise it hides
// another one that is held.
func TestADialIsCountedAsHeldBeforeItIsBack(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	d, _ := dialer(t, url)
	soon, end := context.WithTimeout(t.Context(), 20*time.Second)
	defer end()
	_, err := d.Dial(soon, session+"-0")
	require.NoError(t, err)
	over, now := context.WithCancel(t.Context())
	now()
	var dials sync.WaitGroup
	for range 8 {
		dials.Go(func() {
			for range 500 {
				_, _ = d.Dial(over, session+"-0")
			}
		})
	}
	ended := make(chan struct{})
	go func() {
		dials.Wait()
		close(ended)
	}()
	counts := func() (viewers, least int) {
		d.mu.Lock()
		defer d.mu.Unlock()
		for _, l := range d.links {
			viewers, least = viewers+l.viewers, min(least, l.held)
		}
		return viewers, least
	}
	for running := true; running; {
		select {
		case <-ended:
			running = false
		default:
		}
		_, least := counts()
		require.Zero(t, least, "a dial was counted as back before it was counted as held")
	}
	require.Eventually(t, func() bool { viewers, _ := counts(); return viewers == 1 }, 10*time.Second, time.Millisecond, "a dial that failed keeps its place")
}

func (d *Dialer) of(n int) link {
	d.mu.Lock()
	defer d.mu.Unlock()
	return *d.links[n]
}

func TestADialerThatConnectsHoldsNobodyPastItsTime(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	agents(t, url, 1)
	var may sync.WaitGroup
	may.Add(1)
	d := &Dialer{Connect: func() (*nats.Conn, error) {
		may.Wait()
		return nats.Connect(url)
	}}
	ctx, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	_, err := d.Dial(ctx, session+"-0")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	may.Done()
	viewer, err := d.Dial(t.Context(), session+"-0")
	require.NoError(t, err)

	d.Close()
	_, err = io.ReadAll(viewer)
	require.Error(t, err)
	_, err = d.Dial(t.Context(), session+"-0")
	require.ErrorIs(t, err, nats.ErrConnectionClosed)
}
