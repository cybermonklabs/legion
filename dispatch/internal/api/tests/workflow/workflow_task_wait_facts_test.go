//go:build testhooks

package workflow_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

type taskWaitFactsRig struct {
	testserver.TaskSettlementFixture
	proof string
}

func newTaskWaitFactsRig(t *testing.T) taskWaitFactsRig {
	t.Helper()
	rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	attempt := rig.Take(t, "work", rig.Team)
	worker := rig.Worker(t, "session-waiting-worker")
	return taskWaitFactsRig{TaskSettlementFixture: rig, proof: fmt.Sprintf(
		`"task_key":%q,"attempt":%q,"launch":1,"session":%q,"team_run":%q,"binding_id":%q`,
		apitest.TaskAttemptIn(t, rig.Workflow(t), attempt).TaskKey, attempt, worker.Token, rig.Team, rig.Confirm(t, attempt, rig.Team, worker))}
}

func (r taskWaitFactsRig) declare(t *testing.T, id, more string) *httptest.ResponseRecorder {
	t.Helper()
	return r.Call(t, http.MethodPut, "/workflow/waits/"+id, r.Daemon,
		json.RawMessage(`{"task_wait":{`+r.proof+`,"waiting_on":"the benchmark","wake_at":"2026-12-28T08:00:00Z"`+more+`}}`))
}

func (r taskWaitFactsRig) end(t *testing.T, id, more string) *httptest.ResponseRecorder {
	t.Helper()
	return r.Call(t, http.MethodPut, "/workflow/waits/"+id+"/acknowledgement", r.Daemon,
		json.RawMessage(`{"task_wait":{`+r.proof+more+`}}`))
}

func answeredTaskWait(t *testing.T, what string, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	return apitest.DecodeBody[struct {
		TaskWait map[string]any `json:"task_wait"`
	}](t, apitest.WantStatus(t, what, response, http.StatusOK)).TaskWait
}

func (r taskWaitFactsRig) stored(t *testing.T, id string) map[string]any {
	t.Helper()
	read := apitest.DecodeBody[struct {
		People struct {
			Waits []struct {
				ID       string         `json:"id"`
				TaskWait map[string]any `json:"task_wait"`
			} `json:"waits"`
		} `json:"people"`
	}](t, apitest.WantStatus(t, "read the issue's waits", r.Call(t, http.MethodGet, "/workflow", r.Daemon, nil), http.StatusOK))
	for _, wait := range read.People.Waits {
		if wait.ID == id {
			return wait.TaskWait
		}
	}
	t.Fatalf("the workflow has no wait %s: %+v", id, read.People.Waits)
	return nil
}

func TestATaskWaitKeepsWhetherItIsForAJobOfTheAgentsOwn(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	for _, tc := range []struct {
		name, sent, other string
		want              any
	}{
		{name: "its own job", sent: `,"own_job":true`, other: `,"own_job":false`, want: true},
		{name: "no job of its own", sent: `,"own_job":false`, other: `,"own_job":true`, want: false},
		{name: "not known", want: nil},
	} {
		id := uuid.NewString()
		for _, what := range []string{"declare", "repeat"} {
			if got := answeredTaskWait(t, what+": "+tc.name, rig.declare(t, id, tc.sent)); got["own_job"] != tc.want || got["current"] != true {
				t.Fatalf("%s: %s: Dispatch answered %v, want the current wait with own_job %v", what, tc.name, got, tc.want)
			}
		}
		if got := rig.stored(t, id); got["own_job"] != tc.want {
			t.Fatalf("%s: the workflow shows own_job %v, want %v", tc.name, got["own_job"], tc.want)
		}
		if tc.other == "" {
			continue
		}
		apitest.RequireRefused(t, rig.declare(t, id, tc.other), http.StatusConflict, "RUN_REPORT_CONFLICT")
		if got := answeredTaskWait(t, "repeat without own_job: "+tc.name, rig.declare(t, id, "")); got["own_job"] != tc.want {
			t.Fatalf("%s: a repeat that does not know own_job changed it to %v, want %v", tc.name, got["own_job"], tc.want)
		}
	}
}

