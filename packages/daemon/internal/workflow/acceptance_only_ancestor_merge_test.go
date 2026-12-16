package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// S25 of the review of #9523: the root LEGION-208 gives the plan `acceptance:owner`, so its code
// lands in its children and it opens no pull request, and its child's own pull request #43 merges
// into the root's branch, a stack only a person makes. That merge is the child's (ancestorOfBase),
// so the child waits in verifying until a merge into main is proved to hold it. The root's owner
// signs it off with no pull request, and the root waits in verifying for the child beneath it. Each
// waits on the other, and no step of the root's plan will ever open the pull request that would
// carry legion/LEGION-208 into main. A month later nothing has moved either, so the architect that
// owns the work must have been told of that branch, or the two wait for ever. The child must not
// close meanwhile, since its change is on no default branch. The act the notice asks for then ends
// both waits: a pull request from legion/LEGION-208 merges into main, the read proves it holds
// the child's merge, the child closes on it (on its production check, where one runs) and the
// root's close waits for the child no longer.
func TestAChildMergedIntoAnAcceptanceOnlyAncestorsBranchDoesNotWaitForEver(t *testing.T) {
	t.Parallel()
	const root, child, repo = "LEGION-208", heldParentChild, "sjawhar/legion"
	rootBranch := claim.IssueBranch(root)
	for _, tc := range []struct {
		name   string
		checks bool
	}{{"without production", false}, {"with production", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			now := stepClock
			engine := stepEngine(nil)
			engine.cfg.Clock = func() time.Time { return now }
			if !tc.checks {
				engine.cfg.ProductionCheckRole = ""
			}
			apply := applyFacts(t, pool, engine)
			stepRoot(t, pool, phase.Admitted)
			dropPullRequest(t, pool, root)
			seedStepsPlan(t, pool, root, 1, "acceptance:owner")
			mergingChild(t, pool, engine)
			pr := recordedPR(t, pool, child)
			pr.Base = rootBranch
			seedPR(t, pool, pr)
			var proofs []record.CarrierProof
			readChild := func(id string) {
				t.Helper()
				now = now.Add(time.Minute)
				answer := answerOf(child, nil)
				answer.Carriers = proofs
				apply(id, intake.CloseChecksRead{Issue: child, Generation: 3, ReadAt: now, Answer: &answer})
			}
			readRoot := func(id string) {
				t.Helper()
				now = now.Add(time.Minute)
				answer := answerOf(root, nil)
				apply(id, intake.CloseChecksRead{Issue: root, Generation: 1, ReadAt: now, Answer: &answer})
			}

			now = now.Add(time.Minute)
			mustSpend(t, "the child's merge", apply("child-merge", intake.PullRequestMerged{Repo: repo, Number: 43,
				HeadSHA: pr.HeadSHA, MergeSHA: "merge-43", Base: rootBranch, MergedAt: now}))
			readChild("child-read")
			firstStep(t, pool, engine, root)
			now = now.Add(time.Minute)
			mustTake(t, "the owner's sign-off", apply("sign-off", rootsSignOff(t, pool, engine, root)))
			issueStandsIn(t, pool, root, phase.Verifying)
			readRoot("root-read")
			now = now.Add(30 * 24 * time.Hour)
			readChild("child-read-a-month-on")
			readRoot("root-read-a-month-on")

			got := issueRecord(t, pool, child)
			if got.Phase == phase.Done || got.Status == record.DoneStatus {
				t.Fatalf("%s closed while its change sits on %s, which nothing has carried into main: phase=%s status=%s",
					child, rootBranch, got.Phase, got.Status)
			}
			for _, write := range statusWrites(t, pool, child) {
				if write.Status == record.DoneStatus {
					t.Fatalf("%s queued a done status while its change sits on %s: %+v", child, rootBranch, write)
				}
			}
			if told := toldOfBranch(t, pool, rootBranch, root, child); len(told) == 0 {
				t.Errorf("%s stands in %s a month after its merge into %s, whose issue %s passed its last step with no pull request; "+
					"its close waits %s and the root's %s, and no notice to an architect names %s, so nothing ends the wait",
					child, got.Phase, rootBranch, root, got.CloseWait, issueRecord(t, pool, root).CloseWait, rootBranch)
			}

			seedPR(t, pool, record.PullRequest{Issue: root, Repo: repo, Number: 44, Branch: rootBranch, Base: "main",
				HeadSHA: "carrier-head", State: record.PullRequestOpen, Failing: []string{}})
			now = now.Add(time.Minute)
			mustSpend(t, "the carrier's merge", apply("carrier-merge", intake.PullRequestMerged{Repo: repo, Number: 44,
				HeadSHA: "carrier-head", MergeSHA: "merge-44", Base: "main", MergedAt: now}))
			proofs = []record.CarrierProof{{Repo: repo, Merge: "merge-43", Number: 44, Carrier: "merge-44"}}
			readChild("child-read-after-the-carrier")
			if tc.checks {
				check := productionCheck(t, pool, child)
				if check == nil || !check.Open() || check.Number != 44 || check.MergeSHA != "merge-44" {
					t.Fatalf("%s's production check after the carrier merged = %+v, want one open on #44 at merge-44", child, check)
				}
				now = now.Add(time.Minute)
				mustSpend(t, "the production report", apply("production-pass", intake.CheckReport{Issue: child, Look: 1,
					OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "seen in production"}))
				readChild("child-read-after-the-production-pass")
			}
			issueStandsIn(t, pool, child, phase.Done)
			readRoot("root-read-after-the-child")
			if after := issueRecord(t, pool, root); after.Phase != phase.Done {
				stored, err := storedWaitOf(*after)
				if err != nil {
					t.Fatalf("read the stored wait of %s: %v", root, err)
				}
				if len(stored.Beneath) != 0 {
					t.Fatalf("%s's close after %s closed still waits for the issues beneath it: %+v", root, child, stored.Beneath)
				}
			}
		})
	}
}

// toldOfBranch is the reason of every notice to an architect queued on any of keys that names
// branch.
func toldOfBranch(t *testing.T, pool *pgxpool.Pool, branch string, keys ...string) []string {
	t.Helper()
	var told []string
	for _, key := range keys {
		for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindNotice)) {
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindNotice, Issue: key, Payload: row.payload})
			if err != nil {
				t.Fatalf("decode notice row %d of %s: %v", row.id, key, err)
			}
			if notice, ok := payload.(record.Notice); ok && notice.Role == claim.RoleArchitect && strings.Contains(notice.Reason, branch) {
				told = append(told, notice.Reason)
			}
		}
	}
	return told
}
