// Package copyrules holds the rules by which a stored message becomes what a session gets: the cut
// of a private project's text out of a body, the lane rule, the measure of a message as its finished
// body in JSON, the check of a message's stated source against the subject it was first published
// on, and the comparison of a publisher-owned stored subject with its envelope topic. The listener
// judges by them, and so will every other reader that copies a message to
// a session, so that one rule never reads two ways.
//
// The package imports no NATS package, directly or through its imports, so a reader judges by these
// rules with no server: it takes a message as its subject, its raw header block and its bytes.
package copyrules
