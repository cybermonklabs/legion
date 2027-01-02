package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func sraRecord(t *testing.T, r *tasksRig, issue string) record.Issue {
	t.Helper()
	var stored *record.Issue
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Issue(ctx, tx, issue)
		return err
	}); err != nil || stored == nil {
		t.Fatalf("read the record of %s: %+v, %v", issue, stored, err)
	}
	return *stored
}

func sraNewSpecVersion(r *tasksRig, issue string) {
	r.t.Helper()
	spec := r.specs[issue]
	var text struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	r.person(http.MethodGet, "/api/v1/artifacts/"+spec+"/text", nil, http.StatusOK, &text)
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]any{"name": "spec.md",
		"content": text.Markdown + "\nThe change also keeps its log.\n", "precondition": map[string]string{"document": text.Token}},
		http.StatusCreated, &uploaded)
	if uploaded.Artifact.ID != spec || uploaded.Version.Number < 2 {
		r.t.Fatalf("the person's new version of %s's primary spec %s saved as %+v", issue, spec, uploaded)
	}
}

func sraApprovalTaken(t *testing.T, r *tasksRig, issue string, after int64) {
	t.Helper()
	spec, eventID := r.specs[issue], ""
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch's artifact.approved event of "+issue, func() bool {
		var events []struct {
			ID      int64  `json:"id"`
			Type    string `json:"type"`
			Payload struct {
				ArtifactID string `json:"artifact_id"`
			} `json:"payload"`
		}
		r.person(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", issue, after), nil, http.StatusOK, &events)
		for _, event := range events {
			if event.Type == "artifact.approved" && event.Payload.ArtifactID == spec {
				eventID = fmt.Sprintf("dispatch-%d", event.ID)
				return true
			}
		}
		return false
	})
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon's take of Dispatch event "+eventID, func() bool {
		var taken bool
		if err := r.st.Pool().QueryRow(context.Background(),
			"select exists(select 1 from processed_events where source = 'dispatch' and event_id = $1)", eventID).Scan(&taken); err != nil {
			t.Fatalf("read whether the daemon took %s: %v", eventID, err)
		}
		return taken
	})
}

func sraDispatchIssue(r *tasksRig, issue string) scratchIssue {
	r.t.Helper()
	var read scratchIssue
	r.person(http.MethodGet, "/api/v1/issues/"+issue, nil, http.StatusOK, &read)
	return read
}

func sraAsks(r *tasksRig, issue string) []string {
	r.t.Helper()
	var asks []struct {
		ID string `json:"id"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+issue+"/asks?state=all", nil, http.StatusOK, &asks)
	ids := make([]string, 0, len(asks))
	for _, ask := range asks {
		ids = append(ids, ask.ID)
	}
	return ids
}

// A person moves a running root to Backlog or Icebox, then approves the current version of its
// primary spec through Dispatch. The approval leaves the root parked: Dispatch keeps its status, the
// daemon keeps its stop, no agent of the root starts and no ask opens. The person's own todo then
// resumes the root and starts its architect.
func TestAPersonsApprovalOfAParkedRootsSpecWaitsForThePersonsTodo(t *testing.T) {
	t.Parallel()
	for _, parkedIn := range []string{"backlog", "icebox"} {
		t.Run(parkedIn, func(t *testing.T) {
			t.Parallel()
			sraApprovalWaitsForTodo(t, parkedIn)
		})
	}
}

func sraApprovalWaitsForTodo(t *testing.T, parkedIn string) {
	r, _ := newTypedPlanRig(t)
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s = %d %s, want 200", root, status, body)
	}
	approveTypedPlan(r)
	r.taskLaunchOf(root, claim.RoleImplementer, 0)

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": parkedIn}, http.StatusOK, nil)
	r.waitPhaseOf(root, phase.Done)
	var stopped record.Issue
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the person's stop of "+root, func() bool {
		stopped = sraRecord(t, r, root)
		return stopped.StoppedBy != ""
	})
	asks, from := sraAsks(r, root), len(r.rt.Calls())

	sraNewSpecVersion(r, root)
	before := sraDispatchIssue(r, root)
	r.openTaskGate()
	sraApprovalTaken(t, r, root, before.LastSeq)
	parked := func() string {
		read, after := sraDispatchIssue(r, root), sraRecord(t, r, root)
		if read.Status != parkedIn || after.StoppedBy != stopped.StoppedBy || after.Generation != stopped.Generation || after.Phase != phase.Done {
			return fmt.Sprintf("the approval of parked %s's primary spec moved it to %s: record %+v, before %+v; want it parked in %s, still stopped",
				root, read.Status, after, stopped, parkedIn)
		}
		if launched := sraLaunchesOfIssueSince(r, root, from); len(launched) != 0 {
			return fmt.Sprintf("the approval of parked %s's primary spec launched %d agents, first %s; want none before the person's todo", root, len(launched), launched[0])
		}
		if now := sraAsks(r, root); !slices.Equal(now, asks) {
			return fmt.Sprintf("the approval of parked %s's primary spec opened asks: before %v, after %v", root, asks, now)
		}
		return ""
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		if broken := parked(); broken != "" {
			t.Fatal(broken)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	todoAt := len(r.rt.Calls())
	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
	architect := r.token(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the architect's start on the person's todo", func() bool {
		return len(launchesSince(r.rt, architect, todoAt)) > 0
	})
	if resumed := sraRecord(t, r, root); resumed.StoppedBy != "" || resumed.Generation <= stopped.Generation {
		t.Fatalf("the person's todo left %s as %+v; want its stop lifted in a new generation after %d", root, resumed, stopped.Generation)
	}
}

func sraLaunchesOfIssueSince(r *tasksRig, issue string, from int) []claim.Token {
	var launched []claim.Token
	for _, call := range r.rt.Calls()[from:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			launched = append(launched, call.Spec.Claim)
		}
	}
	return launched
}
