package fault_test

import (
	"go/importer"
	"go/token"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

// A SQL state reaches code through PgError's SQLState method as well as its Code field, and
// through fault.SQLState, which is for text and records only; a connection error reaches it
// through a type switch or a type assertion as well as errors.As. Each form, used to decide,
// reads the PostgreSQL boundary's codes outside its policy. The inventory names
// each form as it names the field and the errors.As target.
func TestTheBoundaryInventoryNamesEveryFormOfASQLStateOrConnectErrorRead(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/fault")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	checkPlantedBoundaryReads(t, fset, imports, "internal/supervise/planted_read_forms.go", `package supervise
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
`, []plantedBoundaryRead{
		{9, " PostgreSQL: pgconn.PgError.SQLState"},
		{13, " PostgreSQL: pgconn.ConnectError"},
		{19, " PostgreSQL: pgconn.ConnectError"},
		{23, " PostgreSQL: fault.SQLState"},
	})
}
