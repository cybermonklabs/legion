package policypurity

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestPolicyPurityRefusesAPlantedImportCallAndGoStatement(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/legion/daemon/internal/domain/tree/policy",
		"github.com/sjawhar/legion/daemon/internal/domain/tree/worker",
	)
}
