package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func mergeAnswerWithRepository(t *testing.T, id int64, at time.Time) pullAnswer {
	t.Helper()
	baseRepo := map[string]any{"full_name": "acme/widgets"}
	if id > 0 {
		baseRepo["id"] = id
	}
	body, err := json.Marshal(map[string]any{
		"number": 86, "state": "closed", "merged": true, "merged_at": at, "merge_commit_sha": "merged-code",
		"updated_at": at, "body": "Dispatch: CAPTURE-1",
		"base": map[string]any{"ref": "main", "sha": answeredBase, "repo": baseRepo},
		"head": map[string]any{"ref": "legion/CAPTURE-1", "sha": "code", "repo": map[string]any{"id": 123, "full_name": "acme/widgets"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return pullAnswer{body: string(body)}
}

func requireMergeRepositoryIDs(t *testing.T, pool *store.Pool, issue, repo string, number int, wantPull, wantMerge *int64) {
	t.Helper()
	var pullID, mergeID *int64
	if err := pool.QueryRow(t.Context(), `select p.repository_id, i.merge_repository_id
		from pull_requests p join issues i on i.key = p.issue
		where i.key = $1 and p.repo = $2 and p.number = $3 and p.state = 'merged' and i.merge_number = p.number`,
		issue, repo, number).Scan(&pullID, &mergeID); err != nil {
		t.Fatalf("read the pull request and merge snapshot of %s, %s#%d: %v", issue, repo, number, err)
	}
	if !reflect.DeepEqual(pullID, wantPull) {
		t.Errorf("%s#%d pull request repository ID = %s, want %s", repo, number, printedRepoID(pullID), printedRepoID(wantPull))
	}
	if !reflect.DeepEqual(mergeID, wantMerge) {
		t.Errorf("%s merge snapshot repository ID = %s, want %s", issue, printedRepoID(mergeID), printedRepoID(wantMerge))
	}
	pr := linkedRow(t, pool, repo, number)
	snapshot := readIssue(t, pool, issue).Merge
	if pr == nil {
		t.Fatalf("read %s#%d through the pull request scanner: no row", repo, number)
	}
	if wantPull != nil && pr.MergeSnapshot().RepositoryID != *wantPull || wantPull == nil && pr.MergeSnapshot().RepositoryID != 0 {
		t.Errorf("%s#%d repository ID through MergeSnapshot = %d, want %s", repo, number, pr.RepositoryID, printedRepoID(wantPull))
	}
	if wantMerge != nil && snapshot.RepositoryID != *wantMerge || wantMerge == nil && snapshot.RepositoryID != 0 {
		t.Errorf("%s repository ID through the issue scanner = %d, want %s", issue, snapshot.RepositoryID, printedRepoID(wantMerge))
	}
}

func printedRepoID(id *int64) string {
	if id == nil {
		return "NULL"
	}
	return fmt.Sprint(*id)
}

func TestMergeRepositoryIdentity(t *testing.T) {
	t.Parallel()
	const issue, repo, number = "CAPTURE-1", "acme/widgets", 86
	mergedAt := captureHeadUpdated.Add(time.Minute)
	first, second := int64(710), int64(973)
	for _, reader := range []string{"webhook", "per-issue", "ladder", "queue", "conflict", "linked"} {
		t.Run(reader, func(t *testing.T) {
			t.Parallel()
			answer := mergeAnswerWithRepository(t, first, mergedAt)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			switch reader {
			case "webhook":
				js := workflowJetStream(t, workflowNATS(t))
				consumers, err := intake.OpenConsumers(t.Context(), js, rig.pool, intake.ConsumerSpec{
					Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse(repo)},
					AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(),
					ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "merge repository ID webhook"),
					ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "merge repository ID webhook"),
				})
				if err != nil {
					t.Fatal(err)
				}
				run, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() { done <- consumers.Run(run, rig.w.handlers...) }()
				t.Cleanup(func() {
					cancel()
					if err := testwait.Receive(t, "merge webhook intake to stop", done); err != nil {
						t.Error(err)
					}
					consumers.Close()
				})
				const event = "merge-repository-identity"
				publishDaemonGrantEnvelope(t, js, "notifications.github.acme.widgets.pr.86", "github", event, fmt.Sprintf(
					`{"kind":"pr","action":"closed","repo":"acme/widgets","number":"86","head_ref":"legion/CAPTURE-1",
					"head_repo":"acme/widgets","head_sha":"code","base_ref":"main","merged":"true","merge_commit_sha":"merged-code",
					"merged_at":%q,"base_repository_id":"710","repository_id":"123"}`, mergedAt.Format(time.RFC3339)))
				testwait.Eventually(t, "merge webhook to be applied", func() bool {
					applied, err := intake.Applied(t.Context(), rig.pool, "github", []string{event})
					return err == nil && applied[event]
				})
			case "queue":
				if err := rig.runner.mergeQueueRead(t.Context(), record.OutboxRow{ID: 123, Issue: issue},
					record.MergeQueueRead{Repo: repo, Number: number, Head: "code"}); err != nil {
					t.Fatal(err)
				}
			case "linked":
				seedLinks(t, rig.pool, issue, []record.PullRequestLink{{Issue: issue, Repo: repo, Number: number}})
				read, err := rig.w.readLink(t.Context(), issue, repo, number, func(context.Context, ghrepo.Repository) (string, error) { return "", nil })
				if err != nil {
					t.Fatal(err)
				}
				applyFact(t, rig.pool, "outbox", read.eventID, read.fact, rig.w.handlers...)
			default:
				if reader == "conflict" {
					rig.firstRead(t, time.Now().UTC().Add(-3*time.Minute).Truncate(time.Microsecond))
				}
				if err := readObservationReader(t.Context(), rig, reader); err != nil {
					t.Fatal(err)
				}
			}
			assertObservedMerge(t, rig.pool, "code", mergedAt)
			requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, &first, &first)
		})
	}
	t.Run("closed issue REST recovery", testMergeRepositoryIdentityRecovery)

	t.Run("reused spelling does not reidentify the issue snapshot", func(t *testing.T) {
		t.Parallel()
		unknown := mergeAnswerWithRepository(t, 0, mergedAt.Add(time.Minute))
		answers := []pullAnswer{mergeAnswerWithRepository(t, first, mergedAt), mergeAnswerWithRepository(t, second, mergedAt), unknown}
		rig := newReadRig(t, seedObservationMerge, func(read int32) pullAnswer { return answers[read-1] })
		_, open := capturePhase(t, rig.pool)
		if ok, err := rig.w.confirmReportedMerge(t.Context(), *open, "code", "merged-code"); !ok || err != nil {
			t.Fatalf("confirm repository 710: %t, %v", ok, err)
		}
		requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, &first, &first)
		before := readIssue(t, rig.pool, issue)
		beforePull := linkedRow(t, rig.pool, repo, number).MergeSnapshot()
		var originalEffects string
		if err := rig.pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(o) order by id)::text, '[]') from outbox o where issue = $1`, issue).Scan(&originalEffects); err != nil {
			t.Fatal(err)
		}
		if ok, err := rig.w.confirmReportedMerge(t.Context(), *open, "code", "merged-code"); !ok || err != nil {
			t.Fatalf("confirm repository 973: %t, %v", ok, err)
		}
		requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, &first, &first)
		pull := linkedRow(t, rig.pool, repo, number)
		want := beforePull
		want.RepositoryID = second
		if got := pull.ReobservedMerge; got == nil || got.Number != want.Number || got.Head != want.Head || got.SHA != want.SHA ||
			got.Base != want.Base || got.Repo != want.Repo || got.RepositoryID != want.RepositoryID || !got.MergedAt.Equal(want.MergedAt) {
			t.Fatalf("reobserved merge = %+v, want %+v", got, want)
		}
		if got := pull.MergeSnapshot(); got != beforePull {
			t.Fatalf("the pull's original merge changed: %+v -> %+v", beforePull, got)
		}
		history := record.MergeHistoryRow{}
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			history, err = record.NewStore().MergeHistoryOf(ctx, tx, issue)
			return err
		}); err != nil || history.Evidence.Merge != before.Merge {
			t.Fatalf("existing merge selection returned %+v, %v; want %+v", history.Evidence.Merge, err, before.Merge)
		}
		var effects string
		if err := rig.pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(o) order by id)::text, '[]') from outbox o where issue = $1`, issue).Scan(&effects); err != nil || effects != originalEffects {
			t.Fatalf("the observation changed queued work: %v", err)
		}
		after := readIssue(t, rig.pool, issue)
		if before.Merge != after.Merge || before.Phase != after.Phase {
			t.Fatalf("second observation changed the issue: (%+v, %s) -> (%+v, %s)", before.Merge, before.Phase, after.Merge, after.Phase)
		}
		if _, err := rig.w.readRecordedPullRequest(t.Context(), *open); err != nil {
			t.Fatal(err)
		}
		pull = linkedRow(t, rig.pool, repo, number)
		if got := pull.ReobservedMerge; got == nil || got.RepositoryID != 0 || !got.MergedAt.Equal(mergedAt.Add(time.Minute)) {
			t.Fatalf("the replacement without an ID = %+v; want the newer time with an unknown ID", got)
		}
		requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, &first, &first)
	})

	t.Run("reobservation under the old name after the row moved", func(t *testing.T) {
		t.Parallel()
		answers := []pullAnswer{mergeAnswerWithRepository(t, first, mergedAt), mergeAnswerWithRepository(t, second, mergedAt)}
		rig := newReadRig(t, seedObservationMerge, func(read int32) pullAnswer { return answers[read-1] })
		_, old := capturePhase(t, rig.pool)
		readCapture(t, rig.w)
		const renamed = "acme/renamed"
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := record.RenameIssueRepository(ctx, tx, issue, repo, renamed)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		requireMergeRepositoryIDs(t, rig.pool, issue, renamed, number, &first, &first)
		rig.w.engineUnder(record.NewStore(), ghrepo.MustRenames(ghrepo.MustRename(repo, renamed)))
		before := rig.logs.String()
		_, err := rig.w.readRecordedPullRequest(t.Context(), *old)
		after := rig.logs.String()
		stored := linkedRow(t, rig.pool, renamed, number)
		if got := stored.ReobservedMerge; err != nil || got == nil || got.Repo != repo ||
			got.Number != number || got.SHA != "merged-code" || got.RepositoryID != second {
			t.Fatalf("old-name observation on stored %s#%d = %+v, error %v, new log %q; want %s#%d at merged-code with ID %d",
				renamed, number, got, err, strings.TrimPrefix(after, before), repo, number, second)
		}
		t.Logf("stored %s#%d retains ID %d; old-name observation %s#%d records ID %d",
			renamed, number, stored.RepositoryID, stored.ReobservedMerge.Repo, stored.ReobservedMerge.Number, stored.ReobservedMerge.RepositoryID)
		requireMergeRepositoryIDs(t, rig.pool, issue, renamed, number, &first, &first)
		if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			reobservation := *stored.ReobservedMerge
			records := record.NewStore()
			if err := records.ReplacePullRequestMergeObservation(ctx, tx, issue, renamed, reobservation); err != nil {
				return fmt.Errorf("repeat the same observation: %w", err)
			}
			err := records.ReplacePullRequestMergeObservation(ctx, tx, issue, "acme/missing", reobservation)
			if err == nil || !strings.Contains(err.Error(), "under acme/missing is missing") {
				return fmt.Errorf("a missing stored row returned %v; want a missing-row error", err)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})

	for _, mode := range []string{"old writer", "current writer without an ID"} {
		t.Run(mode+" cannot leave a stale ID", func(t *testing.T) {
			t.Parallel()
			answer := mergeAnswerWithRepository(t, first, mergedAt)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			readCapture(t, rig.w)
			requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, &first, &first)
			records := record.NewStore()
			for _, id := range []int64{first, 0} {
				if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					if id == 0 && mode == "old writer" {
						if _, err := tx.Exec(ctx, `update issues set merge_number = merge_number, merge_head = merge_head,
							merge_sha = merge_sha, merge_base = merge_base, merge_repo = merge_repo, merged_at = merged_at where key = $1`, issue); err != nil {
							return err
						}
						_, err := tx.Exec(ctx, `update pull_requests set state = state, head_sha = head_sha,
							base = base, merge_sha = merge_sha, merged_at = merged_at where issue = $1 and repo = $2 and number = $3`, issue, repo, number)
						return err
					}
					pr, err := records.PullRequestByNumber(ctx, tx, repo, number)
					if err != nil || pr == nil {
						return fmt.Errorf("read merge to replace: %v", err)
					}
					pr.MergedAt = pr.MergedAt.Add(time.Minute)
					pr.RepositoryID = id
					if err := records.PutPullRequest(ctx, tx, *pr); err != nil {
						return err
					}
					written, err := records.PutMergeSnapshot(ctx, tx, issue, pr.MergeSnapshot())
					if err != nil || !written {
						return fmt.Errorf("replace issue merge: written %t: %v", written, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				var want *int64
				if id != 0 {
					want = &id
				}
				requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, want, want)
			}
		})
	}

	for _, tc := range []struct {
		name string
		id   *int64
	}{
		{name: "legacy NULL stays unknown after rename and re-observation"},
		{name: "known ID survives rename", id: &first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var original int64
			if tc.id != nil {
				original = *tc.id
			}
			answer := mergeAnswerWithRepository(t, original, mergedAt)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return answer })
			readCapture(t, rig.w)
			requireMergeRepositoryIDs(t, rig.pool, issue, repo, number, tc.id, tc.id)
			const renamed = "acme/renamed"
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := record.RenameIssueRepository(ctx, tx, issue, repo, renamed)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			requireMergeRepositoryIDs(t, rig.pool, issue, renamed, number, tc.id, tc.id)
			var reply githubPullRequest
			if err := json.Unmarshal([]byte(mergeAnswerWithRepository(t, first, mergedAt).body), &reply); err != nil {
				t.Fatal(err)
			}
			reply.Base.Repo.FullName = renamed
			pr := linkedRow(t, rig.pool, renamed, number)
			if err := rig.w.recordReadMerge(t.Context(), *pr, reply, "merge-read-after-rename"); err != nil {
				t.Fatal(err)
			}
			requireMergeRepositoryIDs(t, rig.pool, issue, renamed, number, tc.id, tc.id)
		})
	}
}
