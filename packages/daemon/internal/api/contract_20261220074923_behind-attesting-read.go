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
// against (since #11012, cf729ac2), and a completion behind that run at the pull request's head is
// taken. The read is of entry 0 where that run is of an earlier generation, which the record
// answers for a role that raised no entry at this one, so the completion of a run a rollback's roll
// forward left uncounted is taken rather than refused at every try. The core now refuses
// `409 ATTESTATION_STALE_READ`, unspent, a completion whose own entry, the one its claim serves,
// stands for no entry of that run: both entries are above 0, as rule 8 requires, and the
// completion's is neither the run's nor one below it that no run of another step raised. So an
// entry of another step's or task's run is refused, and an entry above the run's. A claim that
// serves no entry, and a run whose start raised none, are compared with nothing, as rule 8 leaves
// them. The words of `ATTESTATION_STALE_READ` now name the first field that differs, with both
// values, and the run of another step that holds the entry. The code, its status and its unspent
// key do not change. No request or answer shape changes, and no value table widens.
const behindAttestingReadContract = 20261220074923

func init() {
	registerEntry(contractEntry{id: behindAttestingReadContract, slug: "behind-attesting-read"})
}
