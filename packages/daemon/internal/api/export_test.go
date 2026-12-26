package api

// AttestationWaitingMessage is attestationWaitingMessage, the words of the completion refusal
// ATTESTATION_WAITING, for the tests of package api_test: they read the state internal/projection
// builds, which imports this package, so a file inside package api could not read both.
var AttestationWaitingMessage = attestationWaitingMessage
