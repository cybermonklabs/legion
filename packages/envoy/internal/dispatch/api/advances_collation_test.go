// advances_collation_test.go reads the `advances` relation on a database whose collation does not
// order the priority ids as Go does. advancesScan.resolve merges an issue's own ids and the ids it
// inherits in one pass with Go's comparison of the bytes, and drops an id the issue holds both
// ways only where the two lists meet it in the same step. So the two lists must come back in that
// same byte order, which issueAdvancesTerms names as `collate "C"` rather than leaving to the
// database's default collation.
package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The two ids of the measured case. `ci-fixes` sorts before `cicd` by the bytes, since `-` is
// below every letter, while a collation that weighs punctuation last, which is glibc's en_US,
// compares `cifixes` with `cicd` first and puts `cicd` ahead.
const (
	punctuatedPriority = "ci-fixes"
	letteredPriority   = "cicd"
	// originPriority is one only the child in backlog states, so the child is its origin, and so
	// a fault of priority work in backlog or icebox: no issue above it carries it.
	originPriority = "docs"
)

// collatePriorityIDsAsADeploymentDoes holds the priority ids under a collation that sorts `cicd`
// before `ci-fixes`, which is what a deployment's database does: its collation is the one the
// cluster's Postgres was created with, glibc's en_US on the measured one. The test database's own
// default (ICU en-US on the pod's test server) orders these two ids as Go does, so a test left to
// it cannot see the defect; the ids are put under one known collation of the test's own, as
// cireconcile's collateDefaultsAsADeploymentDoes puts the project defaults' names.
func collatePriorityIDsAsADeploymentDoes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	// A PostgreSQL built with ICU carries ICU collations of its own and one built without ICU
	// carries none, so this count is the server's own answer to whether the collation below can
	// be made. An error from the read itself ends the test.
	var icu bool
	if err := database.Pool.QueryRow(ctx, `select count(*) > 0 from pg_collation where collprovider = 'i'`).Scan(&icu); err != nil {
		t.Fatalf("ask whether this Postgres was built with ICU: %v", err)
	}
	if !icu {
		t.Skip("a PostgreSQL built with ICU must serve this test: ICU is what holds the priority ids under one known collation weighing punctuation last, an order the Go merge of the advances lists does not follow")
	}
	// ICU's `ka-shifted` weighs punctuation only where the letters are equal, which is the rule
	// glibc's en_US was measured to follow. The walk orders and groups priority_tuples.to_id and
	// joins it to priority_nodes.id, so both take the collation: one of them alone would leave the
	// join comparing two columns of different collations. priority_tuples.from_id is left alone,
	// since it holds issue keys and the walk joins it to issues.key.
	//
	// Postgres refuses to change the type of a column a row-security policy reads, and the policy
	// of priority_tuples (viewer) reads to_id in its issue arm. So that policy is dropped around
	// the alter and made again from its own definition, as pg_policies reads it back, and every
	// read below meets the policy each request meets.
	remake := rowSecurityPolicyStatement(t, database, "priority_tuples", "viewer")
	for _, statement := range []string{
		`create collation punctuation_last (provider = icu, locale = 'en-US-u-ka-shifted')`,
		`drop policy viewer on priority_tuples`,
		`alter table priority_tuples alter column to_id type text collate punctuation_last`,
		remake,
		`alter table priority_nodes alter column id type text collate punctuation_last`,
	} {
		// The server has ICU, so a statement it refuses here is a permission or a schema problem
		// rather than an absence to pass over, and the test says so rather than skips.
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold the priority ids under a deployment's own collation (%s): %v", statement, err)
		}
	}
	// The case only tells if the collation does put the two ids in the other order; a server
	// whose ICU answers otherwise would leave the reads below proving nothing.
	var lettersFirst bool
	if err := database.Pool.QueryRow(ctx, `select $1::text collate punctuation_last < $2::text collate punctuation_last`,
		letteredPriority, punctuatedPriority).Scan(&lettersFirst); err != nil {
		t.Fatalf("compare the two ids under the collation: %v", err)
	}
	if !lettersFirst {
		t.Fatalf("punctuation_last does not sort %q before %q, so it is not the order the defect turns on", letteredPriority, punctuatedPriority)
	}
}

