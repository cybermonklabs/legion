//go:build testhooks

package docs

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type loadingDocument struct {
	id, other, third    string
	beforeLoad, holding int64
	page                <-chan openedSocket
	waiting             <-chan struct{}
	finish              func()
}

func holdFirstLoad(t *testing.T, service *Service, serverURL string, atEnd func(id string)) loadingDocument {
	t.Helper()
	service.srv.RoomIdleTimeout = time.Hour
	ids := createDocuments(t, service.store, 3)
	rows := markdownRows(t, strings.Repeat("words of prose ", 8192))
	for _, id := range ids {
		storeRows(t, service.store, id, rows)
	}
	beforeLoad := storedLogOf(t, service, ids[0]).charge()
	service.roomSlots.limit = 2 * beforeLoad
	shown := admitSocket(t, serverURL, ids[2], "a page that shows what a loaded document is charged")
	holding := chargeOf(service, ids[2])
	leaveDocument(shown)
	closeDocumentRoom(t, service, ids[2])
	testwait.Until(t, "the first document to give its charge back", func() (int64, bool) {
		charged := chargedSum(service)
		return charged, charged == 0
	})
	if 2*holding > beforeLoad {
		t.Fatalf("a loaded document is charged %d, and %d before its load: want at most half", holding, beforeLoad)
	}

	loading, finish, waiting := make(chan struct{}, 1), make(chan struct{}), make(chan struct{}, 1)
	document := loadingDocument{id: ids[0], other: ids[1], third: ids[2], beforeLoad: beforeLoad, holding: holding, waiting: waiting}
	document.finish = sync.OnceFunc(func() { close(finish) })
	testcleanup.Add(t, document.finish)
	service.afterLoadDeletesRead = func(room string) {
		if room == document.id {
			signal(loading)
			<-finish
			atEnd(room)
		}
	}
	service.awaitingLoads = func(room string) {
		if room == document.other {
			signal(waiting)
		}
	}
	document.page = dialSocketAsync(t, serverURL, document.id)
	testwait.Receive(t, "the first page's document to load", loading)
	return document
}

func holdLoadAtItsEnd(t *testing.T, service *Service, id string) (reached <-chan struct{}, finish func()) {
	t.Helper()
	loaded, end := make(chan struct{}, 1), make(chan struct{})
	finish = sync.OnceFunc(func() { close(end) })
	testcleanup.Add(t, finish)
	service.afterLoadDeletesVerified = func(room string) {
		if room == id {
			signal(loaded)
			<-end
		}
	}
	return loaded, finish
}

func pageOutcome(t *testing.T, what string, page <-chan openedSocket) int {
	t.Helper()
	opened := testwait.Receive(t, what, page)
	if opened.err != nil {
		if strings.HasPrefix(opened.err.Error(), "503 ") {
			return http.StatusServiceUnavailable
		}
		t.Fatalf("%s: %v", what, opened.err)
	}
	testcleanup.Add(t, func() { _ = opened.connection.Close() })
	_ = opened.connection.SetReadDeadline(socketDeadline(t))
	_, _, err := opened.connection.ReadMessage()
	if err == nil {
		return 0
	}
	var closed *gws.CloseError
	if !errors.As(err, &closed) {
		t.Fatalf("%s: its first frame: %v, want the room's sync or a close", what, err)
	}
	return closed.Code
}

func TestAPageWaitsForTheSpaceThatALoadHolds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		atEnd  func(t *testing.T, service *Service, id string)
		spare  func(document loadingDocument) int64
		closed int
	}{
		{"the load ends and leaves space", func(*testing.T, *Service, string) {},
			func(document loadingDocument) int64 { return document.holding }, 0},
		{"the load ends and leaves no space", func(*testing.T, *Service, string) {},
			func(document loadingDocument) int64 { return document.holding / 2 }, contracts.DocumentBusyCloseCode},
		{"the load fails", func(t *testing.T, service *Service, id string) {
			t.Helper()
			markDocumentDeleted(t, service.store, "DOC-1", id)
		}, func(loadingDocument) int64 { return 0 }, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, server := newTestServiceInstance(t, storetest.Open(t))
			first := holdFirstLoad(t, service, server.URL, func(id string) { test.atEnd(t, service, id) })
			lowerLimit(service, first.beforeLoad+test.spare(first))
			charged, endLoad := holdLoadAtItsEnd(t, service, first.id)

			second := dialSocketAsync(t, server.URL, first.other)
			testwait.Receive(t, "the second page to wait for the first document's load", first.waiting)
			if refused := service.RoomFigures().RefusedPages; refused != 0 {
				t.Errorf("%d pages were refused while a document loads, want the second page to wait", refused)
			}
			first.finish()
			if test.closed != 0 {
				testwait.Receive(t, "the first document to be charged for what it holds", charged)
				testwait.Receive(t, "the second page to wait on until that load ends", first.waiting)
			}
			endLoad()
			closed := pageOutcome(t, "the second page's socket to open", second)
			if closed != test.closed {
				t.Errorf("the second page's socket closed with %d, want %d (0 is an open document)", closed, test.closed)
			}
			figures := service.RoomFigures()
			if wantRefused := min(test.closed, 1); int(figures.RefusedPages) != wantRefused || figures.ChargedBytes > figures.LimitBytes {
				t.Errorf("%d pages were refused and %d of %d bytes are charged, want %d refused, within the limit",
					figures.RefusedPages, figures.ChargedBytes, figures.LimitBytes, wantRefused)
			}
		})
	}
}

