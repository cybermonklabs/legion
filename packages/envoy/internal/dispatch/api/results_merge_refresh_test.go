package api

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func mergeRefreshParityPair(t *testing.T) *parityPair {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	appKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	return newParityPair(t, appKey)
}

func (s parityScript) answersDetail(number int, detail string) {
	s.pair.each(func(stack *parityStack) {
		stack.github.mu.Lock()
		defer stack.github.mu.Unlock()
		if stack.github.details == nil {
			stack.github.details = map[int]string{}
		}
		stack.github.details[number] = detail
	})
}

// The first head read learns the merge. The later, unreadable detail read must stamp that
// request's current head, not replay the old physical row over it.
func TestAnUnreadableMergeRefreshKeepsTheRequestsLearnedHead(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.issue(t, "RRA", parityAfterMergeCheck+"\n"+parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-time.Hour)
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.database, 91, newHeadCommit, issue, learned)
		if _, err := stack.rig.database.Pool.Exec(context.Background(), `
			update pull_request_heads set event_at = null where repo = $1 and number = 91
		`, parityRepo); err != nil {
			t.Fatalf("make the old open row eventless: %v", err)
		}
	})
	pair.record(t, issue, "k1", headCommit)
	pair.github.answersPulls(func(sha string) string {
		if sha != headCommit {
			return `[]`
		}
		return fmt.Sprintf(`[{"number":91,"title":%q,"body":"","html_url":"https://github.com/%s/pull/91",
			"state":"closed","merged":true,"merged_at":null,"merge_commit_sha":null,
			"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"integration/x"}}]`,
			issue+" the work", parityRepo, headCommit, parityRepo)
	})
	// No detail is scripted, so the real refresh route answers 404 after that successful read-through.
	read := pair.read(t, issue, "learn the merge, then refresh its unreadable detail")
	read.calls(t, parityPull, 1)
	before := checkOf(t, read.writer, "k1")
	if len(before.ComparedWith) != 1 || before.ComparedWith[0].Commit != headCommit || !before.ComparedWith[0].Merged {
		t.Fatalf("the writer's current head is %+v, want the newly learned merged head %s", before.ComparedWith, headCommit)
	}
}

// A rule refresh can move the newest merge to another issue. The subject snapshot and the CI
// derivation must both use the remaining attributed head, including in a read-only request.
func TestMergeRefreshReattributionChangesBothSubjectsAndCI(t *testing.T) {
	t.Parallel()
	pair := mergeRefreshParityPair(t)
	issue := pair.issue(t, "RRB", ciCheckBlock("c1", ciCheckKept))
	other := pair.issue(t, "RRC", parityBeforeMergeCheck)
	learned := pair.clock.now().Add(-2 * time.Hour)
	pair.each(func(stack *parityStack) {
		for number, sha := range map[int]string{5: headCommit, 6: newHeadCommit} {
			storeParityHead(t, stack.rig.database, number, sha, issue, learned)
		}
		if _, err := stack.rig.database.Pool.Exec(context.Background(), `
			update pull_request_heads set state = 'merged', merged_at = null, event_at = null,
				attribution_rule = 0 where repo = $1 and number in (5, 6)
		`, parityRepo); err != nil {
			t.Fatalf("store two legacy merged rows needing a rule refresh: %v", err)
		}
	})
	detail := func(number int, sha, titledIssue, merge string, at time.Time) string {
		return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
			"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,
			"head":{"ref":"legion/work","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}`,
			number, titledIssue+" the work", parityRepo, number, at.Format(time.RFC3339), merge, sha, parityRepo)
	}
	pair.github.answersDetail(5, detail(5, headCommit, issue, mergeCommit, learned.Add(time.Minute)))
	pair.github.answersDetail(6, detail(6, newHeadCommit, other, baseMergeCommit, learned.Add(time.Hour)))
	pair.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"))
	read := pair.read(t, issue, "refresh both legacy merges before choosing a CI subject")
	read.calls(t, parityPull, 2)
	check := checkOf(t, read.writer, "c1")
	if len(check.ComparedWith) != 1 || check.ComparedWith[0].PullRequest == nil || *check.ComparedWith[0].PullRequest != 5 {
		t.Fatalf("comparison retained a reattributed merge: %+v; want only pull request 5", check.ComparedWith)
	}
	if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.PullRequest == nil ||
		*check.PassStands.Subjects[0].Basis.PullRequest != 5 || check.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("subjects and successful CI disagree after reattribution: %+v; want a standing pass at pull request 5", check.PassStands)
	}
}