// rowSecurityPolicyStatement is the create policy statement that makes table's policy named
// policy again as it stands, from its definition in pg_policies: its mode, its command, its roles
// and its using and with check expressions, each where it has one.
func rowSecurityPolicyStatement(t *testing.T, database *store.Store, table, policy string) string {
	t.Helper()
	var permissive, command string
	var roles []string
	var using, check *string
	if err := database.Pool.QueryRow(context.Background(), `
		select permissive, roles::text[], cmd, qual, with_check
		from pg_policies
		where schemaname = 'public' and tablename = $1 and policyname = $2
	`, table, policy).Scan(&permissive, &roles, &command, &using, &check); err != nil {
		t.Fatalf("read the row-security policy %s of %s: %v", policy, table, err)
	}
	for index, role := range roles {
		if role != "public" {
			roles[index] = pgx.Identifier{role}.Sanitize()
		}
	}
	statement := fmt.Sprintf("create policy %s on %s as %s for %s to %s", pgx.Identifier{policy}.Sanitize(),
		pgx.Identifier{table}.Sanitize(), permissive, command, strings.Join(roles, ", "))
	if using != nil {
		statement += " using (" + *using + ")"
	}
	if check != nil {
		statement += " with check (" + *check + ")"
	}
	return statement
}

// Every read of an issue's `advances` lists each priority once, own before inherited where it is
// both, in the byte order of the id, however the database collates the ids. The issue states
// `ci-fixes` and `docs`, and its parent states `ci-fixes` and `cicd`, so the issue holds `ci-fixes`
// both ways: under a collation weighing punctuation last its inherited list comes back
// `cicd, ci-fixes`, and a merge that trusted that order met `ci-fixes` twice and listed it twice.
// The issue stands in backlog and is the origin of `docs`, which no issue above it carries, so the
// second fault of GET /api/v1/priorities, priority work in backlog or icebox, reads it as well.
func TestAdvancesListEachPriorityOnceHoweverTheDatabaseCollatesTheIDs(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	collatePriorityIDsAsADeploymentDoes(t, database)
	createTestProject(t, handler, "COLL")
	for _, id := range []string{punctuatedPriority, letteredPriority, originPriority} {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	parent := seedPriorityIssue(t, handler, "COLL", "The parent stating both", "", "",
		[]string{punctuatedPriority, letteredPriority})
	child := seedPriorityIssue(t, handler, "COLL", "The child stating two", "backlog", parent,
		[]string{punctuatedPriority, originPriority})

	want := map[string][]string{
		parent: {punctuatedPriority + " own", letteredPriority + " own"},
		child:  {punctuatedPriority + " own", letteredPriority + " inherited", originPriority + " own"},
	}
	for key, entries := range want {
		if got := advanceEntries(readTestIssue(t, handler, key).Advances); !slices.Equal(got, entries) {
			t.Errorf("the read of %s says it advances %v, want %v", key, got, entries)
		}
	}
	for _, target := range []string{
		"/api/v1/issues?advances=any",
		"/api/v1/issues?advances=" + punctuatedPriority,
		"/api/v1/issues?advances=" + letteredPriority,
	} {
		for key, entries := range want {
			if got := advanceEntries(listedIssue(t, handler, target, key).Advances); !slices.Equal(got, entries) {
				t.Errorf("%s says %s advances %v, want %v", target, key, got, entries)
			}
		}
	}
	body := readPriorities(t, handler, "")
	if got, entries := advanceEntries(backlogRow(t, body, child).Advances), want[child]; !slices.Equal(got, entries) {
		t.Errorf("the backlog-or-icebox list says %s advances %v, want %v", child, got, entries)
	}
}
