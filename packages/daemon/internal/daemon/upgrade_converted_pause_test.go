package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAConvertedCopyThatHoldsAControllersPauseLaunchesNothingUntilThePauseEnds(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInReviewing)
	if _, err := r.st.Pool().Exec(context.Background(), `insert into project_pauses (project, began_at, by_kind, by_session, reason)
		values ($1, now() - interval '1 hour', 'controller', 'ses_controller', 'the controller paused the project before the upgrade')`, r.cfg.Project); err != nil {
		t.Fatalf("pause %s as the controller of the release before: %v", r.cfg.Project, err)
	}
	r.boot()
	r.converted()
	if launched := testwait.Holds(3*time.Second, 100*time.Millisecond, func() bool { return len(r.launchesSince(0)) > 0 }); launched {
		t.Fatalf("the paused copy of %s launched %v, want nothing while the controller's pause stands", r.key, r.launchesSince(0))
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusOK {
		t.Fatalf("resume %s = %d %s, want 200", r.cfg.Project, status, body)
	}
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleArchitect)
	reviewer := r.token(claim.RoleReviewer)
	testwait.WithinPolling(t, 15*time.Second, 50*time.Millisecond, "the recorded reviewer to launch after the resume", func() bool {
		r.attach()
		return r.claims[reviewer] != nil
	})
	r.resumedInItsSession(claim.RoleReviewer)
	r.nextStep("the reviewer's imported task")
	r.wentOnFromItsStep(reviewer)

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/resume", nil, true); status != http.StatusConflict ||
		!strings.Contains(string(body), pause.CodeNotPaused) {
		t.Fatalf("second resume %s = %d %s, want 409 %s", r.cfg.Project, status, body, pause.CodeNotPaused)
	}
	want := []string{"Resume " + string(r.token(claim.RoleArchitect)), "Resume " + string(reviewer)}
	if testwait.Holds(time.Second, 50*time.Millisecond, func() bool {
		launched := r.launchesSince(0)
		slices.Sort(launched)
		return !slices.Equal(launched, want)
	}) {
		t.Fatalf("initial and repeated resumes launched %v, want %v once", r.launchesSince(0), want)
	}
}

func (r *leftIssueRig) converted() {
	r.t.Helper()
	if held := r.heldImport; held != nil {
		r.heldImport = nil
		if err := held.Rollback(context.Background()); err != nil {
			r.t.Fatalf("let the held import of %s go: %v", r.key, err)
		}
	}
	testwait.Eventually(r.t, "the import of "+r.key+" to hold Dispatch's receipt", func() bool {
		stage, err := store.ReadTaskWorkflowImport(context.Background(), r.st.Pool(), r.key)
		if err != nil {
			r.t.Fatalf("read the import of %s: %v", r.key, err)
		}
		return stage.Imported
	})
}

func (r *leftIssueRig) holdImport() (release func()) {
	r.t.Helper()
	held, err := r.st.Pool().BeginTx(r.t.Context(), pgx.TxOptions{})
	if err != nil {
		r.t.Fatalf("begin the hold of the import of %s: %v", r.key, err)
	}
	release = func() { _ = held.Rollback(context.Background()) }
	var id string
	if _, err = held.Exec(r.t.Context(), "set local idle_in_transaction_session_timeout = 0"); err == nil {
		err = held.QueryRow(r.t.Context(), `select import_id::text from task_workflow_imports
			where issue = $1 and payload is null and imported_at is null for update`, r.key).Scan(&id)
	}
	if err != nil {
		release()
		r.t.Fatalf("hold the unsent import of %s: %v", r.key, err)
	}
	r.heldImport = held
	return release
}

func (r *leftIssueRig) launchesSince(from int) []string {
	r.t.Helper()
	var launched []string
	for _, call := range r.rt.Calls()[from:] {
		if call.Method == "Spawn" || call.Method == "Resume" {
			launched = append(launched, call.Method+" "+string(call.Spec.Claim))
		}
	}
	return launched
}
