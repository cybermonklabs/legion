package blockers

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestBlockedByRequiresCurrentPlannedMerges(t *testing.T) {
	t.Parallel()
	const repo, branch, key = "acme/widgets", "legion/CODE-1", "CODE-1"
	created := time.Unix(100, 0).UTC()
	at := created.Add(20 * time.Second)
	readAt := at.Add(time.Minute)
	good := record.BlockerPull{Repo: repo, Number: 1, Attributed: true, HeadRepo: repo, Branch: branch,
		Base: "main", DefaultBranch: "main", State: record.PullRequestMerged, CreatedAt: created, MergedAt: at, ClosedAt: at}
	cases := []struct {
		name string
		edit func(*Row)
		hold bool
	}{
		{name: "all planned merges on main"},
		{name: "missing merge step", hold: true, edit: func(row *Row) { row.Merge.Merges = nil }},
		{name: "plan needs not recorded", hold: true, edit: func(row *Row) { row.Merge.Plans[0].NeedsKnown = false }},
		{name: "Legion blocker without a plan", hold: true, edit: func(row *Row) {
			row.Merge.LegionRun, row.Merge.Plans = true, nil
		}},
		{name: "next change on the old issue branch", hold: true, edit: func(row *Row) {
			row.Merge.Plans = append(row.Merge.Plans, record.BlockerPlan{
				Generation: 2, MadeAt: at.Add(time.Second), Merging: []string{"one"}, NeedsKnown: true,
			})
		}},
		{name: "missing merge evidence", hold: true, edit: func(row *Row) { row.Merge = nil }},
		{name: "unknown possible match", hold: true, edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{Repo: repo})
		}},
		{name: "wrong base", hold: true, edit: func(row *Row) { row.Merge.Pulls[0].Base = "release" }},
		{name: "fork", hold: true, edit: func(row *Row) { row.Merge.Pulls[0].HeadRepo = "example/widgets" }},
		{name: "merge is bound to another repository", hold: true, edit: func(row *Row) {
			row.Merge.Pulls[0].Repo, row.Merge.Pulls[0].HeadRepo, row.Merge.Merges[0].Repo = "acme/other", "acme/other", "acme/other"
		}},
		{name: "renamed repository", edit: func(row *Row) {
			row.Merge.Partner = "acme/renamed"
			row.Merge.Pulls[0].Repo, row.Merge.Pulls[0].HeadRepo = row.Merge.Partner, row.Merge.Partner
		}},
		{name: "unread history", hold: true, edit: func(row *Row) { row.Merge.Known = false }},
		{name: "before reopen", hold: true, edit: func(row *Row) { row.Merge.Reopened = []time.Time{at.Add(time.Second)} }},
		{name: "evidence newer than the mirror", edit: func(row *Row) { row.Merge.Seq++ }},
		{name: "evidence older than the mirror", hold: true, edit: func(row *Row) { row.Seq++ }},
		{name: "open pull on planned branch", hold: true, edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{
				Repo: repo, HeadRepo: repo, Branch: branch, State: record.PullRequestOpen, CreatedAt: at,
			})
		}},
		{name: "unrelated open pull", edit: func(row *Row) {
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{
				Repo: repo, HeadRepo: repo, Branch: "feature/other", State: record.PullRequestOpen, CreatedAt: at,
			})
		}},
		{name: "first of two merges", hold: true, edit: func(row *Row) {
			row.Merge.Plans[0].Merging = append(row.Merge.Plans[0].Merging, "two")
		}},
		{name: "both planned merges", edit: func(row *Row) {
			row.Merge.Plans[0].Merging = append(row.Merge.Plans[0].Merging, "two")
			row.Merge.Merges = append(row.Merge.Merges, record.BlockerTaskMerge{
				Generation: 1, Task: "two", Repo: repo, Number: 2, StartedAt: created,
			})
			second := good
			second.Number, second.Branch = 2, "feature/two"
			row.Merge.Pulls = append(row.Merge.Pulls, second)
		}},
		{name: "closed without a pull request", edit: func(row *Row) { row.Status, row.Merge = "done", nil }},
		{name: "unplanned blocker merges in another repository", edit: func(row *Row) {
			row.Merge.Plans = nil
			row.Merge.Pulls[0].Repo, row.Merge.Pulls[0].HeadRepo = "acme/other", "acme/other"
		}},
		{name: "unplanned blocker has another open pull", hold: true, edit: func(row *Row) {
			row.Merge.Plans = nil
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{
				Repo: "acme/other", HeadRepo: "acme/other", Branch: "feature/open", State: record.PullRequestOpen,
				Base: "main", DefaultBranch: "main", Attributed: true, CreatedAt: at,
			})
		}},
		{name: "unplanned blocker has an open fork pull", hold: true, edit: func(row *Row) {
			row.Merge.Plans = nil
			row.Merge.Pulls = append(row.Merge.Pulls, record.BlockerPull{Repo: repo, HeadRepo: "fork/widgets",
				Branch: "feature/open", Base: "main", DefaultBranch: "main", State: record.PullRequestOpen,
				Attributed: true, CreatedAt: at})
		}},
		{name: "unplanned blocker was created after the merge", hold: true, edit: func(row *Row) {
			row.Merge.Plans, row.Merge.CreatedAt = nil, at.Add(time.Second)
		}},
		{name: "unplanned merge without attribution", hold: true, edit: func(row *Row) {
			row.Merge.Plans, row.Merge.Pulls[0].Attributed = nil, false
		}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			row := Row{Status: "verifying", Seq: 12, Merge: &record.BlockerMerge{
				Seq: 12, ReadAt: readAt, Repo: repo, CreatedAt: created, Known: true, Pulls: []record.BlockerPull{good},
				Plans:  []record.BlockerPlan{{Generation: 1, MadeAt: created, Merging: []string{"one"}, NeedsKnown: true}},
				Merges: []record.BlockerTaskMerge{{Generation: 1, Task: "one", Repo: repo, Number: 1, StartedAt: created}},
			}}
			if tt.edit != nil {
				tt.edit(&row)
			}
			const dependent = "CODE-2"
			wait := Unfinished(map[string]Row{key: row, dependent: {Blockers: []string{key}}}, dependent)
			if (len(wait) != 0) != tt.hold {
				t.Fatalf("Unfinished = %v, hold = %t", wait, tt.hold)
			}
		})
	}
}

