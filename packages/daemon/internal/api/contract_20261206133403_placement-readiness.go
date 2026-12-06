package api

// 20261206133403 placement-readiness: launcher_start appends optional publicReadiness
// (the public_since timestamp of a completed return fence) and privateReadiness
// ({state, closing_since}, the closing or private state whose fence permits private work).
// launcher_hello appends discardsCancelledReadiness and holdsPrivateWorkForTheFence,
// each omitted when false. The daemon sends a start carrying readiness only to a launcher
// advertising the corresponding capability; an older pod waits for its update round.
// A private pod's launcher is configured with LEGION_PLACEMENT=private and refuses a start
// without privateReadiness before writing files, dialing its session store or starting a child.
// The daemon checks the read epoch at the last send boundary and stops a sent generation
// whose readiness was cancelled while its start was in flight. Every generation owns a
// startup context cancelled by its stop, including the connector build and proof dial,
// and a refused start closes every partial resource and remembers its refusal.
// New members are appended and omitempty: an older launcher ignores them and a start with
// no readiness retains its old bytes. No API table or state-route member changes.
const placementReadinessContract = 20261206133403

func init() {
	registerEntry(contractEntry{id: placementReadinessContract, slug: "placement-readiness"})
}
