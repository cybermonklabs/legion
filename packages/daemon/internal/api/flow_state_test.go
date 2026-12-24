package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func init() {
	entries := func() []record.FlowEntry {
		at := time.Date(2026, 12, 23, 18, 42, 24, 0, time.UTC)
		return []record.FlowEntry{
			{ID: 1, At: at, Kind: "start", Issue: "LEGION-207", RunID: new(int64(1)), Repo: "acme/widgets", Reasons: []string{}, Known: true},
			{ID: 2, At: at, Kind: "hold", Issue: "LEGION-208", Repo: "acme/widgets", Reasons: []string{}, Known: true},
		}
	}
	carry := func(state State) State {
		flow := FlowAdmission{Holds: true}
		if state.Admission.Flow != nil {
			flow = *state.Admission.Flow
		}
		flow.Entries = entries()
		state.Admission.Flow = &flow
		return state
	}
	withRestart := func(state State) State {
		state.Issues = maps.Clone(state.Issues)
		if state.Issues == nil {
			state.Issues = make(map[string]Issue, 1)
		}
		issue := Issue{Key: "LEGION-998", Tree: "LEGION-998", Generation: 1,
			Phase: phase.Implementing, Status: "in_progress",
			Repo: "acme/widgets", DefaultBranch: "main",
			WaitingLine: &WaitingLineView{Place: 1, Length: 1, Kind: "member_restart"}}
		state.Issues[issue.Key] = issue
		return state
	}
	registerEntryTestRows(entryTestRows{
		entry:    flowLimitContract,
		states:   func(*testing.T) []State { return []State{withRestart(carry(State{}))} },
		carry:    carry,
		requests: map[string]reflect.Type{"POST " + ProjectFlowHoldsRoute: reflect.TypeFor[ProjectFlowHoldsRequest]()},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerState:     {bodies: []any{map[string]any{"admission": record.AdmissionBlock{FlowEntries: entries()}}}},
				AnswerFlowHolds: {roots: typesOf(FlowHoldsAnswer{}), bodies: []any{FlowHoldsAnswer{Holds: true}}},
			}
		},
	})
}

func TestFlowHoldsControllerRouteHasAContract(t *testing.T) {
	t.Parallel()
	const route = "POST " + ProjectFlowHoldsRoute
	recorded := buildRecords(t)
	if len(recorded) == 0 {
		t.Fatal("no daemon contract records")
	}
	current := recorded[len(recorded)-1]
	index := slices.IndexFunc(current.Requests, func(row requestShape) bool { return row.Route == route })
	if index < 0 {
		t.Errorf("%s: no recorded request at the current contract", route)
	} else if got := current.Requests[index].FieldPaths; !slices.Equal(got, []string{"grantId", "holds", "reason"}) {
		t.Errorf("%s: request fields %v, want grantId, holds, and reason", route, got)
	}
	if !slices.ContainsFunc(current.Answers, func(answer Answer) bool {
		return answer.ID == "flow-holds" && slices.Contains(answer.Routes, route)
	}) {
		t.Errorf("%s: no recorded flow-holds answer at the current contract", route)
	}
}

