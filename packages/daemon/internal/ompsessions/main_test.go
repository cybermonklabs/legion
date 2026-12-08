package ompsessions

import (
	"testing"

	"github.com/sjawhar/envoy/testparallel"
)

// Every test of this package calls t.Parallel() as its first statement or says why not in a
// `// Not parallel:` comment on its first line. testparallel.Require fails naming each test that
// does neither (docs/testing.md, "A test in a daemon package that states the rule runs beside the
// others").
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}
