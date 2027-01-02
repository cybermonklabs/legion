package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func TestOnlyTheKeyOnceAsTrueAsksForADryRun(t *testing.T) {
	t.Parallel()
	tries := RouteFromPolicy(http.MethodPost, "/api/v2/things", routing.Policy{DryRunKey: "dry_run"}, nil, routing.RequestBody{})
	for query, want := range map[string]bool{
		"dry_run=true":              true,
		"dry%5Frun=true":            true,
		"session=s1&dry_run=true":   true,
		"":                          false,
		"dry_run":                   false,
		"dry_run=":                  false,
		"dry_run=false":             false,
		"dry_run=TRUE":              false,
		"dry_run=1":                 false,
		"dry_run=+true":             false,
		"dry_run=true&dry_run=true": false,
		"dry_run=true&dry_run=":     false,
		"Dry_Run=true":              false,
		"dry_run=true&a=%zz":        false,
		"dry_run=true;a=b":          false,
	} {
		if asked := tries.AsksDryRun(httptest.NewRequest(http.MethodPost, "/api/v2/things?"+query, nil)); asked != want {
			t.Errorf("the query %q asks for a dry run: %t, want %t", query, asked, want)
		}
	}
	without := RouteFromPolicy(http.MethodPost, "/api/v2/things", routing.Policy{}, nil, routing.RequestBody{})
	for _, query := range []string{"dry_run=true", "=true"} {
		if without.AsksDryRun(httptest.NewRequest(http.MethodPost, "/api/v2/things?"+query, nil)) {
			t.Errorf("the query %q asks a route that states no dry run for one", query)
		}
	}
}

func TestADryRunAdmitsATokenThatMayOnlyComputeAndNoOtherLimitedToken(t *testing.T) {
	t.Parallel()
	write := RouteFromPolicy(http.MethodPost, "/api/v2/things", routing.Policy{DryRunKey: "dry_run"}, nil, routing.RequestBody{})
	dryRun := write.ForDryRuns()
	refusal := func(actor model.Actor, route ApiRoute) string {
		refused, _ := LimitedCallerRefusal(actor, LimitedTokenFactsOf(&route), limitedTokenMessages{}, http.MethodPost, StepPath{}).(*apicode.Refused)
		if refused == nil {
			return ""
		}
		return refused.Code.Name()
	}
	for who, test := range map[string]struct {
		actor            model.Actor
		asWrite, asTrial string
	}{
		"a token with no limit":               {model.Actor{Credential: &model.Credential{}}, "", ""},
		"a sign-in that may approve":          {model.Actor{Credential: &model.Credential{SignInApprove: true}}, "", ""},
		"a token that may only compute":       {model.Actor{Credential: &model.Credential{Delegated: true}}, "DELEGATION_ONLY_TOKEN", ""},
		"a read-only token":                   {model.Actor{Credential: &model.Credential{ReadOnly: true}}, "READ_ONLY_TOKEN", "READ_ONLY_TOKEN"},
		"a read-only token at a past time":    {model.Actor{Credential: &model.Credential{ReadOnly: true, Cut: time.Unix(1, 0)}}, "READ_ONLY_TOKEN", "READ_ONLY_TOKEN"},
		"a token for results":                 {model.Actor{Credential: &model.Credential{ResultsOnly: true}}, "RESULTS_ONLY_TOKEN", "RESULTS_ONLY_TOKEN"},
		"a token that may only approve":       {model.Actor{Credential: &model.Credential{ApproveOnly: true}}, "APPROVE_ONLY_TOKEN", "APPROVE_ONLY_TOKEN"},
		"a token for deploys":                 {model.Actor{Credential: &model.Credential{DeploysOnly: true}}, "DEPLOYS_ONLY_TOKEN", "DEPLOYS_ONLY_TOKEN"},
		"the publisher of the staging report": {model.Actor{Service: new(LegionPublisherService), Credential: &model.Credential{ReadOnly: true}}, "READ_ONLY_TOKEN", "READ_ONLY_TOKEN"},
	} {
		if asWrite, asTrial := refusal(test.actor, write), refusal(test.actor, dryRun); asWrite != test.asWrite || asTrial != test.asTrial {
			t.Errorf("%s is refused the write with %q and its dry run with %q, want %q and %q", who, asWrite, asTrial, test.asWrite, test.asTrial)
		}
	}
}