func passLoadWait(_ *Service, fake *clocktest.Fake, _ context.CancelFunc) { fake.Advance(loadWait) }

func leavePage(_ *Service, _ *clocktest.Fake, leave context.CancelFunc) { leave() }

func stopSpaceWaits(service *Service, _ *clocktest.Fake, _ context.CancelFunc) {
	service.EndWaitsForSpace()
}

func TestAWaitForALoadEnds(t *testing.T) {
	t.Parallel()
	withItsService := func(service *Service, _ *clocktest.Fake, _ context.CancelFunc) {
		now, end := context.WithCancel(context.Background())
		end()
		_ = service.Shutdown(now)
	}
	for _, test := range []struct {
		name          string
		noTurn, space bool
		end           func(service *Service, fake *clocktest.Fake, leave context.CancelFunc)
		fits          bool
		want          error
	}{
		{name: "at its bound", end: passLoadWait},
		{name: "at its bound, with space that came meanwhile", space: true, end: passLoadWait, fits: true},
		{name: "at its bound, with space and no turn to close another document", noTurn: true, space: true, end: passLoadWait, fits: true},
		{name: "with its page", end: leavePage, want: context.Canceled},
		{name: "with its page, with space and no turn", noTurn: true, space: true, end: leavePage, want: context.Canceled},
		{name: "with its process", end: stopSpaceWaits, want: ErrServiceUnavailable},
		{name: "with its process, with space that came meanwhile", space: true, end: stopSpaceWaits, want: ErrServiceUnavailable},
		{name: "with its process, with no turn", noTurn: true, end: stopSpaceWaits, want: ErrServiceUnavailable},
		{name: "with its document service", end: withItsService, want: ErrServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			service, server := newTestServiceInstanceOnClock(t, storetest.Open(t), nil, fake)
			first := holdFirstLoad(t, service, server.URL, func(string) {})
			lowerLimit(service, first.beforeLoad)
			if test.noTurn {
				service.limitTurn <- struct{}{}
				testcleanup.Add(t, func() { <-service.limitTurn })
			}
			page, leave := context.WithCancel(t.Context())
			defer leave()
			arrival := fake.Now()
			type outcome struct {
				fits bool
				err  error
			}
			ended := make(chan outcome, 1)
			go func() {
				fits, err := service.takeSpace(page, first.other, first.beforeLoad)
				ended <- outcome{fits, err}
			}()
			if test.noTurn {
				fake.AwaitArmedAt(t, "the second page to wait for the turn", arrival.Add(loadWait))
			} else {
				testwait.Receive(t, "the second page to wait for the first document's load", first.waiting)
			}
			if test.space {
				service.roomSlots.mu.Lock()
				service.roomSlots.limit *= 2
				service.roomSlots.mu.Unlock()
			}
			test.end(service, fake, leave)
			if got := testwait.Receive(t, "the wait to end while the document still loads", ended); got.fits != test.fits || !errors.Is(got.err, test.want) {
				t.Errorf("the wait ended with space %t and %v, want %t and %v", got.fits, got.err, test.fits, test.want)
			}
		})
	}
}

func holdAClose(t *testing.T, service *Service, id string) (waiting <-chan struct{}, closed <-chan error, letClose func()) {
	t.Helper()
	waits, ended := make(chan struct{}, 1), make(chan error, 1)
	service.awaitingRetirement = func(string) { signal(waits) }
	closing, letClose := holdCloses(t, service)
	go func() {
		_, err := service.retireRoom(withRoomClose(context.Background()), id, func(*roomState, *crdt.Doc) bool { return true }, retireOptions{})
		ended <- err
	}()
	testwait.Receive(t, "the unused document to start its close", closing)
	return waits, ended, letClose
}

func TestAPageThatWaitsForACloseTakesTheSpaceOfALoad(t *testing.T) {
	t.Parallel()
	service, server := newTestServiceInstanceOnClock(t, storetest.Open(t), nil, clocktest.New(time.Now()))
	first := holdFirstLoad(t, service, server.URL, func(string) {})
	openWithNoPage(t, service, first.third)
	waiting, closed, letClose := holdAClose(t, service, first.third)
	lowerLimit(service, first.beforeLoad+2*first.holding+first.holding/2)

	second := dialSocketAsync(t, server.URL, first.other)
	testwait.Receive(t, "the second page to wait for the close and the load", waiting)
	first.finish()
	if code := pageOutcome(t, "the second page's socket to open while the third document still closes", second); code != 0 {
		t.Errorf("the second page's socket closed with %d, want an open document", code)
	}
	select {
	case err := <-closed:
		t.Errorf("the third document's close ended with %v before the page came in, so nothing here is tested", err)
	default:
	}
	letClose()
	if err := testwait.Receive(t, "the third document's close to end", closed); err != nil {
		t.Errorf("close the third document: %v", err)
	}
}

