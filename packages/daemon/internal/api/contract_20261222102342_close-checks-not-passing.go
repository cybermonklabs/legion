package api

// 20261222102342 close-checks-not-passing: close_root answers 409 CLOSE_CHECKS_NOT_PASSING
// when Dispatch refuses a close because a check does not pass. The answer keeps Dispatch's
// reason and says how to resolve it before trying again. The daemon previously answered 502
// under Dispatch's code.
const closeChecksNotPassingContract = 20261222102342

func init() {
	registerEntry(contractEntry{id: closeChecksNotPassingContract, slug: "close-checks-not-passing"})
}
