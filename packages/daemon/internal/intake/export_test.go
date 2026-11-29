package intake

// PrivateCreateBound is privateCreateBound, each try of a private consumer's create, which the
// tests of package intake_test hold OpenConsumers to.
const PrivateCreateBound = privateCreateBound

// These helpers let the external intake integration test use the existing fixtures.
var (
	GrantToken              = readDaemonGrantToken
	GrantTokenFile          = daemonGrantTokenFile
	GrantRefusals           = daemonGrantRefusals
	GrantConsumerSpec       = consumerSpec
	GrantWithout            = heldGrantWithout
	GrantConnectStatic      = connectStaticHeld
	GrantLogLines           = logLines
	GrantPool               = migratedPool
	GrantPublish            = publish
	GrantAwaitWaiting       = awaitWaiting
	GrantAssertAcknowledged = assertAcknowledgedThrough
	GrantIssueEnvelope      = capturedIssueUpdatedEnvelope
	GrantGitHubEnvelope     = capturedGitHubEnvelope
	GrantDocumentEnvelope   = documentEnvelope
	GrantDocumentSubject    = documentSubject
	GrantEnvelope           = envelopeJSON
	GrantEnvelopeWithID     = envelopeWithID
	GrantAppliedEvents      = appliedEvents
	GrantRun                = runConsumers
	GrantWaitGivenUp        = waitGivenUp
	GrantConsumerInfo       = consumerInfo
)

const (
	GrantAccount     = daemonGrantAccount
	GrantStream      = notificationStream
	GrantWakeSubject = legionWakeSubject
)

type GrantHandler = handlerFunc
