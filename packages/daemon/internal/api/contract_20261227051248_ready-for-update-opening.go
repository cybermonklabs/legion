package api

// 20261227051248 ready-for-update-opening: dispatch://INFRA-8862 -- `claims/ready-for-update` answers for
// the opening its round has now. A pod that an update round kept can have a second round with the
// same id, and a call that reached the daemon before that second opening, and then waited on the
// claim's machine, answered it. The daemon now reads its own clock before the request's body and
// its secret check, and answers such a call with the 409 that it gives an answer for another
// round, whose words say that the round opened again. It takes every other answer as before, one
// that comes before the opening's ask included, and that answer cancels no ask and ends no round
// before the ask has reached the role. No request or answer key, code, status or enumeration value
// is added: no shaping band changes, and every previous contract's records stay intact.
const readyForUpdateOpeningContract = 20261227051248

func init() {
	registerEntry(contractEntry{id: readyForUpdateOpeningContract, slug: "ready-for-update-opening"})
}
