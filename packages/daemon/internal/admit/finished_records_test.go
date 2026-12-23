package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	// runningTrees is the slotted roots the project runs, each with a live child.
	runningTrees = 350
	// finishedTrees is the done roots of the larger project, each with finishedChildren done
	// children: finishedTrees * (1 + finishedChildren) done records, every one with its mirror row.
	finishedTrees    = 2000
	finishedChildren = 4
	// stillWaiting is the waiting roots, and the held children, an unfinished Dispatch issue holds.
	stillWaiting = 5
	waitedOn     = "LEGION-BLOCKER"
)

func runningChild(i int) string { return fmt.Sprintf("LEGION-%d", 2000+i) }

// seedRunningProject records runningTrees slotted roots, each implementing with a live child
// implementing beside it, stillWaiting labelled todo roots waiting for a slot and stillWaiting
// children held at admitted in the first trees, the roots and the children all waiting on
// waitedOn, which Dispatch shows unfinished; and, when finished, finishedTrees done roots, one in
// four still lingering, each with its done children, every one with a mirror row.
func seedRunningProject(t *testing.T, pool *pgxpool.Pool, finished bool) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	inTx(t, pool, func(tx pgx.Tx) {
		put := func(issue record.Issue, waits ...string) {
			issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project, issue.Title = "acme/widgets", "main", "acme/widgets", testProject, issue.Key
			issue.Generation, issue.Rank, issue.HandedOver = 1, "M", true
			if err := seedPut(ctx, tx, records, issue); err != nil {
				t.Fatalf("record %s: %v", issue.Key, err)
			}
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: issue.Key, Project: testProject, Seq: 1,
				Status: record.Carry(issue.Status), Parent: record.Carry(""), Blockers: record.Carry(waits)}); err != nil {
				t.Fatalf("mirror %s: %v", issue.Key, err)
			}
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: waitedOn, Project: testProject, Seq: 1,
			Status: record.Carry("todo"), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)}); err != nil {
			t.Fatalf("mirror %s: %v", waitedOn, err)
		}
		for i := range runningTrees {
			root := slottedKey(i)
			put(record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Status: "in_progress"})
			put(record.Issue{Key: runningChild(i), Tree: root, Parent: record.ParentOf(root), Phase: phase.Implementing, Status: "in_progress"})
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: i, AdmittedAt: fixedNow}); err != nil {
				t.Fatalf("slot %s: %v", root, err)
			}
			// The tree's lifecycle, open under the workflow, is what says the tree runs
			// (record.TreeLive): a slot counts one issue at work now, so a running tree is not
			// known by its root's slot any more, and a root the net found in no live tree is
			// taken out of the workflow (releaseUnslotted).
			seedLifecycleTx(t, tx, root)
		}
		for i := range stillWaiting {
			waiting := fmt.Sprintf("LEGION-%d", 3000+i)
			put(record.Issue{Key: waiting, Tree: waiting, Phase: phase.Admitted, Status: "todo"}, waitedOn)
			held := fmt.Sprintf("LEGION-%d", 3100+i)
			put(record.Issue{Key: held, Tree: slottedKey(i), Parent: record.ParentOf(slottedKey(i)), Phase: phase.Admitted, Status: "todo"}, waitedOn)
		}
		if !finished {
			return
		}
		// A record seeded through the store costs about ten statements, so the finished trees
		// past the first few are copies of the rows the seed wrote for one of them (copyFinished).
		lingering := fixedNow.Add(time.Hour)
		before := tableWrites(ctx, t, tx)
		for i := range seededFinished {
			root := finishedKey(i, 0)
			done := record.Issue{Key: root, Tree: root, Phase: phase.Done, Status: "done"}
			if i%4 == 0 {
				done.LingerUntil = &lingering
			}
			put(done)
			for c := 1; c <= finishedChildren; c++ {
				put(record.Issue{Key: finishedKey(i, c), Tree: root, Parent: record.ParentOf(root), Phase: phase.Done, Status: "done"})
			}
		}
		after := tableWrites(ctx, t, tx)
		var wrote []string
		for table, rows := range after {
			if rows != before[table] {
				wrote = append(wrote, table)
			}
		}
		slices.Sort(wrote)
		if !slices.Equal(wrote, finishedTables) {
			t.Fatalf("the seed of a finished tree wrote the tables %v, and copyFinished copies %v", wrote, finishedTables)
		}
		copyFinished(ctx, t, tx)
	})
}

// seededFinished is how many finished trees seedRunningProject seeds through the store: the two
// copyFinished copies from, the first lingering and the second not, and the next four, which it
// holds each copy to.
const seededFinished = 6

// finishedKey is the key of the member-th record of the i-th finished tree, 0 for its root.
func finishedKey(i, member int) string {
	return fmt.Sprintf("LEGION-%d", 10000+i*(1+finishedChildren)+member)
}

