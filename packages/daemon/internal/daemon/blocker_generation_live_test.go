package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestBlockerMergeNextChangeBeforeFirstStepHoldsDependentLive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		nextChange bool
	}{
		{name: "merged generation releases"},
		{name: "next change holds", nextChange: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newBlockerCutoverLive(t, true)
			blocker, dependent := r.pair(t, "next change", 0)
			hold := r.blocker(t, "holds the blocker's next change", 0)
			r.patchIssue(t, blocker, map[string]any{"blocked_by": []string{hold}})
			r.putPlan(t, blocker)
			const number = 12
			r.bindMerge(t, blocker, number)
			r.tick(t)
			r.wantHeld(t, dependent, blocker)

			ctx := cutoverContext(t)
			shown, err := r.client().IssueRow(ctx, blocker)
			if err != nil {
				t.Fatal(err)
			}
			merged := r.dispatchTime(t)
			r.github.merge(number, merged)
			r.clock.advanceTo(merged)
			issue := record.Issue{Key: blocker, Tree: blocker, Project: r.cfg.Project, Title: shown.Title,
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
				Status: shown.Status, DispatchStatus: shown.Status, Rank: shown.Rank, LastDispatchSeq: shown.LastSeq}
			records := record.NewStore()
			if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, issue, phase.Verifying); err != nil {
					return err
				}
				_, err := records.PutMergeSnapshot(ctx, tx, blocker, record.Merge{
					Repo: "acme/widgets", Number: number, Base: "main", Head: cutoverHead, SHA: cutoverHead, MergedAt: merged,
				})
				return err
			}); err != nil {
				t.Fatalf("record %s verifying its first merge: %v", blocker, err)
			}

			if tc.nextChange {
				// The person's todo starts the next change without releasing the blocker's own wait.
				r.clock.advanceTo(r.dispatchTime(t))
				setDispatchStatus(t, r.base, blocker, "todo")
				r.awaitState(t, blocker+" to begin generation two", func(state api.State) bool {
					i := state.Issues[blocker]
					return i.Generation == 2 && i.Phase == phase.Admitted && i.Slot == nil
				})
			}
			r.tick(t)
			if !tc.nextChange {
				r.wantStarted(t, dependent)
				return
			}
			r.wantHeld(t, dependent, blocker)
			r.wantAcceptance(t, dependent, blocker, "")
			var started bool
			if err := r.st.Pool().QueryRow(ctx, `
				select exists (select 1 from step_starts where issue = $1 and generation = 2 and started_at is not null)
			`, blocker).Scan(&started); err != nil || started {
				t.Fatalf("read local second-generation step starts: started=%t, error=%v", started, err)
			}

			status, body := dispatchAnswerAs(t, r.base, http.MethodGet, "/api/v1/issues/"+blocker+"/steps", nil, asPerson)
			if status != http.StatusOK {
				t.Fatalf("read %s's steps: %d %s", blocker, status, body)
			}
			var steps stepRecordsRead
			if err := json.Unmarshal(body, &steps); err != nil {
				t.Fatal(err)
			}
			var firstMerge bool
			for _, step := range steps.records() {
				if step.Generation == 2 && step.StartedAt != nil {
					t.Fatalf("generation two already started %s; the case no longer exercises a next change with no step", step.ID)
				}
				firstMerge = firstMerge || step.Generation == 1 && step.Kind == "merge" && step.StartedAt != nil
			}
			if !firstMerge {
				t.Fatal("Dispatch has no first-generation merge step")
			}
		})
	}
}

