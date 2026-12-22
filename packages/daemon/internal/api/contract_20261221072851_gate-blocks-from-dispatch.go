package api

// 20261221072851 gate-blocks-from-dispatch: every reader of typed blocks in the daemon reads them
// only from Dispatch's own reads of them, never from a document's Markdown: the version read with
// its blocks (GET /api/v1/artifacts/{id}/versions/{n}?blocks=true), the changes read (GET
// /api/v1/artifacts/{id}/changes) and the results read (GET /api/v1/issues/{key}/results). So a
// block that holds a list counts, whatever it holds, where a reader of the Markdown older than the
// Dispatch that wrote the version dropped such a block and said nothing. That covers the four types
// Dispatch lets hold a list: the daemon reads requirements and checks from those reads
// (register_gate's basis and its view fact, the re-parent seed, the close's read of the
// Verification document and its results), a plan task's body as the text its client cuts from the
// version read (PlanDocument), and no reading. Every Dispatch client of the daemon states this
// daemon's contract in `Legion-Daemon-Contract` on every request it sends Dispatch, and the daemon
// repeats its boot whoami every 5 minutes, paused or idle, so Dispatch's record of it stays current;
// a daemon at this entry or above is one Dispatch may serve a list-holding block to. register_gate
// records nothing and answers `502 BLOCKS_UNREADABLE`, naming the version and Dispatch's answer,
// where Dispatch gives a version without its blocks: an answer with no blocks key, or a build's
// `409 DOC_SCHEMA` or `409 DOC_NEWER_CONTENT`; and `409 VERSION_STORED_FILE`, naming the version
// and its document's issue and saying that document needs a version written as Markdown, where
// Dispatch serves the version as a stored file's bytes. A failed request stays
// `502 DISPATCH_FAILED`. Each refusal names the version it read with its document's issue. Each
// refusal's shape is the one every refusal has, so a caller below this entry is answered the code
// as any other refusal code, which no plugin enumerates. No request or answer shape of the daemon's
// API changes, and no value table widens.
const gateBlocksFromDispatchContract = 20261221072851

func init() {
	registerEntry(contractEntry{id: gateBlocksFromDispatchContract, slug: "gate-blocks-from-dispatch"})
}
