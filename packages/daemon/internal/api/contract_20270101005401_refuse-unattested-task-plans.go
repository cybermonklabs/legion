package api

// 20270101005401 refuse-unattested-task-plans: register_plan relays Dispatch's PLAN_INPUT as
// PLAN_REFUSED when a version selected under a held plan task leaves unfinished local work
// without an attester. The reason names the task and how to add an attestation.
const refuseUnattestedTaskPlansContract = 20270101005401

func init() {
	registerEntry(contractEntry{id: refuseUnattestedTaskPlansContract, slug: "refuse-unattested-task-plans"})
}
