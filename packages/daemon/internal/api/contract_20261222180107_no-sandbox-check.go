package api

// Project releases report whether a Sandbox was deleted or left, without inspecting its checkout.
// The release report omits commits, workingCopyChanged and refusal. The daemon normalizes stored
// checkout-specific deletion outcomes to deleted. Routes, authorization and push requests stay.
const noSandboxCheckContract = 20261222180107

func init() {
	registerEntry(contractEntry{id: noSandboxCheckContract, slug: "no-sandbox-check"})
}
