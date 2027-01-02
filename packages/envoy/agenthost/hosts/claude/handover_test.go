package claude

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/abi/mod"
)

func (c *modClient) leave(session string) reply {
	c.t.Helper()
	return c.post(mod.RouteLeave, mod.LeaveBody{SessionID: session}, nil)
}

func (c *modClient) keepsPolling() (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
			}
			c.poll()
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func onlySocket(t *testing.T, path string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("the socket directory holds %v, %v; want only %s", entries, err, filepath.Base(path))
	}
}

type moved struct {
	sink        *Sink
	mod         *modClient
	older, next string
	movedAt     time.Time
}

func movesWithItsMod(t *testing.T) moved {
	t.Helper()
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	older, next := term.socket("session-x"), term.socket("session-y")
	a := newMod(t, "mod-a", older)
	if got := a.hello("session-x"); got.status != http.StatusOK {
		t.Fatalf("hello = %d %s", got.status, got.body)
	}
	stop := newMod(t, "mod-a", older).keepsPolling()
	term.goesTo("session-y")
	time.Sleep(3 * testHold)
	if got := sink.SocketPath(); got != older || exists(next) {
		t.Fatalf("while its mod held the link, the link went to %q (next socket made: %v)", got, exists(next))
	}
	a.leave("session-w")
	time.Sleep(testHold / 2)
	if got := sink.SocketPath(); got != older || exists(next) {
		t.Fatalf("a leave for another session moved the link to %q (next socket made: %v)", got, exists(next))
	}
	stop()
	a.leave("session-x")
	eventually(t, "the link at the next socket", 5*time.Second, func() bool { return sink.SocketPath() == next })
	movedAt := time.Now()
	if got := a.events(mod.Event{Kind: mod.EventSessionID, SessionID: "session-y"}); got.status != http.StatusOK {
		t.Fatalf("session-id at the older socket = %d %s", got.status, got.body)
	}
	if got, body := a.poll(); got.status != http.StatusOK || body.SocketPath != next || len(body.Requests) != 0 {
		t.Fatalf("a poll at the older socket = %d %+v, want an empty answer that names %s", got.status, body, next)
	}
	if !exists(older) || !exists(next) {
		t.Fatalf("right after the move: older socket %v, next socket %v; want both", exists(older), exists(next))
	}
	return moved{sink: sink, mod: a, older: older, next: next, movedAt: movedAt}
}

func TestTheLinkGoesToTheTerminalsNewSessionWhenItsModLeavesTheOldOneAndKeepsTheOldSocketUntilTheModPollsTheNewOne(t *testing.T) {
	m := movesWithItsMod(t)
	m.mod.path = m.next
	if got, _ := m.mod.poll(); got.status != http.StatusOK {
		t.Fatalf("a poll at the next socket = %d %s", got.status, got.body)
	}
	eventually(t, "the older socket to go", 5*time.Second, func() bool { return !exists(m.older) })
	onlySocket(t, m.next)
}

func TestTheOldSocketGoesTwoHoldsAfterTheMoveWithoutAPollAtTheNewOne(t *testing.T) {
	m := movesWithItsMod(t)
	eventually(t, "the older socket to go", 10*testHold, func() bool { return !exists(m.older) })
	if waited := time.Since(m.movedAt); waited < testHold {
		t.Fatalf("the older socket went %s after the move, want about two holds", waited)
	}
	onlySocket(t, m.next)
}

func TestAModMissingTwoLooksIsGivenUpAndItsMessageGoesToTheNextModOnce(t *testing.T) {
	term := newTerminal(t, "session-x")
	sink := term.start("session-x")
	path := sink.SocketPath()
	a, b := newMod(t, "mod-a", path), newMod(t, "mod-b", path)
	a.hello("session-x")
	got := deliver(t, sink, mail)
	a.absent(t, mail.ID)
	stale := a.takeMessage(t, mail)
	eventually(t, "the link to give mod-a up and take mod-b", 5*time.Second, func() bool {
		return b.hello("session-x").status == http.StatusOK
	})
	if settled := got.statuses(); settled != "" {
		t.Fatalf("the message settled %q before any mod answered it", settled)
	}
	if refused, _ := a.poll(); refused.status != mod.StatusTaken {
		t.Fatalf("a poll of the given-up mod = %d %s, want %d", refused.status, refused.body, mod.StatusTaken)
	}
	b.absent(t, mail.ID)
	b.result(b.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u2"})
	got.becomes(t, abi.Applied)
	if late := a.result(stale.ID, mod.SessionMessageResult{As: "row", UUID: "u1"}); late.status != http.StatusOK {
		t.Fatalf("the given-up mod's late result = %d %s, want 200", late.status, late.body)
	}
	got.stays(t, abi.Applied, 2*testHold)
}

func TestANewServerTakesTheSessionOnceTheServerBeforeItCloses(t *testing.T) {
	term := newTerminal(t, "session-x")
	first := term.start("session-x")
	path := first.SocketPath()
	second, warnings := term.startWarning("session-x")
	if second.SocketPath() != "" || len(warnings.all()) != 1 {
		t.Fatalf("a second server while the first serves: socket %q, warnings %q", second.SocketPath(), warnings.all())
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the second server at the session's socket", 5*time.Second, func() bool { return second.SocketPath() == path })
	a := newMod(t, "mod-a", path)
	a.hello("session-x")
	got := deliver(t, second, mail)
	a.absent(t, mail.ID)
	a.result(a.takeMessage(t, mail).ID, mod.SessionMessageResult{As: "row", UUID: "u1"})
	got.becomes(t, abi.Applied)
}

func TestARequestForAModInAnotherSessionGoesOutAtTheNextShortLookAtTheHandoffFile(t *testing.T) {
	const holdMS = 2000
	term := newTerminal(t, "session-x")
	term.env[PollHoldVariable] = strconv.Itoa(holdMS)
	sink := term.start("session-x")
	a := newMod(t, "mod-a", sink.SocketPath())
	a.pollWait = 3 * holdMS * time.Millisecond
	a.hello("session-x")
	a.leave("session-w")
	a.events(mod.Event{Kind: mod.EventSessionID, SessionID: "session-y"})
	polled := make(chan mod.RequestsBody, 1)
	go func() {
		_, body := a.poll()
		polled <- body
	}()
	time.Sleep(100 * time.Millisecond)
	if _, err := sink.link.send(string(mod.CallSessionModel), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case body := <-polled:
		t.Fatalf("a request for a mod in another session went out at once: %+v", body)
	case <-time.After(3 * apartRead):
	}
	term.goesTo("session-y")
	named := time.Now()
	select {
	case body := <-polled:
		if len(body.Requests) != 1 || body.Requests[0].Call != string(mod.CallSessionModel) {
			t.Fatalf("the held poll = %+v, want session.model", body)
		}
		if waited := time.Since(named); waited > holdMS*time.Millisecond/2 {
			t.Fatalf("the request went out %s after the file named the mod's session, want about %s", waited, apartRead)
		}
	case <-time.After(holdMS * time.Millisecond):
		t.Fatal("the request did not go out once the file named the mod's session")
	}
}
