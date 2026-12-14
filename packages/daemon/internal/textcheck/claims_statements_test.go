package textcheck

//ci:reads packages/daemon/**/*.go TestEveryStatementThatReadsClaimsIsInTheInventory walks every non-test .go file under packages/daemon (../..)

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

var (
	// claimsRoot is the tree the inventory's walk reads: packages/daemon, or another commit's copy
	// of it, unpacked outside the workspace, for -dump-statements.
	claimsRoot = flag.String("root", "../..", "the packages/daemon tree TestEveryStatementThatReadsClaimsIsInTheInventory walks")
	// dumpStatements names a file the walk writes each statement's texts to, one a line (package,
	// function, order, a tab, the text), a statement that can send several texts a line for each:
	// how internal/store/testdata/claims-statements-at-main.txt was made from main's tree. The dump
	// is written, and each unread use logged, where the walk fails only on uses it could not read
	// into a statement (claimwalk.UnreadUses), whose Result is whole.
	dumpStatements = flag.String("dump-statements", "", "write each statement the walk finds, a line for each of its texts, to this file")
)

// claimsWalk is the walk of claimsRoot's statements of claims and of its calls of
// EveryClaimOfProject and EveryClaimOfProjectTx, made once for the test binary: the inventory's
// test and the matcher's read the same walk, and only the inventory's reads its calls.
var claimsWalk = sync.OnceValues(func() (claimwalk.Result, error) {
	// Under Bazel the runfiles hold links, which go refuses to embed, so go loads the checkout's copy.
	root, err := testcheckout.Path(*claimsRoot)
	if err != nil {
		return claimwalk.Result{}, err
	}
	return claimwalk.Walk(root, "claims", "EveryClaimOfProject", "EveryClaimOfProjectTx")
})

// claimsInventory is the inventory of the statements in packages/daemon that read claims, relative
// to the root.
const claimsInventory = "internal/store/testdata/claims-statements.txt"

// inventoryLine is one line of claims-statements.txt: a statement by package, function and order,
// whether this change wrote its texts, and the read it is (its kind).
type inventoryLine struct {
	pkg, function, order, changed, kind string
}

func (l inventoryLine) key() string { return l.pkg + " " + l.function + " " + l.order }

// readInventory reads claims-statements.txt: a line is `package function order changed|same kind`,
// and a line that begins with # is a comment.
func readInventory(t *testing.T, path string) map[string]inventoryLine {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the inventory: %v", err)
	}
	defer file.Close()
	lines := map[string]inventoryLine{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		text := strings.TrimSpace(scanner.Text())
		if text == "" || strings.HasPrefix(text, "#") {
			continue
		}
		fields := strings.Fields(text)
		if len(fields) != 5 || (fields[3] != "changed" && fields[3] != "same") {
			t.Fatalf("the inventory line %q is not `package function order changed|same kind`", text)
		}
		line := inventoryLine{pkg: fields[0], function: fields[1], order: fields[2], changed: fields[3], kind: fields[4]}
		if !slices.Contains(claimKinds, line.kind) {
			t.Errorf("the inventory line %q names the kind %q, which is none of %v", text, line.kind, claimKinds)
		}
		if _, twice := lines[line.key()]; twice {
			t.Errorf("the inventory names %s twice", line.key())
		}
		lines[line.key()] = line
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	return lines
}

// claimKinds are the kinds of read a line of the inventory names, each with its index and bound in
// the plan rows of internal/store and internal/record; migration: the send of a
// migrations.Migration's SQL (claimwalk.Result.Migrations), which no plan row holds, since migration
// time and its tests prove it; and index-build: the daemon's build of an index of claims while it
// serves (store.Store.BuildClaimIndexes), no read with a plan, which no plan row holds either, since
// its own tests prove it, and which holds a concurrent index statement of claims alone
// (concurrentIndexStatement).
var claimKinds = []string{"token", "upsert", "boot-hash", "issue", "issue-probe", "issues", "issue-architects", "session", "tree",
	"tree-live", "live", "project", "project-page", "boot-database", "migration", "index-build"}

