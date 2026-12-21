package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The whole daemon, booted over the real Dispatch of this checkout (newStepRecordsRig), answers a
// phase worker's completion through its authenticated route, POST /legion/v1/handoff/complete with
// a grant its claim minted, and writes the handoff record through its real Dispatch client:
//   - On the first issue the planner takes its task, and its run then ends and its step waits for
//     the join of its task's needs, as a rejoin leaves it (beginDefaultJoinWait). The planner's
//     completion of that run, carrying its plan report, is answered 409 HANDOFF_JOIN_WAITING, and so
//     is the same completion sent again with a fresh grant, since the refusal left its key unspent;
//     Dispatch holds no plan handoff record of the issue before or after.
//   - On the second issue, the control, the planner's completion is taken as the walk takes it, and
//     Dispatch holds exactly one plan handoff record of that issue, version 1.
//
// The fault it catches is a daemon that writes the record of a completion the workflow core then
// refuses for its join wait: Dispatch would hold version 1 of the first issue's plan handoff.
func TestTheWholeDaemonRefusesAJoinWaitingCompletionAndDispatchKeepsNoRecord(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 2)
	waiting, control := r.issues[0].key, r.issues[1].key
	r.on(waiting)
	planner := r.worker(claim.RolePlanner)
	planner.take()
	if version := latestHandoffVersion(r, waiting, "plan"); version != 0 {
		t.Fatalf("Dispatch holds version %d of %s's plan handoff before its planner completes, want none", version, waiting)
	}
	beginDefaultJoinWait(t, r, waiting, planner.token)
	req := api.HandoffCompleteRequest{Summary: "planned", Report: handoffReport(waiting, planner.session, "plan")}
	for _, call := range []string{"the completion", "the same completion sent again"} {
		status, body := r.complete(planner, req)
		t.Logf("%s of %s's planner, its run ended and its step waiting for its join: %d %s", call, waiting, status, body)
		if status != http.StatusConflict || !strings.Contains(body, `"HANDOFF_JOIN_WAITING"`) {
			t.Fatalf("%s of %s's planner = %d %s, want 409 HANDOFF_JOIN_WAITING", call, waiting, status, body)
		}
	}
	if version := latestHandoffVersion(r, waiting, "plan"); version != 0 {
		t.Fatalf("Dispatch holds version %d of %s's plan handoff after the refused completions, want none", version, waiting)
	}
	r.on(control)
	r.plan()
	version := latestHandoffVersion(r, control, "plan")
	t.Logf("the control: %s's planner's completion taken; Dispatch holds version %d of its plan handoff", control, version)
	if version != 1 {
		t.Fatalf("Dispatch holds version %d of %s's plan handoff after its planner's completion was taken, want 1", version, control)
	}
}

// latestHandoffVersion is the version of issue's newest handoff record of word that Dispatch
// holds, read as the run's person: 0 where Dispatch answers that it holds none (404).
func latestHandoffVersion(r *stepRecordsRig, issue, word string) int {
	r.t.Helper()
	path := "/api/v1/issues/" + issue + "/handoffs/" + word + "/latest"
	status, answer := r.dispatchRequest(http.MethodGet, path, nil, "X-Dispatch-User", "step-records")
	switch status {
	case http.StatusNotFound:
		return 0
	case http.StatusOK:
		var latest struct {
			Version int `json:"version"`
		}
		if err := json.Unmarshal(answer, &latest); err != nil {
			r.t.Fatalf("decode GET %s: %v", path, err)
		}
		return latest.Version
	}
	r.t.Fatalf("GET %s = %d %s, want 200 or 404", path, status, answer)
	return 0
}

// beginDefaultJoinWait ends each open run of the claim token on issue and writes that the step of
// its default task (plan.DefaultTask) at the issue's generation waits for its join
// (record.Store.WaitForJoin), in one transaction under the fact lock every writer of the
// workflow's tables takes, as a rejoin commits it.
func beginDefaultJoinWait(t *testing.T, r *stepRecordsRig, issue string, token claim.Token) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.apply_fact'))`); err != nil {
			return err
		}
		var generation int64
		if err := tx.QueryRow(ctx, `select generation from issues where key = $1`, issue).Scan(&generation); err != nil {
			return err
		}
		open, err := records.OpenRuns(ctx, tx, []string{issue})
		if err != nil {
			return err
		}
		for _, run := range open {
			if run.Claim != token {
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		_, err = records.WaitForJoin(ctx, tx, issue, uint64(generation), planwords.DefaultTask, time.Now())
		return err
	}); err != nil {
		t.Fatalf("end the runs of %s on %s and wait for its default task's join: %v", token, issue, err)
	}
}
