package launcher

import "github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"

const VolumeRoot = "/legion"

// RoleStateHomeRoot is the directory on the issue volume that holds each role's XDG_STATE_HOME,
// one directory for each slot: the agent run's journal and saved reports and the agent's
// conversation. rolestart sets each role's XDG_STATE_HOME to RoleStateHome of its slot,
// ProtectedPaths lists it among the paths that the volume trimmer keeps, and SavedHolds reads the
// saved reports under it.
const RoleStateHomeRoot = VolumeRoot + "/scratch/state"

// RoleStateHome is the XDG_STATE_HOME of the role in slot: its directory under RoleStateHomeRoot.
func RoleStateHome(slot string) string {
	return RoleStateHomeRoot + "/" + slot
}

// CodegraphBuildLock is the pod's CodeGraph full-build lock, which each role's agent and the warm-up take, so that one
// full build runs in the pod at a time (packages/daemon/docker/codegraph/codegraph-build-lock.py). It lies beside the
// roles' state homes, in scratch/state, which the volume trimmer keeps; no role is named .codegraph.
const CodegraphBuildLock = VolumeRoot + "/scratch/state/.codegraph/build.lock"

type EntryRule string

const (
	GoBuildTrees      EntryRule = "go-build tree"
	GoCacheEntries    EntryRule = "go build cache entry"
	ImmediateChildren EntryRule = "immediate child"
)

type ReclaimableRoot struct {
	Path   string
	Entry  EntryRule
	Except []string
}

const (
	playwrightRegistryDir = "ms-playwright"
	claudeCodeCacheDir    = "legion-claude-code"
)

var ReclaimableRoots = []ReclaimableRoot{
	{Path: VolumeRoot + "/scratch/tmp", Entry: GoBuildTrees},
	{Path: VolumeRoot + "/go/build", Entry: GoCacheEntries},
	{
		Path: VolumeRoot + "/scratch/cache", Entry: ImmediateChildren,
		Except: []string{playwrightRegistryDir, claudeCodeCacheDir},
	},
	{Path: VolumeRoot + "/scratch/bun/install/cache", Entry: ImmediateChildren},
}

var ProtectedPaths = []string{
	VolumeRoot + "/workspaces",
	VolumeRoot + "/repos",
	VolumeRoot + "/reviews",
	RoleStateHomeRoot,
	VolumeRoot + "/scratch/data",
	VolumeRoot + "/go/mod",
	VolumeRoot + "/uv/cache",
	VolumeRoot + "/uv/python",
	VolumeRoot + "/scratch/cache/" + playwrightRegistryDir,
	VolumeRoot + "/scratch/cache/" + claudeCodeCacheDir,
	leakguard.InstallDir,
}
