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

// TestUnderAnEnforcingFrontAListBesideTheRolesRefusesTheBoot: BROKER_POD_OPERATORS under the
// services family, BROKER_PANE_REGISTRARS and BROKER_OIDC_ACCOUNTS under the exchange family, and
// the two VM exchange lists under the vm family refuse the boot naming the setting and the family. With that family left out, or the front off,
// each loads as it does today.
func TestUnderAnEnforcingFrontAListBesideTheRolesRefusesTheBoot(t *testing.T) {
	for _, c := range []struct {
		setting string
		family  identity.RoleFamily
		other   string
		set     map[string]string
	}{
		{setting: "BROKER_POD_OPERATORS", family: identity.RoleServices, other: "exchange", set: map[string]string{
			"BROKER_SERVICE_LOGINS": adaLoginService + "=" + adaAccount, "BROKER_POD_OPERATORS": adaPodOperator}},
		{setting: "BROKER_PANE_REGISTRARS", family: identity.RoleExchange, other: "services", set: map[string]string{
			"BROKER_PANE_REGISTRARS": sharedWorkerAccount}},
		{setting: "BROKER_OIDC_ACCOUNTS", family: identity.RoleExchange, other: "services", set: map[string]string{
			"BROKER_OIDC_ISSUERS":  "actors=https://actors.example=https://cipher.example=/actor.example/space=/actor.example/uid",
			"BROKER_OIDC_ACCOUNTS": "oidc:actors:team-a=EXAMPLE=ada@example.com"}},
		{setting: "BROKER_VM_EXCHANGE_ACCOUNTS", family: identity.RoleVMs, other: "exchange", set: map[string]string{
			"BROKER_GOOGLE_OIDC_AUDIENCE": "not-a-secret-broker", "BROKER_VM_SERVICES": "example-service=" + exampleVMServiceAccount,
			"BROKER_VM_EXCHANGE_ACCOUNTS": exampleVMServiceAccount + "=EXAMPLE=ada@example.com"}},
		{setting: "BROKER_VM_EXCHANGE_JOB_ACCOUNTS", family: identity.RoleVMs, other: "exchange", set: map[string]string{
			"BROKER_GOOGLE_OIDC_AUDIENCE": "not-a-secret-broker", "BROKER_VM_SERVICES": "example-service=" + exampleVMServiceAccount,
			"BROKER_VM_EXCHANGE_JOB_ACCOUNTS": exampleVMServiceAccount + "=EXAMPLE"}},
	} {
		load := func(mode, families string) error {
			e := withK8sIssuer()
			for k, v := range roleFrontEnv(mode, families) {
				if strings.HasPrefix(k, "BROKER_ROLE_") {
					e[k] = v
				}
			}
			for k, v := range c.set {
				e[k] = v
			}
			_, err := Load(env(e))
			return err
		}
		for _, families := range []string{"", string(c.family)} {
			err := load("enforce", families)
			if err == nil || !strings.Contains(err.Error(), c.setting) || !strings.Contains(err.Error(), string(c.family)) {
				t.Errorf("Load(enforce, BROKER_ROLE_FRONT_FAMILIES=%q, %s set) = %v, want a refusal naming %s and the %s family", families, c.setting, err, c.setting, c.family)
			}
		}
		if err := load("enforce", c.other); err != nil {
			t.Errorf("Load(enforce, BROKER_ROLE_FRONT_FAMILIES=%s, %s set) = %v, want a broker: the %s family is left out", c.other, c.setting, err, c.family)
		}
		for _, mode := range []string{"", "off"} {
			if err := load(mode, ""); err != nil {
				t.Errorf("Load(BROKER_ROLE_FRONT=%q, %s set) = %v, want a broker as today", mode, c.setting, err)
			}
		}
	}
}
