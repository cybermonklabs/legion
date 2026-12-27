package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// INFRA-9633's two generations, as the daemon's own import writes them. testdata/reason802 holds the
// payloads the producer wrote with the conversion that carries the delivering generation; the
// fixture and the producer are on the daemon side (dispatch://INFRA-3570/artifact/reason-802-trace-md,
// section 8). The commits are the issue's own.
const (
	reason802Repository  = "theorem-labs/agent-infra"
	reason802Pull        = 22004
	reason802PullHead    = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
	reason802Squash      = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
	reason802Delivered   = "5c897a43-a9c3-5f4f-9ade-afd4f4baaa34"
	reason802Planner     = "7f6f0a4e-2c91-4c2e-9d3b-1b0c2f5a8e41"
	reason802Session     = "session-9633-implementer"
	reason802Binding     = "dcad6d1c-be3c-538f-9fbb-614016f8adac"
	reason802UnmergedSHA = "1111111111111111111111111111111111111111"
)

type reason802Import struct {
	body    map[string]any
	team    string
	commit  string
	planner map[string]any
}

// reason802Payload reads one producer payload and makes the two adaptations the Dispatch side owns:
// the team run becomes this test's own UUID, and the delivered attempt of the earlier generation is
// selected as the slot's result. The planner keeps custody, so its history is retained.
func reason802Payload(t *testing.T, variant string) reason802Import {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "reason802", variant+".json"))
	if err != nil {
		t.Fatalf("read the %s payload: %v", variant, err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode the %s payload: %v", variant, err)
	}
	team := uuid.NewString()
	body["import_id"] = uuid.NewString()
	plan, _ := body["plan"].(map[string]any)
	if plan == nil {
		t.Fatalf("the %s payload has no plan", variant)
	}
	plan["id"] = uuid.NewString()
	loaded := reason802Import{body: body, team: team}
	attempts, _ := body["attempts"].([]any)
	if len(attempts) != 2 {
		t.Fatalf("the %s payload holds %d attempts, want the delivered one and the planner", variant, len(attempts))
	}
	for _, entry := range attempts {
		attempt, _ := entry.(map[string]any)
		attempt["team_run"] = team
		switch attempt["id"] {
		case reason802Delivered:
			attempt["result"] = true
			receipt, _ := attempt["report"].(map[string]any)
			if receipt == nil {
				t.Fatalf("the %s payload's delivered attempt carries no report", variant)
			}
			loaded.commit, _ = receipt["commit"].(string)
		case reason802Planner:
			loaded.planner = attempt
		default:
			t.Fatalf("the %s payload holds an attempt this test does not know: %v", variant, attempt["id"])
		}
	}
	if loaded.commit == "" || loaded.planner == nil {
		t.Fatalf("the %s payload is not the two-generation shape: %+v", variant, body)
	}
	return loaded
}

type reason802Rig struct {
	taskWorkflowRig
	loaded reason802Import
	task   string
}

func newReason802Rig(t *testing.T, variant string) reason802Rig {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	loaded := reason802Payload(t, variant)
	seedExec(t, rig.database, "the default branch of "+reason802Repository,
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, reason802Repository)
	wantStatus(t, "import the two generations", rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, loaded.body), http.StatusOK)

	worker := rig.worker(t, reason802Session)
	facts := report.Facts{Summary: "the delivering generation's work", Verdict: "pass", Commit: loaded.commit, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: reason802Repository, Number: reason802Pull}}
	wantStatus(t, "resend the delivering generation's accepted report", rig.call(t, http.MethodPut,
		"/runs/"+reason802Delivered+"/report", worker, report.Submission{Launch: 1, BindingID: reason802Binding, Facts: facts}),
		http.StatusOK)

	writeKnownMergeOnBase(t, rig.database, reason802Repository, reason802Pull, reason802PullHead, rig.issue.Key, "main", reason802Squash)
	verifyFixturePullRepository(t, rig.database, reason802Repository, reason802Pull)
	return reason802Rig{taskWorkflowRig: rig, loaded: loaded, task: "default"}
}

func (rig reason802Rig) revision(t *testing.T) int {
	t.Helper()
	return readMarkedIssueState(t, rig.database, rig.issue.Key).lastSeq
}

func (rig reason802Rig) close(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.call(t, http.MethodPost, "/close", rig.daemon,
		map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.revision(t)})
}

// endPlanner drives generation 4's no-work planner to its real end through the release routes. It is
// not a cancel: a cancelled slot answers no result at all. OpenTask keeps the slot's selected result
// because a planner that built nothing neither passed nor delivered.
func (rig reason802Rig) endPlanner(t *testing.T) {
	t.Helper()
	release := uuid.NewString()
	wantStatus(t, "release the planner's custody", rig.call(t, http.MethodPost, "/tasks/"+rig.task+"/release/close", rig.daemon,
		map[string]any{"team_run": rig.loaded.team, "attempt": reason802Planner, "release_id": release}), http.StatusOK)
	wantStatus(t, "end the planner", rig.call(t, http.MethodPost, "/tasks/"+rig.task+"/release/open", rig.daemon,
		map[string]any{"team_run": rig.loaded.team, "release_id": release, "ended": []workflowstore.LaunchEnd{}}), http.StatusOK)
}

// TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds is the paired protected close of
// INFRA-9633's shape, three ways.
func TestTheEarlierProvenResultStandsOnlyWhenTheNoWorkPlannerEnds(t *testing.T) {
	t.Run("the current head closes once the planner has ended", func(t *testing.T) {
		rig := newReason802Rig(t, "current-head")
		wantCloseRefused(t, rig.close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		wantClosed(t, rig.close(t), closeOutcomeClosed)
	})
	t.Run("a truly unmerged earlier head stays refused", func(t *testing.T) {
		rig := newReason802Rig(t, "unmerged")
		wantCloseRefused(t, rig.close(t), apicode.CloseDeliveryMissing, rig.task)
		rig.endPlanner(t)
		wantCloseRefused(t, rig.close(t), apicode.CloseDeliveryMissing, rig.task)
	})
	t.Run("a genuinely current later attempt supersedes the earlier result", func(t *testing.T) {
		rig := newReason802Rig(t, "current-head")
		rig.endPlanner(t)
		rig.take(t, rig.task, uuid.NewString())
		wantCloseRefused(t, rig.close(t), apicode.CloseDeliveryMissing, rig.task)
	})
}
