package main

import "testing"

func TestAGroupKeepsItsCompanionsWhenItsTriggerNeedsOne(t *testing.T) {
	t.Parallel()
	env := envGetter(map[string]string{
		"DATABASE_URL":         "postgres://dispatch@127.0.0.1:5432/dispatch",
		"DISPATCH_AGENT_TOKEN": "agent-token", "HOME": t.TempDir(), "XDG_CONFIG_HOME": t.TempDir(),
		"DISPATCH_SIGNIN_DOMAIN": "example.com",
	})
	_, _, problems := collectConfigJudged(env, nil)
	r1CheckExpected(t, problems.found, []string{
		"DISPATCH_SIGNIN_CLIENT_ID: required", "DISPATCH_SIGNIN_CLIENT_SECRET: required", "DISPATCH_SIGNIN_ISSUER: required",
	})
	if got := problems.judgments.state("DISPATCH_SIGNIN_DOMAIN"); got != judgmentOpen {
		t.Errorf("domain state = %v; want open", got)
	}
}
