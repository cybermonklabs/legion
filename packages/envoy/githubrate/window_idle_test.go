package githubrate

import (
	"io"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

type windowServer struct {
	mu    sync.Mutex
	reset time.Time
	used  int
}

func (s *windowServer) set(reset time.Time, used int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset, s.used = reset, used
}

func newWindowServer(t *testing.T) (*windowServer, string) {
	t.Helper()
	s := &windowServer{}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", Core)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(s.reset.Unix(), 10))
		w.Header().Set("X-RateLimit-Used", strconv.Itoa(s.used))
		w.Header().Set("X-RateLimit-Limit", "15000")
	}})
	return s, server.URL + "/repos/acme/widgets/actions/workflows?per_page=1"
}

func TestIdleAnswersDoNotExtendLiveWindows(t *testing.T) {
	for _, anomalies := range []bool{false, true} {
		name := "control: real answers only"
		if anomalies {
			name = "an anomaly every four minutes"
		}
		t.Run(name, func(t *testing.T) {
			real := time.Date(2026, 11, 30, 15, 35, 25, 0, time.UTC)
			start := real.Add(-time.Hour)
			server, path := newWindowServer(t)
			counter := NewCounter()
			now := start.Add(10 * time.Second)
			counter.now = func() time.Time { return now }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport("", nil)}

			server.set(real, 10)
			call(t, client, path, "Bearer ghs_first", "api")
			realCalls := 1
			for step := 1; step <= 14; step++ {
				now = start.Add(time.Duration(step) * 4 * time.Minute)
				if anomalies {
					server.set(now.Add(time.Hour-time.Second), 0)
					call(t, client, path, "Bearer ghs_first", "anomaly")
				}
				now = now.Add(time.Second)
				server.set(real, 1000*step)
				call(t, client, path, "Bearer ghs_first", "api")
				realCalls++
			}

			now = real.Add(-BeforeReset)
			held, err := counter.Observe("101", Core, Bucket{Used: 14000, Limit: 15000, Reset: real})
			core, _ := counter.Own("101")
			t.Logf("before-reset reading: held %+v, err %v, own %v (real calls made %d)", held, err, core, realCalls)
			if err != nil {
				t.Errorf("the real window's before-reset reading was refused: %v", err)
			}
			if core["api"] != realCalls {
				t.Errorf("own api calls = %d, want the %d real-window calls made", core["api"], realCalls)
			}

			now = real.Add(10 * time.Minute)
			core, _ = counter.Own("101")
			t.Logf("10 min after the real reset: own %v", core)
			if len(core) != 0 {
				t.Errorf("the window that ended at %s still counts %v at %s", real.Format(time.TimeOnly), core, now.Format(time.TimeOnly))
			}
		})
	}
}

func TestIdleFirstAnswerDoesNotEstablishWindow(t *testing.T) {
	for _, first := range []string{"real", "anomaly"} {
		t.Run("first answer "+first, func(t *testing.T) {
			real := time.Date(2026, 11, 30, 15, 35, 25, 0, time.UTC)
			server, path := newWindowServer(t)
			counter := NewCounter()
			now := time.Date(2026, 11, 30, 15, 5, 8, 0, time.UTC)
			counter.now = func() time.Time { return now }
			counter.Register("ghs_first", "101")
			client := &http.Client{Transport: counter.Transport("", nil)}
			if first == "anomaly" {
				server.set(now.Add(time.Hour-time.Second), 0)
			} else {
				server.set(real, 5076)
			}
			call(t, client, path, "Bearer ghs_first", "first")

			now = time.Date(2026, 11, 30, 15, 12, 14, 0, time.UTC)
			server.set(real, 7868)
			call(t, client, path, "Bearer ghs_first", "api")
			now = time.Date(2026, 11, 30, 15, 34, 41, 0, time.UTC)
			held, err := counter.Observe("101", Core, Bucket{Used: 11146, Limit: 15000, Reset: real})
			core, _ := counter.Own("101")
			t.Logf("15:34:41 reading: held %+v, err %v, own %v", held, err, core)
			if err != nil || core["api"] != 1 {
				t.Errorf("the real window's reading at 15:34:41: err %v, own %v", err, core)
			}
		})
	}
}

func TestIdleSamplerReadingKeepsAnAmbiguousRepairCharge(t *testing.T) {
	now := time.Now()
	counter := NewCounterWithClock(func() time.Time { return now })
	reset := now.Add(30 * time.Minute)
	const installation = "101"
	observe := func(used int) {
		t.Helper()
		if _, err := counter.Observe(installation, GraphQL, Bucket{Used: used, Limit: 15000, Reset: reset}); err != nil {
			t.Fatal(err)
		}
	}
	observe(0)
	ticket, admitted := counter.AdmitRepair(installation, GraphQL)
	if !admitted {
		t.Fatal("repair was refused against an idle sampler reading")
	}
	request, err := http.NewRequestWithContext(ticket.Context(t.Context()), http.MethodPost, "http://github.test/graphql", nil)
	if err != nil {
		t.Fatal(err)
	}
	transport := counter.CountingTransport("", unansweredRepairTransport{})
	if _, err := transport.RoundTrip(request); err == nil {
		t.Fatal("fixture did not lose the response")
	}
	observe(8999)
	if !counter.RepairBlocked(installation, GraphQL) {
		t.Error("the ambiguous request should still hold the last slot when the sampler approaches the ceiling")
	}
	now = now.Add(time.Hour)
	if counter.RepairBlocked(installation, GraphQL) {
		t.Error("expired observations still hold the repair")
	}
}

type unansweredRepairTransport struct{}

func (unansweredRepairTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, io.ErrUnexpectedEOF
}