func TestStartedGenerationKeepsItsMergedInputAfterReopen(t *testing.T) {
	t.Parallel()
	const blocker, dependent = "CODE-1", "CODE-2"
	issue := record.Issue{Key: dependent, Tree: dependent, Phase: phase.Implementing}
	rule := record.MainRule
	rule.LinkWaitGivesBack = false
	facts := record.LineFacts{Rule: rule}
	for _, accepted := range []string{"", "done", "merge"} {
		t.Run("acceptance="+accepted, func(t *testing.T) {
			row := Row{Blockers: []string{blocker}}
			if accepted != "" {
				row.Accepted = map[string]string{blocker: accepted}
			}
			rows := map[string]Row{blocker: {Status: "in_progress", Seq: 3}, dependent: row}
			var want []string
			if accepted == "" {
				want = []string{blocker}
			}
			if got := UnfinishedStarted(rows, dependent); !slices.Equal(got, want) {
				t.Fatalf("started issue waits on %v, want %v", got, want)
			}
			if got := KeptWaits(rows, issue, facts); !slices.Equal(got, want) {
				t.Fatalf("KeptWaits = %v, want %v", got, want)
			}
			if got := Unfinished(rows, dependent); !slices.Equal(got, []string{blocker}) {
				t.Fatalf("unstarted issue waits on %v, want %s", got, blocker)
			}
		})
	}
}

