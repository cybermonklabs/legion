package launcherconn

import (
	"bufio"
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// launcherEnd is the launcher's side of a link the test serves over loopback TCP, whose kernel
// buffers let either side write a frame the other has not read yet.
type launcherEnd struct {
	t      *testing.T
	conn   net.Conn
	reader *shimwire.Reader
	writer *shimwire.Writer
	served chan struct{}
}

// serveLink accepts a link for key from the actor podUID with or without actor frames, serves it on
// one end of a loopback connection, and returns the link and the launcher's end.
func serveLink(t *testing.T, links *Links, key, podUID string, actorFrames bool) (*Link, *launcherEnd) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- conn
	}()
	launcher, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	daemon, ok := <-accepted
	if !ok {
		t.Fatal("the loopback listener accepted no connection")
	}
	t.Cleanup(func() { _ = launcher.Close(); _ = daemon.Close() })
	link := links.Accept(key, shimwire.LauncherHello{Actor: true, Token: "actor-token", Sandbox: key, PodUID: podUID, LauncherID: "launcher-1"}, actorFrames)
	end := &launcherEnd{t: t, conn: launcher, reader: shimwire.NewReader(launcher), writer: shimwire.NewWriter(launcher), served: make(chan struct{})}
	go func() {
		defer close(end.served)
		link.ServeLauncher(daemon, bufio.NewReader(daemon), shimwire.NewWriter(daemon))
	}()
	// A request made before ServeLauncher has the connection fails as closed: wait until it serves.
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	if served, err := links.Await(ctx, key, podUID); err != nil || served != link {
		t.Fatalf("the link of %s is not served within 10s: %v", key, err)
	}
	return link, end
}

// next is the next frame the daemon wrote to the launcher, failing the test when none comes in
// within, and nil when the connection ended.
func (e *launcherEnd) next(within time.Duration, what string) shimwire.Frame {
	e.t.Helper()
	if err := e.conn.SetReadDeadline(time.Now().Add(within)); err != nil {
		e.t.Fatal(err)
	}
	line, err := e.reader.ReadLine()
	if err != nil {
		var timeout net.Error
		if errors.As(err, &timeout) && timeout.Timeout() {
			e.t.Fatalf("%s: the daemon wrote nothing within %s", what, within)
		}
		return nil
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		e.t.Fatalf("%s: the daemon wrote %q: %v", what, line, err)
	}
	return frame
}

// quiet fails the test when the daemon writes a frame within the wait. shimwire.Reader keeps the
// first error it reads, so the deadline's timeout would fail every later read: quiet gives the end
// a new reader after the wait, which loses nothing when the wait ended with no frame.
func (e *launcherEnd) quiet(wait time.Duration, what string) {
	e.t.Helper()
	if err := e.conn.SetReadDeadline(time.Now().Add(wait)); err != nil {
		e.t.Fatal(err)
	}
	line, err := e.reader.ReadLine()
	if err == nil {
		e.t.Fatalf("%s: the daemon wrote %s, want nothing", what, line)
	}
	e.reader = shimwire.NewReader(e.conn)
}

func (e *launcherEnd) write(frame shimwire.Frame) {
	e.t.Helper()
	if err := e.writer.WriteFrame(frame); err != nil {
		e.t.Fatalf("the launcher's %s: %v", frame.FrameType(), err)
	}
}

// ended waits for the link's reader to return, failing the test when it has not within 10 seconds.
func (e *launcherEnd) ended(what string) {
	e.t.Helper()
	select {
	case <-e.served:
	case <-time.After(10 * time.Second):
		e.t.Fatalf("%s: the link still serves after 10s", what)
	}
}

