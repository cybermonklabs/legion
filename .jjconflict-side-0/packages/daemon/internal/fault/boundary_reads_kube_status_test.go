package fault_test

import (
	"go/importer"
	"go/token"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

// A Kubernetes answer carries its HTTP status in metav1.Status.Code beside its reason. Code that
// compares that status decides from the Kubernetes boundary's answer outside its policy, so the
// inventory names it as it names metav1.Status.Reason.
func TestTheBoundaryInventoryNamesAKubernetesStatusCodeRead(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/fault")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	imports := importer.ForCompiler(fset, "gc", lookup)
	const file = "internal/supervise/planted_kube_status.go"
	checkPlantedBoundaryReads(t, fset, imports, file, `package supervise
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
`, []plantedBoundaryRead{
		{8, " Kubernetes: v1.Status.Code"},
		{12, " Kubernetes: v1.Status.Code"},
	})
}
