package bus

import (
	"encoding/json"
	"testing"
)

// StreamStatus takes from a STREAM.INFO answer's configuration whether the stream refuses a delete
// of one message, whether it refuses a purge and whether it allows a per-message TTL, each as the
// answer says it.
func TestStreamStatusDecodesDenyDeleteAndAllowMsgTTL(t *testing.T) {
	for _, row := range []struct {
		name, config                    string
		denyDelete, denyPurge, allowTTL bool
	}{
		{"deletes denied, purges allowed and TTLs allowed", `{"deny_delete":true,"deny_purge":false,"allow_msg_ttl":true}`, true, false, true},
		{"deletes allowed, purges denied and TTLs denied", `{"deny_delete":false,"deny_purge":true,"allow_msg_ttl":false}`, false, true, false},
		{"none named", `{}`, false, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var page streamStatusPage
			if err := json.Unmarshal([]byte(`{"config":`+row.config+`,"state":{"first_seq":1,"last_seq":2}}`), &page); err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			if status := page.status(); status.DenyDelete != row.denyDelete || status.DenyPurge != row.denyPurge || status.AllowsMessageTTL != row.allowTTL {
				t.Fatalf("StreamStatus of %s = deny delete %t, deny purge %t, allow TTL %t; want %t, %t, %t",
					row.config, status.DenyDelete, status.DenyPurge, status.AllowsMessageTTL, row.denyDelete, row.denyPurge, row.allowTTL)
			}
		})
	}
}
