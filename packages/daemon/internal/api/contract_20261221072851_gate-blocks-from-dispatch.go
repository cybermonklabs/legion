package api

// 20261221072851 gate-blocks-from-dispatch: each reader of a stored document's requirement and
// check blocks in the daemon reads them only from Dispatch's read of that version with its blocks
// (GET /api/v1/artifacts/{id}/versions/{n}?blocks=true), and never from the version's Markdown:
// register_gate's basis and its view fact, the re-parent seed, and the close's read of the
// Verification document. A block Dispatch lists counts whatever it holds, a requirement or a check
// that holds a list among them, where a reader of the Markdown older than the Dispatch that wrote
// the version dropped such a block and said nothing. So every Dispatch client of the daemon states
// this daemon's contract in `Legion-Daemon-Contract` on every request it sends Dispatch, and a
// daemon at this entry or above is one Dispatch may serve a list-holding block to. register_gate
// records nothing and answers `502 BLOCKS_UNREADABLE`, naming the version and Dispatch's answer,
// where Dispatch gives a version without its blocks: an answer with no blocks key, or a build's
// `409 DOC_SCHEMA` or `409 DOC_NEWER_CONTENT`; and `409 VERSION_STORED_FILE`, naming the version
// and asking for one written as Markdown, where Dispatch serves the version as a stored file's
// bytes. A failed request stays `502 DISPATCH_FAILED`. Each refusal's shape is the one every
// refusal has, so a caller below this entry is answered the code as any other refusal code, which
// no plugin enumerates. No request or answer shape of the daemon's API changes, and no value table
// widens.
const gateBlocksFromDispatchContract = 20261221072851

func init() {
	registerEntry(contractEntry{id: gateBlocksFromDispatchContract, slug: "gate-blocks-from-dispatch"})
}
