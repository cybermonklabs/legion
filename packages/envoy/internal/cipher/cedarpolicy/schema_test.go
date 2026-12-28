package cedarpolicy

import (
	"strings"
	"testing"
)

// TestSchemaPassesItsOwnCheck runs the entry the boot runs, so the call that decides whether this
// build starts is the call under test.
func TestSchemaPassesItsOwnCheck(t *testing.T) {
	if err := CheckBuiltSchema(); err != nil {
		t.Fatal(err)
	}
}

// TestAdministerOnBrokerRefused holds the rule that no person administers the broker itself or
// the trust rules: administer applies to a Credential and a Profile alone, and the schema declares
// no TrustRules entity. The control is the same text through the parser with its validation
// dropped, which accepts each one: so each refusal below is the strict validator's and not a
// syntax error, and a credential's administer permit, the case that must keep working, passes
// through both.
func TestAdministerOnBrokerRefused(t *testing.T) {
	const broker = `permit (principal, action == Action::"administer", resource == Broker::"cipher");`
	const rules = `permit (principal, action == Action::"administer", resource == TrustRules::"all");`
	const credential = `permit (principal == Person::"ada@example.com", action == Action::"administer", resource == Credential::"GITHUB_APP");`
	for _, text := range []string{broker, rules} {
		if _, err := ParsePolicy("administer", text); err == nil {
			t.Errorf("accepted %s", text)
		}
		if _, err := parsePolicy("administer", text, nil); err != nil {
			t.Errorf("with validation dropped, %s was refused by something other than the validator: %v", text, err)
		}
	}
	if _, err := ParsePolicy("administer", credential); err != nil {
		t.Errorf("refused a credential's administer permit: %v", err)
	}
}

func TestSchemaCheckRefusesEnumEntity(t *testing.T) {
	checkBadSchema(t, `entity Color enum ["red"];`, "enum")
}

func TestSchemaCheckRefusesActionAttribute(t *testing.T) {
	checkBadSchema(t, `entity E = {"action": Action};`, "action")
	checkBadSchema(t, `entity E = {"details": {"actions": Set<Action>}};`, "action")
}

func TestSchemaCheckRefusesCommonType(t *testing.T) {
	checkBadSchema(t, `type T = {"a": String};`, "common type")
}

func TestSchemaCheckRefusesJSON(t *testing.T) {
	checkBadSchema(t, `{"":{"commonTypes":{"T":{"type":"String"}}}}`, "JSON")
}

func checkBadSchema(t *testing.T, text, want string) {
	t.Helper()
	if err := CheckSchema([]byte(text)); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("CheckSchema(%s) = %v; want error naming %s", text, err, want)
	}
}
