package api

// 20261228214624 typed-plan-registration-input: register_plan takes a typed task list alongside
// its authored document version, so the daemon can relay it without reading the document.
const typedPlanRegistrationInputContract = 20261228214624

func init() {
	registerEntry(contractEntry{id: typedPlanRegistrationInputContract, slug: "typed-plan-registration-input"})
}
