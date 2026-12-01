package fault_test

import (
	"go/importer"
	"go/token"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testtypes"
)

func TestTheBoundaryInventoryNamesDispatchErrorCodeReads(t *testing.T) {
	t.Parallel()
	lookup, err := testtypes.CompiledDependencies(daemonModule + "/internal/dispatch")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checkPlantedBoundaryReads(t, fset, importer.ForCompiler(fset, "gc", lookup),
		"internal/supervise/planted_dispatch_code.go", `package supervise
import d "github.com/sjawhar/legion/daemon/internal/dispatch"
func plantedDispatchCode(refusal *d.Error) bool {
    _ = refusal.Code // carried, not a decision
    if refusal.Code == "ISSUE_CLAIMED" { return true }
    if d.IssueClaimed == string(refusal.Code) { return true }
    switch refusal.Code { case d.IssueClaimed: return true }
    _, code, _ := refusal.DispatchResponse()
    switch code { case "ISSUE_CLAIMED": return true }
    _, otherCode, _ := refusal.DispatchResponse()
    return otherCode != d.IssueClaimed
}
func carryDispatchCode(refusal *d.Error) string {
    _, code, _ := refusal.DispatchResponse()
    return code
}
`, []string{
			"Dispatch: dispatch.Error.Code", "Dispatch: dispatch.Error.Code", "Dispatch: dispatch.Error.Code",
			"Dispatch: dispatch.Error.DispatchResponse code", "Dispatch: dispatch.Error.DispatchResponse code",
		})
}
