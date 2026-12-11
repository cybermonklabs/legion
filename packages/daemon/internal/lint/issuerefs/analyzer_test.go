package issuerefs

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestAnIssueReferenceInAProductionCommentIsRefused(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer, "example")
}
