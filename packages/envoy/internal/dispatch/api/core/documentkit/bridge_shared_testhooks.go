//go:build testhooks

package documentkit

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AdviceBoundForTest = adviceBound

type ArtifactReadForTest = ArtifactRead

type ArtifactTextForTest = ArtifactText

type ArtifactV2ForTest = ArtifactV2

var DerefForTest = Deref

var HandoffPointerTokenForTest = handoffPointerToken

const HandoffProofFieldForTest = handoffProofField

type JsonArtifactUploadForTest = JsonArtifactUpload

var LockAgentArtifactsForTest = lockAgentArtifacts

const MaxNewArtifactKeyBytesForTest = MaxNewArtifactKeyBytes

const NoPlanTaskReasonForTest = noPlanTaskReason

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