// finishedTables is every table the seed of a finished tree writes, by name.
var finishedTables = []string{"dispatch_issues", "issues"}

// tableWrites is the rows tx has inserted, updated and deleted so far in each user table, as
// Postgres counts the transaction's own writes (pg_stat_xact_user_tables). Two readings in one
// transaction differ by what ran between them.
func tableWrites(ctx context.Context, t *testing.T, tx pgx.Tx) map[string]int64 {
	t.Helper()
	rows, err := tx.Query(ctx, `select relname::text, n_tup_ins + n_tup_upd + n_tup_del from pg_stat_xact_user_tables`)
	if err != nil {
		t.Fatalf("read the writes of the transaction: %v", err)
	}
	defer rows.Close()
	counts := map[string]int64{}
	for rows.Next() {
		var table string
		var written int64
		if err := rows.Scan(&table, &written); err != nil {
			t.Fatalf("read the writes of the transaction: %v", err)
		}
		counts[table] = written
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the writes of the transaction: %v", err)
	}
	return counts
}

// copyFinished writes the rows of each finished tree past seededFinished in each table of
// finishedTables as copies of the rows of the first seeded tree for a tree whose index is a
// multiple of four, which lingers, and of the second for the rest, each record's key, tree,
// parent and title its own. It first holds the copies of the seeded trees past those two to the
// rows the seed wrote for them, every column of every row, so a copy cannot drift from the seed.
func copyFinished(ctx context.Context, t *testing.T, tx pgx.Tx) {
	t.Helper()
	ownColumns := map[string]string{
		"key":    "made.key",
		"tree":   "made.tree",
		"title":  "made.key",
		"parent": "case when coalesce(src.parent, '') = '' then src.parent else made.tree end",
	}
	// The copies of the trees given as $1: each member's key, its tree's root, and the key of the
	// member of the seeded tree it copies.
	size := fmt.Sprint(1 + finishedChildren)
	made := `(select format('LEGION-%s', 10000 + tree * ` + size + ` + member) as key,
			format('LEGION-%s', 10000 + tree * ` + size + `) as tree,
			format('LEGION-%s', 10000 + case when tree % 4 = 0 then 0 else ` + size + ` end + member) as source
		from unnest($1::int[]) tree, generate_series(0, ` + fmt.Sprint(finishedChildren) + `) member) made`
	var checked, rest []int32
	for i := 2; i < finishedTrees; i++ {
		if i < seededFinished {
			checked = append(checked, int32(i))
		} else {
			rest = append(rest, int32(i))
		}
	}
	for _, table := range finishedTables {
		rows, err := tx.Query(ctx, `select column_name::text from information_schema.columns
			where table_schema = current_schema() and table_name = $1 and is_generated = 'NEVER'
			and identity_generation is distinct from 'ALWAYS' order by ordinal_position`, table)
		if err != nil {
			t.Fatalf("read the columns of %s: %v", table, err)
		}
		columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(columns) == 0 {
			t.Fatalf("read the columns of %s = %v, %v", table, columns, err)
		}
		values := make([]string, len(columns))
		for i, column := range columns {
			values[i] = "src." + column
			if own, ok := ownColumns[column]; ok {
				values[i] = own
			}
			values[i] += " as " + column
		}
		list := strings.Join(columns, ", ")
		copied := "select " + strings.Join(values, ", ") + " from " + table + " src join " + made + " on made.source = src.key"
		seeded := "select " + list + " from " + table + " where key in (select key from " + made + ")"
		// Compared as JSON, since a json column has no equality for except to compare by.
		copiedRows := "select to_jsonb(c) from (" + copied + ") c"
		seededRows := "select to_jsonb(s) from (" + seeded + ") s"
		for _, diff := range []string{copiedRows + " except all " + seededRows, seededRows + " except all " + copiedRows} {
			var differ int
			if err := tx.QueryRow(ctx, "select count(*) from ("+diff+") d", checked).Scan(&differ); err != nil {
				t.Fatalf("compare the copies of %s with the seed: %v", table, err)
			}
			if differ != 0 {
				t.Fatalf("%d rows of %s differ between the seed of the finished trees %v and their copies", differ, table, checked)
			}
		}
		if _, err := tx.Exec(ctx, "insert into "+table+" ("+list+") "+copied, rest); err != nil {
			t.Fatalf("copy the finished trees into %s: %v", table, err)
		}
	}
}

