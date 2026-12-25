package api

// 20261220224631 merged-work-verifies: the daemon starts no task while another task of the issue
// verifies. A later plan version that adds a task then starts the issue's next change, or keeps
// its request until that change can start. Where the plan names the task under verification, the
// state's waitsFor.task and the 409 ATTESTATION_WAITING message name it, even if the later plan
// changes which task will merge. No request or response shape changes, and no value table widens.
const mergedWorkVerifiesContract = 20261220224631

func init() {
	registerEntry(contractEntry{id: mergedWorkVerifiesContract, slug: "merged-work-verifies"})
}
