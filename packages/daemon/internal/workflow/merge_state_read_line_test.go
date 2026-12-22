package workflow

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mainCommit is the base commit GitHub's answers in these tests name for main, spelled as GitHub
// spells a commit.
const mainCommit = "4444444444444444444444444444444444444444"

// mergeStateReads is every line of logged that records a read of a pull request's merge state
// (MergeStateReadLine), in the order written.
func mergeStateReads(logged *bytes.Buffer) []map[string]any {
	var reads []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == MergeStateReadLine {
			reads = append(reads, entry)
		}
	}
	return reads
}

// The daemon logs each read of a pull request's merge state the record takes, a clean read
// included, with the pull request, the head GitHub answered for, the base and the base commit
// GitHub's answer names, so the log gives the exact head and base of each read. Taken in turn on one pull request, a clean read and a read that finds a conflict each
// write exactly one line. So does each read the engine drops - one of a head the record has left
// and one older than the read the record holds - since GitHub was read all the same; and a read
// that names no base branch and no base commit logs the record's base and no commit.
func TestEachReadOfAMergeStateIsLoggedWithItsHeadAndBase(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Testing, "testing", record.PullRequest{})
	var logged bytes.Buffer
	engine := readsAfter(0)
	engine.log = slog.New(slog.NewJSONHandler(&logged, nil))
	read := func(head string, mergeable record.Mergeability, state record.MergeState, after time.Duration) intake.PullRequestMergeability {
		return intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", BaseSHA: mainCommit, HeadSHA: head,
			Mergeable: mergeable, MergeState: state, ReadAt: firstConflictRead.Add(after)}
	}
	unnamed := read(conflictHead, record.MergeabilityMergeable, record.MergeStateClean, 3*time.Minute)
	unnamed.Base, unnamed.BaseSHA = "", ""
	for _, step := range []struct {
		name      string
		fact      intake.PullRequestMergeability
		base, sha string
	}{
		{"a clean read", read(conflictHead, record.MergeabilityMergeable, record.MergeStateClean, 0), "main", mainCommit},
		{"a read that finds a conflict", read(conflictHead, record.MergeabilityConflicting, record.MergeStateDirty, time.Minute), "main", mainCommit},
		{"a read of a head the record has left", read(headThree, record.MergeabilityMergeable, record.MergeStateClean, 2*time.Minute), "main", mainCommit},
		{"a read older than the one the record holds", read(conflictHead, record.MergeabilityMergeable, record.MergeStateClean, 30*time.Second), "main", mainCommit},
		{"a read that names no base branch and no base commit", unnamed, "main", ""},
	} {
		logged.Reset()
		applyRefusingNothing(t, pool, engine, step.fact)
		lines := mergeStateReads(&logged)
		if len(lines) != 1 {
			t.Fatalf("%s logged %d lines %q (%v), want exactly one", step.name, len(lines), MergeStateReadLine, lines)
		}
		line := lines[0]
		text, _ := line["readAt"].(string)
		readAt, err := time.Parse(time.RFC3339Nano, text)
		if line["issue"] != "LEGION-208" || line["repo"] != "sjawhar/legion" || line["pullRequest"] != float64(42) ||
			line["head"] != step.fact.HeadSHA || line["recordedHead"] != conflictHead || line["base"] != step.base || line["baseSha"] != step.sha ||
			line["mergeable"] != string(step.fact.Mergeable) || line["mergeState"] != string(step.fact.MergeState) ||
			err != nil || !readAt.Equal(step.fact.ReadAt) {
			t.Fatalf("%s logged %v, want LEGION-208's pull request #42 of sjawhar/legion read at head %s, the record at %s, on base %s at commit %q, %s and %s, read at %s",
				step.name, line, step.fact.HeadSHA, conflictHead, step.base, step.sha, step.fact.Mergeable, step.fact.MergeState, step.fact.ReadAt)
		}
	}
}

