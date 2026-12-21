package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// hotUpdates is the HOT updates of claims this transaction made so far
// (pg_stat_xact_user_tables.n_tup_hot_upd), and all its updates of claims beside it.
func hotUpdates(t *testing.T, ctx context.Context, tx pgx.Tx) (hot, all int64) {
	t.Helper()
	if err := tx.QueryRow(ctx, `select n_tup_hot_upd, n_tup_upd from pg_stat_xact_user_tables where relname = 'claims'`).Scan(&hot, &all); err != nil {
		t.Fatalf("read the updates of claims: %v", err)
	}
	return hot, all
}

// requireHOT runs write in tx and holds it to one update of claims that is HOT, or not HOT where
// hot is false.
func requireHOT(t *testing.T, ctx context.Context, tx pgx.Tx, what string, hot bool, write func() error) {
	t.Helper()
	hotBefore, allBefore := hotUpdates(t, ctx, tx)
	if err := write(); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	hotAfter, allAfter := hotUpdates(t, ctx, tx)
	if allAfter-allBefore != 1 {
		t.Fatalf("%s updated claims %d times, want once", what, allAfter-allBefore)
	}
	if got := hotAfter-hotBefore == 1; got != hot {
		t.Errorf("%s: a HOT update = %t, want %t", what, got, hot)
	}
}

