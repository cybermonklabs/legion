package record_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestBlockerMergeUsesThePlanAndStepInForceAtTheMoment(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "feature/one"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := &BlockerMerge{
		Known: true, Repo: repo, CreatedAt: start, ReadAt: at(15),
		Plans: []BlockerPlan{
			{Generation: 1, MadeAt: at(4), NeedsKnown: true, Merging: []string{"first"}},
			{Generation: 1, MadeAt: at(6), NeedsKnown: true, Merging: []string{"replacement"}},
			{Generation: 1, MadeAt: at(7), NeedsKnown: true, Merging: []string{"first"}},
			{Generation: 2, MadeAt: at(9), NeedsKnown: true, Merging: []string{"next"}},
			{Generation: 1, MadeAt: at(14), NeedsKnown: true, Merging: []string{"first"}},
		},
		Merges: []BlockerTaskMerge{
			{Generation: 1, Task: "first", Repo: repo, Number: 1, StartedAt: at(13)},
			{Generation: 1, Task: "first", Repo: repo, Number: 1, StartedAt: at(5)},
			{Generation: 1, Task: "first", Repo: repo, Number: 2, StartedAt: at(8)},
		},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: branch, Base: "main", DefaultBranch: "main",
				State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(3), ClosedAt: at(3)},
			{Repo: repo, Number: 2, HeadRepo: repo, Branch: "feature/replacement", Base: "main", DefaultBranch: "main",
				State: PullRequestOpen, CreatedAt: at(7)},
		},
	}
	for _, c := range []struct {
		name string
		at   int
		want bool
	}{
		{name: "future plan does not apply", at: 3},
		{name: "future step does not apply", at: 4},
		{name: "first step now in force", at: 5, want: true},
		{name: "later version changes the required task", at: 6},
		{name: "another version restores the required task", at: 7, want: true},
		{name: "newest step binds a different pull", at: 8},
		{name: "new generation does not inherit old step", at: 9},
		{name: "later older generation does not displace plan", at: 14},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.at == 3 {
				merge.Merges[1].StartedAt = at(2)
				defer func() { merge.Merges[1].StartedAt = at(5) }()
			}
			if got := merge.MergedAt(at(c.at)); got != c.want {
				t.Fatalf("MergedAt(%d) = %t, want %t", c.at, got, c.want)
			}
		})
	}
	if !merge.MergedSince(at(4)) || merge.MergedSince(at(8)) || merge.MergedSince(at(16)) {
		t.Fatal("the newer plan must preserve the earlier window, but it cannot count for a later link")
	}
}

func TestAnIntermediateMergeDoesNotEndAWholeIssueWait(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	merged := start.Add(time.Second)
	read := merged.Add(time.Second)
	blocker := BlockerMerge{
		Known: true, Repo: repo, CreatedAt: start, ReadAt: read,
		Plans:  []BlockerPlan{{Generation: 1, MadeAt: start, NeedsKnown: true, Merging: []string{"ship"}}},
		Merges: []BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 70, StartedAt: start}},
		Pulls: []BlockerPull{{
			Repo: repo, Number: 70, HeadRepo: repo, Branch: "work/70", Base: "maintenance", DefaultBranch: "main",
			State: PullRequestMerged, Attributed: true, CreatedAt: start, MergedAt: merged, ClosedAt: merged,
		}},
	}
	if blocker.MergedAt(read) || blocker.MergedSince(start) {
		t.Fatal("the task's verified merge into an intermediate branch released a dependent")
	}
	blocker.Pulls[0].Base = "main"
	if !blocker.MergedAt(read) || !blocker.MergedSince(start) {
		t.Fatal("the same task's merge into the required branch did not release a dependent")
	}
}