func TestProvisionalAcceptanceSurvivesUntilACurrentReadDecides(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const blocker, dependent = "LEGION-1", "LEGION-2"
	const repo = "acme/widgets"
	at := time.Unix(100, 0).UTC()
	var now time.Time
	records := record.NewStoreWithBlockerMerges(testProject, time.Hour, func() time.Time { return now })
	for i, tc := range []struct {
		name     string
		known    bool
		merged   bool
		lateLink bool
		want     string
	}{
		{name: "merged before reopen", known: true, merged: true, want: "merge"},
		{name: "reopened without a merge", known: true},
		{name: "unread after reopening", want: "done"},
		{name: "linked after the window closed", known: true, merged: true, lateLink: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mergedAt := at.Add(time.Duration(i) * time.Hour)
			reopened := mergedAt.Add(time.Minute)
			now = reopened.Add(time.Second)
			issue := record.Issue{Key: dependent, Tree: dependent, Project: testProject, Title: dependent,
				Status: "in_progress", Phase: phase.Implementing, Generation: uint64(i + 1),
				HandedOver: true, Repo: repo, DefaultBranch: "main", GitHubRepo: repo}
			inTx(t, pool, func(tx pgx.Tx) {
				acceptanceScenario(t, ctx, tx, records, issue, blocker, now,
					mergedAt, reopened, tc.known, tc.merged, tc.lateLink, tc.want)
			})
		})
	}
}

func TestProvisionalAcceptanceEndsWhenBlockerMirrorRowIsMissing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	const blocker, dependent = "LEGION-1", "LEGION-2"
	now := time.Unix(100, 0).UTC()
	store := record.NewStoreWithBlockerMerges(testProject, time.Hour, func() time.Time { return now })
	issue := record.Issue{Key: dependent, Tree: dependent, Project: testProject, Title: dependent,
		Status: "in_progress", Phase: phase.Implementing, Generation: 1,
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	issues, slots := []record.Issue{issue}, []record.Slot{{Issue: dependent}}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		load := func() map[string]Row {
			t.Helper()
			rows, err := Load(ctx, tx, store, testProject, []string{dependent})
			check(err)
			return rows
		}
		check(recordtest.WriteIssue(ctx, tx, store, issue))
		check(store.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: dependent, Project: testProject,
			Seq: 1, Status: record.Carry(issue.Status), Blockers: record.Carry([]string{blocker})}))
		check(store.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: testProject,
			Seq: 1, Status: record.Carry(record.DoneStatus)}))
		check(AcceptMerges(ctx, tx, store, load(), issue))
		for _, pass := range []struct {
			name      string
			missing   bool
			wantKind  string
			wantWaits []string
		}{
			{name: "blocker still done", wantKind: "done"},
			{name: "blocker row missing", missing: true, wantWaits: []string{blocker}},
		} {
			if pass.missing {
				_, err := tx.Exec(ctx, `delete from dispatch_issues where key = $1`, blocker)
				check(err)
			}
			rows := load()
			if _, present := rows[blocker]; present == pass.missing {
				t.Fatalf("%s: blocker row present = %t", pass.name, present)
			}
			if got := rows[dependent].Accepted[blocker]; got != "done" {
				t.Fatalf("%s: acceptance before the pass = %q, want done", pass.name, got)
			}
			changed, err := AcceptStartedMerges(ctx, tx, store, rows, issues, slots, record.LineFacts{}, now)
			check(err)
			if got := UnfinishedStarted(rows, dependent); !slices.Equal(got, pass.wantWaits) {
				t.Errorf("%s: started waits = %v, want %v", pass.name, got, pass.wantWaits)
			}
			if got := load()[dependent].Accepted[blocker]; got != pass.wantKind {
				t.Errorf("%s: stored acceptance = %q, want %q", pass.name, got, pass.wantKind)
			}
			if changed != pass.missing {
				t.Errorf("%s: acceptance changed = %t, want %t", pass.name, changed, pass.missing)
			}
		}
	})
}

func TestProvisionalAcceptanceLapsesWhenReadsStayUnread(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		evidence record.BlockerMerge
	}{
		{name: "transport failure"},
		{name: "unobserved foreign generation", evidence: record.BlockerMerge{Known: true, LegionRun: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testProvisionalAcceptanceLapses(t, tc.evidence)
		})
	}
}

