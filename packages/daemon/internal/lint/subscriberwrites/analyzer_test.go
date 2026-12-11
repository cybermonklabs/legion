package subscriberwrites

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"
)

func TestASubscriberWritingAnotherAggregateIsRefused(t *testing.T) {
	analysistest.Run(t, analysistest.TestData(), Analyzer,
		"github.com/sjawhar/legion/daemon/internal/domain/tree/subscriber",
	)
}
