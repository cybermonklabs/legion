package api

// 20261220074923 behind-attesting-read: `POST /legion/v1/handoff/complete` takes a completion of an
// attesting step whose entry is behind the entry of the step's run, where the entry fence takes it:
// its commit is the head the pull request stands at, and no move back raised the entry. Before, the
// workflow core refused every such completion `409 ATTESTATION_STALE_READ`, because it held the
// ancestry read's entry, which is the entry the claim serves, to the entry of the run. So a worker
// whose task of the new entry had not yet reached it was refused at every try. The read is still
// held to the completion's own entry, the task's place and join attempt, the completion's commit
// and the inputs the step attests now. The words of `ATTESTATION_STALE_READ` now name the first of
// those fields that differs, with the read's value and the expected one. The code, its status and
// its unspent key do not change. No request or answer shape changes, and no value table widens.
const behindAttestingReadContract = 20261220074923

func init() {
	registerEntry(contractEntry{id: behindAttestingReadContract, slug: "behind-attesting-read"})
}