func TestFlowLimitIsExactInTheStateResponse(t *testing.T) {
	t.Parallel()
	const want = `"41666666666666666666666666666"`
	target, ok := new(big.Rat).SetString("1e30")
	if !ok {
		t.Fatal("invalid test target")
	}
	snapshot := record.FlowSnapshot{Readings: []record.FlowReading{{Repo: "acme/widgets", Delivered: 1}}}
	snapshot.SetTargetHours(map[string]*big.Rat{"acme/widgets": target})
	reading := snapshot.Readings[0]
	entry := record.FlowEntry{Repo: reading.Repo, Delivered: reading.Delivered, TargetHours: reading.TargetHours, Limit: reading.Limit}
	state := State{}
	state.Admission.Flow = &FlowAdmission{Repositories: snapshot.Readings, Entries: []record.FlowEntry{entry}}
	handler := stateServer(t, state, nil)
	body := stateStating(t, handler, statePodAddr+":4100", DaemonAPIVersion())
	var answer struct {
		Admission struct {
			Flow struct {
				Repositories []map[string]json.RawMessage
				Entries      []map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatal(err)
	}
	for name, rows := range map[string][]map[string]json.RawMessage{
		"repositories": answer.Admission.Flow.Repositories,
		"entries":      answer.Admission.Flow.Entries,
	} {
		if len(rows) != 1 {
			t.Errorf("%s: got %d rows, want 1", name, len(rows))
		} else if got := string(rows[0]["limit"]); got != want {
			t.Errorf("%s limit: got %s, want %s", name, got, want)
		}
	}
}

func TestFlowFieldsAreServedToEachContract(t *testing.T) {
	t.Parallel()
	var state State
	if err := json.Unmarshal([]byte(`{"admission":{"flow":{
		"repositories":[{"repo":"acme/widgets","inFlight":1,"delivered":1,"reasons":["repository-unread"],"targetHours":"85.5","limit":"3"}],
		"runs":[{"id":73,"issue":"LEGION-11","repo":"acme/widgets","admittedAt":"2026-12-23T06:38:23Z",
		"endedAt":null,"deliveredAt":"2026-12-23T06:38:23Z","deliveryRepo":"acme/widgets"}]
	}}}`), &state); err != nil {
		t.Fatal(err)
	}
	var added, limitAdded int
	for _, entry := range NumberedEntries() {
		switch entry.Slug {
		case "flow-runs":
			added = entry.Number
		case "flow-limit":
			limitAdded = entry.Number
		}
	}
	if added == 0 {
		t.Fatal("daemon API contract entry flow-runs: got none, want the contract that first serves admission.flow")
	}
	if limitAdded <= added {
		t.Fatalf("daemon API contract entry flow-limit: got %d, want a contract after flow-runs (%d)", limitAdded, added)
	}
	handler := stateServer(t, state, nil)
	for contract := DaemonAPIFloor(); contract <= DaemonAPIVersion(); contract++ {
		body := stateStating(t, handler, statePodAddr+":4100", contract)
		var answer struct {
			Admission map[string]json.RawMessage `json:"admission"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("contract %d: %v", contract, err)
		}
		flow, shown := answer.Admission["flow"]
		if shown != (contract >= added) {
			t.Fatalf("contract %d serves admission.flow: got %t, want %t", contract, shown, contract >= added)
		}
		if !shown {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(flow, &fields); err != nil {
			t.Fatalf("contract %d: %v", contract, err)
		}
		wantFields := []string{"repositories", "runs"}
		if contract >= limitAdded {
			wantFields = []string{"entries", "holds", "repositories", "runs"}
			if string(fields["holds"]) != "false" {
				t.Fatalf("contract %d flow holds: got %s, want false", contract, fields["holds"])
			}
		}
		if keys := slices.Sorted(maps.Keys(fields)); !slices.Equal(keys, wantFields) {
			t.Fatalf("contract %d flow members: got %v, want %v", contract, keys, wantFields)
		}
		repositoryKeys := []string{"delivered", "inFlight", "reasons", "repo"}
		if contract >= limitAdded {
			repositoryKeys = []string{"delivered", "holding", "inFlight", "limit", "reasons", "repo", "since", "targetHours"}
		}
		for _, tc := range []struct {
			member string
			keys   []string
		}{
			{"repositories", repositoryKeys},
			{"runs", []string{"admittedAt", "deliveredAt", "deliveryRepo", "endedAt", "id", "issue", "repo"}},
		} {
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal(fields[tc.member], &rows); err != nil {
				t.Fatalf("contract %d flow %s: %v", contract, tc.member, err)
			}
			if len(rows) != 1 {
				t.Fatalf("contract %d flow %s: got %d rows, want 1", contract, tc.member, len(rows))
			} else if got := slices.Sorted(maps.Keys(rows[0])); !slices.Equal(got, tc.keys) {
				t.Fatalf("contract %d flow %s fields: got %v, want %v", contract, tc.member, got, tc.keys)
			}
			if tc.member == "repositories" && contract >= limitAdded {
				repository := rows[0]
				if string(repository["targetHours"]) != `"85.5"` || string(repository["limit"]) != `"3"` {
					t.Fatalf("contract %d: got target=%s and limit=%s, want \"85.5\" and \"3\"", contract, repository["targetHours"], repository["limit"])
				}
			}
		}
	}
}

type flowSnapshotSource struct {
	fakeSource
	records *record.Postgres
	pool    *store.Pool
	at      time.Time
	between func() error
}

func (s flowSnapshotSource) State(ctx context.Context, tx pgx.Tx) (State, []supervise.Claim, error) {
	snapshot, err := s.records.FlowReadingsTx(ctx, tx, testDispatchProject, s.at, nil)
	if err != nil {
		return State{}, nil, err
	}
	if err := s.between(); err != nil {
		return State{}, nil, err
	}
	runs, err := s.records.FlowRunsTx(ctx, tx, testDispatchProject, s.at)
	if err != nil {
		return State{}, nil, err
	}
	return State{Admission: Admission{Flow: &FlowAdmission{Holds: true, Repositories: snapshot.Readings, Runs: runs}}}, nil, nil
}

func TestStateFlowRunsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	now := time.Now().UTC().Truncate(time.Second)
	before := now.Add(-time.Hour)
	const repo = "acme/widgets"
	keys := []string{testDispatchProject + "-71", testDispatchProject + "-72"}
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	ids := make([]int64, len(keys))
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		for i, key := range keys {
			if _, err := tx.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
				values ($1,$1,$2,$1,'implementing',1,'in_progress','',1,$3,$3,'main')`, key, testDispatchProject, repo); err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
				values ($1,$2,$3,'admission') returning id`, testDispatchProject, key, before).Scan(&ids[i]); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	changed := false
	between := func() error {
		if changed {
			return fmt.Errorf("state called the snapshot source twice")
		}
		changed = true
		return store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `update flow_runs set ended_at=$1, ended_by='done' where id=$2`, now, ids[0]); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update flow_runs set delivered_at=$1, delivery_repo=$2, delivery_pr_repo=$2,
				delivery_pr_number=72 where id=$3`, now, repo, ids[1])
			return err
		})
	}
	src := flowSnapshotSource{records: record.NewStore(), pool: h.store.Pool(), at: now, between: between}
	server := NewServer("127.0.0.1", 0, Options{State: src, StateTransactions: src.pool, OperatorToken: testOperatorToken}).Handler
	res := httptest.NewRecorder()
	server.ServeHTTP(res, operatorRead("/legion/v1/state"))
	if res.Code != http.StatusOK || !changed {
		t.Fatalf("state around the intervening write: got HTTP %d, write=%t, want 200 and the write committed: %s", res.Code, changed, res.Body)
	}
	var got State
	decodeInto(t, res, &got)
	flow := got.Admission.Flow
	if flow == nil || len(flow.Repositories) != 1 || flow.Repositories[0].InFlight != 2 || flow.Repositories[0].Delivered != 0 || len(flow.Runs) != 2 {
		t.Fatalf("reading and runs disagree after the intervening commit: got %+v, want two in-flight runs and no delivery", flow)
	}
	for i, run := range flow.Runs {
		if run.ID != ids[i] || run.Issue != keys[i] || run.Repo != repo || !run.BeganAt.Equal(before) || run.EndedAt != nil || run.DeliveredAt != nil || run.DeliveryRepo != nil {
			t.Fatalf("run %d: got %+v, want %s in %s since %s with no end or delivery", ids[i], run, keys[i], repo, before)
		}
	}
}
