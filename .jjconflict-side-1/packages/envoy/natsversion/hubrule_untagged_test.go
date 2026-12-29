package natsversion

import (
	"encoding/json"
	"testing"
)

// A build without the tag hubruletest keeps its compiled hub rule whatever ENVOY_TEST_HUB_RULE
// says, so no production binary can be given a rule by its environment. The file carries no build
// constraint, since tagged-tests refuses a package whose files name hubruletest in any shape but
// alone; natsversion_hubruletest_test runs only the tests of the files tagged hubruletest, so this
// test runs in natsversion_test's untagged build alone.
func TestABuildWithoutTheTestTagKeepsItsCompiledHubRule(t *testing.T) {
	t.Parallel()
	output, ran, err := hubRuleOfAChild(t, `{"Hold":["catch-up","fan-out"],"Patched":[{"Version":"2.15.4-envoy.1","GitCommit":"abc1234"}]}`)
	if !ran {
		return
	}
	compiled, _ := json.Marshal(CurrentHubRule())
	if err != nil || childRule(output) != string(compiled) {
		t.Errorf("a child with ENVOY_TEST_HUB_RULE set ran with the hub rule %q (%v), want the compiled %s: %s", childRule(output), err, compiled, output)
	}
}
