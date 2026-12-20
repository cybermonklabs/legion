package daemon

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// servedBlockedRows is each row of `admission.blocked` that GET /legion/v1/state serves the
// operator, stating contract in Legion-Plugin-Contract where it is positive, by issue: each key of
// the row as the wire carries it, so a key the route leaves off is absent and one it adds is seen.
// The children's order within a parent's blockedBy is the order Dispatch lists them in, so that
// list is sorted for parent.
func servedBlockedRows(t *testing.T, rig *stateRig, contract int, parent string) map[string]map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rig.stateURL+"/legion/v1/state", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if contract > 0 {
		request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	}
	response, err := rig.stateClient.Do(request)
	if err != nil {
		t.Fatalf("GET the state: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("GET the state = %d %s (%v)", response.StatusCode, body, err)
	}
	var served struct {
		Admission struct {
			Blocked []map[string]json.RawMessage `json:"blocked"`
		} `json:"admission"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the served state: %v\n%s", err, body)
	}
	rows := map[string]map[string]string{}
	for _, row := range served.Admission.Blocked {
		var issue string
		if err := json.Unmarshal(row["issue"], &issue); err != nil {
			t.Fatalf("decode a blocked row's issue: %v\n%s", err, body)
		}
		fields := map[string]string{}
		for key, value := range row {
			fields[key] = string(value)
		}
		rows[issue] = fields
	}
	if row, found := rows[parent]; found {
		var by []string
		if err := json.Unmarshal([]byte(row["blockedBy"]), &by); err != nil {
			t.Fatalf("decode %s's blockedBy: %v", parent, err)
		}
		slices.Sort(by)
		sorted, err := json.Marshal(by)
		if err != nil {
			t.Fatal(err)
		}
		row["blockedBy"] = string(sorted)
	}
	return rows
}

// A blocked_by cycle in a running tree, read off the state route over the real store: LEGION-301,
// a member of LEGION-300's tree held at admitted, is blocked_by LEGION-300, which waits for its
// three open Dispatch children. The child hold names LEGION-301 for its link (blockers.Holds), and
// the children-first judgement names the same link as a cycle (record.ChildWaitRows), so the two
// rows merge into one (blockers.Blocked), which must keep the cycle: the served row names
// LEGION-300 as what it waits on and as the cycle. The parent's own row names its open children
// and no cycle. A caller below the contract entry that added the key is served the same rows with
// no `cycle` (withoutBlockedCycles). The projection's and admission's cycle tests hold a child that
// is its own root, whose cycle row is never merged; this one holds the merge (dispatch://INFRA-6532,
// t-queued-root).
func TestABlockedByCycleInARunningTreeIsServedAsACycle(t *testing.T) {
	t.Parallel()
	rig := newStateRig(t)
	claims := rig.serveState(t, source{runtime: "tmux", admissionCap: 1, startedAt: observedAt.Add(-time.Hour),
		now: func() time.Time { return observedAt }, stateRun: stateTestRun})
	approved, opened := 1, observedAt.Add(-time.Hour)
	rig.seed(t, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for _, issue := range []record.Issue{
			observedIssue("LEGION-300", "LEGION-300", "", "in_progress", phase.Admitted),
			observedIssue("LEGION-301", "LEGION-300", "LEGION-300", "todo", phase.Admitted),
		} {
			if _, err := seedIssueAt(ctx, tx, records, issue, phase.Admitted); err != nil {
				return err
			}
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-300", Step: record.DesignStepSpec,
			ArtifactID: "artifact-LEGION-300", LatestVersion: 1, ApprovedVersion: &approved,
			ApprovedMark: record.EventMark{Seq: 7, At: opened}, EverOpened: true}); err != nil {
			return err
		}
		for _, mirrored := range []struct {
			key, status, parent string
			blockers            []string
		}{
			{"LEGION-300", "in_progress", "", []string{}},
			{"LEGION-301", "todo", "LEGION-300", []string{"LEGION-300"}},
			{"LEGION-302", "todo", "LEGION-300", []string{}},
			{"LEGION-303", "todo", "LEGION-300", []string{}},
		} {
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: mirrored.key, Project: "LEGION", Seq: 1,
				Status: record.Carry(mirrored.status), Parent: record.Carry(mirrored.parent), Blockers: record.Carry(mirrored.blockers)}); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := claims.OpenTreeLifecycle(context.Background(), "legion", "LEGION-300", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the workflow tree of LEGION-300: %v", err)
	}

	want := map[string]map[string]string{
		"LEGION-300": {"issue": `"LEGION-300"`, "blockedBy": `["LEGION-301","LEGION-302","LEGION-303"]`},
		"LEGION-301": {"issue": `"LEGION-301"`, "blockedBy": `["LEGION-300"]`, "cycle": `"LEGION-300"`},
	}
	current := servedBlockedRows(t, rig, 0, "LEGION-300")
	if !maps.EqualFunc(current, want, maps.Equal) {
		t.Errorf("the current caller's admission.blocked = %v, want %v: the merged row of LEGION-301 keeps its cycle", current, want)
	}

	below := api.DaemonAPIVersion() - 1
	delete(want["LEGION-301"], "cycle")
	if old := servedBlockedRows(t, rig, below, "LEGION-300"); !maps.EqualFunc(old, want, maps.Equal) {
		t.Errorf("a caller at contract %d is served admission.blocked = %v, want %v: the same rows with no cycle", below, old, want)
	}
}
