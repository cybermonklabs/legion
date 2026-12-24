package api

// 20261223174056 session-fact-wait: A pre-existing running receipt can satisfy
// a wait only while it belongs to the current attempt. Other session states
// match only after registration. Invalid selectors return WAIT_PREDICATE_INVALID (400).
const sessionFactWaitContract = 20261223174056

func init() {
	registerEntry(contractEntry{id: sessionFactWaitContract, slug: "session-fact-wait"})
}
