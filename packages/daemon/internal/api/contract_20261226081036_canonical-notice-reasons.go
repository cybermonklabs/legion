package api

// 20261226081036 canonical-notice-reasons: backward-move and close reasons, reported defects and
// defect-withdrawal reasons retain their rendered-comment block and decision checks, then also
// validate the complete raw notice with the maximum signed-64-bit outbox marker and the daemon's
// actual project session. The canonical JSON body and actor, encoded with encoding/json's default
// HTML escaping, must fit 1,048,576 bytes. A newly submitted reason that exceeds that request bound
// receives its existing BACKWARD_REASON_TOO_LONG, CLOSE_REASON_TOO_LONG, DEFECT_TEXT_TOO_LONG or
// DEFECT_REASON_TOO_LONG refusal before anything changes. This prevents accepting new reasons the
// dedicated notice receiver cannot preserve. Already queued raw rows are not re-admitted.
// The receiver owns generated party escapes and bounded artifact-refusal annotation; neither
// growth widens new-reason acceptance. Request and response shapes and refusal codes do not change.
const canonicalNoticeReasonsContract = 20261226081036

func init() {
	registerEntry(contractEntry{id: canonicalNoticeReasonsContract, slug: "canonical-notice-reasons"})
}
