//go:build e2e && composed_review_hold_writer

package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
)

func TestComposedWorkflowsCaptureReviewHold(t *testing.T) {
	// Not parallel: the driver owns both transfer databases.
	form := os.Getenv("LEGION_E2E_COMPOSED_FORMS")
	writer := os.Getenv("LEGION_E2E_COMPOSED_HOLDS_WRITER")
	if writer == "" {
		t.Skip("the archived review hold capture supplies the writer and transfer databases")
	}
	if writer != obsoleteHoldsWriter || writer != obsoleteHoldsLoadedRevision || !obsoleteHoldsReview(form) {
		t.Fatalf("review hold writer requires b1 and one observed review form; got %s, %q", writer, form)
	}
	ctx := t.Context()
	nats := os.Getenv(liveNATSURLEnv)
	if nats == "" || os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DAEMON") == "" || os.Getenv("LEGION_E2E_COMPOSED_TRANSFER_DISPATCH") == "" {
		t.Fatal("review hold capture requires the live broker and both isolated transfer databases")
	}
	board := startScratchDispatchOn(t, scratchDispatchOptions{root: liveCLICheckout(t), natsURL: nats,
		binary: testbuild.EnvoyBinary(t, "./cmd/dispatch"),
		log:    evidenceFile(t, filepath.Join(composedEvidence(t), form+"-dispatch-writer.log"))})
	proof := obsoleteHoldsWriterStore(t, nats, board, true)
	proof.cfg.LaunchFailureLimit = 1
	r := seededOwnerStepsRig(t, proof, board, 1, config.Project{}, newStepRecordsGitHub(t))
	r.logTo = evidenceFile(t, filepath.Join(composedEvidence(t), form+"-writer.log"))
	r.boot()
	r.registerArchitects()
	r.givePlan("implementer", "reviewer", "acceptance:owner")
	r.openGate(phase.Implementing)
	r.runStep("implementer", answerPass, phase.Reviewing)
	pool := r.st.Pool()
	f := obsoleteHoldsFixture{Writer: obsoleteHoldsLoadedRevision, Form: form, Project: r.cfg.Project, Issue: r.key,
		Task: "a", Head: stepRecordsHead, Pull: r.number}
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	before := readObsoleteHoldsEntry(t, pool, f.Issue, f.Task)
	if before.Claim != reviewer.token || before.Role != claim.RoleReviewer || before.Entry <= 0 || before.Session != reviewer.session {
		t.Fatal("live reviewer did not take its saved entry")
	}
	repo := r.githubRepository
	if repo == "" {
		repo = liveRepo
	}
	if result, err := r.apply(ctx, "github", "held-review-mergeable", intake.PullRequestMergeability{
		Repo: repo, Number: f.Pull, Base: "main", HeadSHA: f.Head,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
	}); err != nil || result.Refusal != nil {
		t.Fatalf("observe the review head's merge state: %+v, %v", result.Refusal, err)
	}
	r.finish(reviewer, "review", api.HandoffCompleteRequest{Summary: "Reviewed this head.", Commit: f.Head}, phase.Reviewing)
	reviewer.waitState(supervise.StateIdle)
	project, ok := reviewer.token.Project()
	if !ok {
		t.Fatal("the reviewer's claim names no project")
	}
	if saved, found, err := r.st.ClaimOfProject(ctx, project, reviewer.token); err != nil || !found ||
		saved.GivenEntry != before.Entry || saved.ServedEntry != before.Entry || saved.Pending != nil {
		t.Fatalf("the reviewer did not retire the original delivery: found=%t, error=%v", found, err)
	}
	reject := func(context.Context) error { return errors.New("fixture runtime refused the reviewer's relaunch") }
	r.resumeHold.Store(&reject)
	r.rt.ScriptProbeOf(reviewer.token, fake.ProbeResult{Kind: runtime.Gone})
	reviewer.closeConn()
	reviewer.waitState(supervise.StateFailed)
	r.waitPhase(phase.Held)
	if form != "review-handoff-undecided" {
		at := time.Now().UTC().Truncate(time.Microsecond)
		submitted := record.SubmittedReview{Request: strings.Repeat("a", 64), Issue: f.Issue, Repo: repo, Number: f.Pull,
			Head: f.Head, Event: record.ReviewApprove, Claim: reviewer.token, Session: reviewer.session, Entry: before.Entry,
			ReviewID: 11, SubmittedAt: at, RecordedAt: at}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutSubmittedReview(ctx, tx, submitted)
		}); err != nil {
			t.Fatalf("record the reviewer's GitHub submission receipt: %v", err)
		}
		if result, err := r.apply(ctx, "github", "held-review-approval", intake.PullRequestReview{
			Repo: repo, Number: f.Pull, ID: submitted.ReviewID, State: "approved", CommitID: f.Head, HeadSHA: f.Head,
			Author: reviewAppLogin, Body: "Approved.", SubmittedAt: at, Submitted: &submitted,
		}); err != nil || result.Refusal != nil {
			t.Fatalf("old daemon did not observe the reviewer's own approval: %+v, %v", result.Refusal, err)
		}
	}
	if form == "review-handoff-stale-approval" {
		approved := f
		approved.Form, approved.Place, approved.Entry = "review-handoff-approved", before.Place, before
		validateObsoleteReviewHandoff(t, approved, readObsoleteReviewHandoff(t, pool, approved, repo))
		newHead := strings.Repeat("b", 40)
		at := time.Now().UTC().Truncate(time.Microsecond)
		r.github.mu.Lock()
		pull := r.github.find(f.Pull)
		if pull == nil || newHead == f.Head {
			r.github.mu.Unlock()
			t.Fatal("stale review control requires a distinct live pull head")
		}
		pull.head, pull.updated = newHead, at
		r.github.mu.Unlock()
		if result, err := r.apply(ctx, "github", "held-review-head-moved", intake.PullRequestSynchronized{
			Repo: repo, Number: f.Pull, Branch: before.Branch, Before: f.Head, HeadSHA: newHead, Base: "main", UpdatedAt: at,
		}); err != nil || result.Refusal != nil {
			t.Fatalf("old daemon did not take the subsequent pull head: %+v, %v", result.Refusal, err)
		}
		if result, err := r.apply(ctx, "github", "held-review-new-head-clean", intake.PullRequestMergeability{
			Repo: repo, Number: f.Pull, Base: "main", HeadSHA: newHead,
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		}); err != nil || result.Refusal != nil {
			t.Fatalf("observe the subsequent pull head's merge state: %+v, %v", result.Refusal, err)
		}
	}
	recordObsoleteHoldsWriterRead(t, board, form, f.Issue)
	r.d.stop()
	board.stop()
	readObsoleteHoldsFixture(t, pool, &f)
	f.Entry = readObsoleteHoldsEntry(t, pool, f.Issue, f.Task)
	if !sameObsoleteHoldsEntry(before, f.Entry) || f.Entry.Session != before.Session {
		t.Fatal("the old hold changed the reviewer's saved entry")
	}
	saved, found, err := r.st.ClaimOfProject(ctx, project, reviewer.token)
	if err != nil || !found || saved.Pending != nil || len(roleStartRows(t, pool, f.Issue, claim.RoleReviewer)) != 0 {
		t.Fatalf("stopped writer has no saved reviewer or already has a reviewer delivery: %v", err)
	}
	f.GivenEntry, f.ServedEntry = saved.GivenEntry, saved.ServedEntry
	readback := readObsoleteReviewHandoff(t, pool, f, repo)
	validateObsoleteReviewHandoff(t, f, readback)
	composedCapture(t, form+"-review.json", readback)
	finishObsoleteHoldsCapture(t, f, r.cfg.PostgresDSN, board.database)
}
