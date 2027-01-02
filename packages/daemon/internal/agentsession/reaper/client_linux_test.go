package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeReaper is a client wired to one end of a socket pair, and the other end, which the test
// answers by hand. It lets a test choose when an answer arrives, and what it says.
func fakeReaper(t *testing.T, deadline time.Duration) (*Client, *net.UnixConn) {
	t.Helper()
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	var ends [2]*net.UnixConn
	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "fake-reaper")
		conn, err := net.FileConn(f)
		_ = f.Close()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		ends[i] = conn.(*net.UnixConn)
	}
	client := &Client{
		Deadline:   deadline,
		generation: 7,
		conn:       ends[0],
		lines:      bufio.NewReader(ends[0]),
		enc:        json.NewEncoder(ends[0]),
	}
	return client, ends[1]
}

// The socket has no request ids, so an answer belongs to whichever request the client reads it
// for. A reaper that answers after the client gave up would otherwise have that late answer read
// as the answer to the next request: a launch's child taken for an instance, an old NoFork taken
// for a new one. So a client that passed its deadline closes the connection and writes nothing
// more to it. This fake client has no socket to dial again, so every later call is refused.
//
// The first call times out, the fake reaper then answers it, and the second call must neither
// read that answer nor send anything. Both paths that write to the stream are covered: an ask,
// and a launch, which writes its rights with sendmsg.
//
// Control: with breakOff reverted to what the client did before — return the error, leave the
// connection open and the client unmarked — the second call writes its request and reads the late
// answer, failing at "the late answer to the first call was read as the answer to the second".
// Each line of the fix is load-bearing on its own: without `c.broken = err` in breakOff, or the
// usable check at the top of ask, the second call fails on the closed connection with an error
// that is not ErrBroken; without `_ = c.conn.Close()` in breakOff, the fake reaper reads no end of
// stream and this fails at "want the end of the stream".
func TestALateAnswerIsNeverReadAsTheNextAnswer(t *testing.T) {
	t.Parallel()
	for name, first := range map[string]func(*Client, [stdioRights]*os.File) error{
		"after an ask": func(c *Client, _ [stdioRights]*os.File) error {
			_, err := c.Attempts()
			return err
		},
		"after a launch": func(c *Client, stdio [stdioRights]*os.File) error {
			_, err := c.Launch(uuid.New(), []string{"/bin/true"}, "/", stdio, false)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, server := fakeReaper(t, 100*time.Millisecond)
			stdio := nullStdio(t)
			requests := bufio.NewReader(server)
			gaveUp := make(chan struct{})
			answered := make(chan error, 1)
			go func() {
				// The first request is read, and answered only once the client has given up on it.
				if _, err := requests.ReadBytes('\n'); err != nil {
					answered <- err
					return
				}
				<-gaveUp
				// The write may fail: a client that broke off has closed its end.
				_, _ = server.Write([]byte(`{"instance":999,"child":{"pid":999,"start":999}}` + "\n"))
				answered <- nil
			}()
			if err := first(client, stdio); !errors.Is(err, ErrNoAnswer) {
				t.Fatalf("the first call answered %v; want ErrNoAnswer", err)
			}
			close(gaveUp)
			if err := testwait.Receive(t, "the fake reaper to answer late", answered); err != nil {
				t.Fatalf("the fake reaper did not read the first request: %v", err)
			}

			instance, err := client.Instance()
			if instance == 999 {
				t.Fatal("the late answer to the first call was read as the answer to the second")
			}
			if !errors.Is(err, ErrBroken) {
				t.Fatalf("a call after a deadline passed answered %d, %v; want ErrBroken", instance, err)
			}
			if _, err := client.Launch(uuid.New(), []string{"/bin/true"}, "/", stdio, false); !errors.Is(err, ErrBroken) {
				t.Fatalf("a launch after a deadline passed answered %v; want ErrBroken", err)
			}
			// Nothing was written for either call: the fake reaper reads only the end of the stream.
			if err := server.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if line, err := requests.ReadBytes('\n'); !errors.Is(err, io.EOF) {
				t.Fatalf("after the client broke off the fake reaper read %q, %v; want the end of the stream", line, err)
			}
			if err := client.Close(); err != nil {
				t.Fatalf("closing a broken client answered %v", err)
			}
		})
	}
}

