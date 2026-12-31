package bus

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

const (
	IntakeDeliveriesStream     = topology.IntakeDeliveriesStream
	IntakeDeliverySubjects     = topology.IntakeDeliverySubjects
	IntakeDeliveryFenceSubject = topology.IntakeDeliveryFenceSubject
	IntakeGitHubDurable        = topology.IntakeGitHubDurable
	IntakeSlackDurable         = topology.IntakeSlackDurable
	IntakeBodiesBucket         = topology.IntakeBodiesBucket
	IntakeReceiverInbox        = "_INBOX_envoy._intake_receiver"
	BrokerWakeInbox            = "_INBOX_envoy._broker_wake"
)

func SenderToken(senderID string) string {
	sum := sha256.Sum256([]byte(senderID))
	return hex.EncodeToString(sum[:16])
}
