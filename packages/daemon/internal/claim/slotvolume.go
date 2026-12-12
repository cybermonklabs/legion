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

// GHDirSuffix follows a claim's token in the name of the directory of the claim's gh files that a
// runtime keeping them beside the claim's other files writes (runtime.GHConfigDir), the one
// spelling of it: the daemon's prune reads it to tell such a directory from every other entry
// beside it (runtime.ClaimOwns, internal/daemon's removeSecretFiles), and register_plan to refuse a
// role whose claim's file would take the name of another agent's directory (plan.Validate).
const GHDirSuffix = "-gh"

// SlotVolumePrefixes are the prefixes of the volumes of an agent's slot, each followed by "-" and
// the agent's name (SlotVolume). The Sandbox runtime names a slot's volumes by them
// (internal/runtime/sandbox's roleVolume), and register_plan refuses a plan whose agent's slot
// would hold a volume of the name of one of the operator's pod volumes (plan.Validate).
var SlotVolumePrefixes = []string{SlotVolumeLauncher, SlotVolumePrivate, SlotVolumeState, SlotVolumeGH, SlotVolumeAgentSecretsKey}

// SlotVolume is the volume of prefix (SlotVolumePrefixes) of agent's slot: `<prefix>-<agent>`.
func SlotVolume(prefix string, agent Agent) string { return prefix + "-" + string(agent) }

// IsPodSlot says whether an agent name can name a Kubernetes slot's volumes and annotation keys.
// The shared role grammar already bounds it to 32 lowercase letters, digits and hyphens,
// starting with a letter. Kubernetes also requires the final character to be alphanumeric.
// Even the longest SlotVolume prefix leaves a name below its 63-byte label bound.
func IsPodSlot(agent Agent) bool {
	return IsRoleName(string(agent)) && agent[len(agent)-1] != '-'
}
