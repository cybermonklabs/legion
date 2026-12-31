// Package copyrules holds the rules by which a stored message becomes what a session gets. The
// listener judges by the cut of a private project's text out of a body (Cut), the lane rule
// (LaneMessageRefusal), the measure of a message as its finished body in JSON (FinishedBody), and
// the door that reads a stored message and says which role it is for (ReadStoredFrame), which on a
// subject a session or program publishes itself the stored subject alone names (StoredRole). What a
// session may see of a message is decided in internal/visible, which takes only a message that the
// door read and cuts its text with Cut.
//
// The check of a message's stated source against the subject it was first published on
// (SourceRefusal) has no caller in the listener: Envoy's fan-out service will call it, and will
// judge by the other rules too, so that one rule never reads two ways.
//
// EncodedBytes, the envelope's size as the stream stores it, which the bus's payload limit reads,
// stands beside FinishedBody because both count one encoding of the envelope: the finished body is
// that count plus the escapes a second encoding adds, so the two measures cannot drift apart.
//
// The package imports no NATS package, directly or through its imports, so a reader judges by these
// rules with no server: it takes a message as its subject, its raw header block and its bytes.
package copyrules
