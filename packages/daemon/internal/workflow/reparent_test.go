package workflow

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestARootThatRanIsToldOncePerParentThatItStaysItsOwnTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedLiveRoot(t, pool, "LEGION-208", 0)
	seedLiveRoot(t, pool, "LEGION-300", 1)
	seedAt(t, pool, record.Issue{Key: "LEGION-500", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-500", Project: "LEGION", Title: "a tree of its own", Phase: phase.Done, Generation: 2, Status: "todo",
		DispatchStatus: "todo", HandedOver: true, TakenBack: true, Rank: "Z", LastDispatchSeq: 4}, phase.Done)
	engine := testEngine(config.DesignGateRootIssues, nil)

	reparent := func(id, parent string, seq int64) {
		t.Helper()
		applyMirrored(t, pool, engine, id, intake.DispatchIssue{Key: "LEGION-500", ResolvedRepo: "sjawhar/legion", Seq: seq,
			Type: "issue.updated", Status: "todo", Title: "a tree of its own", Parent: parent, Rank: "Z", HandedOver: true})
	}
	read := func(id string, seed record.ReparentSeed) {
		t.Helper()
		applyMirrored(t, pool, engine, id, intake.ReparentRead{Issue: "LEGION-500", Parent: seed.Parent, Tree: seed.Tree, Ran: seed.Ran})
	}

	reparent("moved-under-208", "LEGION-208", 5)
	seeds := reparentSeeds(t, pool, "LEGION-500")
	if len(seeds) != 1 || seeds[0] != (record.ReparentSeed{Parent: "LEGION-208", Tree: "LEGION-208", Ran: "it carries a run handed over to it as a root of its own"}) {
		t.Fatalf("the re-parent seeds of LEGION-500 = %#v, want one reading LEGION-208 in its own live tree", seeds)
	}
	if got := dispatchMessages(t, pool, "LEGION-500"); len(got) != 0 {
		t.Fatalf("the messages on the re-parented root before the seed's read = %q, want none", got)
	}
	if got := toldParent(t, pool, "LEGION-500"); got != "LEGION-208" {
		t.Fatalf("the parent recorded as told = %q, want LEGION-208", got)
	}
	read("read-208", seeds[0])
	first := dispatchMessages(t, pool, "LEGION-500")
	if len(first) != 1 || !strings.Contains(first[0], "LEGION-208") || !strings.Contains(first[0], "stays a tree of its own") {
		t.Fatalf("the messages on the re-parented root = %q, want one saying it stays its own tree under LEGION-208", first)
	}
	if told := noticeReasons(t, pool, "LEGION-208"); len(told) != 1 || told[0] != first[0] {
		t.Fatalf("the notices to the tree of LEGION-208 = %q, want the one the issue was told", told)
	}

	reparent("edited-under-208", "LEGION-208", 6)
	if again := reparentSeeds(t, pool, "LEGION-500"); len(again) != 1 {
		t.Fatalf("the re-parent seeds after a second event under the same parent = %#v, want the first alone", again)
	}
	if again := dispatchMessages(t, pool, "LEGION-500"); len(again) != 1 {
		t.Fatalf("the messages after a second event under the same parent = %q, want the first alone", again)
	}

	reparent("moved-under-300", "LEGION-300", 7)
	seeds = reparentSeeds(t, pool, "LEGION-500")
	if len(seeds) != 2 || seeds[1].Parent != "LEGION-300" || seeds[1].Tree != "LEGION-300" {
		t.Fatalf("the re-parent seeds after the move under LEGION-300 = %#v, want a second reading LEGION-300", seeds)
	}
	read("read-208-late", seeds[0])
	read("read-300", seeds[1])
	if moved := dispatchMessages(t, pool, "LEGION-500"); len(moved) != 2 || !strings.Contains(moved[1], "LEGION-300") {
		t.Fatalf("the messages after the move under LEGION-300 = %q, want a second naming LEGION-300", moved)
	}
	if told := noticeReasons(t, pool, "LEGION-300"); len(told) != 1 {
		t.Fatalf("the notices to the tree of LEGION-300 = %q, want one", told)
	}
	if told := noticeReasons(t, pool, "LEGION-208"); len(told) != 1 {
		t.Fatalf("the notices to the tree of LEGION-208 = %q, want the first alone", told)
	}
	if got := toldParent(t, pool, "LEGION-500"); got != "LEGION-300" {
		t.Fatalf("the parent recorded as told = %q, want LEGION-300", got)
	}
	if got := treeOf(t, pool, "LEGION-500"); got != "LEGION-500" {
		t.Fatalf("the re-parented root is recorded in the tree of %s, want its own", got)
	}

	reparent("moved-under-no-issue", "", 8)
	if got := toldParent(t, pool, "LEGION-500"); got != "" {
		t.Fatalf("the parent recorded as told after the unlink = %q, want none", got)
	}
	reparent("moved-under-300-again", "LEGION-300", 9)
	if seeds = reparentSeeds(t, pool, "LEGION-500"); len(seeds) != 3 || seeds[2].Parent != "LEGION-300" {
		t.Fatalf("the re-parent seeds after an unlink and a second move under LEGION-300 = %#v, want a third reading LEGION-300", seeds)
	}
}