// A drain that Links.Drain takes (returns nil) is answered on the same link with
// launcher_drain_taken of its ID, so the launcher forgets it; a drain whose Drain fails gets no
// answer, so the launcher keeps it and sends it again; the link serves on after both. The control
// is the failing drain, whose answer must not come. A build whose link writes no answer fails at
// the first drain, and a build that answers every drain fails at the second.
func TestALinkAnswersTheDrainItsDaemonTookAndNoOther(t *testing.T) {
	t.Parallel()
	links := NewLinks()
	got := make(chan shimwire.LauncherDrain, 2)
	links.Drain = func(link *Link, drain shimwire.LauncherDrain) error {
		if link.Key != "actor-uid-1" {
			t.Errorf("Drain got the link of %s, want actor-uid-1", link.Key)
		}
		got <- drain
		if drain.ID == "drain-refused" {
			return errors.New("the owner row could not be written")
		}
		return nil
	}
	link, end := serveLink(t, links, "actor-uid-1", "actor-uid-1", true)

	taken := shimwire.LauncherDrain{ID: "drain-taken", Reason: shimwire.LauncherDrainSIGTERM, ActiveTurns: 1}
	end.write(taken)
	if answer, ok := end.next(10*time.Second, "the answer to the drain the daemon took").(shimwire.LauncherDrainTaken); !ok || answer.ID != taken.ID {
		t.Fatalf("the daemon answered the drain it took with %#v, want launcher_drain_taken{id: %s}", answer, taken.ID)
	}
	if drain := <-got; drain != taken {
		t.Fatalf("Drain got %+v, want %+v", drain, taken)
	}

	end.write(shimwire.LauncherDrain{ID: "drain-refused", Reason: shimwire.LauncherDrainSIGTERM})
	select {
	case <-got:
	case <-time.After(10 * time.Second):
		t.Fatal("Drain did not get the second drain within 10s")
	}
	end.quiet(500*time.Millisecond, "a drain whose Drain failed")

	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	listed := make(chan error, 1)
	go func() {
		_, err := link.SavedList(ctx)
		listed <- err
	}()
	request, ok := end.next(10*time.Second, "the saved list after the drains").(shimwire.LauncherSavedList)
	if !ok {
		t.Fatalf("after the drains the daemon wrote %#v, want launcher_saved_list: the link serves on", request)
	}
	end.write(shimwire.LauncherSavedListResult{ID: request.ID})
	if err := <-listed; err != nil {
		t.Fatalf("the saved list after the drains: %v", err)
	}
	if link.Closed() {
		t.Fatal("the link closed after the drains")
	}
}

// A drain with no ID, or on a link accepted without actor frames, is a frame the link does not take:
// it ends the link, and Drain does not get it.
func TestALinkEndsAtADrainItDoesNotTake(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		actorFrames bool
		drain       shimwire.LauncherDrain
	}{
		"no id":                    {actorFrames: true, drain: shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM}},
		"no actor frames":          {actorFrames: false, drain: shimwire.LauncherDrain{ID: "d1", Reason: shimwire.LauncherDrainSIGTERM}},
		"a reason that is no word": {actorFrames: true, drain: shimwire.LauncherDrain{ID: "d1", Reason: "Not One Word"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			links := NewLinks()
			links.Drain = func(*Link, shimwire.LauncherDrain) error {
				t.Error("Drain got a drain the link does not take")
				return nil
			}
			link, end := serveLink(t, links, "actor-uid-1", "actor-uid-1", c.actorFrames)
			end.write(c.drain)
			end.ended("a drain the link does not take")
			if !link.Closed() || links.Link("actor-uid-1", "actor-uid-1") != nil {
				t.Fatal("the link is still open after a drain it does not take")
			}
		})
	}
}

// Adopt sends launcher_adopt under a fresh ID and returns the launcher's answer of that ID; an
// answer of another ID is no answer to it. TookDigest then names the adopted files, whatever the
// frame's ID. The control is the stray answer, which must not end Adopt.
func TestAdoptWaitsForTheAnswerOfItsID(t *testing.T) {
	t.Parallel()
	links := NewLinks()
	link, end := serveLink(t, links, "actor-uid-1", "actor-uid-1", true)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	frame := shimwire.LauncherAdopt{Actor: true, Issue: "ACME-7"}
	type adopted struct {
		result shimwire.LauncherAdoptResult
		err    error
	}
	answered := make(chan adopted, 1)
	go func() {
		result, err := link.Adopt(ctx, frame)
		answered <- adopted{result, err}
	}()
	request, ok := end.next(10*time.Second, "the adoption").(shimwire.LauncherAdopt)
	if !ok || request.ID == "" || request.Issue != "ACME-7" || !request.Actor {
		t.Fatalf("the daemon wrote %#v, want launcher_adopt for ACME-7 with an id", request)
	}
	end.write(shimwire.LauncherAdoptResult{ID: "another-" + request.ID, OK: false, Error: "a stray answer"})
	select {
	case got := <-answered:
		t.Fatalf("Adopt returned %+v, %v at an answer of another id", got.result, got.err)
	case <-time.After(300 * time.Millisecond):
	}
	end.write(shimwire.LauncherAdoptResult{ID: request.ID, OK: true, Issue: "ACME-7"})
	got := <-answered
	if got.err != nil || !got.result.OK || got.result.Issue != "ACME-7" {
		t.Fatalf("Adopt = %+v, %v, want the launcher's OK for ACME-7", got.result, got.err)
	}
	digest, err := FrameDigest(shimwire.LauncherAdopt{ID: "any", Actor: true, Issue: "ACME-7"})
	if err != nil {
		t.Fatal(err)
	}
	if !link.TookDigest(digest) {
		t.Fatal("TookDigest does not name the adoption the launcher answered OK")
	}
	other, err := FrameDigest(shimwire.LauncherAdopt{Actor: true, Issue: "ACME-8"})
	if err != nil {
		t.Fatal(err)
	}
	if link.TookDigest(other) {
		t.Fatal("TookDigest names an adoption the launcher never answered")
	}
}

