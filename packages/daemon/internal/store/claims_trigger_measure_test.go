package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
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
	for _, fixture := range []struct{ state, token string }{
		{"live", "legion-alpha-alpha-1-architect"},
		{"retired", "legion-alpha-alpha-10001-architect"},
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
			triggerTime, executionTime, err := retiredTriggerTime(raw)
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

func retiredTriggerTime(raw []byte) (float64, float64, error) {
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
		if result.Name == "claims_retired_writes_sync" {
			if found || result.Calls == nil || *result.Calls != 1 || result.Time == nil {
				return 0, 0, fmt.Errorf("the trigger is duplicated or lacks one call and its timing")
			}
			found, trigger = true, *result.Time
		}
	}
	if !found {
		return 0, 0, fmt.Errorf("the retired timestamp trigger is absent: %s", raw)
	}
	return trigger, *plans[0].ExecutionTime, nil
}

func TestRetiredTriggerTimingRequiresOneRowAndOneCall(t *testing.T) {
	t.Parallel()
	valid := `[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_sync","Time":0.01,"Calls":1}]}]`
	trigger, execution, err := retiredTriggerTime([]byte(valid))
	if err != nil || trigger != 0.01 || execution != 0.02 {
		t.Fatalf("valid measurement: trigger=%g execution=%g err=%v", trigger, execution, err)
	}
	for _, raw := range []string{
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[]}]`,
		`[{"Plan":{"Actual Rows":0},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_sync","Time":0.01,"Calls":1}]}]`,
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_sync","Time":0.01,"Calls":0}]}]`,
		`[{"Plan":{"Actual Rows":1},"Execution Time":0.02,"Triggers":[{"Trigger Name":"claims_retired_writes_sync","Calls":1}]}]`,
	} {
		if _, _, err := retiredTriggerTime([]byte(raw)); err == nil {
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
