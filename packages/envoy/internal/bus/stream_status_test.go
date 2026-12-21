package bus

import (
	"encoding/json"
	"testing"
)

// StreamStatus takes from a STREAM.INFO answer's configuration whether the stream refuses a delete
// of one message and whether it allows a per-message TTL, each as the answer says it.
func TestStreamStatusDecodesDenyDeleteAndAllowMsgTTL(t *testing.T) {
	for _, row := range []struct {
		name, config         string
		denyDelete, allowTTL bool
	}{
		{"deletes denied and TTLs allowed", `{"deny_delete":true,"allow_msg_ttl":true}`, true, true},
		{"deletes allowed and TTLs denied", `{"deny_delete":false,"allow_msg_ttl":false}`, false, false},
		{"neither named", `{}`, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var page streamStatusPage
			if err := json.Unmarshal([]byte(`{"config":`+row.config+`,"state":{"first_seq":1,"last_seq":2}}`), &page); err != nil {
				t.Fatalf("decode the answer: %v", err)
			}
			if status := page.status(); status.DenyDelete != row.denyDelete || status.AllowsMessageTTL != row.allowTTL {
				t.Fatalf("StreamStatus of %s = deny delete %t, allow TTL %t; want %t, %t", row.config, status.DenyDelete, status.AllowsMessageTTL, row.denyDelete, row.allowTTL)
			}
		})
	}
}