func testProvisionalAcceptanceLapses(t *testing.T, evidence record.BlockerMerge) {
	t.Helper()
	ctx := t.Context()
	pool := migratedPool(t)
	const blocker, dependent = "LEGION-1", "LEGION-2"
	const maxAge = time.Hour
	start := time.Unix(100, 0).UTC()
	now := start
	evidence.Issue = blocker
	evidence.Dependents = []record.BlockerDependent{{Key: dependent, LinkedAt: start}}
	records := record.NewStoreWithBlockerMerges(testProject, maxAge, func() time.Time { return now })
	issue := record.Issue{Key: dependent, Tree: dependent, Project: testProject, Title: dependent,
		Status: "in_progress", Phase: phase.Implementing, Generation: 1,
		HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	mirror := func(tx pgx.Tx, seq int64, status string) {
		t.Helper()
		check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: testProject,
			Seq: seq, Status: record.Carry(status)}))
	}
	inTx(t, pool, func(tx pgx.Tx) {
		check(recordtest.WriteIssue(ctx, tx, records, issue))
		check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: dependent, Project: testProject,
			Seq: 1, Status: record.Carry(issue.Status), Blockers: record.Carry([]string{blocker})}))
		mirror(tx, 1, record.DoneStatus)
		rows, err := Load(ctx, tx, records, testProject, []string{dependent})
		check(err)
		check(AcceptMerges(ctx, tx, records, rows, issue))
	})

	firstOpen := start.Add(3 * maxAge)
	skipped := start.Add(maxAge)
	reclosed := firstOpen.Add(maxAge / 2)
	lastOpen := firstOpen.Add(2 * maxAge)
	for _, pass := range []struct {
		name    string
		at      time.Time
		seq     int64
		status  string
		skipped bool
		wait    bool
	}{
		{"first skipped tick", skipped, 2, "in_progress", true, false},
		{"more than one age bound of skips", skipped.Add(maxAge + time.Second), 2, "in_progress", true, false},
		{"first attempted read, not the acceptance time", firstOpen, 2, "in_progress", false, false},
		{"back to done resets the bound", reclosed, 3, record.DoneStatus, false, false},
		{"another reopen starts a new bound", lastOpen, 4, "in_progress", false, false},
		{"repeated failures do not restart the bound", lastOpen.Add(maxAge / 2), 4, "in_progress", false, false},
		{"still held at the bound", lastOpen.Add(maxAge), 4, "in_progress", false, false},
		{"past the bound gives back the slot", lastOpen.Add(maxAge + time.Second), 4, "in_progress", false, true},
	} {
		t.Run(pass.name, func(t *testing.T) {
			now = pass.at
			inTx(t, pool, func(tx pgx.Tx) {
				mirror(tx, pass.seq, pass.status)
				if !pass.skipped {
					evidence.Seq, evidence.ReadAt = pass.seq, now
					check(records.PutBlockerMergeReads(ctx, tx, []record.BlockerMerge{evidence}))
				}
				load := func() map[string]Row {
					t.Helper()
					rows, err := Load(ctx, tx, records, testProject, []string{dependent})
					check(err)
					return rows
				}
				issues, slots := []record.Issue{issue}, []record.Slot{{Issue: dependent}}
				rows := load()
				if pass.wait {
					changed, err := AcceptStartedMerges(ctx, tx, record.NewStore(), rows, issues, slots, record.LineFacts{}, now)
					check(err)
					if changed || load()[dependent].Accepted[blocker] != "done" {
						t.Fatal("the switch-off pass lapsed the acceptance")
					}
				}
				changed, err := AcceptStartedMerges(ctx, tx, records, rows, issues, slots, record.LineFacts{}, now)
				check(err)
				if changed != pass.wait {
					t.Errorf("pass changed the acceptance: %t, want %t", changed, pass.wait)
				}
				wantKind := "done"
				var wantWait []string
				if pass.wait {
					wantKind, wantWait = "", []string{blocker}
				}
				if waits := UnfinishedStarted(rows, dependent); !slices.Equal(waits, wantWait) {
					t.Errorf("started wait = %v, want %v", waits, wantWait)
				}
				if kind := load()[dependent].Accepted[blocker]; kind != wantKind {
					t.Errorf("stored acceptance = %q, want %q", kind, wantKind)
				}
			})
		})
	}
}

