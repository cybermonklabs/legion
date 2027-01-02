package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceend"
	"github.com/sjawhar/envoy/internal/testwait"
)

type brokerAnswering struct{ err error }

func (b brokerAnswering) Ask(context.Context, serviceend.Service) (serviceend.End, error) {
	return serviceend.End{}, b.err
}

func TestAServerWithNoAnswerAboutServiceEndsStaysOutWhileAnotherAdmitsServices(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	silent, unread := errors.New("connection refused"), errors.New("the read was canceled")
	type probe struct {
		another bool
		err     error
		ready   bool
	}
	for _, row := range []struct {
		name     string
		broker   error
		answered bool
		probes   []probe
	}{
		{"another server admits services, and then stops", silent, false, []probe{{another: true}, {another: true}, {ready: true}, {another: true, ready: true}}},
		{"every server waits for its first answer", silent, false, []probe{{ready: true}, {another: true, ready: true}}},
		{"the registry cannot be read, and then can", silent, false, []probe{{err: unread, ready: true}, {another: true}}},
		{"the broker has answered", nil, true, []probe{{another: true, ready: true}}},
		{"the broker is too old for the question", serviceend.ErrTooOld, true, []probe{{another: true, ready: true}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ends := serviceend.New(brokerAnswering{row.broker}, clock.Real(), slog.New(slog.DiscardHandler))
			_ = ends.Judge(t.Context(), serviceend.Service{}, time.Time{})
			var now probe
			gate := &serviceEndsGate{ends: ends, live: func(context.Context) ([]processes.Process, error) {
				return []processes.Process{{ID: "this server"}, {ID: "another", AdmitsServices: now.another}}, now.err
			}}
			handler := dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, issuers{serviceEnds: gate}, nil)
			get := func(path string, body any) int {
				t.Helper()
				answer := httptest.NewRecorder()
				handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, path, nil))
				if err := json.NewDecoder(answer.Body).Decode(body); err != nil {
					t.Fatalf("decode %s: %v", path, err)
				}
				return answer.Code
			}
			for i, next := range row.probes {
				now = next
				status, missing := http.StatusOK, []string{}
				if !next.ready {
					status, missing = http.StatusServiceUnavailable, []string{"service_ends"}
				}
				var ready readyzObservation
				if ready.Status = get("/readyz", &ready); !ready.matches(missing) {
					t.Errorf("probe %d: /readyz = %+v, want missing %v", i, ready, missing)
				}
				var health healthBody
				if got := get("/healthz", &health); got != status || health.OK != next.ready || health.ServiceEnds == nil || *health.ServiceEnds != row.answered {
					t.Errorf("probe %d: /healthz = %d %s, want %d with service_ends %t", i, got, health, status, row.answered)
				}
			}
			alive := httptest.NewRecorder()
			if handler.ServeHTTP(alive, httptest.NewRequest(http.MethodGet, "/livez", nil)); alive.Code != http.StatusNoContent {
				t.Errorf("/livez = %d, want 204 whatever the broker says", alive.Code)
			}
		})
	}
}