// A turn's, a step's and a suspension's write of a claim, and the registration of the session it
// already records, change no column an index of claims reads, so each stays a HOT update on a page
// with room: n_tup_hot_upd grows by one at each, for an architect's claim, which claims_architect
// holds, as for an implementer's. An index whose key reads state, or one whose predicate reads it,
// added in the same transaction, makes both state writes lose HOT, so the test can fail.
func TestTurnStepSuspensionAndSessionWritesStayHOT(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		architect bool
		index     string
		hot       bool
	}{
		{name: "after every migration", hot: true},
		{name: "an architect's claim beside claims_architect", architect: true, hot: true},
		{name: "with an index whose predicate reads state", index: "create index claims_live_by_state on claims (project) where state <> 'retired'"},
		{name: "with an index whose key reads state", index: "create index claims_project_state on claims (project, state)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			c0 := tmuxClaim("legion-legion-legion-209-implementer")
			if c.architect {
				c0 = tmuxClaim("legion-legion-legion-208-architect")
				c0.Issue, c0.Role = "LEGION-208", claim.RoleArchitect
			}
			c0.State = supervise.StateReady
			if err := st.PutClaim(ctx, c0); err != nil {
				t.Fatalf("put the claim: %v", err)
			}
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				if c.index != "" {
					if _, err := tx.Exec(ctx, c.index); err != nil {
						return err
					}
				}
				working := c0
				working.State = supervise.StateWorking
				requireHOT(t, ctx, tx, "the move from ready to working", c.hot, func() error { return st.PutClaim(ctx, working) })
				suspended := working
				suspended.State, suspended.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
				requireHOT(t, ctx, tx, "the move from working to suspended", c.hot, func() error { return st.PutClaim(ctx, suspended) })
				if c.index != "" {
					return nil
				}
				requireHOT(t, ctx, tx, "a step", true, func() error {
					_, err := st.PutClaimStep(ctx, c0.Token, supervise.StepRecord{At: time.Now(), Tool: "bash", CallID: "call-1", StartedAt: time.Now()})
					return err
				})
				again := suspended
				requireHOT(t, ctx, tx, "the same session registered again", true, func() error { return st.PutClaim(ctx, again) })
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A live claim's write that starts or grows its copy lease stays a HOT update beside
// claims_retired_copy_lease: the index reads retired_copy_lease, which such a write leaves false.
// The end of a retired claim's lease turns that column false, so its write is not HOT: the column
// follows copy_lease, and the index reads it. An index whose predicate reads copy_lease itself,
// added in the same transaction, makes the live claim's lease write lose HOT, so the test can fail.
func TestALiveClaimsLeaseWriteStaysHOTBesideTheRetiredLeaseIndex(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		index string
		hot   bool
	}{
		{name: "after every migration", hot: true},
		{name: "with an index whose predicate reads copy_lease", index: "create index claims_leased on claims (project) where copy_lease <> '{}'::jsonb"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			live := tmuxClaim("legion-legion-legion-209-implementer")
			live.State = supervise.StateWorking
			retired := tmuxClaim("legion-legion-legion-210-implementer")
			retired.Issue = "LEGION-210"
			retired.CopyLease = supervise.CopyLease{Since: at(3), Process: *retired.Locator, Copies: []string{"legion/LEGION-210"}}
			retired.State, retired.Locator, retired.Session, retired.SessionFile = supervise.StateRetired, nil, "", ""
			for _, put := range []supervise.Claim{live, retired} {
				if err := st.PutClaim(ctx, put); err != nil {
					t.Fatalf("put the claim: %v", err)
				}
			}
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				if c.index != "" {
					if _, err := tx.Exec(ctx, c.index); err != nil {
						return err
					}
				}
				leased := live
				leased.CopyLease = supervise.CopyLease{Since: at(4), Process: *live.Locator, Copies: []string{"legion/LEGION-209"}}
				requireHOT(t, ctx, tx, "a live claim's lease start", c.hot, func() error { return st.PutClaim(ctx, leased) })
				grown := leased
				grown.CopyLease.Copies = append(slices.Clone(leased.CopyLease.Copies), "legion/LEGION-209.a")
				requireHOT(t, ctx, tx, "a live claim's lease growth", c.hot, func() error { return st.PutClaim(ctx, grown) })
				if c.index != "" {
					return nil
				}
				ended := retired
				ended.CopyLease = supervise.CopyLease{}
				requireHOT(t, ctx, tx, "a retired claim's lease end", false, func() error { return st.PutClaim(ctx, ended) })
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// A whole-row write of a claim whose session, or whose issue and tree, are long enough to be stored
// out of line sends the same text again, which is a datum other than the stored toast pointer; the
// write keeps the stored datum of each column an index reads, so it stays HOT. The same text
// written as a new datum, as `session = excluded.session` wrote it, loses HOT, so the test can
// fail; a write that changes the value writes the new one.
func TestALongSessionsWholeRowWriteStaysHOT(t *testing.T) {
	t.Parallel()
	long := func(prefix string, n int) string { return prefix + incompressible(n) }
	for _, c := range []struct {
		name    string
		claim   func(supervise.Claim) supervise.Claim
		control string
		// controlArgs is the values control is sent with: the claim's token and the long text again.
		controlArgs func(supervise.Claim) []any
	}{
		{
			name: "a 3,200-byte session",
			claim: func(c supervise.Claim) supervise.Claim {
				c.Session = incompressible(3200)
				return c
			},
			control:     "update claims set session = $2 where token = $1",
			controlArgs: func(c supervise.Claim) []any { return []any{string(c.Token), c.Session} },
		},
		{
			name: "an issue and a tree stored out of line",
			claim: func(c supervise.Claim) supervise.Claim {
				c.Issue, c.Tree = long("LEGION-", 2400), long("LEGION-T", 2400)
				return c
			},
			control:     "update claims set issue = $2, tree = $3 where token = $1",
			controlArgs: func(c supervise.Claim) []any { return []any{string(c.Token), c.Issue, c.Tree} },
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			stored := c.claim(tmuxClaim("legion-legion-legion-310-implementer"))
			stored.State = supervise.StateWorking
			if err := st.PutClaim(ctx, stored); err != nil {
				t.Fatalf("put the claim: %v", err)
			}
			var external bool
			if err := st.pool.QueryRow(ctx, `select pg_column_size(session) < octet_length(session) or pg_column_size(issue) < octet_length(issue)
				or pg_relation_size(reltoastrelid) > 0 from claims, pg_class where pg_class.oid = 'claims'::regclass and token = $1`,
				string(stored.Token)).Scan(&external); err != nil {
				t.Fatal(err)
			}
			if !external {
				t.Fatal("the claim's long text is stored inline: the case holds nothing")
			}
			if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
				suspended := stored
				suspended.State, suspended.SuspendedBy = supervise.StateSuspended, supervise.SuspendedByOperator
				requireHOT(t, ctx, tx, "the suspension", true, func() error { return st.PutClaim(ctx, suspended) })
				working := suspended
				working.State, working.SuspendedBy = supervise.StateWorking, ""
				requireHOT(t, ctx, tx, "the resume", true, func() error { return st.PutClaim(ctx, working) })
				requireHOT(t, ctx, tx, "the same text written as a new datum", false, func() error {
					_, err := tx.Exec(ctx, c.control, c.controlArgs(stored)...)
					return err
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			moved := stored
			moved.Tree, moved.Session = "LEGION-moved", "ses_moved"
			if err := st.PutClaim(ctx, moved); err != nil {
				t.Fatal(err)
			}
			var tree, session string
			if err := st.pool.QueryRow(ctx, "select tree, session from claims where token = $1", string(stored.Token)).Scan(&tree, &session); err != nil {
				t.Fatal(err)
			}
			if tree != moved.Tree || session != moved.Session {
				t.Errorf("a write that changes the tree and the session wrote %q and %q, want %q and %q", tree, session, moved.Tree, moved.Session)
			}
		})
	}
}

// indexColumnsSQL lists each index of claims with every column it reads: its key and INCLUDE
// columns (indkey), and the columns its expressions and its predicate read (indexprs, indpred).
const indexColumnsSQL = `select i.indexrelid::regclass::text, pg_get_indexdef(i.indexrelid),
	array(select a.attname::text from pg_attribute a where a.attrelid = i.indrelid and a.attnum > 0 and (
		a.attnum = any(i.indkey::int2[])
		or (i.indexprs is not null and pg_get_expr(i.indexprs, i.indrelid) ~ ('\m' || a.attname || '\M'))
		or (i.indpred is not null and pg_get_expr(i.indpred, i.indrelid) ~ ('\m' || a.attname || '\M'))
	) order by a.attnum)
	from pg_index i where i.indrelid = 'claims'::regclass order by 1`

// claimIndexColumns are the columns an index of claims may read: none that a turn's, a step's or a
// suspension's write changes. No write changes a claim's role once the claim is made: the
// supervisor writes a role only when it makes a claim, and an agent that works a step of another
// role runs it on that role's own claim (record.PlanStep.RunsAsAgent). retired_copy_lease is
// generated from state and copy_lease (20261221145506_claim_retired_copy_lease): a turn's write can
// change a live claim's copy_lease, but the generated value stays false until the claim retires.
var claimIndexColumns = []string{"token", "project", "issue", "tree", "role", "boot_token_hash", "session", "retired", "retired_copy_lease"}

// plannedClaimIndexes are the indexes of the claims reads, by name and definition: those
// 20261205105245_claims_reads adds, with deduplication off on claims_issue and claims_live
// (20261212194018_claims_without_deduplication), and claims_architect and
// claims_retired_copy_lease, which the daemon builds while it serves (claimIndexes).
var plannedClaimIndexes = map[string]string{
	"claims_issue":              "CREATE INDEX claims_issue ON public.claims USING btree (issue, project) WITH (deduplicate_items=off)",
	"claims_live":               "CREATE INDEX claims_live ON public.claims USING btree (project, tree) WITH (deduplicate_items=off) WHERE (NOT retired)",
	"claims_session":            "CREATE INDEX claims_session ON public.claims USING btree (md5(session)) WHERE (session <> ''::text)",
	"claims_project":            `CREATE INDEX claims_project ON public.claims USING btree (project, token COLLATE "C")`,
	"claims_architect":          "CREATE INDEX claims_architect ON public.claims USING btree (tree) WITH (deduplicate_items=off) WHERE ((role = 'architect'::text) AND (NOT retired))",
	"claims_retired_copy_lease": "CREATE INDEX claims_retired_copy_lease ON public.claims USING btree (project) WHERE retired_copy_lease",
}

// indexFailures is each index of claims that reads a column outside claimIndexColumns, and each
// planned index that is missing or defined otherwise, as the catalog reached through q gives them.
func indexFailures(t *testing.T, ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) []string {
	t.Helper()
	rows, err := q.Query(ctx, indexColumnsSQL)
	if err != nil {
		t.Fatalf("read the indexes of claims: %v", err)
	}
	defer rows.Close()
	var failures []string
	found := map[string]string{}
	for rows.Next() {
		var name, definition string
		var columns []string
		if err := rows.Scan(&name, &definition, &columns); err != nil {
			t.Fatal(err)
		}
		found[name] = definition
		for _, column := range columns {
			if !slices.Contains(claimIndexColumns, column) {
				failures = append(failures, fmt.Sprintf("the index %s reads %s, which a turn's, a step's or a suspension's write can change: %s", name, column, definition))
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for name, want := range plannedClaimIndexes {
		if got, ok := found[name]; !ok {
			failures = append(failures, fmt.Sprintf("claims has no index %s, want %s", name, want))
		} else if got != want {
			failures = append(failures, fmt.Sprintf("the index %s is %s, want %s", name, got, want))
		}
	}
	slices.Sort(failures)
	return failures
}

// Every index of claims reads only columns a turn's, a step's or a suspension's write leaves alone,
// and the planned indexes stand, each as it is written. An index whose key, INCLUDE column or
// predicate reads such a column, planted in a transaction that rolls back, fails it.
func TestNoIndexOfClaimsReadsAColumnATurnStepOrSuspensionWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	for _, failure := range indexFailures(t, ctx, st.pool) {
		t.Error(failure)
	}
	for _, planted := range []string{
		"create index planted_key on claims (state)",
		"create index planted_include on claims (token) include (updated_at)",
		"create index planted_predicate on claims (project) where state <> 'retired'",
		"create index planted_expression on claims ((suspended_by || ''))",
	} {
		tx, err := st.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, planted); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("%s: %v", planted, err)
		}
		failures := indexFailures(t, ctx, tx)
		_ = tx.Rollback(ctx)
		if len(failures) == 0 {
			t.Errorf("the check passes with %s", planted)
		}
	}
}
