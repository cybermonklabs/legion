package catchup

// TextRestoreAge is the age past which a change stores again each text or part it needs
// (textRestoreAge).
const TextRestoreAge = textRestoreAge

// RecordAttemptWait is how long one write of envoy_context_records, of a predecessor's progress or
// of a dead-letter record waits for the stream's acknowledgement (recordAttemptWait).
const RecordAttemptWait = recordAttemptWait

// FallbackSkipWindow is how long after h.sync was last stored, with S added, a pass's fallback puts
// no sync of its own (fallbackSkipWindow).
const FallbackSkipWindow = fallbackSkipWindow