func TestARepeatThatKnowsWhoseJobATaskWaitIsForTellsDispatch(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	id := uuid.NewString()
	first := answeredTaskWait(t, "declare without own_job", rig.declare(t, id, ""))
	want := maps.Clone(first)
	want["own_job"] = true
	for _, sent := range []string{`,"own_job":true`, `,"own_job":true`, ""} {
		if got := answeredTaskWait(t, "repeat with"+sent, rig.declare(t, id, sent)); !maps.Equal(got, want) {
			t.Fatalf("the repeat with %q is answered %v, want %v", sent, got, want)
		}
	}
	if got := rig.stored(t, id); !maps.Equal(got, want) {
		t.Fatalf("the workflow shows the wait as %v, want %v", got, want)
	}
	apitest.RequireRefused(t, rig.declare(t, id, `,"own_job":false`), http.StatusConflict, "RUN_REPORT_CONFLICT")
}

func TestTheEndOfATaskWaitKeepsItsFirstReason(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	for _, tc := range []struct {
		sent string
		want any
	}{
		{sent: `,"end_reason":"deadline"`, want: "deadline"},
		{sent: `,"end_reason":"matched"`, want: "matched"},
		{sent: `,"end_reason":"interrupted"`, want: "interrupted"},
		{sent: `,"end_reason":"agent_ended"`, want: "agent_ended"},
		{want: nil},
	} {
		id := uuid.NewString()
		if got := answeredTaskWait(t, "declare", rig.declare(t, id, "")); got["end_reason"] != nil || got["ended_at"] != nil {
			t.Fatalf("a wait that stands has an end: %v", got)
		}
		first := answeredTaskWait(t, "end with"+tc.sent, rig.end(t, id, tc.sent))
		if first["end_reason"] != tc.want || first["ended_at"] == nil || first["current"] != false {
			t.Fatalf("the end with %q is answered %v, want it ended with the reason %v", tc.sent, first, tc.want)
		}
		for _, later := range []string{`,"end_reason":"matched"`, `,"end_reason":"interrupted"`, ""} {
			if got := answeredTaskWait(t, "end again with"+later, rig.end(t, id, later)); !maps.Equal(got, first) {
				t.Fatalf("a later end with %q changed the wait from %v to %v", later, first, got)
			}
		}
		if got := rig.stored(t, id); !maps.Equal(got, first) {
			t.Fatalf("the workflow shows the ended wait as %v, want %v", got, first)
		}
	}
}

func TestATaskWaitThatALaterOneReplacedHasNoReason(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	first, second := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "declare the first wait", rig.declare(t, first, `,"own_job":true`), http.StatusOK)
	later := answeredTaskWait(t, "declare the second wait", rig.declare(t, second, ""))
	got := rig.stored(t, first)
	if got["ended_at"] == nil || got["ended_at"] != later["declared_at"] || got["end_reason"] != nil || got["own_job"] != true {
		t.Fatalf("the replaced wait is %v, want it ended when the later one was declared (%v), with no reason and its own job kept", got, later["declared_at"])
	}
	replayed := answeredTaskWait(t, "repeat the retired wait", rig.declare(t, first, `,"own_job":true`))
	if !maps.Equal(replayed, got) || !maps.Equal(rig.stored(t, second), later) {
		t.Fatalf("repeating retired wait changed it from %v to %v or displaced current wait %s", got, replayed, second)
	}
}

