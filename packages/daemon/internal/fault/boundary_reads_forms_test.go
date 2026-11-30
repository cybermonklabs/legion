package fault_test

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

// A SQL state reaches code through PgError's SQLState method as well as its Code field, and
// through fault.SQLState, which is for text and records only; a connection error reaches it
// through a type switch or a type assertion as well as errors.As. Each form, used to decide,
// decides from the PostgreSQL boundary's codes outside its policy, which R1 forbids
// (dispatch://INFRA-6266/spec#b-r-boundary), so the inventory names each one as it names the
// field and the errors.As target.
func TestTheBoundaryInventoryNamesEveryFormOfASQLStateOrConnectErrorRead(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/fault")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	const file = "internal/supervise/planted_read_forms.go"
	f, err := parser.ParseFile(fset, file, `package supervise
import (
    "errors"
    pg "github.com/jackc/pgx/v5/pgconn"
    "github.com/sjawhar/legion/daemon/internal/fault"
)
func plantedSQLState(err error) bool {
    var e *pg.PgError
    return errors.As(err, &e) && e.SQLState() == "28P01"
}
func plantedConnectErrorSwitch(err error) bool {
    switch err.(type) {
    case *pg.ConnectError:
        return true
    }
    return false
}
func plantedConnectErrorAssertion(err error) bool {
    _, ok := err.(*pg.ConnectError)
    return ok
}
func plantedPolicySQLState(err error) bool {
    return fault.SQLState(err) == "40001"
}
`, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	path := daemonModule + "/internal/supervise"
	pkg, err := testtypes.CheckFiles(fset, imports, path, []*ast.File{f})
	if err != nil {
		t.Fatal(err)
	}
	rows := readBoundaryCodes(fset, ".", pkg)
	// The planted file's lines that decide from a SQL state or a connection error: the SQLState
	// method, the type switch's case, the type assertion, and the compare of fault.SQLState.
	for _, line := range []int{9, 13, 19, 23} {
		prefix := fmt.Sprintf("%s %s:%d:", path, file, line)
		found := false
		for _, row := range rows {
			if strings.HasPrefix(row, prefix) && strings.Contains(row, " PostgreSQL: ") {
				found = true
			}
		}
		if !found {
			t.Errorf("no PostgreSQL read named at %s; the inventory named:\n%s", prefix, strings.Join(rows, "\n"))
		}
	}
}