func TestAReviewRequestChangeReadsMergeStateForAnApprovingCompletion(t *testing.T) {
	t.Parallel()
	const repo = "sjawhar/legion"
	for _, tc := range []struct {
		name, report, head, verdict string
		decision                    *record.ReviewDecision
		approved                    bool
		conflicting                 bool
		linked                      bool
		want                        bool
	}{
		{name: "a GitHub approval without a completion", approved: true,
			decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: true}},
		{name: "a completion without a report", head: headOne, verdict: "pass", approved: true},
		{name: "a completion without a head", report: "review-1", verdict: "pass", approved: true},
		{name: "a completion without a verdict", report: "review-1", head: headOne, approved: true,
			decision: &record.ReviewDecision{State: "approved", Head: headOne}},
		{name: "a completion asking for changes", report: "review-1", head: headOne, verdict: "fail", approved: true,
			decision: &record.ReviewDecision{State: "approved", Head: headOne}},
		{name: "a completion approving another head", report: "review-1", head: headTwo, verdict: "pass",
			decision: &record.ReviewDecision{State: "approved", Head: headOne}},
		{name: "a completion approving this head", report: "review-1", head: headOne, verdict: "pass", approved: true, want: true,
			decision: &record.ReviewDecision{State: "approved", Head: headOne, Entry: 1}},
		{name: "a completion approving this conflicting head", report: "review-1", head: headOne, verdict: "pass", approved: true, conflicting: true, want: true,
			decision: &record.ReviewDecision{State: "approved", Head: headOne, Entry: 1}},
		{name: "a completion on the task's own pull request does not authorize an unrelated link", report: "review-1",
			head: headOne, verdict: "pass", approved: true, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			pr := recordedPR(t, pool, "LEGION-208")
			if tc.approved {
				pr.Approval = &record.Approval{Yes: true, Head: headOne}
			}
			if tc.conflicting {
				pr.ConflictingHead, pr.Mergeability, pr.MergeState = headOne, record.MergeabilityConflicting, record.MergeStateDirty
			}
			seedPR(t, pool, pr)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewClaim,
				CompletedAt: time.Unix(1, 0).UTC(), HandoffRecord: tc.report, HandoffCommit: tc.head, Verdict: tc.verdict, Decision: tc.decision})
			engine := readsAfter(0)
			var reads []PullRequestKey
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }

			number, head := 42, headOne
			if tc.linked {
				number, head = 77, headTwo
				seedPR(t, pool, record.PullRequest{Issue: "LEGION-208", Repo: repo, Number: number, Branch: "fix/side",
					Base: "main", State: record.PullRequestOpen, HeadSHA: head, MergeState: record.MergeStateBlocked,
					Approval: &record.Approval{Yes: true}, ReviewDecision: &record.ReviewDecision{State: "approved", Head: head}})
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					if err := records.ReplacePullRequestLinks(t.Context(), tx, "LEGION-208", []record.PullRequestLink{{Repo: repo, Number: number}}); err != nil {
						return err
					}
					pr, err := records.PullRequestRowByNumber(t.Context(), tx, repo, number)
					if err == nil && (pr == nil || !pr.Linked || pr.ReviewDecision == nil) {
						t.Fatalf("side pull request must be linked and hold a legacy approval: %+v", pr)
					}
					return err
				})
			}
			applyRefusingNothing(t, pool, engine, intake.PullRequestReviewRequests{Repo: repo, Number: number, HeadSHA: head})

			if !tc.want && len(reads) != 0 || tc.want && (len(reads) != 1 || reads[0] != (PullRequestKey{Repo: repo, Number: 42})) {
				t.Fatalf("merge-state reads = %v, want one for %s#42 only with an approving completion", reads, repo)
			}
		})
	}
}

func TestAReviewRequestChangeReadsMergeStateAfterAMergeOfMain(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "sjawhar/legion"
	for _, tc := range []struct {
		name    string
		newWork bool
	}{
		{name: "a merge of main keeps the review", newWork: false},
		{name: "a new commit resets the approval", newWork: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedMergeStateRound(t, pool, record.MergeStateBlocked)
			pr := recordedPR(t, pool, key)
			pr.Approval = &record.Approval{Yes: true, Head: headOne}
			seedPR(t, pool, pr)
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewClaim,
				CompletedAt: time.Unix(1, 0).UTC(), HandoffRecord: "review-1", HandoffCommit: headOne, Verdict: "pass",
				Decision: &record.ReviewDecision{State: "approved", Head: headOne, Entry: 1}})
			engine := readsAfter(time.Hour)
			var reads []PullRequestKey
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
			applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{
				Repo: repo, Number: 42, Branch: pr.Branch, Base: "main", Before: headOne, HeadSHA: headTwo,
				Commits: &intake.HeadCommits{From: headOne, To: headTwo, NewWork: tc.newWork},
			})
			moved := recordedPR(t, pool, key)
			if moved.HeadSHA != headTwo || moved.Approval == nil || moved.Approval.Yes == tc.newWork {
				t.Fatalf("synchronize left head %s, approval %+v; want %s and approval yes=%t", moved.HeadSHA, moved.Approval, headTwo, !tc.newWork)
			}
			if !tc.newWork {
				if row := phaseRowOf(t, pool, claim.RoleReviewer); row.HandoffCommit != headOne || row.Verdict != "pass" {
					t.Fatalf("merge of main replaced the reviewer's completed report: %+v", row)
				}
			}
			for _, fact := range []intake.Fact{
				intake.PullRequestReviewRequests{Repo: repo, Number: 42, HeadSHA: headTwo},
				intake.PullRequestChecks{Repo: repo, Number: 42, HeadSHA: headTwo, Generation: 1, Snapshot: "settled",
					CheckRuns: []record.AttemptRun{{Name: "unit tests", ID: 2, Conclusion: record.RunSucceeded}}},
			} {
				reads = nil
				applyRefusingNothing(t, pool, engine, fact)
				want := 1
				if tc.newWork {
					want = 0
				}
				if len(reads) != want || want == 1 && reads[0] != (PullRequestKey{Repo: repo, Number: 42}) {
					t.Fatalf("%T queued %v, want %d reads of %s#42", fact, reads, want, repo)
				}
			}
		})
	}
}