// SavedList refuses on a link accepted without actor frames, whose launcher would end the
// connection at the request, and writes nothing there; on a link with actor frames it returns the
// launcher's list of its ID.
func TestSavedListOnlyOnALinkWithActorFrames(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()

	plain, plainEnd := serveLink(t, NewLinks(), "pod-a", "pod-uid-a", false)
	if _, err := plain.SavedList(ctx); !errors.Is(err, ErrNoActorFrames) {
		t.Fatalf("SavedList on a link without actor frames = %v, want ErrNoActorFrames", err)
	}
	plainEnd.quiet(300*time.Millisecond, "SavedList on a link without actor frames")

	link, end := serveLink(t, NewLinks(), "actor-uid-1", "actor-uid-1", true)
	type listed struct {
		result shimwire.LauncherSavedListResult
		err    error
	}
	answered := make(chan listed, 1)
	go func() {
		result, err := link.SavedList(ctx)
		answered <- listed{result, err}
	}()
	request, ok := end.next(10*time.Second, "the saved list").(shimwire.LauncherSavedList)
	if !ok || request.ID == "" {
		t.Fatalf("the daemon wrote %#v, want launcher_saved_list with an id", request)
	}
	hold := shimwire.LauncherSavedHold{Slot: "implementer", Key: "k1", SavedAt: time.Date(2026, time.December, 31, 6, 0, 0, 0, time.UTC)}
	end.write(shimwire.LauncherSavedListResult{ID: request.ID, Holds: []shimwire.LauncherSavedHold{hold}, Unread: []string{"tester"}})
	got := <-answered
	if got.err != nil || len(got.result.Holds) != 1 || got.result.Holds[0].Key != "k1" || len(got.result.Unread) != 1 {
		t.Fatalf("SavedList = %+v, %v, want the launcher's one hold and one unread slot", got.result, got.err)
	}
}

// EndChildren refuses on a link accepted without actor frames and writes nothing there; on a link
// with actor frames it sends launcher_end_children for the activation and returns PID 1's answer of
// its ID. An answer that says the children ended and names no activation ends the link, and the
// request fails.
func TestEndChildrenSendsTheActivationAndReturnsPIDOnesAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()

	plain, plainEnd := serveLink(t, NewLinks(), "pod-a", "pod-uid-a", false)
	if _, err := plain.EndChildren(ctx, "act-1"); !errors.Is(err, ErrNoActorFrames) {
		t.Fatalf("EndChildren on a link without actor frames = %v, want ErrNoActorFrames", err)
	}
	plainEnd.quiet(300*time.Millisecond, "EndChildren on a link without actor frames")

	type ended struct {
		result shimwire.LauncherChildrenEnded
		err    error
	}
	for _, tc := range []struct {
		name   string
		answer func(id string) shimwire.LauncherChildrenEnded
		ok     bool
	}{
		{"ended", func(id string) shimwire.LauncherChildrenEnded {
			return shimwire.LauncherChildrenEnded{ID: id, ActivationUID: "act-1", Ended: true}
		}, true},
		{"ended with no activation", func(id string) shimwire.LauncherChildrenEnded {
			return shimwire.LauncherChildrenEnded{ID: id, Ended: true}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			link, end := serveLink(t, NewLinks(), "actor-uid-1", "actor-uid-1", true)
			answered := make(chan ended, 1)
			go func() {
				result, err := link.EndChildren(ctx, "act-1")
				answered <- ended{result, err}
			}()
			request, ok := end.next(10*time.Second, "the end of the children").(shimwire.LauncherEndChildren)
			if !ok || request.ID == "" || request.ActivationUID != "act-1" {
				t.Fatalf("the daemon wrote %#v, want launcher_end_children for act-1 with an id", request)
			}
			end.write(tc.answer(request.ID))
			got := <-answered
			if tc.ok != (got.err == nil && got.result.Ended && got.result.ActivationUID == "act-1") {
				t.Fatalf("EndChildren = %+v, %v; want an answer that the children ended: %t", got.result, got.err, tc.ok)
			}
			if !tc.ok && !link.Closed() {
				t.Fatal("a malformed answer to launcher_end_children left the link open")
			}
		})
	}
}

