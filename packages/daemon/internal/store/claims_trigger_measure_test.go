package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type triggerCost struct {
	state                         string
	triggerMedian, triggerP95     float64
	executionMedian, executionP95 float64
}

// measureRetiredTimestampTrigger measures 100 individual claim updates of each state on the
// ten-times fixture. Each EXPLAIN is rolled back; the reported PostgreSQL trigger time excludes
// the rest of the update, whose execution time is reported beside it.
func measureRetiredTimestampTrigger(t *testing.T, ctx context.Context, dsn string) []triggerCost {
	t.Helper()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var costs []triggerCost
	for _, fixture := range []struct {
		state, token  string
		expectTrigger bool
	}{
		{"live", "legion-alpha-alpha-1-architect", false},
		{"retired", "legion-alpha-alpha-10001-architect", true},
	} {
		var trigger, execution []float64
		for range 100 {
			tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var raw []byte
			err = tx.QueryRow(ctx, `explain (analyze, buffers, format json)
				update claims set updated_at = now() where token = $1 returning token`, fixture.token).Scan(&raw)
			rollbackErr := tx.Rollback(ctx)
			if err != nil || rollbackErr != nil {
				t.Fatalf("measure %s claim update: explain=%v rollback=%v", fixture.state, err, rollbackErr)
			}
			triggerTime, executionTime, err := retiredTriggerTime(raw, fixture.expectTrigger)
			if err != nil {
				t.Fatalf("measure %s claim update: %v", fixture.state, err)
			}
			trigger = append(trigger, triggerTime)
			execution = append(execution, executionTime)
		}
		slices.Sort(trigger)
		slices.Sort(execution)
		costs = append(costs, triggerCost{fixture.state, trigger[49], trigger[94], execution[49], execution[94]})
	}
	return costs
}

// measureWarmActiveUpsert runs the actual captured upsert twice on one connection, rolling each
// write back to a savepoint so both see the same row and only connection/cache warmth differs.
func measureWarmActiveUpsert(t *testing.T, ctx context.Context, dsn, sql string, args []any) ([]pgplan.Blocks, error) {
	t.Helper()
	st, err := Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer st.Close()
	tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var blocks []pgplan.Blocks
	for range 2 {
		if _, err := tx.Exec(ctx, "savepoint warm_upsert"); err != nil {
			return nil, err
		}
		beforeHOT, before := hotUpdates(t, ctx, tx)
		var raw []byte
		if err := tx.QueryRow(ctx, "explain (analyze, buffers, format json) "+sql, args...).Scan(&raw); err != nil {
			return nil, fmt.Errorf("explain the active upsert: %w", err)
		}
		afterHOT, after := hotUpdates(t, ctx, tx)
		if after-before != 1 || afterHOT-beforeHOT != 1 {
			return nil, fmt.Errorf("the upsert updated %d claims, %d HOT, want one HOT update", after-before, afterHOT-beforeHOT)
		}
		var plans []struct {
			Plan     json.RawMessage `json:"Plan"`
			Triggers []struct {
				Name  string `json:"Trigger Name"`
				Calls int    `json:"Calls"`
			} `json:"Triggers"`
		}
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 || len(plans[0].Plan) == 0 {
			return nil, fmt.Errorf("decode the active upsert plan: %s, err=%v", raw, err)
		}
		for _, trigger := range plans[0].Triggers {
			if (trigger.Name == "claims_retired_writes_insert" || trigger.Name == "claims_retired_writes_update") && trigger.Calls != 0 {
				return nil, fmt.Errorf("the active upsert called %s %d times", trigger.Name, trigger.Calls)
			}
		}
		blocks = append(blocks, pgplan.SharedBlocks(t, plans[0].Plan))
		if _, err := tx.Exec(ctx, "rollback to savepoint warm_upsert"); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "release savepoint warm_upsert"); err != nil {
			return nil, err
		}
	}
	return blocks, nil
}

