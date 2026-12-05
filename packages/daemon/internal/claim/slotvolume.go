package claim

// The prefixes of the volumes an issue pod gives the slot of each agent it runs
// (SlotVolumePrefixes): its launcher's Secret, its private and its state directory, its gh bundle
// and its agent-secrets key.
const (
	SlotVolumeLauncher        = "launcher"
	SlotVolumePrivate         = "private"
	SlotVolumeState           = "state"
	SlotVolumeGH              = "gh"
	SlotVolumeAgentSecretsKey = "agent-secrets-key"
)

// SlotVolumePrefixes are the prefixes of the volumes of an agent's slot, each followed by "-" and
// the agent's name (SlotVolume). The Sandbox runtime names a slot's volumes by them
// (internal/runtime/sandbox's roleVolume), and register_plan refuses a plan whose agent's slot
// would hold a volume of the name of one of the operator's pod volumes (plan.Validate).
var SlotVolumePrefixes = []string{SlotVolumeLauncher, SlotVolumePrivate, SlotVolumeState, SlotVolumeGH, SlotVolumeAgentSecretsKey}

// SlotVolume is the volume of prefix (SlotVolumePrefixes) of agent's slot: `<prefix>-<agent>`.
func SlotVolume(prefix string, agent Agent) string { return prefix + "-" + string(agent) }
