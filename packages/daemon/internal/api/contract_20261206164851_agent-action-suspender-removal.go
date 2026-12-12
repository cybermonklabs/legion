package api

// 20261206164851 agent-action-suspender-removal: the controller's stop, retry, suspend and resume
// answers lose suspendedBy and suspensionHeldBy. Only the operator's claim routes reveal those
// sources; the current Go and TypeScript session response types contain neither field. State,
// suspensionHeld and phaseNotRestarted keep their meanings, and SUSPENDED_BY_OPERATOR still
// refuses the controller's attempt to lift an operator hold. The action log reads the real
// sources from the machine, never from a response.
//
// A caller below this entry receives unknown for each old key its answer would have carried:
// suspendedBy when state is suspended and suspensionHeldBy when suspensionHeld is true.
// The private legacyAgentAction wrapper is used only by shapeAnswer below this entry. The
// historical enumerated rows, including unknown, stay unchanged. This entry's fixture removes
// both key paths, without deleting their historical value domains.
//
// Explicit contract headers keep precedence. For agent-action answers alone, eligible pod
// claims at and above contract 193 also place headerless callers. The pod's lowest restores
// removed keys and its highest strips added keys, including phaseNotRestarted. State, records
// and every other answer keep their contract-193 placement cutoff. No route or request changes.
const agentActionSuspenderRemovalContract = 20261206164851

func init() {
	registerEntry(contractEntry{id: agentActionSuspenderRemovalContract, slug: "agent-action-suspender-removal"})
}
