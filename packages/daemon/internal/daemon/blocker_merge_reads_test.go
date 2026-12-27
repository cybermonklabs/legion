package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestForeignBlockerReleasesItsWaiterByTheRecordedMergeTasks(t *testing.T) {
	t.Parallel()
	const dependent, repo, number = "CAPTURE-50", "acme/widgets", 12
	for _, tc := range []struct {
		name, mergeField, mergedTask string
		wantSlot                     bool
	}{
		{"recorded producer merge releases the waiter", `,"merging_tasks":["build"]`, "build", true},
		{"omitted list keeps the waiter blocked after the producer merges", "", "build", false},
		{"omitted list falls back to the legacy merge task", "", "check", true},
		{"empty list does not fall back to the legacy merge task", `,"merging_tasks":[]`, "check", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, pool := t.Context(), isolatedOutboxPool(t)
			at := time.Now().UTC().Truncate(time.Microsecond)
			started := at.Add(-time.Second)
			blocker := dispatch.Issue{Key: foreignBlocker, Project: foreignProject, Status: "in_progress",
				LastSeq: 5, LinksKnown: true, HandedOver: true, ResolvedRepo: repo}
			client := &tickDispatch{issues: map[string]dispatch.Issue{foreignBlocker: blocker}}
			now := func() time.Time { return at }
			records := record.NewStoreWithBlockerMerges("CAPTURE", time.Minute, now)
			w := tickRuntimeWithStore(t, pool, client, "CAPTURE", records)
			w.now = now

			var planned dispatch.BlockerPlan
			raw := fmt.Sprintf(`{"generation":1,"made_at":%q,"tasks":[
				{"id":"build","needs":[]},{"id":"check","needs":["build"]}
			]%s}`, started.Format(time.RFC3339Nano), tc.mergeField)
			if err := json.Unmarshal([]byte(raw), &planned); err != nil {
				t.Fatal(err)
			}
			w.blockerEvidence = func(context.Context, string) (dispatch.BlockerEvidence, error) {
				return dispatch.BlockerEvidence{
					Issue: blocker, CreatedAt: started, GenerationObserved: true,
					Plans:  []dispatch.BlockerPlan{planned},
					Merges: []dispatch.BlockerMerge{{Generation: 1, Task: tc.mergedTask, Repo: repo, Number: number, StartedAt: started}},
				}, nil
			}
			github := &cutoverGitHub{t: t, pulls: make(map[int]githubrest.PullRequest)}
			github.open(number, foreignBlocker, started)
			w.tokens = roleTokens{}
			w.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: github.serveHTTP})
			w.defaultBranches = newDefaultBranches(w.tokens, nil, w.githubAPI, defaultBranchTTL, now)

			seedWaitingRoot(t, pool, dependent, "A")
			seedTickMirror(t, pool, dependent, "todo", 1, foreignBlocker)
			seedForeignMirror(t, pool, foreignBlocker, "in_progress", blocker.LastSeq)
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{dependent}, nil)
			w.applyControllerTick(ctx, at)
			if slots := tickSlotted(t, pool); len(slots) != 0 {
				t.Fatalf("slots before the pull request merged = %v, want no slot", slots)
			}

			github.merge(number, at)
			at = at.Add(time.Second)
			seedFixtureRank(t, pool, "CAPTURE", nil, []string{dependent}, nil)
			w.applyControllerTick(ctx, at)
			rows, err := store.ReadOnly(ctx, pool, "read foreign blocker merge evidence", func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
				return records.DispatchIssuesOf(ctx, tx, []string{foreignBlocker})
			})
			if err != nil || len(rows) != 1 || rows[0].Key != foreignBlocker {
				t.Fatalf("read %s's mirror row = %+v, %v, want one blocker row", foreignBlocker, rows, err)
			}
			read := rows[0].Merge
			if read == nil || !read.Known || !read.ReadAt.Equal(at) || !slices.ContainsFunc(read.Pulls, func(pull record.BlockerPull) bool {
				return pull.Number == number && pull.State == record.PullRequestMerged
			}) {
				t.Fatalf("recorded blocker evidence = %+v, want %s's merged pull request read on the second tick", read, tc.mergedTask)
			}
			var want []string
			if tc.wantSlot {
				want = []string{dependent}
			}
			if slots := tickSlotted(t, pool); !slices.Equal(slots, want) {
				t.Errorf("slots after %s's pull request merged = %v, want %v; blocker plan = %+v", tc.mergedTask, slots, want, read.Plans)
			}
		})
	}
}

