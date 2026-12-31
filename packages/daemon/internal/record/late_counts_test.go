package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestBoundaryCheckedAwaitsRequireABoundaryAwareReader(t *testing.T) {
	want := []AwaitedEnd{{Span: 0, Generation: 2}}
	count := LateCount{Awaits: want, EndBoundary: time.Unix(10, 0).UTC()}
	encoded, err := json.Marshal(count)
	must(t, err)
	var legacy struct {
		Awaits []AwaitedEnd `json:"awaits"`
	}
	must(t, json.Unmarshal(encoded, &legacy))
	if len(legacy.Awaits) != 0 {
		t.Fatalf("the old reader can consume %+v without the end boundary", legacy.Awaits)
	}
	var current LateCount
	must(t, json.Unmarshal(encoded, &current))
	if !current.EndBoundary.Equal(count.EndBoundary) || !reflect.DeepEqual(current.Awaits, want) {
		t.Fatalf("decoded boundary and awaits = %v, %+v, want %v, %+v", current.EndBoundary, current.Awaits, count.EndBoundary, want)
	}
	var old LateCount
	must(t, json.Unmarshal([]byte(`{"awaits":[{"span":0,"generation":2}]}`), &old))
	if !old.EndBoundary.IsZero() || !reflect.DeepEqual(old.Awaits, want) {
		t.Fatalf("decoded old boundary and awaits = %v, %+v, want zero time and %+v", old.EndBoundary, old.Awaits, want)
	}
}

func TestALateCountIsFoundByTheLaunchItAwaits(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	store := NewStore()
	const agent claim.Token = "legion-legion-legion-209-planner"
	count := func(id string, generations ...uint64) LateCount {
		awaits := make([]AwaitedEnd, 0, len(generations))
		spans := []CountSpan{}
		for i, generation := range generations {
			awaits = append(awaits, AwaitedEnd{Span: i, Generation: generation})
			spans = append(spans, CountSpan{SetModel: "stand-in/model", Start: &shimwire.Totals{}})
		}
		return LateCount{Project: "LEGION", Issue: "LEGION-209", Spans: spans, Awaits: awaits, SetModelWritten: true,
			Record: StepRecord{ID: id, Task: "default", Step: 1, Kind: "step", Role: "planner", Agent: string(agent), Generation: 1}}
	}
	awaiting := func(t *testing.T, tx pgx.Tx, key LaunchKey) []string {
		t.Helper()
		rows, err := tx.Query(t.Context(), `select id from step_late_counts where agent = $1 and $2 = any(awaits) order by id`, string(key.Claim), int64(key.Generation))
		must(t, err)
		defer rows.Close()
		ids := []string{}
		for rows.Next() {
			var id string
			must(t, rows.Scan(&id))
			ids = append(ids, id)
		}
		must(t, rows.Err())
		return ids
	}
	const first, second = "0ff864dd-db8d-5414-a33b-b9edaf2d05bd", "25f62afd-6a38-5b4e-b39c-d02c62e3eac4"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 2)))
		for _, tc := range []struct {
			key  LaunchKey
			want []string
		}{
			{LaunchKey{Claim: agent, Generation: 2}, []string{first}},
			{LaunchKey{Claim: agent, Generation: 3}, []string{}},
			{LaunchKey{Claim: "legion-legion-legion-209-tester", Generation: 2}, []string{}},
		} {
			if got := awaiting(t, tx, tc.key); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the late counts awaiting %s at %d = %v, want %v", tc.key.Claim, tc.key.Generation, got, tc.want)
			}
		}
		var stored LateCount
		var raw []byte
		must(t, tx.QueryRow(t.Context(), `select count from step_late_counts where id = $1`, first).Scan(&raw))
		must(t, json.Unmarshal(raw, &stored))
		if want := count(first, 2); !reflect.DeepEqual(stored, want) {
			t.Fatalf("the late count kept = %+v, want %+v", stored, want)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 3)))
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); len(got) != 0 {
			t.Fatalf("a count kept again awaiting launch 3 is still found by launch 2: %v", got)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); !reflect.DeepEqual(got, []string{first}) {
			t.Fatalf("a count kept again awaiting launch 3 is found by it as %v, want %v", got, []string{first})
		}
		must(t, store.DropLateCount(t.Context(), tx, first))
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 3}); len(got) != 0 {
			t.Fatalf("a dropped count is still found: %v", got)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(first, 2)))
		if _, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1) where id = $2`,
			LateCountKept.Seconds()+1, first); err != nil {
			t.Fatalf("age the late count: %v", err)
		}
		other := count("8c1f9a7e-7a1b-5c2d-9e3f-4a5b6c7d8e9f", 2)
		other.Project = "OTHER"
		other.Record.Agent = "legion-other-other-209-planner"
		must(t, store.KeepLateCount(t.Context(), tx, other))
		if _, err := tx.Exec(t.Context(), `update step_late_counts set kept_at = now() - make_interval(secs => $1) where id = $2`,
			LateCountKept.Seconds()+1, other.Record.ID); err != nil {
			t.Fatalf("age the other project's late count: %v", err)
		}
		must(t, store.KeepLateCount(t.Context(), tx, count(second, 2)))
		duringRecovery, err := store.DropStaleLateCounts(t.Context(), tx, "LEGION", true)
		must(t, err)
		if len(duringRecovery) != 0 {
			t.Fatalf("expiry dropped legacy counts during end recovery: %+v", duringRecovery)
		}
		dropped, err := store.DropStaleLateCounts(t.Context(), tx, "LEGION", false)
		must(t, err)
		if want := count(first, 2); len(dropped) != 1 || !reflect.DeepEqual(dropped[0], want) {
			t.Fatalf("the stale counts dropped = %+v, want the count older than %s alone: %+v", dropped, LateCountKept, want)
		}
		if got := awaiting(t, tx, LaunchKey{Claim: agent, Generation: 2}); !reflect.DeepEqual(got, []string{second}) {
			t.Fatalf("after the drop of a count older than %s, the counts awaiting launch 2 are %v, want the younger one alone", LateCountKept, got)
		}
		var others int
		if err := tx.QueryRow(t.Context(), `select count(*) from step_late_counts where project = 'OTHER'`).Scan(&others); err != nil {
			t.Fatalf("read the other project's late counts: %v", err)
		}
		if others != 1 {
			t.Fatalf("the LEGION drop left %d OTHER-project counts, want the one it aged untouched", others)
		}
	})
}
