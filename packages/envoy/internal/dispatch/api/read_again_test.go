package api

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/draftstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var lateSnapshots struct {
	sync.Mutex
	routes map[string]bool
}

type expectsLateSnapshots struct{}

func recordSnapshotOnceBegan(ctx context.Context) {
	if expected, _ := ctx.Value(expectsLateSnapshots{}).(*atomic.Int64); expected != nil {
		expected.Add(1)
		return
	}
	if _, served := ctx.Value(mountKey{}).(*mount); !served {
		return
	}
	lateSnapshots.Lock()
	defer lateSnapshots.Unlock()
	if lateSnapshots.routes == nil {
		lateSnapshots.routes = map[string]bool{}
	}
	lateSnapshots.routes[routeName(ctx)] = true
}

func snapshotsOnceBegan() []string {
	lateSnapshots.Lock()
	defer lateSnapshots.Unlock()
	return slices.Sorted(maps.Keys(lateSnapshots.routes))
}

func TestAReadStartsAgainOnlyBeforeItAnswersAndNotForEver(t *testing.T) {
	t.Parallel()
	before, after := model.Viewer{Sees: []string{"PRIV", "PUB"}}, model.Viewer{Sees: []string{"PUB"}}
	for _, test := range []struct {
		name             string
		changes          int
		begins, ignores  bool
		within           bool
		attempts, status int
		body             string
	}{
		{name: "no change", attempts: 1, status: http.StatusOK, body: "read"},
		{name: "one change", changes: 1, attempts: 2, status: http.StatusOK, body: "read"},
		{name: "one change that the handler ignores", changes: 1, ignores: true, attempts: 2, status: http.StatusOK, body: "read"},
		{name: "one change in a read within a read", changes: 1, within: true, attempts: 2, status: http.StatusOK, body: "read"},
		{name: "a change once the answer began", changes: 1, begins: true, attempts: 1, status: http.StatusOK, body: "beganread"},
		{name: "a change in every attempt", changes: readAttempts, attempts: readAttempts, status: http.StatusInternalServerError},
		{name: "a change in every attempt that the handler ignores", changes: readAttempts, ignores: true, attempts: readAttempts, status: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			s := &server{}
			var late atomic.Int64
			attempts := 0
			read := func(w http.ResponseWriter, r *http.Request) {
				if header := w.Header().Get("ETag"); header != "" {
					t.Errorf("attempt %d begins with the ETag %s of the one before", attempts, header)
				}
				if id := r.PathValue("id"); id != "short" {
					t.Errorf("attempt %d reads the id %q, want the one of the request", attempts, id)
				}
				r.SetPathValue("id", "whole")
				successorValue(r, "id", strconv.Itoa(attempts))
				w.Header().Set("ETag", `"held"`)
				if test.begins {
					_, _ = w.Write([]byte("began"))
				}
				gates := after
				if attempts <= test.changes {
					gates = before
				}
				if err := refuseChangedGrants(r.Context(), gates, after); err != nil && !test.ignores {
					s.writeHandlerError(w, r, err)
					return
				}
				_, _ = w.Write([]byte("read"))
			}
			if test.within {
				read = s.readAgainWhereGrantsChanged("/items/{id}", read)
			}
			handler := s.readAgainWhereGrantsChanged("/items/{id}", func(w http.ResponseWriter, r *http.Request) {
				attempts++
				read(w, r)
			})
			var recorded successorValues
			ctx := context.WithValue(context.WithValue(t.Context(), expectsLateSnapshots{}, &late), successorValuesKey{}, &recorded)
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			request.SetPathValue("id", "short")
			response := httptest.NewRecorder()
			response.Header().Set("Vary", "Accept-Encoding")
			handler(response, request)
			if want := test.begins; late.Load() != 0 != want {
				t.Errorf("the run's guard heard of %d snapshots after the answer began, want one: %t", late.Load(), want)
			}
			body, successor := response.Body.String(), []string{strconv.Itoa(attempts)}
			if test.status == http.StatusInternalServerError {
				successor = nil
				if code, _ := refusalOf(t, response); code != "INTERNAL" {
					t.Errorf("the last attempt is refused with %q, want INTERNAL", code)
				}
				body = ""
			}
			if !slices.Equal(recorded.values["id"], successor) {
				t.Errorf("after %d attempts the successor's id is %q, want %q", attempts, recorded.values["id"], successor)
			}
			if attempts != test.attempts || response.Code != test.status || body != test.body || response.Header().Get("Vary") != "Accept-Encoding" {
				t.Errorf("%d attempts answer %d %q with Vary %q; want %d attempts and %d %q", attempts, response.Code, response.Body, response.Header().Get("Vary"), test.attempts, test.status, test.body)
			}
		})
	}
}

func TestALiveStreamSendsItsFirstFrameBeforeItEnds(t *testing.T) {
	t.Parallel()
	first := make(chan struct{})
	s := &server{}
	served := httptest.NewServer(s.readAgainWhereGrantsChanged("/items/{id}", func(w http.ResponseWriter, r *http.Request) {
		reads := 0
		draftstream.Serve(w, r, draftstream.Options{Poll: time.Millisecond, Bound: time.Minute, Clock: clock.Real()}, func(ctx context.Context) (json.RawMessage, bool, error) {
			if reads++; reads == 1 {
				return json.RawMessage(`{"words":"first"}`), false, nil
			}
			select {
			case <-first:
			case <-ctx.Done():
			}
			return nil, true, nil
		})
	}))
	t.Cleanup(served.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, served.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := served.Client().Do(request)
	if err != nil {
		t.Fatalf("the stream sent nothing before it ended: %v", err)
	}
	defer response.Body.Close()
	reader := bufio.NewReader(response.Body)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("the stream sent no draft before it ended: %v", err)
		}
		if strings.Contains(line, `"first"`) {
			break
		}
	}
	close(first)
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Errorf("read the stream to its end: %v", err)
	}
}