func TestBlockerMergeWaitsForTheNewGenerationPlan(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := BlockerMerge{
		Known: true, LegionRun: true, Repo: repo, CreatedAt: start, ReadAt: at(10),
		GenerationObserved: true,
		Generations:        []BlockerGeneration{{Generation: 1, StartedAt: at(1)}},
		Plans:              []BlockerPlan{{Generation: 1, MadeAt: at(2), NeedsKnown: true, Merging: []string{"ship"}}},
		Merges:             []BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 1, StartedAt: at(3)}},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
				State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)},
		},
	}
	if !merge.MergedAt(at(9)) {
		t.Fatal("the first generation alone should release")
	}
	merge.Generations = append(merge.Generations, BlockerGeneration{Generation: 2, StartedAt: at(7)})
	if merge.MergedAt(at(7)) || merge.MergedAt(at(9)) {
		t.Fatal("the next generation cannot inherit the old plan while waiting for its own")
	}
	if !merge.MergedSince(at(3)) || merge.MergedSince(at(8)) {
		t.Fatal("a link before the first generation merged can use its window; a link in the next generation cannot")
	}
}

func TestForeignLegionBlockerNeedsAnObservedGeneration(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	step := start.Add(time.Second)
	merged := start.Add(2 * time.Second)
	readAt := start.Add(3 * time.Second)
	merge := BlockerMerge{
		Known: true, LegionRun: true, Repo: repo, CreatedAt: start, ReadAt: readAt,
		Generations: []BlockerGeneration{{Generation: 1, StartedAt: step}},
		Plans:       []BlockerPlan{{Generation: 1, MadeAt: start, NeedsKnown: true, Merging: []string{"ship"}}},
		Merges:      []BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 1, StartedAt: step}},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
				State: PullRequestMerged, CreatedAt: step, MergedAt: merged, ClosedAt: merged},
		},
	}
	if merge.MergedAt(readAt) || merge.MergedSince(start) {
		t.Fatal("a first step cannot tell us a foreign blocker has not started another generation")
	}
	merge.GenerationObserved = true
	if !merge.MergedAt(readAt) || !merge.MergedSince(start) {
		t.Fatal("the observed generation's merged plan should end the wait")
	}
	merge.GenerationObserved, merge.LocalGeneration = false, 1
	if !merge.MergedAt(readAt) {
		t.Fatal("the local generation does not need a Dispatch observation")
	}
}

func TestForeignBlockerGenerationClearPreservesEarlierMergeWindow(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := BlockerMerge{
		Known: true, LegionRun: true, Repo: repo, CreatedAt: start, ReadAt: at(9),
		Reopened:    []time.Time{at(6)},
		Generations: []BlockerGeneration{{Generation: 1, StartedAt: at(1)}},
		Plans:       []BlockerPlan{{Generation: 1, MadeAt: at(2), NeedsKnown: true, Merging: []string{"ship"}}},
		Merges:      []BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 1, StartedAt: at(3)}},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
				State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)},
		},
	}
	if merge.MergedAt(at(4)) || merge.MergedSince(at(1)) {
		t.Fatal("never observed: even the apparent historical merge must hold the wait")
	}
	cleared := at(7)
	if err := json.Unmarshal([]byte(`{"generationClearedAt":"`+cleared.Format(time.RFC3339Nano)+`"}`), &merge); err != nil {
		t.Fatal(err)
	}
	if !merge.MergedSince(at(1)) {
		t.Error("a link before the historical merge must see its window before the clear")
	}

	merge.Reopened = nil
	if !merge.MergedAt(cleared.Add(-time.Nanosecond)) {
		t.Error("the merge must still count immediately before the clear")
	}
	if merge.MergedAt(cleared) || merge.MergedAt(merge.ReadAt) || merge.MergedSince(cleared) {
		t.Error("a merge must not be inferred at or after the clear")
	}
}

func TestUnplannedBlockerMergeNoWindowWhenPullOpenThroughReopen(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := BlockerMerge{
		Known: true, Repo: repo, CreatedAt: start, ReadAt: at(10), Reopened: []time.Time{at(6)},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
				Attributed: true, State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)},
		},
	}
	if !merge.MergedSince(at(1)) {
		t.Fatal("the first pull alone gives a window before the reopen")
	}
	merge.Pulls = append(merge.Pulls, BlockerPull{
		Repo: repo, Number: 2, HeadRepo: repo, Branch: "feature/two", Base: "main", DefaultBranch: "main",
		Attributed: true, State: PullRequestClosed, CreatedAt: at(2), ClosedAt: at(8),
	})
	if merge.MergedSince(at(1)) {
		t.Fatal("a pull closed after the reopen was open throughout the only possible merge window")
	}
}

