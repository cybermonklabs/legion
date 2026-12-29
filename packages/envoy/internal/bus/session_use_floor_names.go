package bus

// SessionUseFloorKey holds the broker's newest row number and up to 10,000 exact outstanding own-use
// row-number/session-hash identities in PrivacyAnswerBucket.
const SessionUseFloorKey = "session_use_floor"

// SessionUseFloorReplyPrefix starts each server reply about the session-use floor. Only Dispatch subscribes there,
// because a listener that sees the request's reply address could answer in the server's place.
const SessionUseFloorReplyPrefix = "_INBOX_envoy._session_use_floor."