// TestAFailedMergeTimeRefillNamesThePullRequestsCause: a merged pull request of the issue whose
// time of merge or merge commit the read needs, and whose read again in this read fails, leaves the
// check not known for the failed read of the pull request, never for errNoMergeTime or
// errNoMergeCommit, which say that a read answered and named none.
//
// k1's issue holds two merged pull requests and none open: 51, with its time of merge and a whole
// read's marker, and 62, credited by a commit trailer no whole read proved, with no time of merge.
// The read reads 62 again, and GitHub answers that read 502 at every try, so the read cannot tell
// which of the two merged last. m1, an after_merge check, compares with the branch its issue's one
// merge, 51, merged into, which holds no merge commit, and GitHub answers 51's refresh 502 at every
// try; where the read of 51's row after the refresh fails too, m1 names both. And where the request
// ends before the read again of 62 starts, the read records no refresh of 62, so the order a later
// read of the merges takes reads 62 again and names that read's failure.
func TestAFailedMergeTimeRefillNamesThePullRequestsCause(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	noReadAnswered := func(t *testing.T, lines []map[string]any, logID string) {
		t.Helper()
		for _, line := range lines {
			text, _ := line["error"].(string)
			if line["log_id"] == logID && (strings.Contains(text, errNoMergeTime.Error()) || strings.Contains(text, errNoMergeCommit.Error())) {
				t.Errorf("the read names a cause no read failed with: %v", line)
			}
		}
	}
	t.Run("an unproven merge with no time beside a second merge", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiagnosticsRig(t, appKey, "MRF", nil)
			rig.upload(t, parityBeforeMergeCheck)
			writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
			storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, "merged", unheadedCommit, rig.issue)
			rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)
			read, logID, lines := rig.readLogged(t, caller, "the read whose read again of #62 answers 502")
			wantNotKnown(t, read, "k1")
			wantCause(t, lines, logID, causeWant{dependencyPull, map[string]any{"repo": parityRepo, "number": float64(62)}, "502"})
			noReadAnswered(t, lines, logID)
		})
	})
	merged := map[string]any{"repo": parityRepo, "number": float64(51)}
	for _, row := range []struct {
		name, project string
		// readBack is whether the read of 51's row after the refresh fails.
		readBack bool
	}{
		{name: "an after_merge check whose merge holds no merge commit", project: "MRG"},
		{name: "an after_merge check whose merge holds no merge commit, and the read of its row after the refresh failing", project: "MRJ", readBack: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				failing := &failingStatement{marker: mergedReadBack}
				var configure func(*testServerOptions)
				if row.readBack {
					configure = func(options *testServerOptions) { options.tracer = failing }
				}
				rig := newDiagnosticsRig(t, appKey, row.project, configure)
				rig.upload(t, parityAfterMergeCheck)
				rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
				rig.record(t, "m1's pass on main", "m1", "pass", diagnosticsOnMain)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", "")
				rig.github.answer(parityPull+" of "+parityRepo, discoveryBadGateway)
				read, logID, lines := rig.readLogged(t, caller, "the read whose refresh of #51 answers 502")
				wantNotKnown(t, read, "m1")
				wantCause(t, lines, logID, causeWant{dependencyPull, merged, "502"})
				noReadAnswered(t, lines, logID)
				if row.readBack {
					if failing.failed.Load() == 0 {
						t.Fatal("setup: no read of #51 after its refresh failed")
					}
					wantCause(t, lines, logID, causeWant{dependencyMergedPull, merged, "canceled"})
				}
			})
		})
	}
	t.Run("a read again the request's end passed over", func(t *testing.T) {
		t.Parallel()
		rig := newDiagnosticsRig(t, appKey, "MRH", nil)
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
		storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, "merged", unheadedCommit, rig.issue)
		rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
		// The read of the heads answers after the request ended, as one under way at its end does.
		rig.served.resultsReadContext = func(ctx context.Context, dependency string) context.Context {
			if dependency == dependencyIssueHeads {
				return context.WithoutCancel(ctx)
			}
			return ctx
		}
		ended, end := context.WithCancel(t.Context())
		end()
		reader := newComparisonReader(ended, rig.served, noCommitNamed, slog.New(slog.DiscardHandler))
		reader.resolveUnproven(ended, []displaymodel.CheckBlock{{IssueKey: rig.issue}})
		if learned, filled := reader.fills.refreshed[mergeRowOf(parityRepo, 62)]; filled {
			t.Errorf("the read recorded %+v as its refresh of #62, which the request's end passed over", learned)
		}
		heads, err := reader.attributedHeads(t.Context(), rig.issue)
		if err != nil {
			t.Fatalf("read the issue's heads: %v", err)
		}
		rows := make([]delivery.MergeTime, len(heads))
		for index, head := range heads {
			rows[index] = head.MergeTime()
		}
		before := rig.github.snapshot()
		ordered, causes := rig.served.fillMergeTimes(t.Context(), reader.fills, rows)
		wantAsked(t, rig.github.since(before), parityPull+" of "+parityRepo, 1)
		if ordered {
			t.Errorf("the merges %+v are ordered, want them not, since #62 holds no time", rows)
		}
		if !slices.ContainsFunc(causes, func(cause readCause) bool {
			return cause.key == causeKey{dependency: dependencyPull, repo: parityRepo, number: 62} && strings.Contains(cause.err.Error(), "500")
		}) {
			t.Errorf("the order names %v, want the failed read again of #62 among them", causes)
		}
		for _, cause := range causes {
			if errors.Is(cause.err, errNoMergeTime) {
				t.Errorf("the order names %v, though no read of #62 answered", cause)
			}
		}
	})
}