func TestAReparentReadNamesR1sPathOnlyWhereItIsOpen(t *testing.T) {
	t.Parallel()
	const ran = "it ran as a tree of its own"
	stays := "LEGION-500 is now a child of LEGION-208 in Dispatch, and it stays a tree of its own in Legion: " + ran +
		", so the tree of LEGION-208 cannot take it in and no architect of that tree can release it."
	today := stays + " It runs under its own architect, and its work reaches the tree of LEGION-208 only through that tree's own issues."
	path := stays + " It runs under its own architect. LEGION-208 carries the legion label and marks requirement blocks in its primary document. " +
		"A person's approval of that document stands for its version 7, which is its latest version. So the architect of LEGION-500 can write it as a view on LEGION-208. " +
		"Then that architect can register the design gate of LEGION-500 on that approval, with no approval of its own, " +
		"with register_gate's basis."
	for _, tc := range []struct {
		name     string
		version  int
		accepted bool
		want     string
	}{
		{"a parent R1's path is open on", 7, false, path},
		{"a parent R1's path is closed on", 0, false, today},
		{"a parent the record shows accepted", 7, true, today},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedLiveRoot(t, pool, "LEGION-208", 0)
			if tc.accepted {
				seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: "LEGION-208", Project: "LEGION", Title: "LEGION-208", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U"}, phase.Merging)
			}
			seedAt(t, pool, record.Issue{Key: "LEGION-500", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: "LEGION-500", Project: "LEGION", Title: "a tree of its own", Phase: phase.Done, Generation: 2, Status: "todo",
				DispatchStatus: "todo", HandedOver: true, TakenBack: true, Rank: "Z", LastDispatchSeq: 4, ToldParent: "LEGION-208"}, phase.Done)

			applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "read", intake.ReparentRead{Issue: "LEGION-500", Parent: "LEGION-208",
				Tree: "LEGION-208", Ran: ran, BasisVersion: tc.version})

			if got := dispatchMessages(t, pool, "LEGION-500"); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the messages on LEGION-500 = %q, want one reading %q", got, tc.want)
			}
			if got := noticeReasons(t, pool, "LEGION-208"); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("the notices to the tree of LEGION-208 = %q, want one reading %q", got, tc.want)
			}
		})
	}
}

