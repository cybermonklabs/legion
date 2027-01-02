package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	controllerA          = "ses-controller-a"
	controllerB          = "ses-controller-b"
	controllerChangePark = int64(2)
)

func registerControllerSession(t *testing.T, pool *pgxpool.Pool, session string, at time.Time, wantGeneration uint64) {
	t.Helper()
	st, err := testpg.OpenStore(t.Context(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store over the test pool: %v", err)
	}
	defer st.Close()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	generation, err := st.MintController(t.Context(), project, []byte("capability"))
	if err != nil {
		t.Fatalf("mint the controller capability for %s: %v", session, err)
	}
	if ok, err := st.RegisterController(t.Context(), project, generation, session, []byte("secret"), at, 1); err != nil || !ok {
		t.Fatalf("register %s as the controller = %t, %v", session, ok, err)
	}
	var registered string
	var stored uint64
	if err := pool.QueryRow(t.Context(), `select session, generation from controllers where project = $1`, project).Scan(&registered, &stored); err != nil {
		t.Fatalf("read the registered controller: %v", err)
	}
	if registered != session || stored != wantGeneration {
		t.Fatalf("premise: the registered controller is %q at generation %d, want %q at generation %d", registered, stored, session, wantGeneration)
	}
}

func controllerParkAtCommit(t *testing.T, issue record.Issue, session, status string, seq int64, committed time.Time) intake.DispatchIssue {
	t.Helper()
	payload := map[string]any{"key": issue.Key, "title": issue.Title, "status": status, "parent": issue.Parent, "rank": issue.Rank,
		"labels": []string{}, "changed": []string{"status"}, "resolved_repo": issue.Repo, "status_role": "controller"}
	raw, err := json.Marshal(map[string]any{"id": 900 + seq, "seq": seq, "issue_key": issue.Key, "type": "issue.updated", "notify": true,
		"actor": map[string]any{"kind": "session", "id": session}, "created_at": committed, "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", issue.Key, raw)
	decoded, ok := fact.(intake.DispatchIssue)
	if err != nil || !ok || len(unread) != 0 {
		t.Fatalf("decode %s's %s of %s: %#v, unread %q, %v", session, status, issue.Key, fact, unread, err)
	}
	return decoded
}

// TestAControllersParkDeliveredAfterTheControllerChangesKeepsTheIssueInVerificationStopped holds the
// verification park to the authority Dispatch wrote at commitment. A merged child whose production
// check runs is parked at backlog or icebox by the controller's own session A, and Dispatch commits
// that move with status_role controller. The event is withheld from the engine while the project's
// controller changes to session B. Delivered then, it is still the controller's park: the child
// stays in verifying at the park's status, stopped by itself at the park's own sequence, and the
// stop names no session, so neither A, no longer the controller, nor B gains a right over it.
func TestAControllersParkDeliveredAfterTheControllerChangesKeepsTheIssueInVerificationStopped(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			registerControllerSession(t, rig.pool, controllerA, waitMergedAt.Add(-time.Hour), 1)
			child := rig.issue(waitChild)
			if child.Phase != phase.Verifying || child.StoppedBy != "" || child.LastDispatchSeq >= controllerChangePark {
				t.Fatalf("premise: %s before the park stands at %s/%s, stopped by %q, at sequence %d; want it verifying, unstopped, before sequence %d",
					waitChild, child.Phase, child.Status, child.StoppedBy, child.LastDispatchSeq, controllerChangePark)
			}
			committed := rig.now
			park := controllerParkAtCommit(t, child, controllerA, status, controllerChangePark, committed)
			registerControllerSession(t, rig.pool, controllerB, committed.Add(time.Minute), 2)
			rig.now = committed.Add(2 * time.Minute)
			before := doorTraceOf(t, rig.pool, waitChild)
			rig.fact(park)
			if got := rig.issue(waitChild); got.Phase != phase.Verifying || got.Status != status || !record.VerificationParked(got) {
				t.Errorf("%s after %s's %s, committed while %s was the controller and delivered once %s is, stands at %s/%s; want it parked in verifying at %s under the controller's authority at commitment",
					waitChild, controllerA, status, controllerA, controllerB, got.Phase, got.Status, status)
			}
			held := heldStopOf(t, rig.pool, waitChild)
			if held.by != waitChild || held.seq != controllerChangePark {
				t.Errorf("the stop of %s after %s's delivered %s is by %q at sequence %d; want it stopped by itself at the park's sequence %d",
					waitChild, controllerA, status, held.by, held.seq, controllerChangePark)
			}
			if held.actor != "" && held.actor != "controller" {
				t.Errorf("the stop of %s after %s's delivered %s names the actor %q; want the controller's stop, which names no session",
					waitChild, controllerA, status, held.actor)
			}
			doorStopped(t, rig.pool, waitChild, waitChild, before)
		})
	}
}
