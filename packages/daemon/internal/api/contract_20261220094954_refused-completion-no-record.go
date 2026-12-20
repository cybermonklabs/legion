package api

// 20261220094954 refused-completion-no-record: `POST /legion/v1/handoff/complete` writes a
// completion's handoff record to Dispatch only once the workflow core has judged that it takes the
// completion, so a completion the core refuses for what the issue holds leaves no record on the
// Dispatch issue, as each refusal's "nothing was recorded" says. This ends what 20261218082832
// said of every other refusal of the core, that it came after the daemon wrote the record. A
// refusal is answered with the code, words and status it had, and its key is spent or left
// unspent as before. The same completion sent again under a key the core spent on a refusal is
// answered `HANDOFF_ALREADY_RECORDED`, as before, and writes no record either; a completion the core
// took, sent again, still writes its record again under its key, which Dispatch replays. Where
// another fact changes the issue while Dispatch takes the record and the core then refuses the
// completion, the refusal's words end with a sentence that names the record, its id and version,
// and says that the workflow did not take it. No route, key, code or answer shape moves.
const refusedCompletionNoRecordContract = 20261220094954

func init() {
	registerEntry(contractEntry{id: refusedCompletionNoRecordContract, slug: "refused-completion-no-record"})
}
