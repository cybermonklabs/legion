package api

// 20261223174056 session-fact-wait: An A2 wait can name a Dispatch session
// request UUID and state, including a receipt committed before registration.
const sessionFactWaitContract = 20261223174056

func init() {
	registerEntry(contractEntry{id: sessionFactWaitContract, slug: "session-fact-wait"})
}
