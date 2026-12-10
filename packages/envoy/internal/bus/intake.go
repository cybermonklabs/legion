package bus

import (
	"crypto/sha256"
	"encoding/hex"
)

// Intake's stores are provisioned before either program starts. The receiver and processor use
// these names, and natsgrant builds both programs' permissions from them.
const (
	// IntakeDeliveriesStream holds each attempt until its route's durable acknowledges it.
	IntakeDeliveriesStream = "ENVOY_INTAKE_DELIVERIES"
	// IntakeDeliverySubjects begins envoy.intake.deliveries.<route>.<token>.<attempt>, outside
	// notifications so that a session cannot follow a stored delivery.
	IntakeDeliverySubjects = "envoy.intake.deliveries"
	// IntakeDeliveryFenceSubject is the reclaim's delivery fence: a publish the delivery stream
	// captures and neither durable's filter takes, so the interest stream keeps no fence. The
	// processor sends it expecting last sequence 0 on the subject of an object's own attempt.
	IntakeDeliveryFenceSubject = IntakeDeliverySubjects + ".fence"
	// IntakeGitHubDurable and IntakeSlackDurable keep the two routes' backlogs separate.
	IntakeGitHubDurable = "envoy-intake-github"
	IntakeSlackDurable  = "envoy-intake-slack"
	// IntakeBodiesBucket stores one object per attempt for bodies above 512 KiB.
	IntakeBodiesBucket = "envoy_intake_bodies"
	// IntakeHeldBucket holds deliveries whose envelopes were refused for good.
	IntakeHeldBucket = "envoy_intake_held"
	// IntakeHeldFenceKey is the reclaim's held fence: the key of IntakeHeldBucket the processor
	// puts expecting, on an object's held key, the last sequence its pass read there.
	IntakeHeldFenceKey = "fence"
	// IntakeCIPendingStream holds a copy of each stored GitHub delivery whose CI-lane
	// publications the lane did not take, until the pending durable acknowledges it.
	IntakeCIPendingStream = "ENVOY_INTAKE_CI_PENDING"
	// IntakeCIPendingSubjects begins envoy.intake.ci-pending.github.<token>.<attempt>.<copy>,
	// outside notifications so that a session cannot follow a pending copy.
	IntakeCIPendingSubjects = "envoy.intake.ci-pending"
	// IntakeCIPendingFenceSubject is the pending reclaim's fence, which the pending stream
	// captures and the pending durable's filter does not take.
	IntakeCIPendingFenceSubject = IntakeCIPendingSubjects + ".fence"
	// IntakeCIPendingDurable is the processor's durable on IntakeCIPendingStream.
	IntakeCIPendingDurable = "envoy-intake-ci-pending"
	// IntakeCIPendingBodiesBucket stores one object per pending copy for bodies above 512 KiB.
	IntakeCIPendingBodiesBucket = "envoy_intake_ci_pending_bodies"
	// IntakeStateBucket holds the processor's handover, lease, pacing and reconcile state.
	IntakeStateBucket = "envoy_intake_state"
	// IntakeReceiverInbox and IntakeProcessorInbox are the programs' private reply prefixes
	// (nats.CustomInboxPrefix). Neither falls under another serving grant's subscriptions.
	IntakeReceiverInbox  = "_INBOX_envoy._intake_receiver"
	IntakeProcessorInbox = "_INBOX_envoy._intake_processor"
	// IntakeCoverageAskSubject is the core NATS subject a Dispatch replica asks which
	// repositories the processor covers on. No stream captures it.
	IntakeCoverageAskSubject = "envoy.intake.coverage.ask"
	// IntakeCoverageReplySubjects begins every answer to a coverage ask:
	// IntakeCoverageReplyPrefix(<machine id>).<nonce>.
	IntakeCoverageReplySubjects = "envoy.intake.coverage.reply"
	// CIRevisionSubjectPrefix begins the CI fold's revision subjects.
	CIRevisionSubjectPrefix = "envoy.ci.revisions."
)

// SenderToken is the sender's token of a GitHub or Slack sender's id (X-GitHub-Delivery or Slack's
// event_id): the lowercase hex of the first 16 bytes of its sha256, so any id a sender sends is one
// subject token of a fixed length. Intake's subjects, message ids, held keys and object names hold
// it in place of the id (internal/intake/delivery.Token), and so does the publication id of an
// envelope whose listener key would not fit in a header (TokenMsgID).
func SenderToken(senderID string) string {
	sum := sha256.Sum256([]byte(senderID))
	return hex.EncodeToString(sum[:16])
}

// IntakeCoverageReplyPrefix is the reply family of the Dispatch replica of machine machineID:
// IntakeCoverageReplySubjects followed by the machine id in the listener's spelling
// (ListenerSpelling), so a dotted id is one subject token and one machine's family never covers
// another's. Each ask names a reply subject of this prefix and a nonce of its own.
func IntakeCoverageReplyPrefix(machineID string) string {
	return IntakeCoverageReplySubjects + "." + ListenerSpelling(machineID)
}
