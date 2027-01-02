//go:build testhooks

package issuelists_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

var factsOfPlansAlone = []string{"issue", "title", "closed_at", "plan", "duration_seconds", "failed_steps"}

type listedFacts struct {
	keys  []string
	facts map[string]map[string]json.RawMessage
	body  string
}

func walkListedFacts(t *testing.T, handler http.Handler, login, first string) listedFacts {
	t.Helper()
	walk := walkContinuedList(t, signedInAs(handler, login), first, nil)
	read := listedFacts{keys: walk.keys(), facts: map[string]map[string]json.RawMessage{}}
	for _, page := range walk.responses {
		members := apitest.DecodeBody[map[string]json.RawMessage](t, page)
		delete(members, "next")
		read.body += apitest.AsJSON(t, members)
		for _, row := range apitest.DecodeBody[struct {
			Items []struct {
				Key       string                     `json:"key"`
				PlanFacts map[string]json.RawMessage `json:"plan_facts"`
			} `json:"items"`
		}](t, page).Items {
			read.facts[row.Key] = row.PlanFacts
		}
	}
	return read
}

func factsOfProjectPlans(t *testing.T, handler http.Handler, login string, projects ...string) map[string]map[string]json.RawMessage {
	t.Helper()
	facts := map[string]map[string]json.RawMessage{}
	for _, project := range projects {
		path := "/api/v2/projects/" + project + "/plans?limit=200"
		page := apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
		for _, item := range apitest.DecodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, page).Items {
			var key string
			if err := json.Unmarshal(item["issue"], &key); err != nil {
				t.Fatalf("%s: decode an issue's key: %v", path, err)
			}
			for _, member := range factsOfPlansAlone {
				if _, held := item[member]; !held {
					t.Errorf("%s answers %s without %s", path, key, member)
				}
				delete(item, member)
			}
			facts[key] = item
		}
	}
	return facts
}

func TestTheListOfDoneIssuesCarriesTheFactsOfTheirPlans(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	seen, hidden := apitest.CreateListedIssues(t, handler, "SEEN", 3), apitest.CreateListedIssues(t, handler, "VAULT", 2)
	planned, crossed, idle := seen[0], seen[1], seen[2]
	document := uuid.NewString()
	for _, key := range []string{planned, crossed, hidden[0]} {
		project, _, _ := strings.Cut(key, "-")
		daemon := apitest.DaemonSessionOf(project)
		apitest.PutPlanRecordOK(t, handler, key, uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
		apitest.PutPlanRecordOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.DefaultPlanBody(daemon, 2), map[string]any{
			"source": "owner", "artifact_id": document, "version": 2,
			"tasks": []map[string]any{{"id": "web", "steps": []string{"implementer", "tester"}}},
		}))
		apitest.RecordRuns(t, handler, project, key,
			apitest.Run{Kind: "step", Role: "implementer", Place: 1, Started: new(apitest.At(1)), Ended: new(apitest.At(4)), Result: "passed"},
			apitest.Run{Kind: "step", Role: "tester", Place: 2, Started: new(apitest.At(4)), Ended: new(apitest.At(6)), Result: "failed"})
		for generation, reason := range map[int]string{1: "The tests came late in " + key, 2: "The second plan fit " + key} {
			apitest.PutRatingOK(t, handler, key, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(daemon, generation),
				map[string]any{"rating": generation + 2, "rating_reason": reason}))
		}
	}
	const nativeSecret, positionalSecret = "A native retro of VAULT's agent", "A positional retro of VAULT's agent"
	nativeRun, positionalRun := uuid.NewString(), uuid.NewString()
	apitest.SeedFinishedAttempt(t, database, crossed, uuid.NewString(), nativeRun, "generated/retro/1/work", "retro", "retro", "pass", "", 30, 90, new(1), new(nativeSecret))
	apitest.SeedExec(t, database, "give the native run to VAULT's agent",
		`update workflow_task_attempts set team_project = 'VAULT' where issue_key = $1 and id = $2`, crossed, nativeRun)
	apitest.PutRatingOK(t, handler, crossed, positionalRun, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf("SEEN"), 1),
		map[string]any{"rating": 2, "rating_reason": positionalSecret}))
	apitest.SeedExec(t, database, "give the positional run to VAULT's agent",
		`update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:VAULT"}' where kind = 'step' and id = $1`, positionalRun)
	apitest.SeedExec(t, database, "hand a task of each plan to an issue of VAULT", `
		update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0,child_issue}', to_jsonb($1::text))
		where kind = 'plan'`, hidden[1])
	newestFirst := []string{hidden[1], crossed, idle, hidden[0], planned}
	for index, key := range newestFirst {
		apitest.CloseIssueAt(t, handler, database, key, apitest.At(200-index))
	}
	testserver.MakeProjectPrivate(t, database, deps, "VAULT")
	private := []string{"VAULT", nativeSecret, positionalSecret, nativeRun, positionalRun}

	for _, reader := range []struct {
		login          string
		projects, want []string
		seesVault      bool
	}{
		{"alice", []string{"SEEN", "VAULT"}, newestFirst, true},
		{"bob", []string{"SEEN"}, []string{crossed, idle, planned}, false},
	} {
		plans := factsOfProjectPlans(t, handler, reader.login, reader.projects...)
		if got, want := slices.Sorted(maps.Keys(plans)), slices.Sorted(slices.Values(reader.want)); !slices.Equal(got, want) {
			t.Fatalf("the plans of %v list %v to %s, want %v", reader.projects, got, reader.login, want)
		}
		for _, page := range []string{"limit=2&continuation=true", "limit=200"} {
			target := "/api/v2/issues?project=SEEN&project=VAULT&status=done&sort=-closed_at&include=plan_facts&" + page
			read := walkListedFacts(t, handler, reader.login, target)
			if !slices.Equal(read.keys, reader.want) {
				t.Errorf("%s lists %v to %s, want %v", target, read.keys, reader.login, reader.want)
			}
			for key, want := range plans {
				if got := read.facts[key]; !maps.EqualFunc(got, want, func(a, b json.RawMessage) bool { return string(a) == string(b) }) {
					t.Errorf("%s gives %s the facts of %s as\n%s\nwant what its project's plans answer\n%s", target, reader.login, key, apitest.AsJSON(t, got), apitest.AsJSON(t, want))
				}
			}
			for _, text := range private {
				if strings.Contains(read.body, text) != reader.seesVault {
					t.Errorf("%s shows %s %q: %t, want %t", target, reader.login, text, !reader.seesVault, reader.seesVault)
				}
			}
		}
	}
}

