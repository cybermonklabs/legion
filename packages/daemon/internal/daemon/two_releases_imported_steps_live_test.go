//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func twoReleasesImportedSteps(r *twoReleasesRun) {
	t := r.t
	fixtureenv.Live(t)
	h := startOnDispatch(t, "scripts/e2e/two-releases.sh", "TS", "Two releases imported steps")
	signed := h.createIssue("the earlier tool signs off an issue carried over at the owner's acceptance", "in_progress", []string{})
	moved := h.createIssue("the earlier tool moves back an issue carried over at the owner's acceptance", "in_progress", []string{})
	r.importedGitHub(h, signed)
	r.seedCarriedOverAcceptance(h, signed)
	r.seedCarriedOverAcceptance(h, moved)
	r.bootImported(h)
	signer := r.earlierArchitect(h, signed, "ses_earlier_signer")
	mover := r.earlierArchitect(h, moved, "ses_earlier_mover")
	r.earlierContract()
	r.signOffCarriedOver(h, signer)
	r.moveBackCarriedOver(h, mover)
}

func (r *twoReleasesRun) earlierArchitect(h *handoffRecordsLive, key, session string) *handoffClaimant {
	r.t.Helper()
	return r.registerEarlierClaimant(h, h.awaitClaimantLaunch(h.token(key, claim.RoleArchitect), 0), session)
}

func (r *twoReleasesRun) seedCarriedOverAcceptance(h *handoffRecordsLive, key string) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	listed := h.dispatch.issue(key)
	if err := store.Transact(ctx, h.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, h.records, record.Issue{
			Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: h.cfg.Project,
			Title: listed.Title, Phase: phase.Accepting, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: listed.Rank, LastDispatchSeq: listed.LastSeq,
		}, phase.Accepting); err != nil {
			return err
		}
		return h.admit(ctx, tx, key)
	}); err != nil {
		t.Fatalf("seed %s at the owner's acceptance: %v", key, err)
	}
	if _, err := h.st.OpenTreeLifecycle(ctx, h.project, key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
	token := h.token(key, claim.RoleArchitect)
	if _, err := h.st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: h.project, Tree: key, Issue: key, Role: claim.RoleArchitect, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
	}
	writePrompt(t, h.cfg, token)
}

func (r *twoReleasesRun) signOffCarriedOver(h *handoffRecordsLive, architect *handoffClaimant) {
	t := r.t
	t.Helper()
	key := architect.issue
	open, accepted, read, signed := r.actAtAcceptance(h, architect, "legion-signoff", map[string]any{"op": "sign_off", "issue": key})
	later := openAcceptance(read)
	if accepted.Result != "passed" || accepted.ReturnedTo != nil || later.ID != "" {
		t.Fatalf("after the earlier tool's sign_off, Dispatch holds acceptance record %+v and open acceptance %+v, want record %s (step %d attempt %d) passed",
			accepted, later, open.ID, open.Step, open.Attempt)
	}
	if at := h.issue(key).Phase; at == phase.Accepting {
		t.Fatalf("%s stands at %s after the sign-off Dispatch recorded", key, at)
	}
	r.record(twoReleasesOp{ID: "legion-signoff", Daemon: "B", Outcome: earlierOutcome(signed),
		Detail: "Dispatch step record " + accepted.ID + ", step " + strconv.Itoa(accepted.Step) + " attempt " + strconv.Itoa(accepted.Attempt) +
			" of " + key + ", ended " + accepted.Result + " for session " + accepted.Session})
}

func (r *twoReleasesRun) moveBackCarriedOver(h *handoffRecordsLive, architect *handoffClaimant) {
	t := r.t
	t.Helper()
	key := architect.issue
	open, accepted, read, moved := r.actAtAcceptance(h, architect, "legion-phase-backward", map[string]any{"op": "request_backward_move",
		"issue": key, "to": string(phase.Implementing), "reason": "the acceptance found the change incomplete, so the implementer works on it again"})
	var again stepRecordRead
	for _, got := range read.records() {
		if got.Kind == "step" && got.Role == "implementer" && got.EndedAt == nil && accepted.ReturnedTo != nil && got.Step == *accepted.ReturnedTo {
			again = got
		}
	}
	at := h.issue(key).Phase
	if accepted.Result != "failed" || accepted.ReturnedTo == nil || again.ID == "" || at != phase.Implementing {
		t.Fatalf("after the earlier tool's request_backward_move, Dispatch holds acceptance record %+v and open implementer record %+v, and the daemon holds %s at %s, want the acceptance of attempt %d failed back to an open implementer step and the issue at %s",
			accepted, again, key, at, open.Attempt, phase.Implementing)
	}
	h.note("the acceptance record %s of attempt %d ended failed back to step %d, where implementer record %s is open; the daemon holds %s at %s",
		accepted.ID, accepted.Attempt, *accepted.ReturnedTo, again.ID, key, at)
	r.record(twoReleasesOp{ID: "legion-phase-backward", Daemon: "B", Outcome: earlierOutcome(moved),
		Detail: "Dispatch step record " + accepted.ID + ", step " + strconv.Itoa(open.Step) + " attempt " + strconv.Itoa(accepted.Attempt) +
			" of " + key + ", ended " + accepted.Result + " back to step " + strconv.Itoa(*accepted.ReturnedTo) + " for session " + accepted.Session})
}

func (r *twoReleasesRun) actAtAcceptance(h *handoffRecordsLive, architect *handoffClaimant, id string, input map[string]any) (open, accepted stepRecordRead, read stepRecordsRead, outcome clientOutcome) {
	t := r.t
	t.Helper()
	key := architect.issue
	open = testwait.Until(t, "the open acceptance step of "+key+" in Dispatch", func() (stepRecordRead, bool) {
		current := openAcceptance(h.dispatchSteps(key))
		return current, current.ID != ""
	})
	outcome = r.earlierTool(h, architect, "tool", map[string]any{"host": "omp", "input": input})
	if !outcome.OK {
		r.record(twoReleasesOp{ID: id, Daemon: "B", Outcome: earlierOutcome(outcome), Detail: outcome.String()})
		t.Fatalf("the earlier tool's %s of %s %s, want the daemon to take it", input["op"], key, outcome)
	}
	testwait.WithinPolling(t, testwait.Bounded(t, 15*time.Second, time.Second), 100*time.Millisecond,
		"Dispatch to end acceptance record "+open.ID+" of "+key, func() bool {
			read = h.dispatchSteps(key)
			for _, got := range read.records() {
				if got.ID == open.ID {
					accepted = got
				}
			}
			return accepted.EndedAt != nil
		})
	if accepted.Attempt != open.Attempt || accepted.Step != open.Step || accepted.Session != architect.session || accepted.Agent != string(architect.token) {
		t.Fatalf("after the earlier tool's %s, Dispatch ended acceptance record %+v, want record %s (step %d attempt %d) of session %s and agent %s",
			input["op"], accepted, open.ID, open.Step, open.Attempt, architect.session, architect.token)
	}
	return open, accepted, read, outcome
}

func (h *handoffRecordsLive) dispatchSteps(key string) stepRecordsRead {
	var read stepRecordsRead
	h.dispatch.user(http.MethodGet, "/api/v1/issues/"+key+"/steps", nil, http.StatusOK, &read)
	return read
}

func openAcceptance(read stepRecordsRead) stepRecordRead {
	var open stepRecordRead
	for _, got := range read.records() {
		if got.Kind == "step" && got.Role == "acceptance" && got.EndedAt == nil && got.Attempt > open.Attempt {
			open = got
		}
	}
	return open
}