func TestBlockerMergeReadsShareOneTickDeadline(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	const maxAge = 2 * time.Minute
	now := time.Unix(1000, 0).UTC()
	records := record.NewStoreWithBlockerMerges("CODE", maxAge, func() time.Time { return now })
	keys := []string{"CODE-1", "CODE-2", "CODE-3", "CODE-4"}
	blockers := make(map[string][]string, len(keys))
	for _, key := range keys {
		blockers[key] = nil
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
				Key: key, Project: "CODE", Seq: 1, Status: record.Carry("in_progress"),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	load := func(keys []string) []record.DispatchIssueRow {
		t.Helper()
		rows, err := store.ReadOnly(ctx, pool, "read blocker observations", func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
			return records.DispatchIssuesOf(ctx, tx, keys)
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	save := func(reads []record.BlockerMerge) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutBlockerMergeReads(ctx, tx, reads)
		}); err != nil {
			t.Fatal(err)
		}
	}
	prior := record.BlockerMerge{Issue: "CODE-4", Seq: 1, ReadAt: now.Add(-time.Second), Known: true}
	save([]record.BlockerMerge{prior})

	scan := func(wantKeys, wantStored []string) {
		t.Helper()
		order, err := store.ReadOnly(ctx, pool, "order the tick's blocker reads", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return records.BlockerMergeReadOrder(ctx, tx, keys)
		})
		if err != nil {
			t.Fatal(err)
		}
		var reads []record.BlockerMerge
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var attempted []string
			w := workflowRuntime{
				log: quietLogger(),
				now: func() time.Time { return now.Add(time.Since(start)) },
				blockerEvidence: func(ctx context.Context, key string) (dispatch.BlockerEvidence, error) {
					attempted = append(attempted, key)
					if key == "CODE-3" || key == "CODE-4" {
						return dispatch.BlockerEvidence{Issue: dispatch.Issue{Key: key, Project: "CODE", LastSeq: 1, HandedOver: true}}, nil
					}
					<-ctx.Done()
					return dispatch.BlockerEvidence{}, ctx.Err()
				},
			}
			reads = w.readBlockerMerges(t.Context(), order, blockers, func(dispatch.Issue) {})
			if elapsed := time.Since(start); elapsed != time.Minute {
				t.Errorf("scan took %s, want one minute for the tick", elapsed)
			}
			if !slices.Equal(attempted, wantKeys) {
				t.Errorf("attempted %v, want %v", attempted, wantKeys)
			}
			var stored []string
			for _, read := range reads {
				stored = append(stored, read.Issue)
			}
			if !slices.Equal(stored, wantStored) {
				t.Errorf("observations for %v, want %v; a tick deadline must not save an observation", stored, wantStored)
			}
		})
		save(reads)
	}

	scan([]string{"CODE-1", "CODE-2"}, []string{"CODE-1"})
	now = now.Add(time.Minute)
	if rows := load([]string{"CODE-2"}); len(rows) != 1 || rows[0].Merge != nil {
		t.Fatalf("blocker cut off by the tick deadline started an unread wait: %+v", rows)
	}
	if rows := load([]string{prior.Issue}); len(rows) != 1 || rows[0].Merge == nil ||
		!rows[0].Merge.Known || !rows[0].Merge.ReadAt.Equal(prior.ReadAt) {
		t.Fatalf("skipped blocker lost its prior observation: %+v", rows)
	}
	scan([]string{"CODE-2", "CODE-3", "CODE-4", "CODE-1"}, []string{"CODE-2", "CODE-3", "CODE-4"})
	now = now.Add(time.Minute)
	rows := load(keys)
	if len(rows) != len(keys) {
		t.Fatalf("read %d mirror rows, want %d", len(rows), len(keys))
	}
	for i, row := range rows {
		if row.Key != keys[i] || row.Merge == nil || row.Merge.Known != (i >= 2) {
			t.Errorf("row %d = %+v, want %s with a recent observation (known = %t)", i, row, keys[i], i >= 2)
		}
	}
	if rows[0].Merge == nil || !rows[0].Merge.ReadAt.Equal(now.Add(-maxAge)) {
		t.Errorf("tick deadline replaced the earlier failed read: %+v", rows[0].Merge)
	}
}

func TestBlockerMergeReadsDistinguishTickDeadlineFromReadFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		budget       time.Duration
		cleanup      time.Duration
		serviceError error
		wantSaved    bool
	}{
		{name: "tick cut off a read", budget: issueRead / 2},
		{name: "Dispatch failed at the tick deadline", budget: issueRead / 2, serviceError: errors.New("Dispatch refused the read"), wantSaved: true},
		{name: "per-read timeout before the tick", budget: blockerMergeReadBudget, cleanup: issueRead, wantSaved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				w := workflowRuntime{
					log: quietLogger(),
					blockerEvidence: func(ctx context.Context, _ string) (dispatch.BlockerEvidence, error) {
						<-ctx.Done()
						time.Sleep(tc.cleanup)
						if tc.serviceError != nil {
							return dispatch.BlockerEvidence{}, tc.serviceError
						}
						return dispatch.BlockerEvidence{}, fmt.Errorf("reading Dispatch: %w", ctx.Err())
					},
				}
				reads := w.readBlockerMerges(ctx, []string{"CODE-1"}, nil, func(dispatch.Issue) {})
				if tc.wantSaved {
					if len(reads) != 1 || reads[0].Known {
						t.Fatalf("read observations = %+v, want one unknown observation", reads)
					}
				} else if len(reads) != 0 {
					t.Fatalf("read observations = %+v, want no observation", reads)
				}
			})
		})
	}
}
