package api

// 20261220094954 refused-completion-no-record: `POST /legion/v1/handoff/complete` writes a
// completion's handoff record to Dispatch only once the workflow core has judged that it takes the
// completion, so a completion the core refuses for what the issue holds leaves no record on the
// Dispatch issue, as each refusal's "nothing was recorded" says. This ends what 20261218082832
// said of every other refusal of the core, that it came after the daemon wrote the record. A
// refusal is answered with the code, words and status it had, and its key is spent or left
// unspent as before. The same completion sent again under a key the core spent on a refusal writes
// no record and is answered `HANDOFF_ALREADY_RECORDED` whatever report it carries: before, the
// refused completion's record held that key, so a retry with another report was refused
// `HANDOFF_RETRY_CHANGED`; now no record holds it, and that retry is answered
// `HANDOFF_ALREADY_RECORDED`, as the identical retry always was. A completion the core took, sent
// again, still writes its record again under its key, which Dispatch replays, and another report
// under that key is still refused `HANDOFF_RETRY_CHANGED`, a copy that applies while the other is
// on its way included. Where another fact changes the issue while Dispatch takes the record and the
// core then refuses the completion, the refusal's words end with a sentence that names the record,
// its id and version, and says that the workflow did not take it. No route, key or answer shape
// moves; two answers change, both for a retry with another report after a refusal: under a key the
// core spent on its refusal it is answered `HANDOFF_ALREADY_RECORDED`, and under a key it left
// unspent it is judged again; before, both were refused `HANDOFF_RETRY_CHANGED`.
const refusedCompletionNoRecordContract = 20261220094954

func init() {
	registerEntry(contractEntry{id: refusedCompletionNoRecordContract, slug: "refused-completion-no-record"})
}