func acceptanceScenario(t *testing.T, ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue,
	blocker string, readAt, mergedAt, reopened time.Time, known, merged, lateLink bool, want string,
) {
	t.Helper()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(recordtest.WriteIssue(ctx, tx, store, issue))
	check(store.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: issue.Project,
		Seq: int64(issue.Generation), Status: record.Carry(issue.Status), Blockers: record.Carry([]string{blocker})}))
	putBlocker := func(offset int64, status string) {
		t.Helper()
		check(store.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: issue.Project,
			Seq: int64(issue.Generation)*3 + offset, Status: record.Carry(status)}))
	}
	load := func() map[string]Row {
		t.Helper()
		rows, err := Load(ctx, tx, store, issue.Project, []string{issue.Key})
		check(err)
		return rows
	}
	putBlocker(0, record.DoneStatus)
	rows := load()
	if got := rows[issue.Key].Accepted[blocker]; got != "" {
		t.Fatalf("new generation sees acceptance %q", got)
	}
	off := record.NewStore()
	check(AcceptMerges(ctx, tx, off, rows, issue))
	if got := rows[issue.Key].Accepted; got != nil {
		t.Fatalf("switch off altered rows: %v", got)
	}
	if got := load()[issue.Key].Accepted[blocker]; got != "" {
		t.Fatalf("switch off wrote acceptance %q", got)
	}
	check(AcceptMerges(ctx, tx, store, rows, issue))
	if got := rows[issue.Key].Accepted[blocker]; got != "done" {
		t.Fatalf("admission before any merge read recorded %q, want provisional done", got)
	}
	putBlocker(1, "in_progress")
	rows = load()
	if waits := UnfinishedStarted(rows, issue.Key); len(waits) != 0 {
		t.Fatalf("started issue lost the provisional before a read: %v", waits)
	}
	issues, slots := []record.Issue{issue}, []record.Slot{{Issue: issue.Key}}
	changed, err := AcceptStartedMerges(ctx, tx, store, rows, issues, slots, record.LineFacts{}, readAt)
	check(err)
	if changed {
		t.Fatal("a provisional acceptance changed before there was a current read")
	}
	linkedAt := mergedAt.Add(-time.Second)
	if lateLink {
		linkedAt = reopened.Add(time.Second)
	}
	evidence := record.BlockerMerge{Issue: blocker, Seq: rows[blocker].Seq, Known: known, Repo: issue.Repo,
		ReadAt: readAt, CreatedAt: linkedAt.Add(-time.Hour), Reopened: []time.Time{reopened},
		Dependents: []record.BlockerDependent{{Key: issue.Key, LinkedAt: linkedAt}}}
	if merged {
		evidence.Pulls = []record.BlockerPull{{Repo: issue.Repo, HeadRepo: issue.Repo, Number: 1,
			Branch: "feature/one", Base: "main", DefaultBranch: "main", State: record.PullRequestMerged,
			Attributed: true, CreatedAt: mergedAt.Add(-time.Minute), MergedAt: mergedAt, ClosedAt: mergedAt}}
	}
	check(store.PutBlockerMergeReads(ctx, tx, []record.BlockerMerge{evidence}))
	rows = load()
	changed, err = AcceptStartedMerges(ctx, tx, off, rows, issues, slots, record.LineFacts{}, readAt)
	check(err)
	if changed || rows[issue.Key].Accepted[blocker] != "done" || load()[issue.Key].Accepted[blocker] != "done" {
		t.Fatal("switch off decided a provisional acceptance")
	}
	changed, err = AcceptStartedMerges(ctx, tx, store, rows, issues, slots, record.LineFacts{}, readAt)
	check(err)
	if changed != (want != "done") {
		t.Errorf("AcceptStartedMerges wrote = %t, want %t", changed, want != "done")
	}
	if got := rows[issue.Key].Accepted[blocker]; got != want {
		t.Errorf("acceptance in memory = %q, want %q", got, want)
	}
	rows = load()
	if got := rows[issue.Key].Accepted[blocker]; got != want {
		t.Errorf("stored acceptance = %q, want %q", got, want)
	}
	if got := UnfinishedStarted(rows, issue.Key); (len(got) != 0) != (want == "") {
		t.Errorf("started waits = %v with acceptance %q", got, want)
	}
	if got := Unfinished(rows, issue.Key); !slices.Equal(got, []string{blocker}) {
		t.Errorf("unstarted waits = %v, want %s after reopen", got, blocker)
	}
}

