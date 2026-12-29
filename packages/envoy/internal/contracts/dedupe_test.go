package contracts

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDedupeKeyNamesTheUpstreamEvent(t *testing.T) {
	t.Parallel()
	fixture := readDedupeKeys(t)
	if len(fixture.Keys) == 0 {
		t.Fatal("the dedupe-key fixture holds no rows")
	}
	for _, row := range fixture.Keys {
		if got := DedupeKeyNamesTheUpstreamEvent(row.Envelope); got != row.Names {
			t.Errorf("%s: DedupeKeyNamesTheUpstreamEvent = %v, want %v", row.Name, got, row.Names)
		}
	}
}

func TestIsLegionOutboxKey(t *testing.T) {
	t.Parallel()
	fixture := readDedupeKeys(t)
	daemonRows := 0
	for _, row := range fixture.OutboxKeys {
		if got := IsLegionOutboxKey(row.Key); got != row.ListenerHashes {
			t.Errorf("%s: IsLegionOutboxKey(%q) = %v, want %v", row.Name, row.Key, got, row.ListenerHashes)
		}
		if row.DaemonRow > 0 {
			daemonRows++
			if !row.ListenerHashes {
				t.Errorf("%s: the daemon writes %q, and the fixture has the listener not hash it", row.Name, row.Key)
			}
		}
	}
	if daemonRows == 0 {
		t.Fatal("the fixture's outbox_keys hold no key the daemon writes")
	}
}

func TestAReceiversDedupeKeyNamesNoOtherSession(t *testing.T) {
	t.Parallel()
	const receiver, other = "ses_receiver", "ses_other"
	mention := AgentSendDedupeKey(other, "a-comment:role:reviewer:steer")
	for name, key := range map[string]string{
		"an event's":                         "dispatch-41",
		"an event's, through a role":         RoleForwardDedupePrefix + "dispatch-41",
		"a role publish's":                   RoleForwardDedupePrefix + "publish.a-message:btw",
		"the receiver's own send":            AgentSendDedupeKey(receiver, "a-comment:role:reviewer:steer"),
		"the receiver's own, through a role": RoleForwardDedupePrefix + AgentSendDedupeKey(receiver, "a-message:btw"),
	} {
		if got := ReceiverDedupeKey(key, receiver); got != key {
			t.Errorf("%s key = %q, want it as it is: %q", name, got, key)
		}
	}
	digests := map[string]string{}
	for _, key := range []string{mention, RoleForwardDedupePrefix + mention, AgentSendDedupeKey(receiver+"_too", "a-message:btw")} {
		got := ReceiverDedupeKey(key, receiver)
		if strings.Contains(got, other) || strings.Contains(got, "_too") || got != ReceiverDedupeKey(key, receiver) {
			t.Errorf("the key of another session's send = %q, want one digest that names no session", got)
		}
		if earlier, taken := digests[got]; taken {
			t.Errorf("%q and %q share the digest %q", earlier, key, got)
		}
		digests[got] = key
	}
}

type dedupeKeys struct {
	Keys []struct {
		Name     string   `json:"name"`
		Envelope Envelope `json:"envelope"`
		Names    bool     `json:"names"`
	} `json:"keys"`
	OutboxKeys []struct {
		Name           string `json:"name"`
		Key            string `json:"key"`
		DaemonRow      int64  `json:"daemon_row"`
		ListenerHashes bool   `json:"listener_hashes"`
	} `json:"outbox_keys"`
}

func readDedupeKeys(t *testing.T) dedupeKeys {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture dedupeKeys
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	return fixture
}
