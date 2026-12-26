package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestFirstOverdueNoticeAcrossRepositoryTransfer(t *testing.T) {
	const project, issue, oldRepo, newRepo, finalRepo, checkID = "LEGION", "LEGION-1", "acme/widgets", "acme/gizmos", "acme/tools", "c-transfer"
	const repositoryID, reusedID = 710, 973
	for _, tc := range []struct {
		name, recorded, scope          string
		keep, oldInstalled, redirected bool
		foreign, secondTransfer        bool
		branchOnly, reused             bool
		malformed, untrusted           bool
		want                           int
	}{
		{name: "moved before first read", recorded: newRepo, scope: oldRepo, redirected: true, want: 1},
		{name: "kept workspace", recorded: oldRepo, scope: newRepo, keep: true, redirected: true, want: 1},
		{name: "pair alone", recorded: oldRepo, scope: newRepo, oldInstalled: true},
		{name: "unrelated destination with both Apps installed", recorded: oldRepo, scope: newRepo, keep: true, foreign: true},
		{name: "two transfers in sequence", recorded: finalRepo, scope: newRepo, redirected: true, secondTransfer: true, want: 1},
		{name: "original name after two transfers", recorded: finalRepo, scope: oldRepo, redirected: true, secondTransfer: true, want: 1},
		{name: "row 21 exact name", recorded: finalRepo, scope: finalRepo, redirected: true, secondTransfer: true, branchOnly: true, want: 1},
		{name: "row 21 verified transfer", recorded: finalRepo, scope: newRepo, redirected: true, secondTransfer: true, branchOnly: true, want: 1},
		{name: "unrelated repository reuses the intermediate name", recorded: finalRepo, scope: newRepo, redirected: true, secondTransfer: true, reused: true},
		{name: "malformed identifier does not lose the other check", recorded: finalRepo, scope: finalRepo, redirected: true, secondTransfer: true, branchOnly: true, malformed: true, want: 1},
		{name: "unfilled production identity requires an exact name", recorded: newRepo, scope: oldRepo, redirected: true, untrusted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			merge := record.Merge{Repo: oldRepo, Base: "main", Number: 43, SHA: strings.Repeat("6", 40),
				Head: strings.Repeat("7", 40), MergedAt: now.Add(-25 * time.Hour)}
			wait, err := json.Marshal(record.StoredWait{Entered: merge.MergedAt.Add(time.Minute), EnteredGeneration: 1})
			if err != nil {
				t.Fatal(err)
			}
			r, _ := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			r.supervisor, _ = newOutboxSupervisor(t, "legion", t.TempDir())
			listener := newNoticeListener()
			listener.holds(string(mustClaimToken(t, issue, claim.RoleArchitect)), "ses_architect")
			listener.refuseUnheldRoles()
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			r.notices = notify.New(server.URL, "")
			putOutboxIssue(t, r.pool, r.records, record.Issue{Key: issue, Tree: issue, Project: project,
				Repo: oldRepo, GitHubRepo: oldRepo, DefaultBranch: "main", Title: issue, Generation: 1,
				Rank: "U", Phase: phase.Verifying, Status: "testing", DispatchStatus: "testing", CloseWait: wait})
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				written, err := r.records.PutMergeSnapshot(ctx, tx, issue, merge)
				if err != nil || !written {
					return fmt.Errorf("seed pre-transfer merge: written=%t, err=%v", written, err)
				}
				if tc.untrusted {
					// This second merge is recorded only on a linked pull request.
					const linkedNumber = 44
					if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
						Issue: issue, Linked: true, Repo: oldRepo, Number: linkedNumber, Branch: "fix/linked",
						State: record.PullRequestMerged, Base: "main", HeadSHA: strings.Repeat("8", 40),
						MergeSHA: strings.Repeat("9", 40), MergedAt: merge.MergedAt.Add(-time.Minute),
					}); err != nil {
						return err
					}
					return r.records.ReplacePullRequestLinks(ctx, tx, issue, []record.PullRequestLink{{Repo: oldRepo, Number: linkedNumber}})
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var sourceMerges []record.Merge
			runRename := func(from, to, oldAnswer string, installed, keep bool) {
				t.Helper()
				renames := ghrepo.MustRenames(ghrepo.MustRename(from, to))
				repos := newRepositories(project, renames)
				answerInstalled(repos, from, installed)
				answerInstalled(repos, to, true)
				repos.recordRepository(to, ghbranch.Repository{Name: ghrepo.MustParse(to)})
				names := map[string]string{to: to + "@main"}
				if oldAnswer != "" {
					names[from] = oldAnswer
				}
				github := newNamedGitHub(t, names, repositoryID)
				runtime := &workflowRuntime{repositories: repos, githubAPI: github.url, tokens: &workflowTokenRecorder{}}
				pass := renamePass{pool: r.pool, project: project, renames: renames, transferred: runtime.renameTransfer,
					keep: func(string, []string) string {
						if keep {
							return "kept workspace"
						}
						return ""
					},
					written: func() {}, log: quietLogger()}
				if tc.untrusted {
					if oldAnswer == "301 "+to {
						candidates, err := pass.candidates(ctx, from, []string{issue})
						if err != nil {
							t.Fatal(err)
						}
						for _, candidate := range candidates {
							if candidate.Issue == issue {
								sourceMerges = candidate.Merges
							}
						}
					}
					pass.run(ctx, nil)
					return
				}
				// Supply the trusted merge observation the prerequisite will record.
				toRepo, id, left := pass.transferred(ctx, renames.Pairs()[0])
				if left != "" {
					return
				}
				observed := merge
				observed.Repo, observed.RepositoryID = from, repositoryID
				candidate := record.RenameCandidate{Issue: issue, Merges: []record.Merge{observed}}
				if _, err := pass.write(ctx, candidate, from, toRepo.String(), id, keep); err != nil {
					t.Fatal(err)
				}
			}
			if tc.recorded == newRepo {
				runRename(oldRepo, newRepo, "", false, false)
				if got := readIssue(t, r.pool, issue); got.Merge.Repo != oldRepo {
					t.Fatalf("an unread old name moved the merge to %s; want it kept at %s for a later pass", got.Merge.Repo, oldRepo)
				}
				t.Log("unread old name kept the merge available for retry")
			}
			oldAnswer := oldRepo + "@main"
			if tc.redirected {
				oldAnswer = "301 " + newRepo
			}
			runRename(oldRepo, newRepo, oldAnswer, tc.oldInstalled, tc.keep)
			if tc.secondTransfer {
				if got := readIssue(t, r.pool, issue); got.Merge.Repo != newRepo {
					t.Fatalf("first deployment recorded merge under %s, want %s", got.Merge.Repo, newRepo)
				}
				runRename(newRepo, finalRepo, "301 "+finalRepo, false, false)
			}
			merge.Repo = tc.recorded
			if got := readIssue(t, r.pool, issue); got.Repo != tc.recorded || got.Merge != merge {
				t.Fatalf("record after transfer: repo=%s merge=%+v, want repo=%s merge=%+v", got.Repo, got.Merge, tc.recorded, merge)
			}
			if tc.secondTransfer {
				var evidence []record.CloseCheckMergeRename
				err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					evidence, err = r.records.CloseCheckMergeRenames(ctx, tx, issue)
					return err
				})
				var first, second bool
				for _, row := range evidence {
					if row.Number == 43 && row.SHA == merge.SHA {
						first = first || row.OldRepo == oldRepo && row.NewRepo == newRepo
						second = second || row.OldRepo == newRepo && row.NewRepo == finalRepo
					}
				}
				if err != nil || !first || !second {
					t.Fatalf("both transfers of %s#43 were not recorded: %+v, %v", tc.recorded, evidence, err)
				}
			}
			var pair [2]string
			if tc.recorded == oldRepo {
				pair = [2]string{oldRepo, newRepo}
			}
			const noticeKind = "post-merge-check-overdue"
			wantMerge := tc.recorded + "#43"
			receiptCount := func() int {
				t.Helper()
				var receipts int
				err := r.pool.QueryRow(ctx, `select count(*) from processed_events where source = $1 and event_id in ($2, $3, $4)`,
					noticeKind+":"+project, issue+":"+oldRepo+"#43:"+merge.SHA, issue+":"+newRepo+"#43:"+merge.SHA,
					issue+":"+finalRepo+"#43:"+merge.SHA).Scan(&receipts)
				if err != nil {
					t.Fatal(err)
				}
				return receipts
			}
			if got := receiptCount(); got != 0 {
				t.Fatalf("before the first read: %d receipts, want 0", got)
			}
			var trusted map[string]record.Merge
			if tc.untrusted {
				var evidence []record.CloseCheckMergeRename
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					evidence, err = r.records.CloseCheckMergeRenames(ctx, tx, issue)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				t.Logf("verified rename to %s; close_check_merge_renames readback for %s: %+v", tc.recorded, issue, evidence)
				if len(evidence) != 0 {
					t.Errorf("a merge without a recorded ID wrote transfer evidence: %+v", evidence)
				}
				wantSnapshot := merge
				wantSnapshot.Repo = oldRepo
				if !containsMerge(sourceMerges, wantSnapshot) {
					t.Errorf("rename candidate lacks issue merge %+v: %+v", wantSnapshot, sourceMerges)
				}
				wantLinked := record.Merge{Repo: oldRepo, Number: 44, Base: "main", Head: strings.Repeat("8", 40),
					SHA: strings.Repeat("9", 40), MergedAt: merge.MergedAt.Add(-time.Minute)}
				if !containsMerge(sourceMerges, wantLinked) {
					t.Errorf("rename candidate lacks linked merge %+v: %+v", wantLinked, sourceMerges)
				}
				t.Logf("rename candidate source merges: %+v", sourceMerges)
			} else {
				observed := merge
				observed.RepositoryID = repositoryID
				trusted = map[string]record.Merge{issue: observed}
			}
			type readStage struct {
				name, scope, check, when, branch, commit string
				want                                     int
				repositoryID                             int64
			}
			first := readStage{"first read", tc.scope, checkID, dispatch.CheckAfterMerge, "main", merge.SHA, tc.want, repositoryID}
			if tc.branchOnly {
				first.when, first.branch, first.commit = dispatch.CheckDefaultBranch, "trunk", ""
				if tc.scope == tc.recorded {
					first.repositoryID = 0
				}
			}
			second := first
			second.name = "restarted read"
			if tc.foreign {
				first.when, first.branch, first.commit = dispatch.CheckDefaultBranch, "trunk", ""
				second = readStage{"genuine read", oldRepo, "c-genuine", dispatch.CheckAfterMerge, "main", merge.SHA, 1, repositoryID}
			}
			if tc.untrusted {
				second = readStage{"genuine read", tc.recorded, "c-genuine", dispatch.CheckDefaultBranch, "trunk", "", 1, 0}
			}
			if tc.reused {
				github := newNamedGitHub(t, map[string]string{newRepo: newRepo + "@trunk"}, reusedID)
				var reply struct {
					Name   string `json:"full_name"`
					Branch string `json:"default_branch"`
					ID     int64  `json:"id"`
				}
				client := githubrest.Client{API: githubrest.RepositoryAPI(github.url, ghrepo.MustParse(newRepo))}
				redirected, err := client.GetOnOrigin(ctx, "", &reply)
				if err != nil || redirected || reply.Name != newRepo || reply.Branch != "trunk" || reply.ID != reusedID {
					t.Fatalf("expected a live unrelated repository at %s, got %+v, redirected=%t, err=%v", newRepo, reply, redirected, err)
				}
				t.Logf("live GitHub name %s, default branch %s, repository ID %d (transferred ID %d)", reply.Name, reply.Branch, reply.ID, repositoryID)
				first.check, first.when, first.branch, first.commit, first.repositoryID = "c-reused-name", dispatch.CheckDefaultBranch, reply.Branch, "", reply.ID
				second = readStage{"genuine read", finalRepo, "c-genuine", dispatch.CheckDefaultBranch, "trunk", "", 1, repositoryID}
			}
			for _, stage := range []readStage{first, second} {
				now = now.Add(time.Second)
				block := dispatch.DocumentBlock{Type: "check", ID: stage.check, Text: "The repository responds.",
					Attributes: map[string]string{"ci_repo": stage.scope, "when": stage.when}}
				// Decode the comparison as sent across the Dispatch boundary, including its optional repository ID.
				var basis dispatch.CheckBasis
				if err := json.Unmarshal(fmt.Appendf(nil, `{"kind":"branch","repo":%q,"branch":%q,"merge_commit":%q,"repository_id":%d}`,
					stage.scope, stage.branch, stage.commit, stage.repositoryID), &basis); err != nil {
					t.Fatal(err)
				}
				answer := record.CheckReadAnswer{
					Results: dispatch.IssueResults{Issue: issue, VerificationArtifactID: "verification", Checks: []dispatch.CheckBlock{{
						BlockID: stage.check, ArtifactID: "verification", CIRepo: stage.scope, When: stage.when,
						ApprovedVerificationVersion: 1,
						ComparedWith:                []dispatch.CheckBasis{basis},
						PassStands:                  dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
					}}},
					Approval: &record.CheckApproval{Version: 1, Approved: []dispatch.DocumentBlock{block}, Current: []dispatch.DocumentBlock{block}},
				}
				if tc.malformed {
					const malformedID = "c-malformed"
					// Dispatch returns both approved checks together. Decode the malformed
					// alternate name before the exact-name check in the same response.
					genuine, err := json.Marshal(answer.Results.Checks[0])
					if err != nil {
						t.Fatal(err)
					}
					wire := fmt.Appendf(nil, `{"issue":%q,"verification_artifact_id":"verification","checks":[{
						"block_id":%q,"artifact_id":"verification","ci_repo":%q,"when":"default_branch","approved_verification_version":1,
						"compared_with":[{"kind":"branch","repo":%q,"branch":"trunk","repository_id":""}],
						"pass_stands":{"answer":"no","reason":"no_result"}},%s]}`, issue, malformedID, newRepo, newRepo, genuine)
					if err := json.Unmarshal(wire, &answer.Results); err != nil {
						t.Fatalf("a malformed alternate identifier discarded the genuine check: %v", err)
					}
					other := dispatch.DocumentBlock{Type: "check", ID: malformedID, Text: "Check the former name.",
						Attributes: map[string]string{"ci_repo": newRepo, "when": dispatch.CheckDefaultBranch}}
					answer.Approval.Approved = append(answer.Approval.Approved, other)
					answer.Approval.Current = append(answer.Approval.Current, other)
				}
				overdueReadInput{DSN: r.pool.Config().ConnString(), Project: project, ID: stage.name, WantIssues: []string{issue},
					Now: now, Design: config.DesignGateOff, Answers: map[string]record.CheckReadAnswer{issue: answer}, Rename: pair, TrustedMerges: trusted}.runAndKill(t)
				rows, err := r.listDue(ctx, "", []record.OutboxKind{record.OutboxKindNotice}, now)
				if err != nil {
					t.Fatal(err)
				}
				for _, row := range rows {
					if err := r.runRow(ctx, row); err != nil {
						t.Fatal(err)
					}
				}
				var notices []listenerPublish
				for _, got := range listener.acceptedOn(architectTopic(t, issue)) {
					if got.Message == noticeKind+" on "+issue {
						notices = append(notices, got)
					}
				}
				receipts := receiptCount()
				t.Logf("%s: scope=%s merge=%s receipts=%d accepted=%d", stage.name, stage.scope, wantMerge, receipts, len(notices))
				for _, sent := range notices {
					t.Logf("%s: accepted payload %s", stage.name, sent.Payload)
				}
				if receipts != stage.want || len(notices) != stage.want {
					t.Errorf("%s: got %d receipts and %d accepted notices, want %d of each", stage.name, receipts, len(notices), stage.want)
					continue
				}
				if stage.want != 0 {
					var receipt bool
					err := r.pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = $1 and event_id = $2)`,
						noticeKind+":"+project, issue+":"+wantMerge+":"+merge.SHA).Scan(&receipt)
					if err != nil || !receipt {
						t.Fatalf("%s: exact receipt for %s not written: %t, %v", stage.name, wantMerge, receipt, err)
					}
					sent := notices[0]
					var payload record.Notice
					if err := json.Unmarshal([]byte(sent.Payload), &payload); err != nil {
						t.Fatalf("%s: invalid architect payload: %v", stage.name, err)
					}
					since := now
					if stage.name == "restarted read" {
						since = now.Add(-time.Second)
					}
					wantReason := fmt.Sprintf("Agreed checks of %s still have no pass 24 hours after the merge of %s.\n- %s: no (no_result), since %s.\nRead their results in Dispatch.",
						issue, wantMerge, stage.check, since.Format(time.RFC3339))
					if payload.Kind != noticeKind || payload.Role != claim.RoleArchitect || payload.Reason != wantReason || sent.DedupeKey == "" {
						t.Errorf("%s: got payload %q, want one architect notice with reason %q and a delivery key", stage.name, sent.Payload, wantReason)
					}
				}
			}
		})
	}
}

// Compare the merge time by instant: the pull reader can return a different location.
func containsMerge(merges []record.Merge, want record.Merge) bool {
	return slices.ContainsFunc(merges, func(got record.Merge) bool {
		sameTime := got.MergedAt.Equal(want.MergedAt)
		got.MergedAt = want.MergedAt
		return sameTime && got == want
	})
}
