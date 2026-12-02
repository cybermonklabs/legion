package bus

// RoomSubjectPrefix starts the document-room subjects. A room subject is
// dispatch.rooms.<document>.<kind>; the document and kind are nonempty single
// NATS tokens without dots, wildcards, whitespace, or control characters.
// A room subscription can replace either or both tokens with a whole-token *;
// it cannot use >. A reply adds one NUID token to the request's subject, so
// four-token room subscriptions do not receive replies. The requester
// subscribes to its reply subject for the life of the request.
// Only Dispatch's grant may use these subjects. The prefix is outside
// notifications. so the notification stream does not store room traffic and
// grants for notifications.> do not reach it.
const RoomSubjectPrefix = "dispatch.rooms."
