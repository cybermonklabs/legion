package api

// The required destination keeps the workflow daemon from substituting a controller or a person for Dispatch's parent architect.
const escalationToContract = 20261222100250

func init() {
	registerEntry(contractEntry{id: escalationToContract, slug: "escalation-to"})
}
