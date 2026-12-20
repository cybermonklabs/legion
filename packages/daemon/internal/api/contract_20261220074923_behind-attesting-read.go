package api

// 20261220074923 behind-attesting-read: `POST /legion/v1/handoff/complete` attributes a completion
// to the run whose start raised the entry its claim serves (record.Store.RunOfEntry), where that
// run is of another task or step than the claim's open run: entry numbers count per issue and
// role, so one claim's open run can be another task's, whose task has not reached it. The
// completion is then judged, keyed and attested on that run's task. Before, it was judged on the
// task of the claim's open run, and taken there as a completion behind that run's entry. The
// owed answer (`POST /legion/v1/claims/owed`) and the claimed record's completion phase read the
// same run, and so does a review submission (`POST /legion/v1/reviews/submit`): one that names no
// pull request is posted to the own pull request of that run's task.
//
// At an attesting step the route's ancestry read names the entry of the run the completion is read
// against (since #11012, cf729ac2), and a completion one entry behind that run at the pull request's
// head is taken. The core now refuses `409 ATTESTATION_STALE_READ`, unspent,
// a completion whose own entry, the one its claim serves, is above 0 and stands for no entry of that
// run: an entry of another step's or task's run, an entry above the run's, or any entry against a
// run whose start raised none. A claim that serves no entry is taken, as rule 8 compares it with
// nothing. The words of `ATTESTATION_STALE_READ` now name the first field that differs, with both
// values, and the run of another step that holds the entry. The code, its status and its unspent key
// do not change. No request or answer shape changes, and no value table widens.
const behindAttestingReadContract = 20261220074923

func init() {
	registerEntry(contractEntry{id: behindAttestingReadContract, slug: "behind-attesting-read"})
}
