package api

// 20261225082745 owner-acceptance-wait: an architect can declare a wait on the owner's
// open acceptance run through POST /legion/v1/claims/wait. The declaration suppresses
// task answers while the wait stands. The existing wait-news route ends the wait when
// news reaches that session. The request and response shapes stay the same.
const ownerAcceptanceWaitContract = 20261225082745

func init() {
	registerEntry(contractEntry{id: ownerAcceptanceWaitContract, slug: "owner-acceptance-wait"})
}