func TestARootThatNeverRanIsToldNothingWhenItIsReparented(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedLiveRoot(t, pool, "LEGION-208", 0)
	seedIssue(t, pool, record.Issue{Key: "LEGION-501", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-501", Project: "LEGION", Title: "a root waiting for a slot", Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "Z", LastDispatchSeq: 4})

	applyMirrored(t, pool, testEngine(config.DesignGateRootIssues, nil), "moved", intake.DispatchIssue{
		Key: "LEGION-501", ResolvedRepo: "sjawhar/legion", Seq: 5, Type: "issue.updated", Status: "todo",
		Title: "a root waiting for a slot", Parent: "LEGION-208", Rank: "Z", HandedOver: true})

	if got := dispatchMessages(t, pool, "LEGION-501"); len(got) != 0 {
		t.Fatalf("the messages on a queued root a person re-parented = %q, want none: the release adopts it", got)
	}
	if got := reparentSeeds(t, pool, "LEGION-501"); len(got) != 0 {
		t.Fatalf("the re-parent seeds of a queued root a person re-parented = %#v, want none: the release adopts it", got)
	}
	if got := toldParent(t, pool, "LEGION-501"); got != "" {
		t.Fatalf("the parent recorded as told = %q, want none", got)
	}
}

func TestANewParentOfARootWritesTheParentAlone(t *testing.T) {
	t.Parallel()
	const ran = "it carries a run handed over to it as a root of its own"
	ranRoot := record.Issue{Key: "LEGION-500", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-500", Project: "LEGION", Title: "a tree of its own", Phase: phase.Done, Generation: 2, Status: "todo",
		DispatchStatus: "todo", HandedOver: true, TakenBack: true, Rank: "Z", LastDispatchSeq: 4, Priority: record.P1}
	queuedRoot := record.Issue{Key: "LEGION-501", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-501", Project: "LEGION", Title: "a root waiting for a slot", Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "Z", LastDispatchSeq: 4}
	member := record.Issue{Key: "LEGION-502", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "a member of a live tree", Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "Y", LastDispatchSeq: 4, Parent: record.ParentOf("LEGION-208"),
		Ancestry: []string{"LEGION-208"}}
	type read struct {
		id   string
		fact intake.DispatchIssue
	}
	for _, tc := range []struct {
		name     string
		seed     record.Issue
		at       phase.Phase
		reads    []read
		parent   string
		ancestry []string
		told     string
		seeds    []record.ReparentSeed
	}{
		{"a root that ran, linked under a live tree, read twice", ranRoot, phase.Done, []read{
			{"link", intake.DispatchIssue{Key: "LEGION-500", Parent: "LEGION-208", Ancestry: []string{"LEGION-208"}, Seq: 6}},
			{"link-again", intake.DispatchIssue{Key: "LEGION-500", Parent: "LEGION-208", Ancestry: []string{"LEGION-208"}, Seq: 7}},
		}, "LEGION-208", nil, "LEGION-208", []record.ReparentSeed{{Parent: "LEGION-208", Tree: "LEGION-208", Ran: ran}}},
		{"a queued root, linked", queuedRoot, phase.Admitted, []read{
			{"link", intake.DispatchIssue{Key: "LEGION-501", Parent: "LEGION-208", Ancestry: []string{"LEGION-208"}, Seq: 5}},
		}, "LEGION-208", []string{"LEGION-208"}, "", nil},
		{"a queued root, linked and unlinked", queuedRoot, phase.Admitted, []read{
			{"link", intake.DispatchIssue{Key: "LEGION-501", Parent: "LEGION-208", Ancestry: []string{"LEGION-208"}, Seq: 5}},
			{"unlink", intake.DispatchIssue{Key: "LEGION-501", Seq: 6}},
		}, "", nil, "", nil},
		{"a queued root, read older than its record", queuedRoot, phase.Admitted, []read{
			{"older", intake.DispatchIssue{Key: "LEGION-501", Parent: "LEGION-208", Ancestry: []string{"LEGION-208"}, Seq: 3}},
		}, "", nil, "", nil},
		{"a member of a tree", member, phase.Admitted, []read{
			{"moved", intake.DispatchIssue{Key: "LEGION-502", Parent: "LEGION-300", Ancestry: []string{"LEGION-300"}, Seq: 9}},
		}, "LEGION-208", []string{"LEGION-208"}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedLiveRoot(t, pool, "LEGION-208", 0)
			seedLiveRoot(t, pool, "LEGION-300", 1)
			if tc.at == phase.Done {
				seedAt(t, pool, tc.seed, tc.at)
			} else {
				seedIssue(t, pool, tc.seed)
			}
			before := storedIssue(t, pool, tc.seed.Key)
			engine := testEngine(config.DesignGateRootIssues, nil)
			for _, r := range tc.reads {
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
					return engine.ReparentRoot(ctx, tx, r.fact)
				}); err != nil {
					t.Fatalf("%s: %v", r.id, err)
				}
			}
			after := storedIssue(t, pool, tc.seed.Key)
			if got := intake.ParentKey(after.Parent); got != tc.parent {
				t.Fatalf("the recorded parent of %s = %q, want %q", tc.seed.Key, got, tc.parent)
			}
			if !slices.Equal(after.Ancestry, tc.ancestry) {
				t.Fatalf("the recorded ancestry of %s = %q, want %q", tc.seed.Key, after.Ancestry, tc.ancestry)
			}
			if after.ToldParent != tc.told {
				t.Fatalf("the parent recorded as told to %s = %q, want %q", tc.seed.Key, after.ToldParent, tc.told)
			}
			if got := reparentSeeds(t, pool, tc.seed.Key); !slices.Equal(got, tc.seeds) {
				t.Fatalf("the re-parent seeds of %s = %#v, want %#v", tc.seed.Key, got, tc.seeds)
			}
			before.Parent, before.Ancestry, before.ToldParent, before.RowVersion = after.Parent, after.Ancestry, after.ToldParent, after.RowVersion
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("the read of the parent changed more of %s than its parent:\nbefore %+v\nafter  %+v", tc.seed.Key, before, after)
			}
		})
	}
}