// A project keeps the record of every issue it ever finished, and its mirror row, for good, while
// what it runs at once is bounded by admission's cap. Every pass (the pass rule, Admission.Apply)
// runs admission under the one fact lock, so a pass that read every record would cost more with
// each tree the project finishes, until the consumers fall behind Dispatch and GitHub. Each kind
// of fact the daemon applies all day — a pull request opened, pushed to, settled and reviewed, an
// observation of a running root, one of an issue nobody handed to Legion (which asks whether a
// slot stands free), and the controller tick — reads the same statements and the same rows with
// 10,000 finished records as with none.
func TestAFactReadsAsManyRowsWhateverNumberOfFinishedRecordsTheProjectKeeps(t *testing.T) {
	t.Parallel()
	branch := "legion/" + runningChild(0)
	facts := []struct {
		name, source string
		fact         intake.Fact
	}{
		{"a pull request opened", "github", intake.PullRequestOpened{Repo: "acme/widgets", Number: 7, Branch: branch, HeadSHA: "a1", Body: "Dispatch: " + runningChild(0),
			URL: "https://github.com/acme/widgets/pull/7", UpdatedAt: fixedNow}},
		{"a push to it", "github", intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 7, Branch: branch, HeadSHA: "a2", UpdatedAt: fixedNow.Add(time.Minute)}},
		{"its checks settled", "github", intake.PullRequestChecks{Repo: "acme/widgets", Number: 7, HeadSHA: "a2", CheckRuns: []intake.CheckRun{{Name: "unit", ID: 70}},
			Snapshot: "settled-a2", Failing: []string{}, Cancelled: []string{}}},
		{"a review of it", "github", intake.PullRequestReview{Repo: "acme/widgets", Number: 7, ID: 9, SubmittedAt: fixedNow.Add(2 * time.Minute), State: "commented",
			CommitID: "a2", HeadSHA: "a2", Author: "someone", Body: "a comment"}},
		{"an observation of a running root", "dispatch", intake.DispatchIssue{Key: slottedKey(0), Seq: 5, Type: "issue.updated", Status: "in_progress",
			Title: slottedKey(0), Rank: "M", HandedOver: handed, ResolvedRepo: "acme/widgets"}},
		{"an issue nobody handed to Legion moved to todo", "dispatch", intake.DispatchIssue{Key: "LEGION-9", Seq: 5, Type: "issue.updated", Status: "todo",
			Title: "someone else's", Rank: "Z", ResolvedRepo: "acme/widgets"}},
		{"the controller tick", "controller", intake.ControllerTick{}},
	}
	type cost struct{ statements, rows int64 }
	run := func(t *testing.T, finished bool) ([]cost, *pgxpool.Pool) {
		t.Helper()
		pool := migratedPool(t)
		seedRunningProject(t, pool, finished)
		registerController(t, pool)
		counter := &statementCounter{}
		counted := countedPool(t, pool, counter)
		admission := newAdmission(t, 2*runningTrees+10, slog.New(slog.NewTextHandler(io.Discard, nil)))
		handlers := []intake.Handler{blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission}
		costs := make([]cost, len(facts))
		for i, tc := range facts {
			counter.sent.Store(0)
			counter.rows.Store(0)
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(counted), tc.source, fmt.Sprintf("fact-%d", i), tc.fact, handlers...); err != nil {
				t.Fatalf("apply %s: %v", tc.name, err)
			}
			// A fact that owes its pass (Apply's pass rule) is counted with the owed pass, which
			// runs on the same counted pool.
			settleOwedPasses(t, counted, admission)
			costs[i] = cost{counter.sent.Load(), counter.rows.Load()}
		}
		return costs, pool
	}

	none, _ := run(t, false)
	many, pool := run(t, true)
	for i, tc := range facts {
		if many[i] != none[i] {
			t.Errorf("%s: %d statements reading %d rows with %d finished records, %d reading %d with none; want as many",
				tc.name, many[i].statements, many[i].rows, finishedTrees*(1+finishedChildren), none[i].statements, none[i].rows)
		}
	}

	// The facts did their work on the larger project: the pull request is recorded at its new head,
	// and the controller was woken for the free slot and by the tick, the tick naming every root and
	// child the unfinished issue holds.
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestByNumber(context.Background(), tx, "acme/widgets", 7)
		if err != nil || pr == nil || pr.HeadSHA != "a2" {
			t.Fatalf("the pull request = %#v, %v; want it recorded at a2", pr, err)
		}
	})
	var kinds []record.NoticeKind
	var blocked []string
	for _, got := range effects(t, pool) {
		if notice, ok := got.payload.(record.ControllerNotice); ok {
			kinds = append(kinds, notice.Kind)
			for _, issue := range notice.Blocked {
				blocked = append(blocked, issue.Issue)
			}
		}
	}
	if !slices.Equal(kinds, []record.NoticeKind{record.TodoNotice, record.TickNotice}) {
		t.Fatalf("controller notices = %v, want the free slot's todo wake, then the tick", kinds)
	}
	var want []string
	for i := range stillWaiting {
		want = append(want, fmt.Sprintf("LEGION-%d", 3000+i), fmt.Sprintf("LEGION-%d", 3100+i))
	}
	slices.Sort(want)
	if !slices.Equal(blocked, want) {
		t.Fatalf("the tick names %v blocked, want %v", blocked, want)
	}
}
