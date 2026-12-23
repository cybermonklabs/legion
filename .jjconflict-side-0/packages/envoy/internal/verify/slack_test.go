package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

// TestSlack: Slack accepts only a signature its secret made over a timestamp inside the 5-minute
// window. An empty secret checks nothing, so it answers false for every signature, the one made
// with the empty key too.
func TestSlack(t *testing.T) {
	body := []byte(`{"type":"event_callback"}`)
	now := time.Unix(1_700_000_000, 0)
	timestamp := func(offset time.Duration) string { return fmt.Sprintf("%d", now.Add(offset).Unix()) }
	current, old := timestamp(0), timestamp(-10*time.Minute)
	oldEdge, newEdge := timestamp(-300*time.Second), timestamp(300*time.Second)
	tooOld, tooNew := timestamp(-301*time.Second), timestamp(301*time.Second)
	sign := func(secret, ts string) string {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(fmt.Sprintf("v0:%s:%s", ts, string(body))))
		return "v0=" + hex.EncodeToString(mac.Sum(nil))
	}
	for _, tc := range []struct {
		name, secret, timestamp, signature string
		want                               bool
	}{
		{name: "no secret, a signature made with the empty key", timestamp: current, signature: sign("", current)},
		{name: "control: a secret and its signature", secret: "secret", timestamp: current, signature: sign("secret", current), want: true},
		{name: "control: another secret's signature", secret: "wrong", timestamp: current, signature: sign("secret", current)},
		{name: "control: a secret and a bad digest", secret: "secret", timestamp: current, signature: "v0=deadbeef"},
		{name: "control: a secret and no signature", secret: "secret", timestamp: current},
		{name: "control: a stale timestamp, signed over that timestamp", secret: "secret", timestamp: old, signature: sign("secret", old)},
		{name: "signed 300 seconds ago", secret: "secret", timestamp: oldEdge, signature: sign("secret", oldEdge), want: true},
		{name: "signed 300 seconds ahead", secret: "secret", timestamp: newEdge, signature: sign("secret", newEdge), want: true},
		{name: "signed 301 seconds ago", secret: "secret", timestamp: tooOld, signature: sign("secret", tooOld)},
		{name: "signed 301 seconds ahead", secret: "secret", timestamp: tooNew, signature: sign("secret", tooNew)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Slack(tc.secret, body, tc.timestamp, tc.signature, now)
			t.Logf("Slack(secret set %v, timestamp %s, signature %q) = %v", tc.secret != "", tc.timestamp, tc.signature, got)
			if got != tc.want {
				t.Fatalf("Slack(secret=%q, timestamp=%s, signature=%q) = %v, want %v", tc.secret, tc.timestamp, tc.signature, got, tc.want)
			}
		})
	}
}
