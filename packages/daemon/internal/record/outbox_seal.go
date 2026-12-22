package record

// The marker of OutboxPayload, one line for each payload type: a type that is missing here cannot
// be queued, so a new kind fails to compile until it joins the list.

func (StatusWrite) outboxPayload()              {}
func (MessagePost) outboxPayload()              {}
func (ClaimRelease) outboxPayload()             {}
func (Notice) outboxPayload()                   {}
func (ControllerNotice) outboxPayload()         {}
func (SuperviseRequest) outboxPayload()         {}
func (GateSeed) outboxPayload()                 {}
func (PendingBasisSeed) outboxPayload()         {}
func (ReparentSeed) outboxPayload()             {}
func (LingerClose) outboxPayload()              {}
func (IssueSuspend) outboxPayload()             {}
func (IssueWorkspaceCheck) outboxPayload()      {}
func (IssueRelease) outboxPayload()             {}
func (WorkspaceRemove) outboxPayload()          {}
func (TaskCopyRemove) outboxPayload()           {}
func (RoleMessage) outboxPayload()              {}
func (GatedStepsPublish) outboxPayload()        {}
func (ProjectControllerPublish) outboxPayload() {}
func (DesignGatesPublish) outboxPayload()       {}
func (DesignNewsReconcile) outboxPayload()      {}
func (RoleHoldersPublish) outboxPayload()       {}
func (StateChange) outboxPayload()              {}
func (StateAdmission) outboxPayload()           {}
func (StateBoot) outboxPayload()                {}
func (StepRecord) outboxPayload()               {}
func (PlanRecord) outboxPayload()               {}
func (IssueBranch) outboxPayload()              {}
func (TaskBranch) outboxPayload()               {}
func (TaskPullRequestsClose) outboxPayload()    {}
func (CloseRead) outboxPayload()                {}
func (CloseWaitPublish) outboxPayload()         {}
func (MergeRead) outboxPayload()                {}
func (ForwardMergeRead) outboxPayload()         {}
func (StackedCarryRead) outboxPayload()         {}
func (CheckWakeDue) outboxPayload()             {}
func (CheckLook) outboxPayload()                {}
func (CheckBound) outboxPayload()               {}
func (WaitDue) outboxPayload()                  {}
func (RetroBound) outboxPayload()               {}
func (PhaseEnded) outboxPayload()               {}
func (HookPrompt) outboxPayload()               {}
func (CapPrompt) outboxPayload()                {}
func (UpdateAsk) outboxPayload()                {}
func (MergeQueueRead) outboxPayload()           {}
func (MergeQueueRemoval) outboxPayload()        {}
func (ConflictConfirm) outboxPayload()          {}
func (MergeForwardMessage) outboxPayload()      {}
func (PullRequestLinkRead) outboxPayload()      {}
func (PullRequestBranchRead) outboxPayload()    {}
func (CoreOutage) outboxPayload()               {}
func (CorePoint) outboxPayload()                {}
func (GatewayClass) outboxPayload()             {}
func (AttestationRecord) outboxPayload()        {}
