package api

// 20261222060341 accept-plans-without-attesters: register_plan takes a plan whose implementation
// tasks have no tester or reviewer, including a later version that removes the only reader of
// a task. A missing reader is not a reason to return PLAN_REFUSED. The other checks still apply.
const acceptPlansWithoutAttestersContract = 20261222060341

func init() {
	registerEntry(contractEntry{id: acceptPlansWithoutAttestersContract, slug: "accept-plans-without-attesters"})
}
