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
// The route also takes a completion of an attesting step whose entry is behind the entry of the
// step's run, where the entry fence takes it (its commit is the head the pull request stands at,
// and no move back raised the entry) and its entry is above 0 and is no entry of a run of another
// step. Before, the workflow core refused every such completion `409 ATTESTATION_STALE_READ`, so a
// worker whose task of the new entry had not yet reached it was refused at every try. A read of
// entry 0, a read against a run of entry 0, and a read of an entry of another step's run are
// refused as before. The words of `ATTESTATION_STALE_READ` now name the first field of the read
// that differs, with the read's value and the expected one, and the run of another step that
// holds its entry. The code, its status and its unspent key do not change. No request or answer
// shape changes, and no value table widens.
const behindAttestingReadContract = 20261220074923

func init() {
	registerEntry(contractEntry{id: behindAttestingReadContract, slug: "behind-attesting-read"})
}
