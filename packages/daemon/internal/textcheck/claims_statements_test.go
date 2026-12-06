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
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/textcheck/claimwalk"
)

var (
	// claimsRoot is the tree the inventory's walk reads: packages/daemon, or another commit's copy
	// of it, unpacked outside the workspace, for -dump-statements.
	claimsRoot = flag.String("root", "../..", "the packages/daemon tree TestEveryStatementThatReadsClaimsIsInTheInventory walks")
	// dumpStatements names a file the walk writes each statement's texts to, one a line (package,
	// function, order, a tab, the text), a statement that can send several texts a line for each:
	// how internal/store/testdata/claims-statements-at-main.txt was made from main's tree. The dump
	// is written, and each literal logged, where the walk fails only on string literals it could
	// not read into a statement (claimwalk.UnheldLiterals), whose Result is whole.
	dumpStatements = flag.String("dump-statements", "", "write each statement the walk finds, a line for each of its texts, to this file")
)

// claimsWalk is the walk of claimsRoot's statements of claims and of its calls of
// EveryClaimOfProject and EveryClaimOfProjectTx, made once for the test binary: the inventory's
// test and the matcher's read the same walk, and only the inventory's reads its calls.
var claimsWalk = sync.OnceValues(func() (claimwalk.Result, error) {
	return claimwalk.Walk(*claimsRoot, "claims", "EveryClaimOfProject", "EveryClaimOfProjectTx")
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
// the plan rows of internal/store and internal/record.
var claimKinds = []string{"token", "upsert", "boot-hash", "issue", "issue-probe", "issues", "session", "tree",
	"tree-live", "live", "project", "project-page", "boot-database"}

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
// fails here, naming it. The walk reads each text a statement can send, through each value its
// function gives a local, a string parameter's incoming value, each return of a fragment function
// that holds table text, the templates of a helper and constants (claimwalk's package doc), and it
// fails, naming the send or the literal, wherever it cannot read a literal of claims, so this test
// fails with it. With -dump-statements alone, a walk that fails only on string literals of claims
// it read into no statement (claimwalk.UnheldLiterals) writes its statements and logs each
// literal, since another commit's tree, as main's, can hold one; any other failure of the walk
// fails the dump too. A statement with no where on claims fails whatever its line says, as
// readClaims(ctx, tx, "") did (store.Claims), but an upsert, whose arbiter is the token's index; a
// page with no token range or no limit fails. A statement that can send several texts is held to
// these rules in each. Neither Store.Claims, Store.ClaimsTx nor supervisor.Claims is declared, and
// only the paths everyClaimReaders names read every claim of the project.
func TestEveryStatementThatReadsClaimsIsInTheInventory(t *testing.T) {
	result, err := claimsWalk()
	if *dumpStatements != "" {
		var unheld *claimwalk.UnheldLiterals
		if err != nil && !errors.As(err, &unheld) {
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
		if unheld != nil {
			for _, literal := range unheld.Literals {
				t.Logf("the walk read this string literal of claims into no statement: %s", literal)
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

// inventoryFailures is each way result breaks inventory and the rules of the walk.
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
		lower := strings.ToLower(statement.Text)
		if !strings.Contains(lower, "where") && !(line.kind == "upsert" && strings.Contains(lower, "on conflict (token)")) {
			failures = append(failures, fmt.Sprintf("%s:%d: %s reads claims with no where:\n\t%s", statement.File, statement.Line, statement.Key(), statement.Text))
		}
		if line.kind == "project-page" && (!strings.Contains(lower, "token >") || !strings.Contains(lower, "limit")) {
			failures = append(failures, fmt.Sprintf("%s:%d: %s is a page with no token range or no limit:\n\t%s", statement.File, statement.Line, statement.Key(), statement.Text))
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
// EveryClaimOfProjectTx, and fail that call made by another method of the store.
func TestTheClaimsWalkFindsEveryForm(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	planted := "package store\n\n" +
		"const fragment = `select c.token " + "from claims c where c.issue = $1`\n\n" +
		"func fragmentFunction(where string) string { return \"select token \" + \"from claims where \" + where }\n\n" +
		"func helper(ctx any, tx querier, filter string) { tx.Query(ctx, fragment+filter) }\n\n" +
		"type querier interface { Query(any, string, ...any) (any, error); Exec(any, string, ...any) (any, error) }\n\n" +
		"type Store struct{}\n\n" +
		"func (s *Store) Claims() {}\n\n" +
		"func (s *Store) EveryClaimOfProject() { s.EveryClaimOfProjectTx() }\n\n" +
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
		"}\n\n" +
		"func reader(s interface{ EveryClaimOfProject(string) }) { s.EveryClaimOfProject(\"p\") }\n"
	if err := os.WriteFile(filepath.Join(dir, "planted.go"), []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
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
		t.Fatalf("the walk found %v, want the nine forms of the planted file %v (and not its read of claim_sessions)", keys, want)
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
