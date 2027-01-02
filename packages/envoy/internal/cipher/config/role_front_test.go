package config

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

func roleFrontEnv(mode, families string) map[string]string {
	e := validEnv()
	e["BROKER_ROLE_FRONT"] = mode
	e["BROKER_ROLE_GROUP"] = "access-broker-{role}@example.com"
	e["BROKER_ROLE_PRINCIPAL_PREFIX"] = "wp-"
	e["BROKER_ROLE_FRONT_FAMILIES"] = families
	return e
}

func TestUnderAnEnforcingFrontTheFamiliesSettingNamesWhatTheRolesDecide(t *testing.T) {
	for _, unset := range []string{"", "  "} {
		cfg, err := Load(env(roleFrontEnv("enforce", unset)))
		if err != nil {
			t.Fatalf("Load(enforce, BROKER_ROLE_FRONT_FAMILIES=%q) = %v, want a broker", unset, err)
		}
		for _, family := range identity.RoleFamilies {
			if !cfg.RoleFront.Decides(family) {
				t.Errorf("BROKER_ROLE_FRONT_FAMILIES=%q under enforce: Decides(%s) = false, want every family", unset, family)
			}
		}
	}
	cfg, err := Load(env(roleFrontEnv("enforce", " powers, vm ")))
	if err != nil {
		t.Fatalf("Load(enforce, BROKER_ROLE_FRONT_FAMILIES=powers,vm) = %v, want a broker", err)
	}
	for _, family := range identity.RoleFamilies {
		if want := family == identity.RolePowers || family == identity.RoleVMs; cfg.RoleFront.Decides(family) != want {
			t.Errorf("BROKER_ROLE_FRONT_FAMILIES=powers,vm: Decides(%s) = %v, want %v", family, !want, want)
		}
	}
	if !cfg.RoleFront.Enforced() {
		t.Error("BROKER_ROLE_FRONT_FAMILIES=powers,vm: the front does not enforce; want it enforcing, so a Google-issued credential of a workload principal is refused whatever the families")
	}
}

func TestAnUnknownOrRepeatedFamilyRefusesTheBoot(t *testing.T) {
	for _, families := range []string{"powers,exchnage", "powers,,vm", "powers,powers", "Powers", "exchange vm"} {
		_, err := Load(env(roleFrontEnv("enforce", families)))
		if err == nil || !strings.Contains(err.Error(), "BROKER_ROLE_FRONT_FAMILIES") {
			t.Errorf("Load(enforce, BROKER_ROLE_FRONT_FAMILIES=%q) = %v, want a refusal naming BROKER_ROLE_FRONT_FAMILIES", families, err)
		}
	}
}

func TestWithTheFrontOffTheFamiliesSettingIsNotRead(t *testing.T) {
	for _, mode := range []string{"", "off"} {
		cfg, err := Load(env(roleFrontEnv(mode, "not-a-family")))
		if err != nil {
			t.Fatalf("Load(BROKER_ROLE_FRONT=%q, BROKER_ROLE_FRONT_FAMILIES=not-a-family) = %v, want a broker: the setting is read only under enforce", mode, err)
		}
		for _, family := range identity.RoleFamilies {
			if cfg.RoleFront.Decides(family) {
				t.Errorf("BROKER_ROLE_FRONT=%q: Decides(%s) = true, want no family", mode, family)
			}
		}
	}
}

func TestAnEnforcingFrontNeedsItsPrincipalPrefix(t *testing.T) {
	e := roleFrontEnv("enforce", "")
	delete(e, "BROKER_ROLE_PRINCIPAL_PREFIX")
	if _, err := Load(env(e)); err == nil || !strings.Contains(err.Error(), "BROKER_ROLE_PRINCIPAL_PREFIX") {
		t.Errorf("Load(enforce, no BROKER_ROLE_PRINCIPAL_PREFIX) = %v, want a refusal naming it", err)
	}
}
