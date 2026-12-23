package main

import (
	"slices"
	"testing"
)

func TestSignInComparisonsUseValidatedFactsWithoutAcceptingFences(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, identity, domain string
		group                  bool
		want                   []string
	}{
		{"open identity fence preserves valid pair", "oauth", "example.com", true, []string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_GROUP: conflict"}},
		{"malformed domain supplies no fact", "oauth", "Example.COM", true, []string{"DISPATCH_IDENTITY: invalid", "DISPATCH_SIGNIN_DOMAIN: invalid"}},
		{"malformed header grants no acting identity", "header:Authorization", "example.com", false, []string{"DISPATCH_IDENTITY: invalid"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			env := map[string]string{
				"HOME": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(),
				"DATABASE_URL": "postgres://dispatch@127.0.0.1:5432/dispatch", "DISPATCH_AGENT_TOKEN": "agent-token",
				"DISPATCH_IDENTITY": row.identity, "DISPATCH_SIGNIN_DOMAIN": row.domain,
			}
			if row.group {
				env["DISPATCH_SIGNIN_GROUP"] = "admins"
			}
			_, _, problems := collectConfigJudged(envGetter(env), nil)
			r1CheckExpected(t, problems.found, row.want)
			if row.group && row.domain == "example.com" {
				if problems.judgments.state("DISPATCH_SIGNIN_DOMAIN") != judgmentOpen {
					t.Error("the validated domain fact accepted the unrelated identity fence")
				}
				if !slices.ContainsFunc(problems.judgments.checks, func(check settingJudgment) bool {
					return check.name == "DISPATCH_SIGNIN_GROUP" && check.state == judgmentRefused &&
						slices.ContainsFunc(check.facts, func(fact judgmentFact) bool { return fact.name == "DISPATCH_SIGNIN_DOMAIN" && fact.valid })
				}) {
					t.Error("the pair conflict has no validated domain fact")
				}
			}
		})
	}
}