func TestATaskWaitWithAnUnknownValueIsRefusedAndChangesNothing(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	id := uuid.NewString()
	refusedWith := func(what string, response *httptest.ResponseRecorder, code string, words ...string) {
		t.Helper()
		got, text := testserver.RefusalOf(t, response)
		if response.Code != http.StatusBadRequest || got != code || slices.ContainsFunc(words, func(word string) bool { return !strings.Contains(text, word) }) {
			t.Fatalf("%s: %d %s %q, want 400 %s that names %v", what, response.Code, got, text, code, words)
		}
	}
	refusedWith("own_job as a text", rig.declare(t, id, `,"own_job":"yes"`), "INVALID_JSON", "own_job", "true or false")
	apitest.RequireRefused(t, rig.end(t, id, ""), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	standing := answeredTaskWait(t, "declare the wait", rig.declare(t, id, ""))
	refusedWith("an unknown end_reason", rig.end(t, id, `,"end_reason":"finished"`), "INVALID_ASK", "finished", "deadline", "matched", "interrupted", "agent_ended")
	refusedWith("end_reason as a number", rig.end(t, id, `,"end_reason":1`), "INVALID_JSON", "end_reason", "a string")
	if got := rig.stored(t, id); !maps.Equal(got, standing) {
		t.Fatalf("a refused end changed the wait from %v to %v", standing, got)
	}
}

func TestATaskWaitCannotExtendBeyondTwentyFourHours(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	api.ServerDepsForTest(rig.Served).Clock = clocktest.New(now)
	for _, tc := range []struct {
		name  string
		after time.Duration
	}{
		{name: "exactly one day", after: 24 * time.Hour},
		{name: "one microsecond longer", after: 24*time.Hour + time.Microsecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			deadline := now.Add(tc.after).Format(time.RFC3339Nano)
			response := rig.Call(t, http.MethodPut, "/workflow/waits/"+id, rig.Daemon,
				json.RawMessage(`{"task_wait":{`+rig.proof+`,"waiting_on":"the benchmark","wake_at":"`+deadline+`"}}`))
			if tc.after > 24*time.Hour {
				apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_ASK")
				apitest.RequireRefused(t, rig.end(t, id, ""), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
				return
			}
			answer := answeredTaskWait(t, "declare", response)
			if got := rig.stored(t, id); !maps.Equal(got, answer) || got["current"] != true || got["wake_at"] != deadline {
				t.Fatalf("wait %s = %v, want the current wait due exactly at %s", id, got, deadline)
			}
		})
	}
}

func TestAWriterThatDoesNotKnowTheNewFactsOfATaskWaitGetsTheAnswerOfBefore(t *testing.T) {
	t.Parallel()
	rig := newTaskWaitFactsRig(t)
	members := []string{"attempt", "current", "declared_at", "id", "launch", "session", "task_key", "waiting_on", "wake_at"}
	requireMembers := func(what string, wait map[string]any, want []string) {
		t.Helper()
		if got := slices.Sorted(maps.Keys(wait)); !slices.Equal(got, want) {
			t.Fatalf("%s has the members %v, want %v", what, got, want)
		}
	}
	ended := slices.Sorted(slices.Values(append([]string{"ended_at"}, members...)))
	declared := uuid.NewString()
	requireMembers("the declared wait", answeredTaskWait(t, "declare without the new facts", rig.declare(t, declared, "")), members)
	requireMembers("the ended wait", answeredTaskWait(t, "end without the new facts", rig.end(t, declared, "")), ended)

	var proof report.TaskWaitProof
	if err := json.Unmarshal([]byte("{"+rig.proof+"}"), &proof); err != nil {
		t.Fatal(err)
	}
	older, now := uuid.NewString(), time.Now().UTC().Truncate(time.Microsecond)
	for _, write := range []struct {
		sql  string
		args []any
	}{
		{`insert into workflow_task_waits
			(issue_key, id, attempt, launch, session, waiting_on, wake_at, declared_at)
			values ($1, $2::uuid, $3::uuid, $4, $5, $6, $7, $8)`,
			[]any{rig.Issue.Key, older, proof.Attempt, proof.Launch, proof.Session, "the benchmark", now.Add(time.Hour), now}},
		{`update workflow_task_waits set ended_at = $3 where issue_key = $1 and id = $2::uuid`, []any{rig.Issue.Key, older, now}},
	} {
		if _, err := rig.Database.Pool.Exec(t.Context(), write.sql, write.args...); err != nil {
			t.Fatalf("the statement of the build before fails on this schema: %v\n%s", err, write.sql)
		}
	}
	requireMembers("the wait that the build before stored and ended", rig.stored(t, older), ended)
}
