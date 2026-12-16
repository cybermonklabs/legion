// Package envelope holds the envelope every Envoy message travels in, as its producers and readers
// write and read it in Go: Envelope and EnvelopeSender with their checks (envelope_generated.go,
// which packages/contracts/scripts/gen-go.ts writes from schemas/envelope.schema.json), and the
// expects_reply field's vocabulary (expects_reply.go). The listener, its clients' bodies
// (listenerwire), internal/contracts' aliases and the Legion daemon all read the one type here.
//
// It imports the standard library alone, so a client links no package of the server by reading an
// envelope, and listenerwire, which its clients import, stays as small as its own rule
// (listenerwire's deps_test.go).
package envelope
