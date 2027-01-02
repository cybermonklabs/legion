package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/pace"
)

func legionEntry(id, issue, role, started string) string {
	return fmt.Sprintf(`{"session_id":%q,"legion_project":"infra","issue":%q,"role":%q,"role_token":%q,"title":%q,"harness":"omp","started_at":%q}`,
		id, issue, role, "legion-infra-"+strings.ToLower(issue)+"-"+role, "Legion "+role+" · "+issue, started)
}

type legionAnswer struct {
	SessionID     string  `json:"session_id"`
	LegionProject string  `json:"legion_project"`
	Issue         string  `json:"issue"`
	Role          string  `json:"role"`
	RoleToken     string  `json:"role_token"`
	Title         string  `json:"title"`
	Harness       string  `json:"harness"`
	StartedAt     string  `json:"started_at"`
	RecordedAt    string  `json:"recorded_at"`
	Live          bool    `json:"live"`
	Answering     bool    `json:"answering"`
	ReplacedBy    *string `json:"replaced_by"`
	ReplacedAt    *string `json:"replaced_at"`
}

func decodeLegion[T any](t *testing.T, body string) T {
	t.Helper()
	var value T
	if err := json.Unmarshal([]byte(body), &value); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return value
}

func legionIDs(t *testing.T, body string) []string {
	t.Helper()
	list := decodeLegion[struct{ Entries []legionAnswer }](t, body)
	ids := make([]string, len(list.Entries))
	for i, entry := range list.Entries {
		ids[i] = entry.SessionID
	}
	return ids
}

func TestABatchFailureAnswersItsOwnStatusWithWhatItWrote(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cause  error
		status int
		retry  string
	}{
		{"a key NATS refuses", fmt.Errorf("write legion agent key role.x: %w", bus.ErrInvalidSubject), http.StatusBadRequest, ""},
		{"a key too long", fmt.Errorf("write legion agent key role.x: %w", bus.ErrTooLarge), http.StatusRequestEntityTooLarge, ""},
		{"a session another write claimed", &legionagents.ConflictError{SessionID: "ses-raced", Issue: "INFRA-448", Role: "tester"}, http.StatusConflict, ""},
		{"a write the bucket did not answer", errors.New("nats: timeout"), http.StatusServiceUnavailable, "1"},
	} {
		recorder := httptest.NewRecorder()
		writeLegionAgentError(recorder, &legionagents.PartialWriteError{Written: 2, Total: 3, Err: &legionagents.BatchError{Index: 2, Err: tc.cause}})
		failure := decodeLegion[legionAgentBatchFailure](t, recorder.Body.String())
		if recorder.Code != tc.status || recorder.Header().Get("Retry-After") != tc.retry {
			t.Fatalf("%s: %d (Retry-After %q) %s, want %d (Retry-After %q)", tc.name, recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), tc.status, tc.retry)
		}
		if failure.Written != 2 || !strings.Contains(failure.Error, "wrote 2 of 3 legion agents, then entries[2]: "+tc.cause.Error()) {
			t.Fatalf("%s: body %s, want written 2 and the failed entry's cause", tc.name, recorder.Body.String())
		}
	}
}

func listenerGrantConfig(deny ...string) string {
	quoted := make([]string, len(deny))
	for i, subject := range deny {
		quoted[i] = strconv.Quote(subject)
	}
	return fmt.Sprintf(`jetstream {}
authorization {
  users = [ { user: listener, password: listener, permissions: { publish: { allow: [">"], deny: [%s] }, subscribe: { allow: [">"] } } } ]
}
`, strings.Join(quoted, ", "))
}

