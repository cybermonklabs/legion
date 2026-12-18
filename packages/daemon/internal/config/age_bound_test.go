package config

import (
	"strings"
	"testing"
)

// notAPodBound is each top-level key whose name holds a drain or a maximum age but which bounds no
// issue pod, with the reason it bounds none.
var notAPodBound = map[string]string{
	"controller_session_max_age_hours": "it bounds the age of the project controller's session, read from its id, past which a " +
		"launch the daemon makes of the controller anyway starts a fresh session: it starts no launch and replaces no pod, " +
		"and the controller's pod is outside the rule (dispatch://INFRA-4754 R5)",
}

// No key of the daemon's configuration bounds how long an issue pod may run on its old image and
// settings (dispatch://INFRA-4754 R4): a pod whose drift only drains keeps working until a release
// of it, however old. A top-level key whose name holds a drain or a maximum age is such a bound,
// unless notAPodBound names it with its reason.
func TestNoKeySetsAnAgeBound(t *testing.T) {
	if len(topLevelKeys) == 0 {
		t.Fatal("the key table holds no top-level key, so this test reads nothing")
	}
	exempt := map[string]bool{}
	for _, key := range topLevelKeys {
		if !strings.Contains(key.Name, "drain") && !strings.Contains(key.Name, "max_age") {
			continue
		}
		if notAPodBound[key.Name] != "" {
			exempt[key.Name] = true
			continue
		}
		t.Errorf("the top-level key %q bounds a pod's age, which no key may", key.Name)
	}
	for name := range notAPodBound {
		if !exempt[name] {
			t.Errorf("notAPodBound names %q, which the key table holds no more: drop it", name)
		}
	}
}
