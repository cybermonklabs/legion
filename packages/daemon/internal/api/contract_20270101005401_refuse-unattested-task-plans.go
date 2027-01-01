package api

// 20270101005401 refuse-unattested-task-plans: register_plan relays Dispatch's PLAN_INPUT as
// PLAN_REFUSED when a version selected under a held plan task leaves unfinished local work
// that no other task names in attests. The reason names the work that needs a check.
const refuseUnattestedTaskPlansContract = 20270101005401

func init() {
	registerEntry(contractEntry{id: refuseUnattestedTaskPlansContract, slug: "refuse-unattested-task-plans"})
}
