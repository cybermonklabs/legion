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

// An HTTP status or a Dispatch error code copied into a local and compared later in the same
// function decides from the boundary's answer as much as a compare of the field itself, so the
// inventory names the compare, as it does for a copied SQL state, errno or provider status
// (dispatch://INFRA-6266/comment/d8e09674-6799-4cd4-bad5-c1219e5f05c5, point 3).
func TestTheBoundaryInventoryNamesACopiedHTTPStatusOrDispatchCode(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/dispatch")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	const file = "internal/supervise/planted_http_dispatch.go"
	f, err := parser.ParseFile(fset, file, `package supervise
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
	// The planted file's compares of a copied status (line 9) and of a copied Dispatch code (line 17).
	for _, line := range []int{9, 17} {
		prefix := fmt.Sprintf("%s %s:%d:", path, file, line)
		found := false
		for _, row := range rows {
			if strings.HasPrefix(row, prefix) && strings.Contains(row, " Dispatch: ") {
				found = true
			}
		}
		if !found {
			t.Errorf("no Dispatch read named at %s; the inventory named:\n%s", prefix, strings.Join(rows, "\n"))
		}
	}
}
