package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestBackgroundWaitJoinsAgentListenerUntilClose(t *testing.T) {
	t.Parallel()
	served := register(http.NewServeMux(), t.Context(), Deps{})
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(clock.Real(), time.Now().Add(time.Second))
	conn, err := net.Dial("unix", listener.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	waited := waitParkedIn(t, "background wait", served.waitBackground, "duty.(*Work).Wait", "the agent listener was still accepting calls")
	listener.Close(clock.Real(), time.Now().Add(time.Second))
	select {
	case <-waited:
	case <-time.After(time.Second):
		t.Fatal("background wait did not return within 1 s after the agent listener closed")
	}
}

type probeHeldConn struct {
	net.Conn
	release <-chan struct{}
}

func (c probeHeldConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil {
		<-c.release
	}
	return n, err
}

func TestAgentServeJoinsItsDisconnectProbeBeforeReturning(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served, client := net.Pipe()
		defer func() { _ = served.Close() }()
		defer func() { _ = client.Close() }()
		release := make(chan struct{})
		releaseProbe := sync.OnceFunc(func() { close(release) })
		defer releaseProbe()
		secret := []byte("disconnect-probe-test")
		listener := &AgentListener{ctx: t.Context(), secret: secret}
		ids, done := make(chan uint64, 1), make(chan struct{})
		go func() {
			defer close(done)
			ids <- goroutinetest.ID()
			listener.serve(probeHeldConn{Conn: served, release: release})
		}()
		id := testwait.Receive(t, "the agent call to start", ids)
		body, err := json.Marshal(agentwire.HelloRequest{Instance: "probe-test"})
		if err != nil {
			t.Fatal(err)
		}
		request, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: secret, Call: agentwire.CallHello, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if err := agentwire.WriteFrame(client, request, agentwire.MaxRequestLimit); err != nil {
			t.Fatal(err)
		}
		if _, err := agentwire.ReadFrame(client, agentwire.AnswerLimit(agentwire.CallHello)); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		select {
		case <-done:
			t.Fatal("the agent call returned while its disconnect probe was still reading the closed connection")
		default:
		}
		releaseProbe()
		testwait.Receive(t, "the agent call to return once its disconnect probe returned", done)
		synctest.Wait()
		if left := goroutinesStartedBy(id); len(left) != 0 {
			t.Fatalf("the agent call returned with its disconnect probe still running: %v", left)
		}
	})
}

func TestProductionReadWorkerRefusalDoesNotRunOrKeepObservationBusy(t *testing.T) {
	t.Parallel()
	served := register(http.NewServeMux(), t.Context(), Deps{})
	served.readWorkers = &duty.Work{}
	served.readWork.Stop()
	called := false
	if served.goReadWorker(func() { called = true }) {
		t.Fatal("a stopped production read owner admitted a worker")
	}
	if called {
		t.Fatal("the refused production read worker ran")
	}
	if workRunning(served.readWorkers) {
		t.Fatal("the refused production read worker left its optional observer busy")
	}
}

func TestARelatedCheckRefusedItsReadWorkersAnswersAtOnce(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{Embedder: &fakeEmbedder{}})
		served.readWork.Stop()
		started := time.Now()
		embedding := served.startRelatedEmbedding(t.Context(), "beacon keeper")
		testwait.Receive(t, "the refused embedding of the question to settle", embedding.done)
		if !errors.Is(embedding.err, errShuttingDown) {
			t.Fatalf("the refused embedding of the question ended with %v, want %v", embedding.err, errShuttingDown)
		}
		check := served.relatedCheck(t.Context(), relatedInput{
			project: "REFUSED", text: "beacon keeper", question: true, embedding: embedding, viewer: fixedRelatedViewer(everyProjectViewer),
		})
		if check.Outcome != relatedNotMade || check.Missing != relatedSearchFailedMissing {
			t.Fatalf("the check refused its read workers answered %q (%q), want %q (%q)",
				check.Outcome, check.Missing, relatedNotMade, relatedSearchFailedMissing)
		}
		if waited := time.Since(started); waited != 0 {
			t.Fatalf("the check refused its read workers waited %s before it answered, want none", waited)
		}
	})
}

func TestTheStopOfAdmissionRefusesEveryServerWorkerAndSettlesItsResult(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		served := register(http.NewServeMux(), t.Context(), Deps{})
		served.stopAdmission()
		ran := false
		if served.goReadWorker(func() { ran = true }) {
			t.Fatal("the stop of admission left production read admission open")
		}
		for _, counted := range []*duty.Work{&served.subscriptions, &served.agentSubscriptions} {
			running := served.runSubscription(t.Context(), counted, func(context.Context) { ran = true })
			testwait.Receive(t, "the refused subscription's completed lifetime", running.done)
		}
		served.githubSnippets.init()
		_, err := served.githubSnippets.shared(t.Context(), "late", func() (gitHubSnippetFile, bool, error) {
			return gitHubSnippetFile{}, false, nil
		}, func(gitHubSnippetFile, error) {}, func(context.Context) (gitHubSnippetFile, error) {
			ran = true
			return gitHubSnippetFile{}, nil
		})
		if err == nil {
			t.Fatal("the stop of admission left shared snippet fetch admission open")
		}
		if served.agentInterrupts.Go(func() { ran = true }) {
			t.Fatal("the stop of admission left agent interrupt admission open")
		}
		synctest.Wait()
		if ran {
			t.Fatal("a worker admitted after the stop of admission ran")
		}
		press, admitted := served.readPressTime(t.Context(), time.Now().Add(time.Second))
		if admitted {
			t.Fatal("the stop of admission left the press-time read admitted")
		}
		if _, err := press.wait(t.Context()); err == nil {
			t.Fatal("a refused press-time read did not settle its result")
		}
	})
}
