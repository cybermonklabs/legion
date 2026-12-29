// Package copyrules holds the rules by which a stored message becomes what a session gets: the cut
// of a private project's text out of a body, the lane rule, the measure of a message as its finished
// body in JSON, the check of a message's stated source against the subject it was first published
// on, and the role a stored message is for, which on a subject a session or program publishes
// itself the stored subject alone names (StoredRole). The listener judges by them, and so will every
// other reader that copies a message to a session, so that one rule never reads two ways.
//
// EncodedBytes, the envelope's size as the stream stores it, which the bus's payload limit reads,
// stands beside FinishedBody because both count one encoding of the envelope: the finished body is
// that count plus the escapes a second encoding adds, so the two measures cannot drift apart.
//
// The package imports no NATS package, directly or through its imports, so a reader judges by these
// rules with no server: it takes a message as its subject, its raw header block and its bytes.
package copyrules
