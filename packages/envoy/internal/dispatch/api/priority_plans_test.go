package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// planRuns reaches past the initial custom plans so PostgreSQL can choose its generic plan.
const planRuns = 10

// planBuffersRatio is how many times the forced custom plan's buffers another plan may read.
const planBuffersRatio = 2

// TestPrioritiesReadKeepsItsPlans traces both route forms, then explains the same statements
// and arguments under the forced plans and ten executions with PostgreSQL choosing the plan.
// EXPLAIN EXECUTE advances the named statement's plan cache without requiring auto_explain.
func TestPrioritiesReadKeepsItsPlans(t *testing.T) {
	// Not parallel: it compares the plans' shared-buffer counts on the same corpus.
	corpus := seedSpeedCorpus(t)
	for _, form := range []struct {
		name, target, bodySQL string
		statements            int
	}{
		{"full", "/api/v1/priorities", priorityReadQuery, priorityBodyStatements},
		{"summary", "/api/v1/priorities?summary=true", prioritySummaryQuery, prioritySummaryStatements},
	} {
		t.Run(form.name, func(t *testing.T) {
			var baseline [2][2]float64
			var wantBody []byte
			for _, mode := range []string{"force_custom_plan", "force_generic_plan", "auto"} {
				t.Run(mode, func(t *testing.T) {
					trace := &speedTrace{}
					database := storetest.Reopened(t, corpus.database, func(config *pgxpool.Config) {
						config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
						config.ConnConfig.RuntimeParams["plan_cache_mode"] = mode
						config.ConnConfig.RuntimeParams["jit"] = "off"
					})
					handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{store: database, tracer: trace, identity: headerIdentity(database)})
					response := listRead(t, handler, form.target, listReadOptions{counted: true})
					if response.Code != http.StatusOK {
						t.Fatalf("%s: HTTP %d, %s", form.target, response.Code, response.Body)
					}
					if mode == "force_custom_plan" {
						wantBody = response.Body.Bytes()
					} else if !bytes.Equal(response.Body.Bytes(), wantBody) {
						t.Error("the route's answer differs from the forced custom plan")
					}
					statements, trips := trace.take()
					if len(statements) != form.statements || trips != priorityReadRoundTrips || statements[1].sql != form.bodySQL {
						t.Fatalf("%s sent %d statements in %d round trips, want %d statements (including the %s statement) in %d trips",
							form.target, len(statements), trips, form.statements, form.name, priorityReadRoundTrips)
					}
					conn, err := database.Pool.Acquire(t.Context())
					if err != nil {
						t.Fatalf("take the connection to explain the priorities read: %v", err)
					}
					defer conn.Release()
					for index, statement := range statements {
						name := fmt.Sprintf("priority_plan_%d", index)
						if _, err := conn.Conn().Prepare(t.Context(), name, statement.sql); err != nil {
							t.Fatalf("prepare statement %d: %v", index+1, err)
						}
						query := "explain (analyze, buffers, format json) execute " + name + speedLiterals(t, statement.arguments)
						// Compare the first execution to the custom plan's first execution.
						// It can read catalog pages for the new statement that later runs do not.
						runs := 2
						if mode == "auto" {
							runs = planRuns
						}
						for run := 1; run <= runs; run++ {
							var raw []byte
							if err := conn.QueryRow(t.Context(), query).Scan(&raw); err != nil {
								t.Fatalf("explain statement %d: %v", index+1, err)
							}
							var plan analyzedNode
							if err := json.Unmarshal(explaintest.OnePlan(t, raw), &plan); err != nil {
								t.Fatalf("read the plan of statement %d: %v", index+1, err)
							}
							buffers := plan.SharedHitBlocks + plan.SharedReadBlocks
							if buffers == 0 {
								t.Fatalf("statement %d touched no shared buffers: %s", index+1, raw)
							}
							if index == 1 {
								for _, fault := range priorityPlanFaults(plan, form.name == "summary") {
									t.Errorf("statement %d, run %d: %s", index+1, run, fault)
								}
							}
							t.Logf("statement %d, run %d: %.0f shared buffers", index+1, run, buffers)
							slot := 1
							if run == 1 {
								slot = 0
							}
							if mode == "force_custom_plan" {
								baseline[index][slot] = buffers
							} else if want := baseline[index][slot]; want > 0 && buffers > planBuffersRatio*want {
								t.Errorf("statement %d, run %d: %.0f shared buffers, want at most %dx the custom plan's %.0f", index+1, run, buffers, planBuffersRatio, want)
							}
						}
					}
				})
			}
		})
	}
}

// priorityPlanFaults checks the body statement, not the separate list of live priorities.
// The issue, event and projection reads must use indexes. PostgreSQL may scan the
// small ask and priority tables in these fixtures; count those buffers in the plan ratio.
func priorityPlanFaults(plan analyzedNode, summary bool) []string {
	indexes := []string{"issues_open_in_flight", "priority_members_open", "priority_members_origins"}
	if !summary {
		indexes = append(indexes, "priority_members_closed", "priority_members_newest")
	}
	var faults []string
	used := map[string]bool{}
	for _, node := range plan.everyNode() {
		if node.Loops > 0 {
			used[node.IndexName] = true
		}
		if node.NodeType == "Seq Scan" {
			switch node.RelationName {
			case "asks", "priority_nodes", "priority_tuples":
				// On the measured corpus these scans read 8, 3 and 31 buffers respectively.
				if node.SharedHitBlocks+node.SharedReadBlocks <= 64 {
					continue
				}
			}
			faults = append(faults, "reads "+node.RelationName+" by sequential scan")
		}
	}
	for _, index := range indexes {
		if !used[index] {
			faults = append(faults, "does not use "+index)
		}
	}
	return faults
}