// ChildrenEndedTaken writes launcher_children_ended_taken of the answer's ID and activation on a
// link with actor frames, and refuses on a link without them, where it writes nothing. The control
// is the link without actor frames: it stays quiet.
func TestChildrenEndedTakenWritesTheReceiptOfTheAnswer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	answer := shimwire.LauncherChildrenEnded{ID: "end-1", ActivationUID: "act-1", Ended: true}
	plain, plainEnd := serveLink(t, NewLinks(), "pod-a", "pod-uid-a", false)
	if err := plain.ChildrenEndedTaken(ctx, answer); !errors.Is(err, ErrNoActorFrames) {
		t.Fatalf("ChildrenEndedTaken on a link without actor frames = %v, want ErrNoActorFrames", err)
	}
	plainEnd.quiet(300*time.Millisecond, "ChildrenEndedTaken on a link without actor frames")
	link, end := serveLink(t, NewLinks(), "actor-uid-1", "actor-uid-1", true)
	if err := link.ChildrenEndedTaken(ctx, answer); err != nil {
		t.Fatal(err)
	}
	receipt, ok := end.next(10*time.Second, "the receipt").(shimwire.LauncherChildrenEndedTaken)
	if !ok || receipt.ID != "end-1" || receipt.ActivationUID != "act-1" {
		t.Fatalf("the daemon wrote %#v, want launcher_children_ended_taken{id: end-1, activationUid: act-1}", receipt)
	}
}

// A frame the link does not take ends it: a saved list's answer on a link without actor frames, or
// a frame of another kind; the waiting request fails, and Links forgets the link.
func TestAFrameTheLinkDoesNotTakeEndsItAndFailsItsWaiters(t *testing.T) {
	t.Parallel()
	for name, frame := range map[string]shimwire.Frame{
		"a saved list's answer without actor frames":       shimwire.LauncherSavedListResult{ID: "s1"},
		"an end of children's answer without actor frames": shimwire.LauncherChildrenEnded{ID: "e1", ActivationUID: "act-1", Ended: true},
		"a command": shimwire.LauncherSavedList{ID: "s1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			links := NewLinks()
			link, end := serveLink(t, links, "pod-a", "pod-uid-a", false)
			ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
			defer cancel()
			failed := make(chan error, 1)
			go func() {
				_, err := link.Adopt(ctx, shimwire.LauncherAdopt{Issue: "ACME-7"})
				failed <- err
			}()
			if _, ok := end.next(10*time.Second, "the adoption").(shimwire.LauncherAdopt); !ok {
				t.Fatal("the daemon wrote no launcher_adopt")
			}
			end.write(frame)
			end.ended(name)
			if err := <-failed; err == nil || !strings.Contains(err.Error(), "closed") {
				t.Fatalf("the waiting adoption = %v, want it failed as the link closed", err)
			}
			if links.Link("pod-a", "pod-uid-a") != nil || len(links.All()) != 0 {
				t.Fatal("Links still holds the ended link")
			}
		})
	}
}

// A newer link of the same machine replaces the older one, whose waiting request fails; Link and
// Await then return the newer one, and a link from another pod UID is none.
func TestANewerLinkReplacesTheOlderAndFailsItsWaiters(t *testing.T) {
	t.Parallel()
	links := NewLinks()
	older, olderEnd := serveLink(t, links, "actor-uid-1", "actor-uid-1", true)
	ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
	defer cancel()
	failed := make(chan error, 1)
	go func() {
		_, err := older.SavedList(ctx)
		failed <- err
	}()
	if _, ok := olderEnd.next(10*time.Second, "the older link's saved list").(shimwire.LauncherSavedList); !ok {
		t.Fatal("the older link wrote no launcher_saved_list")
	}
	newer, _ := serveLink(t, links, "actor-uid-1", "actor-uid-1", true)
	if err := <-failed; err == nil {
		t.Fatal("the older link's waiting saved list did not fail when a newer link replaced it")
	}
	olderEnd.ended("the replaced link")
	if got := links.Link("actor-uid-1", "actor-uid-1"); got != newer {
		t.Fatalf("Link = %p, want the newer link %p", got, newer)
	}
	if got := links.Link("actor-uid-1", "another-uid"); got != nil {
		t.Fatal("Link returned a link for another pod UID")
	}
	awaited, err := links.Await(ctx, "actor-uid-1", "actor-uid-1")
	if err != nil || awaited != newer {
		t.Fatalf("Await = %p, %v, want the newer link %p", awaited, err, newer)
	}
}
