package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_FORCE_START_OWNER": testForceStartOwnerSetting,
})

func testForceStartOwnerSetting(t *testing.T) {
	t.Helper()
	if boot := resolveWith(t, map[string]string{"DISPATCH_FORCE_START_OWNER": " owner@example.com "}); boot.ForceStartOwner != "owner@example.com" {
		t.Errorf("ForceStartOwner = %q, want the configured canonical identity", boot.ForceStartOwner)
	}
	if boot := resolveWith(t, nil); boot.ForceStartOwner != "" {
		t.Errorf("unset ForceStartOwner = %q, want no seeded owner", boot.ForceStartOwner)
	}
	for _, value := range []string{"Owner@example.com", "owner", "owner@", "@example.com", "owner@example.com,another@example.com", "owner@example.com another@example.com"} {
		refusedWith(t, map[string]string{"DISPATCH_FORCE_START_OWNER": value}, "DISPATCH_FORCE_START_OWNER must be one lowercase email")
	}
}

func TestForceStartOwnerSetting(t *testing.T) {
	t.Parallel()
	testForceStartOwnerSetting(t)
}

func TestTheForceStartOwnerSeedIsAppliedBeforeServing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	served := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		Env: map[string]string{"DISPATCH_FORCE_START_OWNER": "owner@example.com"},
	})
	served.waitHealthy(t)
	var giver string
	if err := database.Pool.QueryRow(t.Context(), `select granted_by from explicit_scope_grants where person = 'owner@example.com' and scope = 'force-start'`).Scan(&giver); err != nil || giver != "deployment-configuration" {
		t.Errorf("boot did not seed the configured owner's explicit grant before serving: giver=%q err=%v", giver, err)
	}
}
