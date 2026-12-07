package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func configurationBrokerEnv(t *testing.T, database string, values map[string]string) []string {
	t.Helper()
	names := make([]string, 0, len(values))
	for name := range values {
		names = append(names, name)
	}
	sort.Strings(names)
	env := []string{"BROKER_DATABASE_URL=" + database, "BROKER_LISTEN_ADDR=127.0.0.1:0", "BROKER_PUBLIC_URL=http://127.0.0.1:0"}
	for _, name := range names {
		env = append(env, name+"="+values[name])
	}
	return env
}

func adoptedIdentity(t *testing.T, broker *brokerProcess) policy.HeadIdentity {
	t.Helper()
	lines := recordsWith(broker.Boot, policy.PolicyRevisionMessage, nil)
	if len(lines) != 1 {
		t.Fatalf("adoption lines=%d, want one before listening; boot:\n%s", len(lines), broker.Boot)
	}
	text, ok := lines[0]["identity"].(string)
	if !ok {
		t.Fatalf("identity is not one canonical string: %+v", lines[0])
	}
	var identity policy.HeadIdentity
	if err := json.Unmarshal([]byte(text), &identity); err != nil {
		t.Fatal(err)
	}
	canonical, err := identity.Canonical()
	if err != nil || string(canonical) != text {
		t.Fatalf("adoption identity is not canonical: %q %v", text, err)
	}
	return identity
}

func TestAConfigurationConflictFailsStartup(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	database := storetest.URL(t)
	values := withSettings(map[string]string{"BROKER_MEMORY_SECRETS_FILE": emptyMemoryFile(t), "BROKER_UPPERCASE_NAMES": "on"})
	first := startBroker(t, brokerOptions{Binary: binary, Env: configurationBrokerEnv(t, database, values)})
	requireHealthy(t, first.Addr)
	values["BROKER_UPPERCASE_NAMES"] = "off"
	second := startBroker(t, brokerOptions{Binary: binary, NoWaitForListening: true, Env: configurationBrokerEnv(t, database, values)})
	testwait.Until(t, "the conflicting binary to refuse startup or incorrectly begin serving", func() (string, bool) {
		select {
		case <-second.Exited:
			return second.Log(), true
		default:
		}
		return second.Log(), len(recordsWith(second.Log(), "broker listening", nil)) != 0
	})
	select {
	case <-second.Exited:
	default:
		t.Fatal("same-generation configuration conflict served requests")
	}
	if second.Cmd.ProcessState.Success() {
		t.Fatal("configuration conflict exited successfully")
	}
	for _, want := range []string{"candidate generation=0", "head revision=1", "configuration="} {
		if !strings.Contains(second.Log(), want) {
			t.Fatalf("startup conflict lacks %q:\n%s", want, second.Log())
		}
	}
	requireHealthy(t, first.Addr)
}