// concurrentIndexStatement is the one statement a line of the kind index-build may hold, read
// lowercased with each run of white space as one space: a create index concurrently on claims, or a
// drop index concurrently or a reindex index concurrently of one index, with no statement after it.
// A drop or a reindex names an index alone, and the walk lists a text only where it reads claims.
var concurrentIndexStatement = regexp.MustCompile(`^(create (unique )?index concurrently (if not exists )?([a-z_][a-z0-9_$]* )?on (only )?claims \([^;]*|drop index concurrently (if exists )?[a-z_][a-z0-9_$]*|reindex index concurrently [a-z_][a-z0-9_$]*);?$`)

// everyClaimReaders are the functions that may read every claim of the project
// (store.EveryClaimOfProject and EveryClaimOfProjectTx): the boot's machines and its stranded
// report, the whole state and its view observed, the operator's list with no parameter, and the
// supervisor's one forwarder for that list.
var everyClaimReaders = []string{
	"internal/daemon openSupervision",
	"internal/daemon reportStranded",
	"internal/daemon source.State",
	"internal/daemon source.ObservedState",
	"internal/api server.list",
	"internal/daemon supervisor.EveryClaimOfProject",
}

// everyClaimStandalone is the one call of the two reads that everyClaimReaders does not name, as
// package, function and method: store.EveryClaimOfProject's call of EveryClaimOfProjectTx, the
// same read through a read-only transaction of its own, whose own callers the list holds.
const everyClaimStandalone = "internal/store Store.EveryClaimOfProject EveryClaimOfProjectTx"

