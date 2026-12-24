package api

// 20261223174056 session-fact-wait: A running receipt can satisfy a wait declared
// later unless a newer start, failure, end or exhaustion was recorded for that
// request in the same run and mode epochs. Other states match only after registration.
// Invalid selector values, including null and empty strings, return WAIT_PREDICATE_INVALID (400).
// Numbers, booleans, arrays and objects in selector fields get the invalid-body refusal.
const sessionFactWaitContract = 20261223174056

func init() {
	registerEntry(contractEntry{id: sessionFactWaitContract, slug: "session-fact-wait"})
}