func TestEachPageReadsPlanFactsWithAPlanForItsKeys(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	keys := apitest.CreateListedIssues(t, handler, "SEEN", 3)
	for index, key := range keys {
		apitest.CloseIssueAt(t, handler, database, key, apitest.At(index))
	}
	if err := storetest.RunScript(ctx, database.Pool, `do $$ begin
		execute format('alter database %I set plan_cache_mode = force_generic_plan', current_database());
	end $$`); err != nil {
		t.Fatalf("make generic plans the database's default: %v", err)
	}
	rig := newContinuationRig(t, database, newFakeListenerServer(t, &apitest.FakeRoster{}))
	const plain = "/api/v2/issues?project=SEEN&status=done&sort=-closed_at&limit=1"
	const byOffset = plain + "&include=plan_facts"
	later, _ := apitest.NextTargetOf(t, rig.serve(t, "alice", byOffset+"&continuation=true"))
	planModes := func(target string) (modes []string) {
		rig.trace.setHook(func(_ context.Context, connection *pgx.Conn, sql string, _ []any) {
			if !strings.Contains(sql, "records as (") {
				return
			}
			var mode string
			if err := connection.QueryRow(ctx, `select current_setting('plan_cache_mode')`).Scan(&mode); err != nil {
				t.Errorf("%s: read the plan mode of the facts statement: %v", target, err)
			}
			modes = append(modes, mode)
		})
		apitest.WantStatus(t, target, rig.serve(t, "alice", target), http.StatusOK)
		rig.trace.setHook(nil)
		return modes
	}
	for _, target := range []string{byOffset, byOffset + "&continuation=true", later, byOffset + "&key=" + keys[0]} {
		if modes := planModes(target); !slices.Equal(modes, []string{"force_custom_plan"}) {
			t.Errorf("%s reads the plan facts under plan_cache_mode %v, want once under force_custom_plan", target, modes)
		}
	}
	for _, target := range []string{plain, plain + "&continuation=true"} {
		if modes := planModes(target); len(modes) != 0 {
			t.Errorf("%s reads the plan facts %d times, want never without include=plan_facts", target, len(modes))
		}
	}
}
