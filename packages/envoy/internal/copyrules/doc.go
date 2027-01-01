// Package copyrules holds the rules by which a stored message becomes what a session gets. The
// listener judges by the cut of a private project's text out of a body (Cut), the lane rule
// (LaneMessageRefusal), the measure of a message as its finished body in JSON (FinishedBody), and
// the door that reads a stored message and says which role it is for (ReadStoredFrame), which on a
// subject a session or program publishes itself the stored subject alone names (StoredRole). What a
// session may see of a message is decided in internal/visible, which takes only a message that the
// door read and cuts its text with Cut.
//
// The check of a message's stated source against the subject it was first published on
// (SourceRefusal) is for Envoy's fan-out service, which will judge by the other rules too, so that
// one rule never reads two ways. The listener makes that check itself, while
// ENVOY_LISTENER_SOURCE_CHECK is on, by the same table (native.PublisherSourceAllowed): it also
// judges the envelope's source_session, and leaves its own wake reports out.
//
// EncodedBytes, the envelope's size as the stream stores it, which the bus's payload limit reads,
// stands beside FinishedBody because both count one encoding of the envelope: the finished body is
// that count plus the escapes a second encoding adds, so the two measures cannot drift apart.
// FinishedText counts those same escapes in a text as it stands, for whoever makes a copy of one.
//
// EventRepository names the repository of a GitHub event, for the listener and for a copy's word that
// a message is too large (internal/copyform) alike.
//
// The package imports no NATS package, directly or through its imports, so a reader judges by these
// rules with no server: it takes a message as its subject, its raw header block and its bytes.
package copyrules