func retiredTriggerTime(raw []byte, expectTrigger bool) (float64, float64, error) {
	var plans []struct {
		Plan struct {
			Rows *float64 `json:"Actual Rows"`
		} `json:"Plan"`
		ExecutionTime *float64 `json:"Execution Time"`
		Triggers      []struct {
			Name  string   `json:"Trigger Name"`
			Time  *float64 `json:"Time"`
			Calls *int     `json:"Calls"`
		} `json:"Triggers"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil {
		return 0, 0, fmt.Errorf("decode the plan: %w", err)
	}
	if len(plans) != 1 || plans[0].Plan.Rows == nil || *plans[0].Plan.Rows != 1 || plans[0].ExecutionTime == nil {
		return 0, 0, fmt.Errorf("the plan did not update exactly one claim: %s", raw)
	}
	var trigger float64
	found := false
	for _, result := range plans[0].Triggers {
		if result.Name == "claims_retired_writes_update" {
			if found || result.Calls == nil || *result.Calls != 1 || result.Time == nil {
				return 0, 0, fmt.Errorf("the trigger is duplicated or lacks one call and its timing")
			}
			found, trigger = true, *result.Time
		}
	}
	if found != expectTrigger {
		return 0, 0, fmt.Errorf("the retired-write trigger ran=%t, want %t: %s", found, expectTrigger, raw)
	}
	return trigger, *plans[0].ExecutionTime, nil
}

func TestRetiredTriggerTimingRequiresOneRowAndOneCall(t *testing.T) {
	t.Parallel()
	valid := `[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_update","Time":0.01,"Calls":1}]}]`
	trigger, execution, err := retiredTriggerTime([]byte(valid), true)
	if err != nil || trigger != 0.01 || execution != 0.02 {
		t.Fatalf("valid measurement: trigger=%g execution=%g err=%v", trigger, execution, err)
	}
	if _, _, err := retiredTriggerTime([]byte(valid), false); err == nil {
		t.Error("an active update with a trigger call passed")
	}
	active := `[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[]}]`
	if trigger, execution, err := retiredTriggerTime([]byte(active), false); err != nil || trigger != 0 || execution != 0.02 {
		t.Fatalf("active measurement: trigger=%g execution=%g err=%v", trigger, execution, err)
	}
	for _, raw := range []string{
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[]}]`,
		`[{"Plan":{"Actual Rows":0},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_update","Time":0.01,"Calls":1}]}]`,
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_update","Time":0.01,"Calls":0}]}]`,
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_update","Calls":1}]}]`,
	} {
		if _, _, err := retiredTriggerTime([]byte(raw), true); err == nil {
			t.Errorf("accepted an invalid trigger measurement: %s", raw)
		}
	}
}

func TestRetiredTriggerTimingMeasuresBothClaimStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_trigger_timing")
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values
		('legion-alpha-alpha-1-architect', 'alpha', 'ALPHA-1', 'ALPHA-1', 'architect', 0, '', '', 'idle', 0, 0, 0, 0),
		('legion-alpha-alpha-10001-architect', 'alpha', 'ALPHA-10001', 'ALPHA-10001', 'architect', 0, '', '', 'retired', 0, 0, 0, 0)`); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()
	costs := measureRetiredTimestampTrigger(t, ctx, dsn)
	if len(costs) != 2 || costs[0].state != "live" || costs[1].state != "retired" {
		t.Fatalf("trigger measurements = %+v, want live and retired", costs)
	}
	for _, cost := range costs {
		if cost.triggerP95 < cost.triggerMedian || cost.executionP95 < cost.executionMedian ||
			cost.executionMedian < cost.triggerMedian || cost.executionP95 < cost.triggerP95 {
			t.Errorf("invalid timing distribution: %+v", cost)
		}
	}
}

type activeUpsertTrace struct {
	sql  string
	args []any
}

func (t *activeUpsertTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "insert into claims (") {
		t.sql, t.args = data.SQL, slices.Clone(data.Args)
	}
	return ctx
}

func (*activeUpsertTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestWarmUpsertSamplerRequiresAnExistingClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_upsert_timing")
	trace := &activeUpsertTrace{}
	st, err := OpenTraced(ctx, dsn, trace)
	if err != nil {
		t.Fatal(err)
	}
	c := tmuxClaim("legion-legion-legion-209-implementer")
	c.State, c.Session, c.SessionFile, c.Locator = supervise.StateQueued, "", "", nil
	c.BootTokenHash, c.CapabilityHash = nil, nil
	if err := st.PutClaim(ctx, c); err != nil {
		st.Close()
		t.Fatal(err)
	}
	st.Close()
	if trace.sql == "" || len(trace.args) == 0 {
		t.Fatal("the real claim upsert was not captured")
	}
	blocks, err := measureWarmActiveUpsert(t, ctx, dsn, trace.sql, trace.args)
	if err != nil || len(blocks) != 2 || blocks[0].Hit+blocks[0].Read == 0 || blocks[1].Hit+blocks[1].Read == 0 {
		t.Fatalf("warm upsert blocks = %+v, err=%v; want two nonempty samples", blocks, err)
	}
	missing := slices.Clone(trace.args)
	missing[0] = "a-token-not-in-the-fixture"
	if _, err := measureWarmActiveUpsert(t, ctx, dsn, trace.sql, missing); err == nil || !strings.Contains(err.Error(), "updated 0 claims") {
		t.Errorf("upsert of an absent token: err=%v, want the zero-update refusal", err)
	}
}
