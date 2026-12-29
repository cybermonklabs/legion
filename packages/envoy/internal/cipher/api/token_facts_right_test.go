package api

import (
	"slices"
	"testing"
)

func TestTheTokenFactsRightIsDispatchsAloneAndOpensOneRoute(t *testing.T) {
	t.Parallel()
	alone := Account{Name: "facts", powers: readsTokenFacts}
	var opened []string
	for _, route := range routes() {
		if route.Handler.auth == authAccount && alone.may(route.Handler.power) {
			opened = append(opened, route.Method+" "+route.Pattern)
		}
	}
	if want := []string{"POST /v1/oauth/token-facts"}; !slices.Equal(opened, want) {
		t.Errorf("the right to read token facts opens %q, want %q", opened, want)
	}
	var holders []string
	for _, name := range KnownCallers() {
		if account, _ := AccountFor(name); account.may(readsTokenFacts) {
			holders = append(holders, name)
		}
	}
	if want := []string{"dispatch"}; !slices.Equal(holders, want) {
		t.Errorf("the right to read token facts is held by %q, want %q", holders, want)
	}
}
