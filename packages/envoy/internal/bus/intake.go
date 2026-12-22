package bus

import (
	"crypto/sha256"
	"encoding/hex"
)

// Intake's stores and route durables are provisioned before the receiver starts.
const (
	IntakeDeliveriesStream     = "ENVOY_INTAKE_DELIVERIES"
	IntakeDeliverySubjects     = "envoy.intake.deliveries"
	IntakeDeliveryFenceSubject = IntakeDeliverySubjects + ".fence"
	IntakeGitHubDurable        = "envoy-intake-github"
	IntakeSlackDurable         = "envoy-intake-slack"
	IntakeBodiesBucket         = "envoy_intake_bodies"
	// IntakeReceiverInbox lies outside other serving grants' reply families.
	IntakeReceiverInbox = "_INBOX_envoy._intake_receiver"
)

// SenderToken is the lowercase hex of the first 16 bytes of the sender ID's SHA-256.
// It is the ordinary supplied-ID receipt token; App-scoped status and missing-ID Slack use other forms.
func SenderToken(senderID string) string {
	sum := sha256.Sum256([]byte(senderID))
	return hex.EncodeToString(sum[:16])
}
