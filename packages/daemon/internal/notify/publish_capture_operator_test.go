package notify

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
)

const (
	capturedAnswersDirVariable       = "LEGION_TEST_PUBLISH_FIXTURES"
	capturedListenerRevisionVariable = "LEGION_TEST_PUBLISH_LISTENER_REVISION"
)

func capturedRun() (fixtures capturedFixtures, captured bool, err error) {
	dir, revision := os.Getenv(capturedAnswersDirVariable), os.Getenv(capturedListenerRevisionVariable)
	switch {
	case dir == "" && revision == "":
		return capturedFixtures{}, false, nil
	case dir == "" || revision == "":
		return capturedFixtures{}, false, fmt.Errorf("%s is %q and %s is %q: a capture names both its directory and its listener commit",
			capturedAnswersDirVariable, dir, capturedListenerRevisionVariable, revision)
	case !capturedCommit.MatchString(revision):
		return capturedFixtures{}, false, fmt.Errorf("%s names the directory %s, but %s names %q, not the full commit of the listener its fixtures were captured from",
			capturedAnswersDirVariable, dir, capturedListenerRevisionVariable, revision)
	}
	return capturedFixtures{dir: dir, listener: revision}, true, nil
}

// TestACapturedPublishAnswerHoldsItsRule is the judge of an ordinary capture.sh run: the directory
// capturedAnswersDirVariable names holds no file that no answer of capturedAnswerRules owns, and,
// in a subtest of each id, that answer's fixture, captured from the listener commit
// capturedListenerRevisionVariable names and holding every rule of its answer. capture.sh runs the
// subtest of one id over a directory that holds that fixture alone. Without either variable it
// skips: publish_request_test.go replays the committed fixtures of capturedAnswersDir.
func TestACapturedPublishAnswerHoldsItsRule(t *testing.T) {
	t.Parallel()
	fixtures, captured, err := capturedRun()
	if err != nil {
		t.Fatal(err)
	}
	if !captured {
		t.Skipf("judges a capture.sh run alone: set %s and %s", capturedAnswersDirVariable, capturedListenerRevisionVariable)
	}
	for _, problem := range unlistedCaptureProblems(fixtures.dir, capturedAnswerRules) {
		t.Error(problem)
	}
	for _, id := range slices.Sorted(maps.Keys(capturedAnswerRules)) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			for _, problem := range capturedFixtureProblems(fixtures, id) {
				t.Error(problem)
			}
		})
	}
}