func TestUnplannedBlockerMergeWaitsForOpenLinkedPull(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := BlockerMerge{
		Known: true, Repo: repo, CreatedAt: start, ReadAt: at(10),
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
				Attributed: true, State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)},
		},
	}
	if !merge.MergedAt(merge.ReadAt) {
		t.Fatal("the first pull alone should release")
	}
	merge.Pulls = append(merge.Pulls, BlockerPull{
		Repo: "acme/tools", Number: 2, HeadRepo: "contributor/tools", Branch: "feature/two",
		Base: "main", DefaultBranch: "main", Attributed: true, State: PullRequestOpen, CreatedAt: at(2),
	})
	if merge.MergedAt(merge.ReadAt) {
		t.Fatal("the linked fork pull from another repository is still open")
	}
}

func TestUnplannedBlockerMergeWithDeletedFork(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merged := BlockerPull{Repo: repo, Number: 1, HeadRepo: repo, Branch: "feature/one", Base: "main", DefaultBranch: "main",
		Attributed: true, State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)}
	deletedFork := BlockerPull{Repo: repo, Number: 2, Branch: "feature/two", Base: "main", DefaultBranch: "main",
		Attributed: true, State: PullRequestClosed, CreatedAt: at(2), ClosedAt: at(6)}
	for _, tc := range []struct {
		name string
		edit func(*BlockerPull)
		want bool
	}{
		{name: "closed unmerged", want: true},
		{name: "closed unmerged without branch details", want: true, edit: func(p *BlockerPull) {
			p.Branch, p.Base, p.DefaultBranch = "", "", ""
		}},
		{name: "still open", edit: func(p *BlockerPull) {
			p.State, p.ClosedAt = PullRequestOpen, time.Time{}
		}},
		{name: "unread state", edit: func(p *BlockerPull) { p.State = "" }},
		{name: "unread creation time", edit: func(p *BlockerPull) { p.CreatedAt = time.Time{} }},
		{name: "unread close time", edit: func(p *BlockerPull) { p.ClosedAt = time.Time{} }},
		{name: "merged without a head repository", edit: func(p *BlockerPull) {
			p.State, p.MergedAt = PullRequestMerged, p.ClosedAt
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := deletedFork
			if tc.edit != nil {
				tc.edit(&pull)
			}
			merge := BlockerMerge{Known: true, Repo: repo, CreatedAt: start, ReadAt: at(10), Pulls: []BlockerPull{merged, pull}}
			if got := merge.MergedAt(merge.ReadAt); got != tc.want {
				t.Errorf("MergedAt = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestBlockerMergeWindowChangesWhenABranchPullCloses(t *testing.T) {
	t.Parallel()
	const repo, branch = "acme/widgets", "feature/one"
	start := time.Unix(100, 0).UTC()
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	merge := &BlockerMerge{
		Known: true, Repo: repo, CreatedAt: start, ReadAt: at(10), Reopened: []time.Time{at(9)},
		Plans:  []BlockerPlan{{Generation: 1, MadeAt: start, NeedsKnown: true, Merging: []string{"first"}}},
		Merges: []BlockerTaskMerge{{Generation: 1, Task: "first", Repo: repo, Number: 1, StartedAt: at(2)}},
		Pulls: []BlockerPull{
			{Repo: repo, Number: 1, HeadRepo: repo, Branch: branch, Base: "main", DefaultBranch: "main",
				State: PullRequestMerged, CreatedAt: at(1), MergedAt: at(4), ClosedAt: at(4)},
			{Repo: repo, Number: 2, HeadRepo: repo, Branch: branch, Base: "main", DefaultBranch: "main",
				State: PullRequestClosed, CreatedAt: at(5), ClosedAt: at(7)},
		},
	}
	for _, c := range []struct {
		at   int
		want bool
	}{{4, true}, {5, false}, {7, true}, {9, false}} {
		if got := merge.MergedAt(at(c.at)); got != c.want {
			t.Errorf("MergedAt(%d) = %t, want %t", c.at, got, c.want)
		}
	}
	if !merge.MergedSince(at(5)) || merge.MergedSince(at(9)) {
		t.Fatal("the pull closing before reopen created a window, but it did not last through reopen")
	}
	merge.ReadAt = at(6)
	if merge.MergedSince(at(5)) {
		t.Fatal("a pull that closed beyond the read's horizon cannot open a window in that read")
	}
}

func TestBlockerMergeStoreFencesReadsAndAcceptances(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	const project, dependent, blocker = "LEGION", "LEGION-21", "LEGION-22"
	at := time.Unix(500, 0).UTC()
	now := at.Add(time.Minute)
	records := NewStoreWithBlockerMerges(project, time.Minute, func() time.Time { return now })
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(dependent)
		issue.Generation = 2
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		mirror := func(seq int64) {
			t.Helper()
			must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: blocker, Project: project,
				Seq: seq, Status: Carry("in_progress")}))
		}
		mirror(1)
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: dependent, Project: project,
			Seq: 1, Status: Carry("in_progress"), Blockers: Carry([]string{blocker})}))
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{Issue: blocker, Seq: 2, ReadAt: at, Known: true}}))
		read := func(store Store, wantRead bool, wantKind string) {
			t.Helper()
			rows, err := store.DispatchIssuesOf(ctx, tx, []string{dependent})
			must(t, err)
			if len(rows) != 2 || rows[0].Key != dependent || rows[1].Key != blocker {
				t.Fatalf("read returned %+v, want dependent and its blocker", rows)
			}
			if evidence := rows[1].Merge; (evidence != nil) != wantRead || evidence != nil && !evidence.ReadAt.Equal(at) {
				t.Errorf("evidence = %+v, want read at %s: %t", evidence, at, wantRead)
			}
			if got := rows[0].Accepted[blocker]; got != wantKind {
				t.Errorf("acceptance = %q, want %q", got, wantKind)
			}
		}
		accept := func(generation uint64, kind string) {
			t.Helper()
			_, err := records.AcceptBlockerMerges(ctx, tx, dependent, generation, kind, []string{blocker})
			must(t, err)
		}
		accept(1, "merge")
		read(records, true, "")
		accept(2, "done")
		read(records, true, "done")
		accept(2, "merge")
		accept(2, "done")
		accept(1, "done")
		_, err := records.ReconcileProvisionalBlockerMerges(ctx, tx, dependent, 2, now, []string{blocker}, nil, nil)
		must(t, err)
		read(records, true, "merge")
		read(NewStore(), false, "")
		now = now.Add(time.Microsecond)
		read(records, false, "merge")
		now = at
		mirror(3)
		read(records, false, "merge")

		now = now.Add(time.Second)
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{Issue: blocker, Seq: 4, ReadAt: now}}))
		ahead, err := records.DispatchIssuesOf(ctx, tx, []string{blocker})
		must(t, err)
		if len(ahead) != 1 || ahead[0].Seq != 3 || ahead[0].Merge == nil || ahead[0].Merge.Seq != 4 || ahead[0].Merge.Known {
			t.Fatalf("want unread evidence at sequence 4 joined to the mirror at sequence 3: %+v", ahead)
		}
		now = now.Add(time.Second)
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{Issue: blocker, Seq: 4, ReadAt: now, Known: true}}))
		now = now.Add(time.Second)
		must(t, records.PutBlockerMergeReads(ctx, tx, []BlockerMerge{{Issue: blocker, ReadAt: now}}))
		rows, err := records.DispatchIssuesOf(ctx, tx, []string{blocker})
		must(t, err)
		if len(rows) != 1 || rows[0].Merge == nil || rows[0].Merge.Known || !rows[0].Merge.ReadAt.Equal(now) {
			t.Fatalf("the unread observation did not invalidate the evidence ahead of the mirror: %+v", rows)
		}
	})
}
