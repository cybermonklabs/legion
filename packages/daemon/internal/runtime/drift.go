package runtime

import "slices"

type DriftKind string

const (
	DriftImage                  DriftKind = "image"
	DriftResources              DriftKind = "resources"
	DriftVolumes                DriftKind = "volumes"
	DriftMounts                 DriftKind = "mounts"
	DriftDisk                   DriftKind = "disk"
	DriftSandbox                DriftKind = "sandbox"
	DriftUnreadableShape        DriftKind = "unreadable_shape"
	DriftRoles                  DriftKind = "roles"
	DriftLeakCheck              DriftKind = "leak_check"
	DriftAccount                DriftKind = "service_account"
	DriftRoleOverlays           DriftKind = "role_overlays"
	DriftEnrollment             DriftKind = "enrollment"
	DriftExchangeIdentity       DriftKind = "exchange_identity"
	DriftExchangeIdentityServed DriftKind = "exchange_identity_served"
	DriftSessionStore           DriftKind = "session_store"
	DriftGhOwner                DriftKind = "gh_owner"
	DriftGhRepositoryDir        DriftKind = "gh_repository_dir"
	DriftGhNoPairs              DriftKind = "gh_no_pairs"
	DriftGhNarrowedOwner        DriftKind = "gh_narrowed_owner"
	DriftFloor                  DriftKind = "floor"
	DriftRepository             DriftKind = "repository"
	DriftMergedHeads            DriftKind = "merged_heads"
	DriftCheckoutRepository     DriftKind = "checkout_repository"
)

type DriftDeclaration struct {
	Kind       DriftKind
	Drains     bool
	StartWaits bool
	Reason     string
}

var driftDeclarations = []DriftDeclaration{
	{Kind: DriftImage, Drains: true, Reason: "A pod is built whole from one image, and its launcher, shim, workspace-init, " +
		"gh wrapper and Oh My Pi run that image's release for the pod's life. The stale-plugin lane " +
		"moves an Oh My Pi claim onto the daemon's plugins in the same pod, and a release whose daemon " +
		"can no longer serve an older pod's processes raises the floor (DriftFloor) instead."},
	{Kind: DriftResources, Drains: true, Reason: "The reservation bounds the pod's CPU and memory and nothing a role reads: " +
		"the roles keep the bound they started under, and the memory guard holds them to it."},
	{Kind: DriftVolumes, Drains: true, Reason: "An operator's volumes are the pod's own, fixed when it was made, and the old " +
		"pod keeps the ones it was made with. On 2026-11-23 one added operator volume and mount " +
		"opened 172 rounds over one project's pods, asking 595 claims to push and stop for a file " +
		"none of their work needed."},
	{Kind: DriftMounts, Drains: true, Reason: "An operator's mounts are the pod's own, fixed when it was made, and the old " +
		"pod keeps the ones it was made with, as it keeps its volumes."},
	{Kind: DriftDisk, Drains: true, Reason: "The disk's size bounds how much the workspace holds and nothing a role reads: " +
		"the old disk holds what it held, and the volume trimmer and its notices guard its fill."},
	{Kind: DriftSandbox, Drains: true, Reason: "The sandbox class is where the pod runs, fixed when it was made: the old pod " +
		"keeps the sandbox, the disk class and the metadata endpoint it was made with, and its roles " +
		"keep working in it."},
	{Kind: DriftUnreadableShape, Reason: "A recorded shape this daemon cannot read says nothing it can " +
		"compare, so nothing shows the pod's roles can keep working."},
	{Kind: DriftRoles, Drains: true, StartWaits: true, Reason: "A pod's launcher runs only the roles its template was " +
		"built with, and every one of them keeps working in it. An agent the issue's plan named since under a " +
		"name no role has (its slot, PlanSlotsDrift) cannot start in it: a start with a row waits on that row " +
		"(roleWaitsForItsPod), and a launch with no row is refused with a wait that names the pod and is charged " +
		"nothing (AwaitsPodUpdate); neither writes anything. So the drift opens a round only where a start or a " +
		"claim of such an agent waits, or where the plan names such an agent, and that round, whose read keeps a " +
		"pod that holds work, asks each role to push first."},
	{Kind: DriftLeakCheck, Drains: true, Reason: "A pod keeps the leak check its install was made under, and a kept pod's " +
		"roles are told that digest (keptPod.checker), so every push stays checked."},
	{Kind: DriftAccount, Reason: "The ServiceAccount is the identity every call of the pod's roles carries, " +
		"so a pod on another account holds a grant the deployment has moved away from."},
	{Kind: DriftRoleOverlays, Drains: true, Reason: "A role's overlays are files its Oh My Pi reads when it starts. No running " +
		"role is stopped for them, and a role started in the kept pod is told only the overlays the " +
		"pod can be shown to hold, so it starts without the rest and can still push and answer."},
	{Kind: DriftEnrollment, Reason: "The secrets broker's enrollment is the token a role's agent-secrets " +
		"calls carry, and the shim refuses to start a role without its token file."},
	{Kind: DriftExchangeIdentity, Reason: "The pod carries no identity the exchange trades while a role " +
		"launched into it would hold no required credential without one. That identity is required " +
		"for Dispatch without a transition token and for the Envoy listener without a bearer. " +
		"The affected launch is refused until a round replaces the pod " +
		"(ErrAwaitingPodRound), and a pod kept for work would leave a claim that waits on it with no " +
		"way to run again."},
	{Kind: DriftExchangeIdentityServed, Drains: true, Reason: "Every other drift of the exchange identity leaves each role " +
		"its Dispatch and its listener credential: a token of another lifetime still trades, and where " +
		"the identity is missing and no launch is refused, a role keeps the credential it had, carries " +
		"the Dispatch transition token, or carries the Envoy bearer."},
	{Kind: DriftSessionStore, Reason: "The session store is where each role writes its conversation, so a " +
		"pod on another store writes where the daemon no longer reads."},
	{Kind: DriftGhOwner, Drains: true, Reason: "An owner the daemon newly serves and the pod lacks leaves only the gh calls " +
		"for that owner without a token: every repository the pod already works keeps its token, " +
		"which the kubelet refreshes in place, and a directory the pod holds that the daemon no longer " +
		"serves costs nothing."},
	{Kind: DriftGhRepositoryDir, Reason: "A repository directory in the gh volume is the layout from before " +
		"contract 152; the current layout uses installation-wide owner directories."},
	{Kind: DriftGhNoPairs, Reason: "A gh Secret projection with no pairs file is the layout from before " +
		"contract 152 (version.go's entry 152): its wrappers answer a moved repository with the old " +
		"owner's token, a push GitHub refuses, and the deployment repository records pods with no " +
		"renames file whose pushes failed with 403."},
	{Kind: DriftGhNarrowedOwner, Reason: "A pod made from the narrowed-github-credentials entry up to the " +
		"installation-wide-github-credentials entry projects a gh directory only for each owner of its task's " +
		"repositories, and the projection is fixed for the pod's life: a role whose App now reaches another " +
		"owner holds no token for it, so its reads and pushes of that owner's repositories fail until the " +
		"pod is replaced."},
	{Kind: DriftFloor, Reason: "A pod made by a daemon below the floor runs a launcher, a shim, a " +
		"workspace-init, a gh wrapper or an Oh My Pi this daemon can no longer serve."},
	{Kind: DriftRepository, Reason: "A pod clones the repository it was built from into the issue's " +
		"workspace once, and holds that repository's owner's gh directories and token for its whole " +
		"life, so no role can move the work onto the repository the issue's record has moved to in " +
		"it."},
	{Kind: DriftMergedHeads, Reason: "A pod made below the workspace-merged-heads entry runs a shim and a " +
		"launcher that ignore the merged heads of the workspace-work frame for its whole life, so its " +
		"read of the workspace counts a squash-merged pull request's final head as work that origin " +
		"does not hold, a commit no role's push can land, and that read keeps the pod for ever. Only a " +
		"pod made on the current image reads the heads."},
	{Kind: DriftCheckoutRepository, Drains: true, StartWaits: true, Reason: "A pod clones one repository into the " +
		"issue's workspace and holds that repository's owner's gh directories for its whole life, so a " +
		"session whose checkout names another repository cannot start in it, while every role already in " +
		"the pod keeps working on the pod's repository. That launch is refused with a wait that names the " +
		"pod and is charged nothing (ErrAwaitingPodRound), and writes nothing, so the drift opens a round " +
		"only while such a launch waits, and that round, whose read keeps a pod that holds work, asks each " +
		"role to push first."},
}

