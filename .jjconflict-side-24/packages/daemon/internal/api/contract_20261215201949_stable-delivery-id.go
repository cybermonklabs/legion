package api

// 20261215201949 stable-delivery-id: A task keeps one delivery id across every send of it, and the worker shim's record of a delivery is what keeps a send after the wait for a turn from running the task twice: the shim answers a prompt of an id it holds from its record, replays the result of a turn that ran to a retry, and forgets the delivery when Oh My Pi's answer says no turn ran (a refusal, an acknowledgement or result with `agentInvoked:false`) or the turn ended in an error, so the daemon's next send of that id reaches Oh My Pi as a real prompt (`internal/shimwire`'s Dedupe). Oh My Pi writes no `prompt_result` after an acknowledgement with `agentInvoked:false`, so the shim writes that prompt's result itself, once, with no turn run, and the daemon reads it as every prompt that ran no turn. A pod an image before this entry made runs a shim that forgets a delivery only at a refusal and keeps no result, so a provider error's retry or a send after a turn that ran none is answered from its record and never reaches Oh My Pi: the floor is this entry (DaemonAPIFloor), and every pod below it takes one paced update round.
const stableDeliveryIdContract = 20261215201949

func init() {
	registerEntry(contractEntry{id: stableDeliveryIdContract, slug: "stable-delivery-id"})
}