// Every statement in packages/daemon that reads claims is a line of the inventory, and each line is
// a statement the walk finds: a statement added with no line, or a line whose statement is gone,
// fails here, naming it. The walk reads the packages a main package of the module reaches, and each
// text a statement can send by one rule for every string variable, a local, a parameter and a named
// result alike: the set of every value its function gives it, "" where it is declared with none and
// a parameter's incoming value among them, each return of each call whose result the text reads,
// each element of a finite collection a range reads, the templates of a helper and constants
// (claimwalk's package doc). It fails at a send whose text reads a variable given a value in a form
// it does not read, where it cannot write that variable as one part, at any send holding an unknown
// SQL-capable part, and at each use of claims text it cannot read into a statement. A visible claims
// prefix never exempts an unknown suffix. Reads are tracked per use: a readable use elsewhere hides
// none. The send of a migrations.Migration's SQL is no statement but a migration
// (claimwalk.Result.Migrations), which needs a line of the kind migration, and no statement may
// take that kind. A statement whose line names index-build holds one concurrent index statement of
// claims alone (concurrentIndexStatement), and is spared the rule of the where below, which a build
// of an index with no predicate would break. With -dump-statements alone, a walk that fails only on
// unread uses (claimwalk.UnreadUses) writes its statements and logs each use, since another
// commit's tree, as main's, can hold one; any other failure of the walk fails the dump too. A
// statement with no where on claims fails whatever its line says, as readClaims(ctx, tx, "") did
// (store.Claims), but an upsert, whose arbiter is the token's index, and a build of an index; a page
// with no token range or no limit fails. An unread part of a text (claimwalk.Unread) never stands
// for a where clause, a token range or a limit, since the code can send the text with that part
// empty (TestTheClaimsRulesReadNoClauseInAnUnreadPart). A statement that can send several texts is
// held to these rules in each. Neither Store.Claims, Store.ClaimsTx nor supervisor.Claims is
// declared, and only the paths everyClaimReaders names read every claim of the project.
func TestEveryStatementThatReadsClaimsIsInTheInventory(t *testing.T) {
	result, err := claimsWalk()
	if *dumpStatements != "" {
		var unread *claimwalk.UnreadUses
		if err != nil && !errors.As(err, &unread) {
			t.Fatalf("walk %s: %v", *claimsRoot, err)
		}
		var out strings.Builder
		for _, statement := range result.Statements {
			fmt.Fprintf(&out, "%s\t%s\n", statement.Key(), statement.Text)
		}
		if err := os.WriteFile(*dumpStatements, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %d statements to %s", len(result.Statements), *dumpStatements)
		if unread != nil {
			for _, use := range unread.Uses {
				t.Logf("the walk read this use of claims text into no statement: %s", use)
			}
		}
		return
	}
	if err != nil {
		t.Fatalf("walk %s: %v", *claimsRoot, err)
	}
	for _, failure := range inventoryFailures(t, result, readInventory(t, filepath.Join(*claimsRoot, claimsInventory))) {
		t.Error(failure)
	}
}

// inventoryFailures is each way result breaks inventory and the rules of the walk. The rules read a
// statement's text with each part the walk could not read (claimwalk.Unread) removed, so such a
// part, whatever its name, never stands for a where clause, a token range or a limit. A migration
// (result.Migrations) needs a line of the kind migration, and a statement's line may not name that
// kind, so a statement read at run time cannot pass as a migration. A statement whose line names
// index-build is one concurrent index statement of claims (concurrentIndexStatement), so a read
// cannot pass as a build, whose line no plan row holds.
func inventoryFailures(t *testing.T, result claimwalk.Result, inventory map[string]inventoryLine) []string {
	t.Helper()
	var failures []string
	found := map[string]bool{}
	for _, statement := range result.Statements {
		found[statement.Key()] = true
		line, listed := inventory[statement.Key()]
		if !listed {
			failures = append(failures, fmt.Sprintf("%s:%d: %s sends a statement that reads claims and the inventory %s has no line for it:\n\t%s",
				statement.File, statement.Line, statement.Key(), claimsInventory, statement.Text))
			continue
		}
		if line.kind == "migration" {
			failures = append(failures, fmt.Sprintf("%s:%d: %s reads claims at run time, and the inventory's line calls it a migration, which only the send of a migrations.Migration's SQL is:\n\t%s",
				statement.File, statement.Line, statement.Key(), statement.Text))
			continue
		}
		lower := strings.ToLower(claimwalk.Unread.ReplaceAllString(statement.Text, ""))
		if line.kind == "index-build" {
			if !concurrentIndexStatement.MatchString(strings.Join(strings.Fields(lower), " ")) {
				failures = append(failures, fmt.Sprintf("%s:%d: %s takes the kind index-build, which only one create index concurrently, drop index concurrently or reindex index concurrently of an index of claims takes:\n\t%s",
					statement.File, statement.Line, statement.Key(), statement.Text))
			}
			continue
		}
		if !strings.Contains(lower, "where") && !(line.kind == "upsert" && strings.Contains(lower, "on conflict (token)")) {
			failures = append(failures, fmt.Sprintf("%s:%d: %s reads claims with no where:\n\t%s", statement.File, statement.Line, statement.Key(), statement.Text))
		}
		if line.kind == "project-page" && (!strings.Contains(lower, "token >") || !strings.Contains(lower, "limit")) {
			failures = append(failures, fmt.Sprintf("%s:%d: %s is a page with no token range or no limit:\n\t%s", statement.File, statement.Line, statement.Key(), statement.Text))
		}
	}
	for _, migration := range result.Migrations {
		found[migration.Key()] = true
		switch line, listed := inventory[migration.Key()]; {
		case !listed:
			failures = append(failures, fmt.Sprintf("%s:%d: %s sends the SQL of a migration (%s), and the inventory %s has no line of the kind migration for it",
				migration.File, migration.Line, migration.Key(), migration.Text, claimsInventory))
		case line.kind != "migration":
			failures = append(failures, fmt.Sprintf("%s:%d: %s sends the SQL of a migration (%s), and the inventory's line names the kind %s, not migration",
				migration.File, migration.Line, migration.Key(), migration.Text, line.kind))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(inventory)) {
		if !found[key] {
			failures = append(failures, fmt.Sprintf("the inventory's line %s names no statement the walk finds", key))
		}
	}
	for _, declaration := range result.Declarations {
		if (declaration.Package == "internal/store" && declaration.Receiver == "Store" && (declaration.Name == "Claims" || declaration.Name == "ClaimsTx")) ||
			(declaration.Package == "internal/daemon" && declaration.Receiver == "supervisor" && declaration.Name == "Claims") {
			failures = append(failures, fmt.Sprintf("%s declares %s.%s, the read of every claim, which no package may declare", declaration.Package, declaration.Receiver, declaration.Name))
		}
	}
	for _, call := range result.Calls {
		if call.Package+" "+call.Function+" "+call.Method == everyClaimStandalone {
			continue
		}
		if !slices.Contains(everyClaimReaders, call.Package+" "+call.Function) {
			failures = append(failures, fmt.Sprintf("%s:%d: %s %s calls %s, which only %v may call",
				call.File, call.Line, call.Package, call.Function, call.Method, everyClaimReaders))
		}
	}
	return failures
}

// The walk finds each form a statement that reads claims takes, and the rules fail a planted
// statement with no where and a planted caller of EveryClaimOfProject outside the paths
// everyClaimReaders names; they pass the store's EveryClaimOfProject that calls
// EveryClaimOfProjectTx, and fail that call made by another method of the store. A read of
// claim_sessions and the drop of claims_architect (store.Store.BuildClaimIndexes' drop of a
// leftover) name no relation of claims, so the walk lists neither.
func TestTheClaimsWalkFindsEveryForm(t *testing.T) {
	planted := "package store\n\n" +
		"const fragment = `select c.token " + "from claims c where c.issue = $1`\n\n" +
		"func fragmentFunction(where string) string { return \"select token \" + \"from claims where \" + where }\n\n" +
		"func helper(ctx any, tx querier, filter string) { tx.Query(ctx, fragment+filter) }\n\n" +
		"type querier interface { Query(any, string, ...any) (any, error); Exec(any, string, ...any) (any, error) }\n\n" +
		"type Store struct{}\n\n" +
		"func (s *Store) Claims() {}\n\n" +
		"func (s *Store) EveryClaimOfProject() { s.EveryClaimOfProjectTx() }\n\n" +
		"func (s *Store) EveryClaimOfProjectTx() {}\n\n" +
		"func (s *Store) IssueClaims() { s.EveryClaimOfProjectTx() }\n\n" +
		"func forms(ctx any, tx querier) {\n" +
		"\ttx.Query(ctx, `select 1 " + "from claims c`)\n" +
		"\ttx.Query(ctx, `select 1 from issues i join " + "claims c on c.issue = i.key where i.key = $1`)\n" +
		"\ttx.Query(ctx, `select 1 from issues i, " + "claims holder where holder.token = $1`)\n" +
		"\ttx.Exec(ctx, `delete from t using " + "claims holder where holder.token = t.claim`)\n" +
		"\ttx.Exec(ctx, `update " + "claims set state = $2 where token = $1`)\n" +
		"\ttx.Exec(ctx, `insert into " + "claims (token) values ($1) on conflict (token) do nothing`)\n" +
		"\ttx.Query(ctx, fragment)\n" +
		"\ttx.Query(ctx, fragmentFunction(\"token = $1\"))\n" +
		"\thelper(ctx, tx, \" and c.project = $2\")\n" +
		"\ttx.Query(ctx, `select 1 from claim_sessions where name = $1`)\n" +
		"\ttx.Exec(ctx, `drop index concurrently if exists claims_architect`)\n" +
		"}\n\n" +
		"func reader(s interface{ EveryClaimOfProject(string) }) { s.EveryClaimOfProject(\"p\") }\n"
	root, _ := plantStore(t, planted)
	result, err := claimwalk.Walk(root, "claims", "EveryClaimOfProject", "EveryClaimOfProjectTx")
	if err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, statement := range result.Statements {
		keys = append(keys, statement.Key())
	}
	var want []string
	for order := 1; order <= 9; order++ {
		want = append(want, fmt.Sprintf("internal/store forms %d", order))
	}
	if !slices.Equal(keys, want) {
		t.Fatalf("the walk found %v, want the nine forms of the planted file %v (and not its read of claim_sessions or its drop of claims_architect)", keys, want)
	}
	inventory := map[string]inventoryLine{}
	for i, key := range keys {
		fields := strings.Fields(key)
		kind := "token"
		if i == 5 {
			kind = "upsert"
		}
		inventory[key] = inventoryLine{pkg: fields[0], function: fields[1], order: fields[2], changed: "same", kind: kind}
	}
	failures := strings.Join(inventoryFailures(t, result, inventory), "\n")
	for _, wanted := range []string{"internal/store forms 1 reads claims with no where", "declares Store.Claims", "reader calls EveryClaimOfProject",
		"Store.IssueClaims calls EveryClaimOfProjectTx"} {
		if !strings.Contains(failures, wanted) {
			t.Errorf("the rules do not report %q:\n%s", wanted, failures)
		}
	}
	if strings.Contains(failures, "Store.EveryClaimOfProject calls") {
		t.Errorf("the rules report the store's EveryClaimOfProject, which calls EveryClaimOfProjectTx alone:\n%s", failures)
	}
	delete(inventory, "internal/store forms 9")
	inventory["internal/store gone 1"] = inventoryLine{pkg: "internal/store", function: "gone", order: "1", changed: "same", kind: "token"}
	failures = strings.Join(inventoryFailures(t, result, inventory), "\n")
	for _, wanted := range []string{"internal/store forms 9 sends a statement", "line internal/store gone 1 names no statement"} {
		if !strings.Contains(failures, wanted) {
			t.Errorf("the rules do not report %q:\n%s", wanted, failures)
		}
	}
}

// Inventory clause checks remove every unread part, so no placeholder supplies a where, token
// range or limit. The walk enumerates finite clause functions, including their empty returns.
// Thus called and ranged expose their whole-table alternatives, while known pageLimit and
// pageOrder returns are real SQL text. Independently supplied unread Results still fail closed.
func TestTheClaimsRulesReadNoClauseInAnUnreadPart(t *testing.T) {
	planted := `package store

type querier interface{ Query(any, string, ...any) (any, error) }

func whereClause(byIssue bool) string {
	if byIssue {
		return " where issue = $1"
	}
	return ""
}

func pageLimit() string { return " limit 100" }

func pageOrder() string { return " order by token" }

func ranged(ctx any, tx querier) {
	for _, where := range []string{"", " where issue = $1"} {
		tx.Query(ctx, "select token from claims"+where)
	}
}

func called(ctx any, tx querier, byIssue bool) {
	tx.Query(ctx, "select token from claims"+whereClause(byIssue))
}

func paged(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where project = $1 and token > $2 order by token"+pageLimit())
}

func boundedPage(ctx any, tx querier) {
	tx.Query(ctx, "select token from claims where project = $1 and token > $2"+pageOrder()+" limit 100")
}
`
	root, _ := plantStore(t, planted)
	result, err := claimwalk.Walk(root, "claims")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, statement := range result.Statements {
		got[statement.Key()] = append(got[statement.Key()], statement.Text)
	}
	want := map[string][]string{
		"internal/store ranged 1":      {"select token from claims", "select token from claims where issue = $1"},
		"internal/store called 1":      {"select token from claims", "select token from claims where issue = $1"},
		"internal/store paged 1":       {"select token from claims where project = $1 and token > $2 order by token limit 100"},
		"internal/store boundedPage 1": {"select token from claims where project = $1 and token > $2 order by token limit 100"},
	}
	sameTexts := func(a, b []string) bool {
		return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
	}
	if !maps.EqualFunc(got, want, sameTexts) {
		t.Fatalf("the walk read the planted sends as %v, want %v", got, want)
	}
	// An unread part never supplies a clause, even in a Result the walk did not produce: each
	// Statement planted below holds a where, a token range or a limit only inside an unread part.
	result.Statements = append(result.Statements,
		claimwalk.Statement{
			Package: "internal/store", Function: "indexed", Order: 1,
			Text: "select token from claims{where token > $2 limit 100}", File: "planted.go", Line: 1,
		},
		claimwalk.Statement{
			Package: "internal/store", Function: "unreadPage", Order: 1,
			Text: "select token from claims where project = $1 and token > $2{limit 100}", File: "planted.go", Line: 2,
		},
	)
	kinds := map[string]string{"ranged": "token", "indexed": "project-page", "called": "token", "paged": "project-page", "boundedPage": "project-page", "unreadPage": "project-page"}
	inventory := map[string]inventoryLine{}
	for function, kind := range kinds {
		key := "internal/store " + function + " 1"
		inventory[key] = inventoryLine{pkg: "internal/store", function: function, order: "1", changed: "same", kind: kind}
	}
	failures := strings.Join(inventoryFailures(t, result, inventory), "\n")
	for _, wanted := range []string{
		"internal/store ranged 1 reads claims with no where",
		"internal/store indexed 1 reads claims with no where",
		"internal/store indexed 1 is a page with no token range or no limit",
		"internal/store called 1 reads claims with no where",
		"internal/store unreadPage 1 is a page with no token range or no limit",
	} {
		if !strings.Contains(failures, wanted) {
			t.Errorf("the rules do not report %q:\n%s", wanted, failures)
		}
	}
	for _, function := range []string{"boundedPage", " paged "} {
		if strings.Contains(failures, function) {
			t.Errorf("the rules report %s despite its readable page bounds:\n%s", function, failures)
		}
	}
}

// The send of the unchanged SQL field of a migrations.Migration (internal/store/migrations) is a
// migration only where each caller gives an element of the embedded list migrations.All gives
// (claimwalk's package doc): the walk lists it in Result.Migrations and among no
// statements, and the inventory holds it as one line of the kind migration, so a missing line, a
// line of another kind, a statement read at run time that a line calls a migration, and a
// migration line that names no send each fail. A field SQL of another type or package is not a
// migration and is refused at its send. A migration parameter that its function gives another
// value is no migration either: a load of it reads each value stored to it, the incoming
// {migration.SQL} among them, so the walk either refuses the send at its line naming
// {migration.SQL}, since the planted function has no static caller, or lists the replacement's
// text among the send's texts; either way Result.Migrations does not list the send.
func TestTheWalkListsAMigrationOfTheEmbeddedList(t *testing.T) {
	t.Parallel()
	const head = "package store\n\nimport \"example/%s\"\n\nvar _ migrations.Migration\n\ntype querier interface{ Exec(any, string, ...any) (any, error) }\n\ntype Store struct{}\n\n"
	plant := func(t *testing.T, imported, body string) (string, string, string) {
		t.Helper()
		source := fmt.Sprintf(head, imported) + body
		root, path := plantStore(t, source)
		plantFile(t, root, filepath.Join("internal", "store", "migrations", "migrations.go"),
			"package migrations\n\ntype Migration struct {\n\tVersion int\n\tName, SQL string\n}\n\ntype Other struct{ SQL string }\n\nfunc All() ([]Migration, error) { return nil, nil }\n")
		plantFile(t, root, filepath.Join("internal", "other", "migrations", "migrations.go"), "package migrations\n\ntype Migration struct{ SQL string }\n")
		return root, source, path
	}
	t.Run("the migration's send", func(t *testing.T) {
		t.Parallel()
		root, _, _ := plant(t, "internal/store/migrations", `func (s *Store) apply(ctx any, tx querier, migration migrations.Migration) {
	tx.Exec(ctx, "select pg_advisory_xact_lock($1)", migration.Version)
	tx.Exec(ctx, migration.SQL)
}

func (s *Store) Migrate(ctx any, tx querier) {
	all, _ := migrations.All()
	for _, migration := range all {
		s.apply(ctx, tx, migration)
	}
}

func reads(ctx any, tx querier) {
	tx.Exec(ctx, "select token from claims where token = $1")
}
`)
		result, err := claimwalk.Walk(root, "claims")
		if err != nil {
			t.Fatal(err)
		}
		var migrated, statements []string
		for _, migration := range result.Migrations {
			migrated = append(migrated, migration.Key()+" "+migration.Text)
		}
		for _, statement := range result.Statements {
			statements = append(statements, statement.Key())
		}
		if want := []string{"internal/store Store.apply 1 {migration.SQL}"}; !slices.Equal(migrated, want) {
			t.Errorf("the walk listed the migrations %v, want %v", migrated, want)
		}
		if want := []string{"internal/store reads 1"}; !slices.Equal(statements, want) {
			t.Errorf("the walk listed the statements %v, want %v and no migration among them", statements, want)
		}
		line := func(function, kind string) inventoryLine {
			return inventoryLine{pkg: "internal/store", function: function, order: "1", changed: "same", kind: kind}
		}
		reads, migration := line("reads", "token"), line("Store.apply", "migration")
		whole := map[string]inventoryLine{"internal/store reads 1": reads, "internal/store Store.apply 1": migration}
		if failures := inventoryFailures(t, result, whole); len(failures) > 0 {
			t.Errorf("the rules fail the inventory that holds the statement and the migration:\n%s", strings.Join(failures, "\n"))
		}
		for _, tc := range []struct {
			name      string
			inventory map[string]inventoryLine
			want      string
		}{
			{
				name:      "no line for the migration",
				inventory: map[string]inventoryLine{"internal/store reads 1": reads},
				want:      "internal/store Store.apply 1 sends the SQL of a migration ({migration.SQL}), and the inventory " + claimsInventory + " has no line of the kind migration",
			},
			{
				name:      "the migration under another kind",
				inventory: map[string]inventoryLine{"internal/store reads 1": reads, "internal/store Store.apply 1": line("Store.apply", "token")},
				want:      "internal/store Store.apply 1 sends the SQL of a migration ({migration.SQL}), and the inventory's line names the kind token, not migration",
			},
			{
				name:      "a statement under the kind migration",
				inventory: map[string]inventoryLine{"internal/store reads 1": line("reads", "migration"), "internal/store Store.apply 1": migration},
				want:      "internal/store reads 1 reads claims at run time, and the inventory's line calls it a migration",
			},
			{
				name:      "a migration line that names no send",
				inventory: map[string]inventoryLine{"internal/store reads 1": reads, "internal/store Store.apply 1": migration, "internal/store gone 1": line("gone", "migration")},
				want:      "the inventory's line internal/store gone 1 names no statement the walk finds",
			},
		} {
			if failures := strings.Join(inventoryFailures(t, result, tc.inventory), "\n"); !strings.Contains(failures, tc.want) {
				t.Errorf("%s: the rules do not report %q:\n%s", tc.name, tc.want, failures)
			}
		}
	})
	for _, tc := range []struct {
		name, imported, body string
	}{
		{
			name:     "a field SQL of another type of the migrations package",
			imported: "internal/store/migrations",
			body: `func (s *Store) apply(ctx any, tx querier, migration migrations.Other) {
	tx.Exec(ctx, migration.SQL)
}
`,
		},
		{
			name:     "a type Migration of another package",
			imported: "internal/other/migrations",
			body: `func (s *Store) apply(ctx any, tx querier, migration migrations.Migration) {
	tx.Exec(ctx, migration.SQL)
}
`,
		},
		{
			name:     "a function named apply that sends a field SQL of an unrelated type",
			imported: "internal/store/migrations",
			body: `type job struct{ SQL string }

func (s *Store) apply(ctx any, tx querier, migration job) {
	tx.Exec(ctx, migration.SQL)
}
`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, source, path := plant(t, tc.imported, tc.body)
			result, err := claimwalk.Walk(root, "claims")
			at := plantedAt(t, source, path, "tx.Exec(ctx, migration.SQL)")
			if err == nil || !strings.Contains(err.Error(), "internal/store Store.apply sends at "+at+" ") || !strings.Contains(err.Error(), "{migration.SQL}") {
				t.Fatalf("the walk returned %v and the migrations %v, want it to refuse the send at %s naming {migration.SQL}", err, result.Migrations, at)
			}
		})
	}
	t.Run("a migration value its function gives another value", func(t *testing.T) {
		t.Parallel()
		root, source, path := plant(t, "internal/store/migrations", `func (s *Store) apply(ctx any, tx querier, migration migrations.Migration) {
	migration = migrations.Migration{SQL: "update claims set state = 'x' where token = $1"}
	tx.Exec(ctx, migration.SQL)
}
`)
		result, err := claimwalk.Walk(root, "claims")
		at := plantedAt(t, source, path, "tx.Exec(ctx, migration.SQL)")
		if len(result.Migrations) != 0 {
			t.Errorf("the walk listed the migrations %v, want none: the function sends the value it gives the parameter", result.Migrations)
		}
		if err != nil {
			if !strings.Contains(err.Error(), "internal/store Store.apply sends at "+at+" ") || !strings.Contains(err.Error(), "{migration.SQL}") {
				t.Fatalf("the walk failed with %v, want it to refuse the send at %s naming {migration.SQL}", err, at)
			}
			return
		}
		var texts []string
		for _, statement := range result.Statements {
			if statement.Key() == "internal/store Store.apply 1" && fmt.Sprintf("%s:%d", statement.File, statement.Line) == at {
				texts = append(texts, statement.Text)
			}
		}
		if !slices.Contains(texts, "update claims set state = 'x' where token = $1") {
			t.Errorf("the walk listed %v, want the texts of internal/store Store.apply 1 at %s to hold the replacement", result.Statements, at)
		}
	})
}

// A line of the kind index-build holds one create index concurrently, drop index concurrently or
// reindex index concurrently of an index of claims, and nothing else, so the plan rows' exemption of
// the kind (internal/store's storeInventory) cannot hide a read: each row is a walk's Result of one
// statement whose line names index-build, which the rules pass or fail. A read, a build that is not
// concurrent, and a concurrent build followed by a read after a ; each fail; the three concurrent
// statements pass, the drop and the reindex with no where, which the rules spare such a line.
func TestOnlyAConcurrentIndexStatementOfClaimsTakesTheKindIndexBuild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		text   string
		passes bool
	}{
		{"create index concurrently if not exists claims_architect on claims (tree) where role = 'architect' and not retired", true},
		{"drop index concurrently if exists claims_architect", true},
		{"reindex index concurrently claims_live", true},
		{"select token from claims where project = $1", false},
		{"create index claims_x on claims (tree)", false},
		{"create index concurrently claims_x on claims (tree); select token from claims", false},
	} {
		statement := claimwalk.Statement{Package: "internal/store", Function: "build", Order: 1, Text: tc.text, File: "planted.go", Line: 1}
		inventory := map[string]inventoryLine{statement.Key(): {pkg: "internal/store", function: "build", order: "1", changed: "same", kind: "index-build"}}
		failures := inventoryFailures(t, claimwalk.Result{Statements: []claimwalk.Statement{statement}}, inventory)
		if passes := len(failures) == 0; passes != tc.passes {
			t.Errorf("a line of the kind index-build that holds %q passes the rules = %t (%v), want %t", tc.text, passes, failures, tc.passes)
		}
	}
}
