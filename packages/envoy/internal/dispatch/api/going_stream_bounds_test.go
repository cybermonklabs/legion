package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A stream of a run no pod ends - recorded, one frame stored, its ends_at minutes away and nothing
// answering it, as a reader meets a run another pod answers or one whose pod died - ends within a
// second of the server's lifetime ending, with nothing written past the frame it had written: no
// ending, which the run has not stored and the stream stores none of, so the reader resumes on
// another pod from the frame it holds. A stream that waited for the run's ends_at would hold the
// shutdown's drain for the rest of the run's window. The stream's wait between two reads runs on a
// fake no one moves (Deps.GoingStreamPollClock) and its deadline on a held clock (clocktest.Held),
// so once its first read has written the frame, only the server's lifetime can end it.
func TestAShortAnswerStreamEndsAtTheServersShutdownWritingNothingMore(t *testing.T) {
	t.Parallel()
	lifetime, stop := context.WithCancel(t.Context())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{lifetime: lifetime, clock: clocktest.Held(),
		goingStreamPollClock: clocktest.New(time.Now())})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	ctx := context.Background()
	run, err := rig.server.recordGoingRequest(ctx, goingAsker, "", "who is answering this?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	if time.Until(run.EndsAt) < time.Minute {
		t.Fatalf("the run's record ends at %v, want minutes away: a wait for ends_at must not pass this test", run.EndsAt)
	}
	if _, err := appendGoingEvent(ctx, rig.server.deps.Store.Pool, run.ID, going.Text("Nobody ")); err != nil {
		t.Fatalf("append the run's frame: %v", err)
	}

	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
	// The request ends with the test, so a stream that never reads the shutdown still returns.
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/going/requests/"+run.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	served := make(chan struct{})
	var returned time.Time
	go func() {
		defer close(served)
		handler.ServeHTTP(sink, request)
		returned = time.Now()
	}()
	testwait.Receive(t, "the stream's headers (its first flush)", sink.flushed)
	testwait.Receive(t, "the run's frame (the stream's second flush)", sink.flushed)
	written := storedFramesText(t, rig, run.ID, 1)

	stopped := time.Now()
	stop()
	testwait.Receive(t, "the stream to end at the server's shutdown", served)
	if returned.Before(stopped) {
		t.Fatalf("the stream returned %s before the server's lifetime ended: it ended by itself rather than at shutdown", stopped.Sub(returned))
	}
	if got := sink.text(); got != written {
		t.Errorf("the stream wrote %q, want the run's frame alone, %q: nothing past it at the shutdown", got, written)
	}
	if _, err := readGoingTerminalEvent(ctx, rig.server.deps.Store.Pool, run.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the run's ending reads %v, want none stored: a stream the shutdown ends ends no run", err)
	}
}

// openGoingAnswerStream opens GET /api/v1/going/requests/{id}/stream on server as login, and
// answers its status with the close of the open stream, or the refusal's code and words.
func openGoingAnswerStream(t *testing.T, server *httptest.Server, id, login string) (status int, code, words string, closeStream func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v1/going/requests/"+id+"/stream", nil)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", login)
	response, err := server.Client().Do(request)
	if err != nil {
		cancel()
		t.Fatalf("open the stream of %s: %v", id, err)
	}
	if response.StatusCode != http.StatusOK {
		var refusal refusalAnswer
		_ = json.NewDecoder(response.Body).Decode(&refusal)
		_ = response.Body.Close()
		cancel()
		return response.StatusCode, refusal.Code, refusal.Error, func() {}
	}
	testcleanup.Add(t, cancel)
	return http.StatusOK, "", "", func() {
		cancel()
		_ = response.Body.Close()
	}
}

// One process serves at most 4 streams of one short answer and 20 of one person's short answers,
// as it serves the streams of an agent run's events (goingRunReaders): the fifth reader of one run
// and the 21st of one person's runs are refused 429 GOING_RUN_READERS_FULL, each in the words of
// its own bound, and a reader that closes frees its place. Each run is recorded with no pod
// answering it and its ends_at minutes away, so each stream of it stays open, polling, until its
// reader closes it.
func TestTheShortAnswerStreamRefusesTheFifthReaderOfARunAndTheTwentyFirstOfAPerson(t *testing.T) {
	t.Parallel()
	// open opens one more stream of id as alice, which the server must admit.
	open := func(t *testing.T, server *httptest.Server, id string) func() {
		t.Helper()
		status, code, words, closeStream := openGoingAnswerStream(t, server, id, "alice")
		if status != http.StatusOK {
			t.Fatalf("a reader of %s within the bounds answered %d %s %q, want 200", id, status, code, words)
		}
		return closeStream
	}
	// refused opens one more stream of id as alice, which the server must refuse in words that
	// hold bound.
	refused := func(t *testing.T, server *httptest.Server, id, what, bound string) {
		t.Helper()
		status, code, words, _ := openGoingAnswerStream(t, server, id, "alice")
		if status != http.StatusTooManyRequests || code != apicode.GoingRunReadersFull.V1Name() || !strings.Contains(words, bound) {
			t.Fatalf("%s answered %d %s %q, want 429 %s saying %q", what, status, code, words, apicode.GoingRunReadersFull.V1Name(), bound)
		}
	}
	// admitted opens a stream of id as alice once the server admits one again, the release of a
	// closed reader running once the server reads its connection closed.
	admitted := func(t *testing.T, server *httptest.Server, id, what string) func() {
		t.Helper()
		var closeStream func()
		goingEventually(t, what, func() bool {
			var status int
			status, _, _, closeStream = openGoingAnswerStream(t, server, id, "alice")
			return status == http.StatusOK
		})
		return closeStream
	}
	// setUp is a server of the row's own, so the streams counted are the row's alone, and the
	// record of one more of alice's runs.
	setUp := func(t *testing.T) (*httptest.Server, func(t *testing.T) string) {
		t.Helper()
		rig := newGoingRoutesRig(t, nil)
		server := httptest.NewServer(rig.handler)
		testcleanup.Add(t, server.Close)
		record := func(t *testing.T) string {
			t.Helper()
			run, err := rig.server.recordGoingRequest(context.Background(), goingAsker, "", "who is answering this?")
			if err != nil {
				t.Fatalf("record the run: %v", err)
			}
			return run.ID
		}
		return server, record
	}

	t.Run("the fifth reader of one run", func(t *testing.T) {
		t.Parallel()
		server, record := setUp(t)
		run := record(t)
		var readers []func()
		for range goingReadersPerRun {
			readers = append(readers, open(t, server, run))
		}
		refused(t, server, run, "the fifth reader of the run", fmt.Sprintf("this run already has %d streams open", goingReadersPerRun))
		readers[0]()
		readers[0] = admitted(t, server, run, "a reader of the run admitted once one closed")
		for _, closeStream := range readers {
			closeStream()
		}
	})

	t.Run("the 21st reader of one person's runs", func(t *testing.T) {
		t.Parallel()
		server, record := setUp(t)
		var readers []func()
		var run string
		for reader := range goingReadersPerPerson {
			// No run takes more than its own bound of the person's streams.
			if reader%goingReadersPerRun == 0 {
				run = record(t)
			}
			readers = append(readers, open(t, server, run))
		}
		another := record(t)
		refused(t, server, another, "the 21st reader of alice's runs", fmt.Sprintf("you already have %d streams of your runs open", goingReadersPerPerson))
		readers[0]()
		readers[0] = admitted(t, server, another, "a reader of alice's runs admitted once one closed")
		for _, closeStream := range readers {
			closeStream()
		}
	})
}