// mergedReadBack is a part of the text of the statement a read sends to read a merged pull
// request back by its number after its refresh (delivery.MergedPullRequestOf), and of no other
// statement of the read.
const mergedReadBack = "and number = $2 and state = 'merged'"

// TestARefusedMergeRefreshNamesTheRefusedRead: m1, an after_merge check, compares with the branch
// its issue's one merge, 51, merged into, which holds no merge commit, and GitHub answers the
// read's refresh of 51 404. m1 reads not known for the refused read of the pull request, never for
// errNoMergeCommit, which says that a read answered and named no merge commit. Where the read of the
// row after the refresh fails too, m1 names both.
func TestARefusedMergeRefreshNamesTheRefusedRead(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	merged := map[string]any{"repo": parityRepo, "number": float64(51)}
	for _, row := range []struct {
		name, project string
		// readBack is whether the read of the row after the refresh fails.
		readBack bool
	}{
		{name: "the refresh alone fails", project: "MRR"},
		{name: "the read of the row after the refresh fails too", project: "MRS", readBack: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				failing := &failingStatement{marker: mergedReadBack}
				var configure func(*testServerOptions)
				if row.readBack {
					configure = func(options *testServerOptions) { options.tracer = failing }
				}
				rig := newDiagnosticsRig(t, appKey, row.project, configure)
				rig.upload(t, parityAfterMergeCheck)
				rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
				rig.record(t, "m1's pass on main", "m1", "pass", diagnosticsOnMain)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", "")
				read, logID, lines := rig.readLogged(t, caller, "the read whose refresh of #51 GitHub answers 404")
				wantNotKnown(t, read, "m1")
				wantCause(t, lines, logID, causeWant{dependencyPull, merged, delivery.ErrPullRequestNotFound.Error()})
				for _, line := range lines {
					if text, _ := line["error"].(string); line["log_id"] == logID && strings.Contains(text, errNoMergeCommit.Error()) {
						t.Errorf("the read names a merge commit GitHub's answer did not name: %v", line)
					}
				}
				if row.readBack {
					if failing.failed.Load() == 0 {
						t.Fatal("setup: no read of #51 after its refresh failed")
					}
					wantCause(t, lines, logID, causeWant{dependencyMergedPull, merged, "canceled"})
				}
			})
		})
	}
}