func TestBlockerMergeUsesForeignGenerationObservationBeforeFirstStepLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	ctx := cutoverContext(t)
	const project, repo, number = "FOREIGN", "acme/widgets", 12
	scratchProject(t, r.base, project, repo)
	blocker := createDispatchIssue(t, r.base, "Foreign blocker", map[string]any{
		"project": project, "title": "Foreign blocker", "labels": []string{"legion"}, "force": true,
	}, asSession)
	setDispatchStatus(t, r.base, blocker, "in_progress")
	r.putPlan(t, blocker)
	r.bindMerge(t, blocker, number)
	dependent := r.dependent(t, "foreign generation", []string{blocker})
	merged := r.dispatchTime(t)
	r.github.merge(number, merged)

	r.tick(t)
	r.wantHeld(t, dependent, blocker)

	observedAt := r.dispatchTime(t)
	if _, err := r.dispatchDB.Exec(ctx, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, 'generation', '2'::jsonb, $3)`, project, blocker, observedAt); err != nil {
		t.Fatal(err)
	}
	r.tick(t)
	records := record.NewStoreWithBlockerMerges(r.cfg.Project, 2*r.cfg.ControllerWakeInterval, r.clock.Now)
	read, err := store.ReadOnly(ctx, r.st.Pool(), "read foreign blocker evidence", func(ctx context.Context, tx pgx.Tx) (*record.BlockerMerge, error) {
		local, err := records.Issue(ctx, tx, blocker)
		if err != nil {
			return nil, err
		}
		if local != nil {
			t.Fatalf("foreign blocker has a local issue record: %+v", local)
		}
		rows, err := records.DispatchIssuesOf(ctx, tx, []string{blocker})
		if err != nil {
			return nil, err
		}
		if len(rows) != 1 {
			t.Fatalf("want one mirror row for %s, got %d", blocker, len(rows))
		}
		return rows[0].Merge, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if read == nil || !read.Known || len(read.Generations) != 2 ||
		read.Generations[1].Generation != 2 || !read.Generations[1].StartedAt.Equal(observedAt) {
		t.Fatalf("want generation two from the Dispatch observation at %s, got %+v", observedAt, read)
	}
	if !read.MergedAt(merged) || read.MergedAt(read.ReadAt) {
		t.Fatalf("the first generation should prove a merge before the observation, not after it: %+v", read)
	}
	r.wantHeld(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")

	setDispatchStatus(t, r.base, blocker, "done")
	r.tick(t)
	r.wantStarted(t, dependent)
}

func TestBlockerMergeHoldsAfterAForeignDaemonRollsBackLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	ctx := cutoverContext(t)
	const project, repo, number = "FOREIGN", "acme/widgets", 12
	scratchProject(t, r.base, project, repo)
	blocker := createDispatchIssue(t, r.base, "Foreign blocker", map[string]any{
		"project": project, "title": "Foreign blocker", "labels": []string{"legion"}, "force": true,
	}, asSession)
	setDispatchStatus(t, r.base, blocker, "in_progress")
	r.putPlan(t, blocker)
	r.bindMerge(t, blocker, number)
	r.github.merge(number, r.dispatchTime(t))
	if _, err := r.dispatchDB.Exec(ctx, `
		insert into legion_observations (project, issue_key, field, value, observed_at)
		values ($1, $2, 'generation', '1'::jsonb, $3)`, project, blocker, r.dispatchTime(t)); err != nil {
		t.Fatal(err)
	}

	earlier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/legion/v1/state" {
			http.NotFound(w, req)
			return
		}
		_, _ = fmt.Fprintf(w, `{"daemon":{"project":%q,"stateSeq":1,"stateId":"earlier-store"},
			"settings":{"dispatch_url":%q},"issues":{%q:{"phase":"verifying"}}}`, project, r.base, blocker)
	}))
	t.Cleanup(earlier.Close)
	dispatchCall(t, r.base, http.MethodPut, "/api/v1/projects/"+project+"/legion/daemon", map[string]string{
		"state_url": earlier.URL,
	}, nil)
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, "Dispatch to observe the earlier daemon", func() bool {
		var cleared bool
		err := r.dispatchDB.QueryRow(ctx, `
			select value = 'null'::jsonb from legion_current
			where project = $1 and issue_key = $2 and field = 'generation'`, project, blocker).Scan(&cleared)
		if err != nil {
			t.Fatal(err)
		}
		return cleared
	})
	dependent := r.dependent(t, "foreign rollback", []string{blocker})
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")

	setDispatchStatus(t, r.base, blocker, "done")
	r.tick(t)
	r.wantStarted(t, dependent)
}

func TestBlockerMergeCacheRejectsPreviousLocalGeneration(t *testing.T) {
	t.Parallel()
	ctx := cutoverContext(t)
	st, err := store.Open(ctx, blockersDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const project, blocker, repo = "LEGION", "LEGION-1", "acme/widgets"
	const seq = 7
	readAt := time.Unix(120, 0).UTC()
	now := readAt.Add(time.Second)
	records := record.NewStoreWithBlockerMerges(project, time.Minute, func() time.Time { return now })
	engine := workflow.New(records, workflow.Config{Project: project, Clock: func() time.Time { return now }},
		quietLogger(), workflowtest.Core)
	issue := record.Issue{Key: blocker, Title: blocker, Project: project, Tree: blocker,
		Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: seq}
	earlier := readAt.Add(-time.Minute)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Verifying); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, blocker, record.Merge{
			Repo: repo, Number: 12, Base: "main", Head: cutoverHead, SHA: cutoverHead, MergedAt: readAt,
		}); err != nil {
			return err
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: blocker, Project: project, Seq: seq, Status: record.Carry(issue.Status),
		}); err != nil {
			return err
		}
		return records.PutBlockerMergeReads(ctx, tx, []record.BlockerMerge{{
			Issue: blocker, Seq: seq, ReadAt: readAt, Known: true, Repo: repo, LegionRun: true,
			LocalGeneration: 1, CreatedAt: earlier,
			Plans:  []record.BlockerPlan{{Generation: 1, MadeAt: earlier, Merging: []string{"ship"}, NeedsKnown: true}},
			Merges: []record.BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 12, StartedAt: earlier}},
			Pulls: []record.BlockerPull{{Repo: repo, HeadRepo: repo, Number: 12, Branch: "feature/ship",
				Base: "main", DefaultBranch: "main", State: record.PullRequestMerged, CreatedAt: earlier, ClosedAt: readAt, MergedAt: readAt}},
		}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read := func() *record.BlockerMerge {
			t.Helper()
			rows, err := records.DispatchIssuesOf(ctx, tx, []string{blocker})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Seq != seq {
				t.Fatalf("mirror = %+v, want one row at unchanged sequence %d", rows, seq)
			}
			return rows[0].Merge
		}
		if got := read(); got == nil || !got.MergedAt(now) {
			t.Fatalf("the cached first-generation plan did not prove a merge: %+v", got)
		}
		started, err := engine.StartRequestedChange(ctx, tx, blocker, workflow.Request{
			Requester: record.RequesterPerson, Text: "Change the shipped code.", Person: "operator",
		}, workflow.ChangePlace{})
		if err != nil {
			return err
		}
		if started == nil || started.Generation != 2 {
			t.Fatalf("next change = %+v, want generation 2", started)
		}
		if got := read(); got != nil {
			t.Fatalf("cached first-generation merge remained valid after generation two started: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