// A client whose stream broke dials the reaper's socket again before its next call, and that call
// is answered over the new stream, with the same peer and generation checks as Dial. The broken
// stream stays closed, so nothing on it is ever read as an answer.
//
// Controls, in the same test. A client that was closed after its stream broke does not dial
// again, and refuses with ErrBroken. A client whose reaper is gone cannot dial again, and
// refuses with ErrBroken. A call that reached the reaper over the new stream therefore came from
// the re-dial, not from the broken stream or a lenient refusal.
func TestABrokenClientDialsTheReaperAgain(t *testing.T) {
	t.Parallel()
	breakStream := func(c *Client) *net.UnixConn {
		c.mu.Lock()
		defer c.mu.Unlock()
		old := c.conn
		_ = c.breakOff(errors.New("test: the stream failed part way"))
		return old
	}

	t.Run("a_later_call_goes_over_a_new_stream", func(t *testing.T) {
		t.Parallel()
		_, c := dial(t)
		old := breakStream(c)
		instance, err := c.Instance()
		if err != nil || instance != 41 {
			t.Fatalf("the call after the stream broke answered %d, %v; want the bound instance 41", instance, err)
		}
		if c.conn == old {
			t.Fatal("the call was answered over the broken stream")
		}
		if _, err := old.Write([]byte("{}\n")); !errors.Is(err, net.ErrClosed) {
			t.Fatalf("the broken stream took a write (%v); want it closed", err)
		}
		if _, err := c.Attempts(); err != nil {
			t.Fatalf("a second call over the new stream answered %v", err)
		}
	})
	t.Run("control_a_closed_client_does_not_dial_again", func(t *testing.T) {
		t.Parallel()
		_, c := dial(t)
		breakStream(c)
		if err := c.Close(); err != nil {
			t.Fatalf("closing a broken client answered %v", err)
		}
		if instance, err := c.Instance(); !errors.Is(err, ErrBroken) {
			t.Fatalf("a closed client answered %d, %v; want ErrBroken", instance, err)
		}
	})
	t.Run("control_a_gone_reaper_cannot_be_dialled_again", func(t *testing.T) {
		t.Parallel()
		s, c := dial(t)
		breakStream(c)
		if err := s.Close(); err != nil {
			t.Fatalf("close the reaper: %v", err)
		}
		if instance, err := c.Instance(); !errors.Is(err, ErrBroken) {
			t.Fatalf("a client whose reaper is gone answered %d, %v; want ErrBroken", instance, err)
		}
	})
}

// A launch answered with no error must name the child it made. An answer with no pid, or with no
// start time to tell the child from a later process given the same pid, is ErrNoChild, which is
// not a refusal that precedes the fork: the caller reconciles the right rather than reading a
// zero child as a launch that started nothing.
//
// Control, in the same test: an answer that names a child is returned as that child. Remove the
// check in launched (reaper_linux.go) and the answers with no child return a zero Child and no
// error, failing at "a launch answered %s returned ... want ErrNoChild".
func TestALaunchAnsweredWithNoChildIsAnError(t *testing.T) {
	t.Parallel()
	launches := map[string]func(*Client, [stdioRights]*os.File) (Child, error){
		"Launch": func(c *Client, stdio [stdioRights]*os.File) (Child, error) {
			return c.Launch(uuid.New(), []string{"/bin/true"}, "/", stdio, false)
		},
		"LaunchEnv": func(c *Client, stdio [stdioRights]*os.File) (Child, error) {
			return c.LaunchEnv(uuid.New(), []string{"/bin/true"}, "/", []string{}, stdio, false)
		},
		"Start": func(c *Client, _ [stdioRights]*os.File) (Child, error) {
			return c.Start(uuid.New(), []string{"/bin/true"}, "/")
		},
	}
	answers := map[string]struct {
		line  string
		child Child
	}{
		"with nothing":       {line: `{}`},
		"with no start time": {line: `{"child":{"pid":4242}}`},
		"with no pid":        {line: `{"child":{"start":77}}`},
		"with a child":       {line: `{"child":{"pid":4242,"start":77}}`, child: Child{PID: 4242, Start: 77}},
	}
	for launchName, launch := range launches {
		for answerName, answer := range answers {
			t.Run(launchName+" answered "+answerName, func(t *testing.T) {
				t.Parallel()
				client, server := fakeReaper(t, 10*time.Second)
				served := make(chan error, 1)
				go func() {
					if _, err := bufio.NewReader(server).ReadBytes('\n'); err != nil {
						served <- err
						return
					}
					_, err := server.Write([]byte(answer.line + "\n"))
					served <- err
				}()
				child, err := launch(client, nullStdio(t))
				if serveErr := testwait.Receive(t, "the fake reaper to answer", served); serveErr != nil {
					t.Fatalf("the fake reaper could not answer: %v", serveErr)
				}
				if answer.child != (Child{}) {
					if err != nil || child != answer.child {
						t.Fatalf("a launch answered %s returned %+v, %v; want %+v", answer.line, child, err, answer.child)
					}
					return
				}
				if !errors.Is(err, ErrNoChild) || child != (Child{}) {
					t.Fatalf("a launch answered %s returned %+v, %v; want ErrNoChild", answer.line, child, err)
				}
				if RefusedBeforeFork(err) {
					t.Fatalf("%v is classified as preceding the fork", err)
				}
			})
		}
	}
}
