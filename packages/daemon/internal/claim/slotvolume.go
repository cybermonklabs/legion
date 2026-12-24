package claim

const (
	SlotVolumeLauncher        = "launcher"
	SlotVolumePrivate         = "private"
	SlotVolumeState           = "state"
	SlotVolumeGH              = "gh"
	SlotVolumeAgentSecretsKey = "agent-secrets-key"
)

const GHDirSuffix = "-gh"

var SlotVolumePrefixes = []string{SlotVolumeLauncher, SlotVolumePrivate, SlotVolumeState, SlotVolumeGH, SlotVolumeAgentSecretsKey}

func SlotVolume(prefix string, agent Agent) string { return prefix + "-" + string(agent) }

func IsPodSlot(agent Agent) bool {
	return IsRoleName(string(agent)) && agent[len(agent)-1] != '-'
}