func TestStartedWaitUsesOnlyWindowsSinceTheLink(t *testing.T) {
	t.Parallel()
	const repo, blocker, dependent = "acme/widgets", "LEGION-1", "LEGION-2"
	at := time.Unix(120, 0).UTC()
	reopened := at.Add(time.Minute)
	merge := &record.BlockerMerge{Seq: 3, ReadAt: reopened.Add(time.Second), Known: true, Repo: repo,
		CreatedAt: at.Add(-time.Hour), Reopened: []time.Time{reopened},
		Pulls: []record.BlockerPull{{Number: 1, Attributed: true, Repo: repo, HeadRepo: repo, Branch: "feature/one",
			Base: "main", DefaultBranch: "main", State: record.PullRequestMerged, CreatedAt: at.Add(-time.Second),
			MergedAt: at, ClosedAt: at}}}
	rows := map[string]Row{
		blocker:   {Status: "in_progress", Seq: 3, Merge: merge},
		dependent: {Blockers: []string{blocker}},
	}
	for _, tc := range []struct {
		name string
		link []record.BlockerDependent
		hold bool
	}{
		{name: "linked during window", link: []record.BlockerDependent{{Key: dependent, LinkedAt: at}}},
		{name: "linked after window", link: []record.BlockerDependent{{Key: dependent, LinkedAt: reopened}}, hold: true},
		{name: "link not read", hold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merge.Dependents = tc.link
			if got := UnfinishedStarted(rows, dependent); (len(got) > 0) != tc.hold {
				t.Fatalf("UnfinishedStarted = %v, hold = %t", got, tc.hold)
			}
		})
	}
}

func TestJudgeLineDropsThePriorGenerationsCachedAcceptance(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), migratedPool(t)
	const repo, blocker, dependent = "acme/widgets", "LEGION-1", "LEGION-2"
	now := time.Unix(200, 0).UTC()
	records := record.NewStoreWithBlockerMerges(testProject, time.Minute, func() time.Time { return now })
	inTx(t, pool, func(tx pgx.Tx) {
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		issue := record.Issue{Key: dependent, Project: testProject, Tree: dependent, Title: dependent,
			Generation: 1, Status: "in_progress", Phase: phase.Implementing, HandedOver: true, Repo: repo,
			GitHubRepo: repo, DefaultBranch: "main"}
		check(recordtest.WriteIssue(ctx, tx, records, issue))
		check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: blocker, Project: testProject,
			Seq: 1, Status: record.Carry("in_progress")}))
		check(records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: dependent, Project: testProject,
			Seq: 1, Status: record.Carry(issue.Status), Blockers: record.Carry([]string{blocker})}))
		_, err := records.AcceptBlockerMerges(ctx, tx, issue.Key, issue.Generation, "merge", []string{blocker})
		check(err)

		slots := []record.Slot{{Issue: dependent, AdmittedAt: now}}
		facts := record.LineFacts{}
		rows, judged, _, _, err := JudgeLine(ctx, tx, records, testProject, []record.Issue{issue}, slots, facts, nil, now)
		check(err)
		if rows[dependent].Accepted[blocker] != "merge" || len(judged.Waits[dependent].Issues) != 0 {
			t.Fatalf("the accepted generation waits on %v with mirror row %+v", judged.Waits[dependent].Issues, rows[dependent])
		}
		issue.Generation++
		check(recordtest.WriteIssue(ctx, tx, records, issue))
		rows, judged, _, _, err = JudgeLine(ctx, tx, records, testProject, []record.Issue{issue}, slots, facts, rows, now)
		check(err)
		if got := judged.Waits[dependent].Issues; rows[dependent].Accepted != nil || !slices.Equal(got, []string{blocker}) {
			t.Fatalf("the new generation waits on %v with mirror row %+v, want %s and no acceptance", got, rows[dependent], blocker)
		}
	})
}
