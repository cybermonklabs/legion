package fault_test

import (
	"go/importer"
	"go/token"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

// An HTTP status or a Dispatch error code copied into a local and compared later in the same
// function decides from the boundary's answer as much as a compare of the field itself, so the
// inventory names the compare, as it does for a copied SQL state, errno or provider status.
func TestTheBoundaryInventoryNamesACopiedHTTPStatusOrDispatchCode(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/dispatch")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checkPlantedBoundaryReads(t, fset, importer.ForCompiler(fset, "gc", lookup),
		"internal/supervise/planted_http_dispatch.go", `package supervise
import (
    "errors"
    "net/http"
    "github.com/sjawhar/legion/daemon/internal/dispatch"
)
func plantedCopiedStatus(resp *http.Response) bool {
    status := resp.StatusCode
    return status >= 500
}
func plantedCopiedDispatchCode(err error) bool {
    var refusal *dispatch.Error
    if !errors.As(err, &refusal) {
        return false
    }
    code := refusal.Code
    return code == "ISSUE_CLOSED"
}
`, []plantedBoundaryRead{
			{9, " Dispatch: http.Response.StatusCode"},
			{17, " Dispatch: dispatch.Error.Code"},
		})
}
