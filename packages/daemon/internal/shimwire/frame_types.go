package shimwire

// FrameTypes returns the modeled wire types; unknown frames are represented by Raw.
func FrameTypes() []string {
	return []string{
		TypeHello, TypeHelloAck, TypeNegotiateProtocol, TypePrompt, TypeResponse,
		TypeGetState, TypeHandoff, TypeAgentStart, TypeAgentEnd, TypeToolExecutionStart,
		TypeToolExecutionEnd, TypePromptResult, TypeShutdown, TypeAdoptWorkingCopy,
		TypeAdoptWorkingCopyResult, TypeRPCChunk, TypeHello2, TypeAgentSecretsEnrollment,
		TypeAgentSecretsEnrollmentResult, TypeAgentSecretsToken, TypeAgentSecretsTokenResult,
		TypeLauncherHello, TypeLauncherHelloAck, TypeLauncherState, TypeLauncherStart,
		TypeLauncherStartResult, TypeLauncherStop, TypeLauncherStopResult, TypeWorkspaceWork,
		TypeWorkspaceWorkResult, TypeStartAtBranch, TypeStartAtBranchResult, TypeLauncherRestored,
		TypeLauncherMemoryKill, TypeLauncherVolumeReport, TypeLauncherLeakCheck,
		TypeLauncherLeakCheckResult, TypeModelTotals, TypeModelTotalsResult, TypeModelTotalsFinal,
		TypeLegionSetModel,
	}
}
