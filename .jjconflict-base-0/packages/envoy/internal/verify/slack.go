package verify

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// Slack verifies a Slack request's v0= signature and that its timestamp is within 5 minutes of now.
// An empty secret checks nothing, so it answers false for every signature.
func Slack(secret string, body []byte, timestamp string, signature string, now time.Time) bool {
	if secret == "" || !strings.HasPrefix(signature, "v0=") || timestamp == "" {
		return false
	}
	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return false
	}
	if delta := now.Unix() - ts; delta > 300 || delta < -300 {
		return false
	}
	return hmac.Equal([]byte(SlackSignature(secret, timestamp, body)), []byte(signature))
}

// SlackSignature is the X-Slack-Signature value Slack sends with body at timestamp (its
// X-Slack-Request-Timestamp) under secret: v0= and the hex HMAC-SHA256 of the base string
// v0:<timestamp>:<body>. A sender of test deliveries signs with it, so the signature it writes is
// the one Slack checks.
func SlackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}