func DriftDeclarations() []DriftDeclaration {
	return append([]DriftDeclaration(nil), driftDeclarations...)
}

func (k DriftKind) Drains() bool {
	return k.declaration().Drains
}

func (k DriftKind) StartWaits() bool {
	return k.declaration().StartWaits
}

func (k DriftKind) declaration() DriftDeclaration {
	for _, d := range driftDeclarations {
		if d.Kind == k {
			return d
		}
	}
	return DriftDeclaration{}
}

type DriftReason struct {
	Kind DriftKind
	Text string
}

type DriftReasons []DriftReason

func (rs DriftReasons) Breaks() bool {
	for _, r := range rs {
		if !r.Kind.Drains() {
			return true
		}
	}
	return false
}

func (rs DriftReasons) OpensRound() bool {
	for _, r := range rs {
		if !r.Kind.Drains() || r.Kind.StartWaits() {
			return true
		}
	}
	return false
}

func (rs DriftReasons) Kinds() []DriftKind {
	var kinds []DriftKind
	for _, r := range rs {
		if !slices.Contains(kinds, r.Kind) {
			kinds = append(kinds, r.Kind)
		}
	}
	return kinds
}

func (rs DriftReasons) Texts() []string {
	texts := make([]string, len(rs))
	for i, r := range rs {
		texts[i] = r.Text
	}
	return texts
}

func (rs DriftReasons) Union(more ...DriftReason) DriftReasons {
	for _, r := range more {
		i := slices.IndexFunc(rs, func(held DriftReason) bool { return held.Text == r.Text })
		switch {
		case i < 0:
			rs = append(rs, r)
		case rs[i].Kind.Drains() && !r.Kind.Drains():
			rs[i] = r
		}
	}
	return rs
}

func (rs DriftReasons) Marked() []string {
	texts := rs.Texts()
	for i, r := range rs {
		if !r.Kind.Drains() {
			texts[i] = BreakingDrift + texts[i]
		}
	}
	return texts
}

func (rs DriftReasons) String() string {
	return RoundReasons(rs.Marked())
}