func TestAWaitForACloseEnds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		end  func(service *Service, fake *clocktest.Fake, leave context.CancelFunc)
		want error
	}{
		{name: "at its bound", end: passLoadWait},
		{name: "with its page", end: leavePage, want: context.Canceled},
		{name: "with its process", end: stopSpaceWaits, want: ErrServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			service, _ := newTestServiceInstanceOnClock(t, storetest.Open(t), nil, fake)
			service.srv.RoomIdleTimeout = time.Hour
			ids := denseDocuments(t, service, 2, 1)
			charge := storedLogOf(t, service, ids[1]).charge()
			openWithNoPage(t, service, ids[0])
			waiting, closed, letClose := holdAClose(t, service, ids[0])

			page, leave := context.WithCancel(t.Context())
			defer leave()
			type outcome struct {
				fits bool
				err  error
			}
			ended := make(chan outcome, 1)
			go func() {
				fits, err := service.takeSpace(page, ids[1], charge)
				ended <- outcome{fits, err}
			}()
			testwait.Receive(t, "the page of the other document to wait for the close", waiting)
			test.end(service, fake, leave)
			if got := testwait.Receive(t, "the wait to end while the first document still closes", ended); got.fits || !errors.Is(got.err, test.want) {
				t.Errorf("the wait ended with space %t and %v, want none and %v", got.fits, got.err, test.want)
			}
			letClose()
			testwait.Receive(t, "the first document's close to end", closed)
		})
	}
}

func TestAPageThatWaitsForSpaceOutlastsTheBoundOfARead(t *testing.T) {
	t.Parallel()
	const admission = time.Second
	for _, test := range []struct {
		name        string
		noTurn      bool
		space, load time.Duration
		closed      int
	}{
		{name: "no space comes", closed: contracts.DocumentBusyCloseCode},
		{name: "the close of another document never ends", noTurn: true, closed: contracts.DocumentBusyCloseCode},
		{name: "space comes near the end, and the load takes half its bound", space: loadWait - admission, load: admissionBound / 2},
		{name: "space comes near the end, and the load takes its whole bound", space: loadWait - admission, load: admissionBound, closed: http.StatusServiceUnavailable},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			logs, logger := testLogger(slog.LevelInfo)
			service, server := newTestServiceInstanceOnClock(t, storetest.Open(t), logger, fake)
			bounded := httptest.NewServer(httpanswer.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(admission)
				service.ServeHTTP(w, r)
			}), httpanswer.Options{Clock: fake}))
			testcleanup.Add(t, bounded.Close)
			first := holdFirstLoad(t, service, server.URL, func(string) {})
			lowerLimit(service, first.beforeLoad+first.holding)
			loading, endLoad := holdLoadAtItsEnd(t, service, first.other)
			if test.noTurn {
				service.limitTurn <- struct{}{}
				testcleanup.Add(t, func() { <-service.limitTurn })
			}

			arrival := fake.Now()
			second := dialSocketAsync(t, bounded.URL, first.other)
			fake.AwaitArmedAt(t, "the second page's wait for space", arrival.Add(admission+loadWait))
			if test.space == 0 {
				fake.Advance(loadWait)
			} else {
				fake.Advance(test.space)
				first.finish()
				testwait.Receive(t, "the second page's document to load", loading)
				fake.Advance(test.load)
				endLoad()
			}
			if closed := pageOutcome(t, "the second page's answer", second); closed != test.closed {
				t.Errorf("the second page's socket closed with %d, want %d (0 is an open document)", closed, test.closed)
			}
			want := 0
			if test.closed == contracts.DocumentBusyCloseCode {
				want = 1
			}
			logged := strings.Count(logs.String(), "pages are refused as busy; each connects by itself")
			if refused := int(service.RoomFigures().RefusedPages); refused != want || logged != want {
				t.Errorf("%d pages are counted as refused, and %d lines say so, want %d of each", refused, logged, want)
			}
		})
	}
}

func TestTheStartLineSaysTheLimitOnOpenDocuments(t *testing.T) {
	t.Parallel()
	for set, want := range map[int64][]string{
		8 << 30: {"open_documents_limit_bytes=8589934592 ", "open_documents_limit_set=true "},
		0:       {"open_documents_limit_bytes=", "open_documents_limit_set=false "},
	} {
		logs, logger := testLogger(slog.LevelInfo)
		service := New(Deps{Logger: logger, OpenDocumentsLimit: set})
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		line := linesHolding(logs.String(), "document rooms' limits")
		for _, want := range want {
			if strings.Count(line, want) != 1 {
				t.Errorf("with the setting at %d, the start line %q does not hold %s", set, line, want)
			}
		}
	}
}
