package agentsocket_test

import (
	"errors"
	"net"
	"net/http"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

func posts(requests []agentsockettest.Request) int {
	n := 0
	for _, r := range requests {
		if r.Method == http.MethodPost {
			n++
		}
	}
	return n
}

func TestALocalWriteWaitsForASocketThatRefusesLongerThanTwoDials(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			const refused = 3
			fixture := agentsockettest.NewRefusedDialsCase(t, route, refused)
			err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: 5 * time.Second}), route)
			if err != nil {
				t.Fatalf("the write after %d refused dials = %v; want it written within the wait", refused, err)
			}
			if got := fixture.Dials(); got != refused+1 {
				t.Errorf("%d dials; want %d: the %d refused and the one that wrote", got, refused+1, refused)
			}
			if got, effects := posts(fixture.Requests()), len(fixture.Effects()); got != 1 || effects != 1 {
				t.Errorf("%d writes and %d stored effects at the socket; want one of each", got, effects)
			}
		})
	}
}

func TestALocalWriteToASocketThatRefusesEveryDialWaitsUntilTheBound(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.NewRefusedDialsCase(t, route, -1)
			start := time.Now()
			err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: bound}), route)
			took := time.Since(start)
			if e := code(t, err, "not_connected"); e.Applied != "no" || !e.Retryable {
				t.Fatalf("error %+v; want nothing applied and a second try that can help", e)
			}
			if took < bound {
				t.Errorf("the write gave up after %v, before the %v wait ended", took, bound)
			}
			if got := fixture.Dials(); got <= 2 {
				t.Errorf("%d dials; want a dial every 50 ms until the %v wait ended", got, bound)
			}
			if got, effects := len(fixture.Requests()), len(fixture.Effects()); got != 0 || effects != 0 {
				t.Errorf("%d requests and %d stored effects at the socket; want none", got, effects)
			}
		})
	}
}

func TestALocalWriteToASocketFileNothingListensOnWaitsUntilTheBound(t *testing.T) {
	t.Parallel()
	path := agentsockettest.RefusedPath(t)
	if conn, err := net.Dial("unix", path); !errors.Is(err, syscall.ECONNREFUSED) {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("a dial to %s = %v; want ECONNREFUSED, the failure this test is about", path, err)
	}
	const bound = 400 * time.Millisecond
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			err := localWrite(t, agentsocket.New(agentsocket.Options{Path: path, Timeout: bound}), route)
			took := time.Since(start)
			if e := code(t, err, "not_connected"); e.Applied != "no" || !e.Retryable {
				t.Fatalf("error %+v; want nothing applied and a second try that can help", e)
			}
			if took < bound {
				t.Errorf("the write gave up after %v, before the %v wait ended", took, bound)
			}
		})
	}
}

func TestALocalWriteWhoseBytesWentOutIsNeverSentAgain(t *testing.T) {
	t.Parallel()
	for _, route := range agentsockettest.LocalWrites {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			fixture := agentsockettest.NewLostWriteCase(t, route)
			err := localWrite(t, agentsocket.New(agentsocket.Options{Path: fixture.Path, Timeout: 2 * time.Second}), route)
			if e := code(t, err, "OUTCOME_UNKNOWN"); e.Applied != "unknown" || e.Retryable {
				t.Fatalf("error %+v; want applied unknown and no second try", e)
			}
			if got := fixture.Dials(); got != 1 {
				t.Errorf("%d dials; want the one that wrote", got)
			}
			if got, effects := posts(fixture.Requests()), len(fixture.Effects()); got != 1 || effects != 1 {
				t.Errorf("%d writes and %d stored effects at the socket; want one of each, and no second write", got, effects)
			}
		})
	}
}
