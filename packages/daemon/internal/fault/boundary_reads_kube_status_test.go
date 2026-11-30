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

// A Kubernetes answer carries its HTTP status in metav1.Status.Code beside its reason. Code that
// compares that status decides from the Kubernetes boundary's answer outside its policy, which R1
// forbids (dispatch://INFRA-6266/spec#b-r-boundary), so the inventory names it as it names
// metav1.Status.Reason: read through a *StatusError's ErrStatus, and through APIStatus.Status().
func TestTheBoundaryInventoryNamesAKubernetesStatusCodeRead(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/fault")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	const file = "internal/supervise/planted_kube_status.go"
	f, err := parser.ParseFile(fset, file, `package supervise
import (
    "errors"
    apierrors "k8s.io/apimachinery/pkg/api/errors"
)
func plantedStatusErrorCode(err error) bool {
    var se *apierrors.StatusError
    return errors.As(err, &se) && se.ErrStatus.Code == 409
}
func plantedAPIStatusCode(err error) bool {
    var s apierrors.APIStatus
    return errors.As(err, &s) && s.Status().Code == 404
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
	// The planted file's lines that compare a Kubernetes answer's HTTP status.
	for _, line := range []int{8, 12} {
		prefix := fmt.Sprintf("%s %s:%d:", path, file, line)
		found := false
		for _, row := range rows {
			if strings.HasPrefix(row, prefix) && strings.Contains(row, " Kubernetes: ") {
				found = true
			}
		}
		if !found {
			t.Errorf("no Kubernetes read named at %s; the inventory named:\n%s", prefix, strings.Join(rows, "\n"))
		}
	}
}
