package main

import "testing"

func TestTheServerAndItsAgentNeverBothPaceToTheWholeQuota(t *testing.T) {
	const deployment = "claude-test"
	floor := barLeastCall
	for _, row := range []struct {
		name    string
		quotas  map[string]int
		ceiling int
		whole   int
	}{
		{"a quota names the deployment", map[string]int{deployment: 1_000_000}, 300_000, 1_000_000},
		{"no quota names the deployment", nil, 1_000_000, 1_000_000},
		{"a quota names another deployment", map[string]int{"other": 50}, 800_000, 800_000},
		{"a ceiling near the smallest call", nil, floor + 1, floor + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			group := modelGroup{Deployment: deployment, TokensPerMinute: row.ceiling}
			agent := barQuotas(row.quotas, group, agentQuotaShare)[deployment]
			server := barQuotas(row.quotas, group, answerQuotaShare)[deployment]
			if agent <= 0 || server <= 0 {
				t.Fatalf("the agent's share is %d and the server's %d of %d, want both above zero", agent, server, row.whole)
			}
			if agent < floor || server < floor {
				t.Errorf("a share under the smallest call, %d: agent %d, server %d", floor, agent, server)
			}
			if row.whole > 2*floor*100/answerQuotaShare && agent+server > row.whole {
				t.Errorf("the agent paces to %d and the server to %d, together past the whole %d", agent, server, row.whole)
			}
			if agent == row.whole && server == row.whole && row.whole > floor {
				t.Errorf("both processes pace to the whole %d", row.whole)
			}
			if other, kept := row.quotas["other"]; kept && barQuotas(row.quotas, group, agentQuotaShare)["other"] != other {
				t.Error("the share changed another deployment's quota")
			}
		})
	}
	if got := barQuotas(map[string]int{deployment: 900}, modelGroup{}, agentQuotaShare); got[deployment] != 900 {
		t.Errorf("with no command-bar group the quotas changed: %v", got)
	}
}