func TestAListenerWithoutTheRegistryGrantServesAndAnswersItsRoutes503(t *testing.T) {
	t.Parallel()
	bucket := "KV_" + bus.LegionAgentBucket
	server, uri := testnats.StartConfig(t, listenerGrantConfig(
		"$JS.API.STREAM.*."+bucket, "$JS.API.STREAM.*.*."+bucket,
		"$JS.API.CONSUMER.*."+bucket, "$JS.API.CONSUMER.*."+bucket+".>",
		"$JS.API.DIRECT.GET."+bucket+".>", "$KV."+bus.LegionAgentBucket+".>",
	), []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "no-registry-grant")
	listener.waitHealthy(t)
	ctx := testwait.Context(t)

	if status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, "/v1/sessions", ""); status != http.StatusOK {
		t.Fatalf("GET /v1/sessions without the registry grant = %d %s, want 200\n%s", status, answer, listener.Output.String())
	}
	entry := legionEntry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	routes := []struct{ method, path, body string }{
		{http.MethodGet, "/v1/legion/agents/sessions/ses-tester", ""},
		{http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry},
		{http.MethodGet, "/v1/legion/agents/roles/legion-infra-infra-448-tester", ""},
		{http.MethodGet, "/v1/legion/agents?issue=INFRA-448", ""},
		{http.MethodPut, "/v1/legion/agents", `{"entries":[` + entry + `]}`},
	}
	for _, route := range routes {
		status, answer := callListenerWithinTest(t, ctx, listener.port, route.method, route.path, route.body)
		if status != http.StatusServiceUnavailable || !strings.Contains(answer, "could not open the legion_agents bucket (a missing grant is the usual cause): ") {
			t.Fatalf("%s %s without the registry grant = %d %s, want a 503 naming the failed open", route.method, route.path, status, answer)
		}
	}
	if count := countRecords(listener, "legion agent registry unavailable: could not open the legion_agents bucket (a missing grant is the usual cause), so the /v1/legion/agents routes answer 503 while every other route serves; the listener retries the open in the background", func(record map[string]any) bool {
		return record["level"] == "ERROR" && record["bucket"] == bus.LegionAgentBucket
	}); count != 1 {
		t.Fatalf("%d ERROR records name the failed open, want 1:\n%s", count, listener.Output.String())
	}

	server.Restart(t, listenerGrantConfig())
	last := "no call was answered"
	testwait.Until(t, "the registry PUT to answer 200 after the grant and reconnect", func() (string, bool) {
		status, answer, gaveUp := doInWait(t, listenerRequest(t, ctx, listener.port, http.MethodPut, "/v1/legion/agents/sessions/ses-tester", entry))
		if gaveUp != nil {
			return fmt.Sprintf("%s; the next call had no answer by the give-up: %v", last, gaveUp), false
		}
		last = fmt.Sprintf("%d %s", status, answer)
		return last, status == http.StatusOK
	})
	status, answer := callListenerWithinTest(t, ctx, listener.port, http.MethodGet, "/v1/legion/agents?issue=INFRA-448", "")
	if ids := legionIDs(t, answer); status != http.StatusOK || !slices.Equal(ids, []string{"ses-tester"}) {
		t.Fatalf("GET INFRA-448's agents after the grant = %d %s, want the tester", status, answer)
	}
}

func TestTheAgentRegistryNamesAMissingBucketAgainEachMinute(t *testing.T) {
	t.Parallel()
	const watched = 5 * time.Minute
	for _, row := range []struct {
		name    string
		cause   error
		repeats bool
	}{
		{"a missing bucket", natsgo.ErrBucketNotFound, true},
		{"a refused open, which is no missing bucket", natsgo.ErrPermissionViolation, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				logs := &lockedBuffer{}
				start := time.Now()
				var named []time.Duration
				lines := func() int { return strings.Count(logs.String(), "legion agent registry unavailable") }
				registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", logs), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
					return nil, row.cause
				}, legionAgentRetryFirstWait, legionAgentRetryMaxWait)
				defer registry.stop()
				for written := 0; time.Since(start) <= watched; synctest.Sleep(time.Second) {
					if got := lines(); got > written {
						written = got
						named = append(named, time.Since(start))
					}
				}
				if !row.repeats {
					if !slices.Equal(named, []time.Duration{0}) {
						t.Fatalf("the registry named the refusal at %v, want once, at its first open", named)
					}
					return
				}
				last := time.Duration(0)
				for _, at := range append(named, watched) {
					if at-last > pace.MissingStoreLine {
						t.Fatalf("the registry named the missing bucket at %v over %s, want no two lines further apart than %s", named, watched, pace.MissingStoreLine)
					}
					last = at
				}
				if most := int(2*watched/pace.MissingStoreLine) + 1; len(named) == 0 || named[0] != 0 || len(named) > most {
					t.Fatalf("the registry named the missing bucket at %v, want its first line at its first open and at most %d lines", named, most)
				}
			})
		})
	}
}

func TestClosingALegionAgentRegistryDoesNotWaitForAnOpenUnderWay(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		var opens atomic.Int32
		inOpen := make(chan struct{})
		release := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		registry := startLegionAgentRegistry(nil, logging.NewWithWriter("test", &lockedBuffer{}), func(context.Context, *natsgo.Conn) (*legionagents.Store, error) {
			if opens.Add(1) == 2 {
				close(inOpen)
				<-release
			}
			return nil, errors.New("nats: timeout")
		}, 10*time.Millisecond, 40*time.Millisecond)
		defer registry.stop()
		defer unblock()
		testwait.Receive(t, "the retry to start its second open", inOpen)

		testwait.Returns(t, "registry close to return while its open is still blocked", func() {
			registry.close(context.Background())
		})
		unblock()
		testwait.Receive(t, "the retry to end once its open returns", registry.retried)
		if n := opens.Load(); n != 2 {
			t.Fatalf("the registry opened %d times, want no open after close", n)
		}
	})
}