func seedLiveRoot(t *testing.T, pool *pgxpool.Pool, key string, slot int) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: key, Project: "LEGION", Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Planning)
	seedGate(t, pool, record.DesignGate{Issue: key, ArtifactID: "artifact-" + key, LatestVersion: 1, ApprovedVersion: new(1)})
	seedSlot(t, pool, record.Slot{Issue: key, Index: slot, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
}

func dispatchMessages(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, "select payload->>'body' from outbox where kind = 'dispatch_message' and issue = $1 order by id", issue)
}

func noticeReasons(t *testing.T, pool *pgxpool.Pool, issue string) []string {
	t.Helper()
	return outboxStrings(t, pool, "select payload->>'reason' from outbox where kind = 'notice' and issue = $1 order by id", issue)
}

func reparentSeeds(t *testing.T, pool *pgxpool.Pool, issue string) []record.ReparentSeed {
	t.Helper()
	var seeds []record.ReparentSeed
	for _, payload := range outboxStrings(t, pool, "select payload::text from outbox where kind = 'reparent_seed' and issue = $1 order by id", issue) {
		var seed record.ReparentSeed
		if err := json.Unmarshal([]byte(payload), &seed); err != nil {
			t.Fatalf("decode a re-parent seed of %s: %v", issue, err)
		}
		seeds = append(seeds, seed)
	}
	return seeds
}

func outboxStrings(t *testing.T, pool *pgxpool.Pool, query, issue string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), query, issue)
	if err != nil {
		t.Fatalf("read the outbox of %s: %v", issue, err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan an outbox row of %s: %v", issue, err)
		}
		got = append(got, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the outbox of %s: %v", issue, err)
	}
	return got
}

func toldParent(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(t.Context(), tx, key)
		return err
	})
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	return issue.ToldParent
}

func treeOf(t *testing.T, pool *pgxpool.Pool, key string) string {
	t.Helper()
	var issue *record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(t.Context(), tx, key)
		return err
	})
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	return issue.Tree
}
