// Package copyrules holds the rules by which a stored message becomes what a session gets. Several
// programs judge by them, so that one rule never reads two ways.
//
// Fan-out, the read service, the role service and the listener's service for programs' calls take a
// stored message through one door (ReadStoredFrame). It says which role the message is for, which on a
// subject that a session or program publishes itself the stored subject alone names (StoredRole). What
// a session may see of a message is decided in internal/visible, which takes only a message that the
// door read and cuts a private project's text out of it with Cut. Fan-out alone applies the lane rule
// (LaneMessageRefusal), since it alone reads the messages on Envoy's lanes as they are stored.
//
// SourceRefusal checks a stored message's stated source against the subject it was first published on,
// for fan-out and the read service. The listener judges a send by the same table
// (native.PublisherSourceAllowed) before it stores it.
//
// The service for programs' calls refuses a send whose finished body in JSON (FinishedBody) is too large.
// EncodedBytes, the envelope's size as the stream stores it, which the bus's payload limit reads,
// stands beside FinishedBody because both count one encoding of the envelope: the finished body is
// that count plus the escapes a second encoding adds, so the two measures cannot drift apart.
// FinishedText counts those same escapes in a text as it stands, for whoever makes a copy of one.
//
// EventRepository names the repository of a GitHub event, for a copy's word that a message is too large
// (internal/copyform).
//
// The package imports no NATS package, directly or through its imports, so a reader judges by these
// rules with no server: it takes a message as its subject, its raw header block and its bytes.
package copyrules
