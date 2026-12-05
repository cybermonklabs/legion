package fault

import "testing"

func TestPolicyCatchAllRulesCloseTheirRows(t *testing.T) {
	t.Parallel()
	checkClosingRules(t, postgresRows[:])
	checkClosingRules(t, procRows[:])
	checkClosingRules(t, providerRows[:])
	checkClosingRules(t, kubeOperations[:])
	checkClosingRules(t, kubeResendOperations[:])
	checkClosingRules(t, natsPolicy[:])
	checkClosingRules(t, envoyPublishRows[:])
	checkClosingRules(t, envoyStateRows[:])
	checkClosingRules(t, envoyStatusRows[:])
	checkClosingRules(t, dispatchRows[:])
	checkClosingRules(t, githubRows[:])
	checkClosingRules(t, brokerRows[:])
	checkClosingRules(t, brokerTradeRows[:])
	checkClosingRules(t, bucketRows[:])
	checkClosingRules(t, daemonAPIRows[:])
}

func checkClosingRules[T any](t *testing.T, rows []ruleRow[T]) {
	t.Helper()
	for _, row := range rows {
		for i, r := range row.rules {
			if r.matches == nil && i != len(row.rules)-1 {
				t.Errorf("%s: catch-all rule %q hides subsequent rules", row.op, r.input)
			}
		}
	}
}
