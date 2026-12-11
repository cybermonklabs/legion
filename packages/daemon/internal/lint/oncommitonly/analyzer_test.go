package oncommitonly

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestOnCommitOutsideTheEngineIsRefused(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/legion/daemon/internal/domain/tree",
		"github.com/sjawhar/legion/daemon/internal/engine",
		"github.com/sjawhar/legion/daemon/internal/engine/worker",
		"github.com/sjawhar/legion/daemon/internal/engineextra",
		"github.com/sjawhar/legion/daemon/internal/store",
		"github.com/sjawhar/legion/daemon/internal/store/worker",
	)
}
