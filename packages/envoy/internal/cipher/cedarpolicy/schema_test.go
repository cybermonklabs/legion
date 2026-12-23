package cedarpolicy

import (
	"strings"
	"testing"
)

func TestSchemaPassesItsOwnCheck(t *testing.T) {
	if err := CheckSchema(schemaText); err != nil {
		t.Fatal(err)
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
