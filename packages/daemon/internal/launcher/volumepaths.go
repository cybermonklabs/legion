package launcher

import "github.com/sjawhar/legion/daemon/internal/leakguard"

const VolumeRoot = "/legion"

// RoleStateHome is the XDG_STATE_HOME of a role in the pod of an issue.
func RoleStateHome(role string) string { return VolumeRoot + "/scratch/state/" + role }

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
	VolumeRoot + "/scratch/state",
	VolumeRoot + "/scratch/data",
	VolumeRoot + "/go/mod",
	VolumeRoot + "/uv/cache",
	VolumeRoot + "/uv/python",
	VolumeRoot + "/scratch/cache/" + playwrightRegistryDir,
	VolumeRoot + "/scratch/cache/" + claudeCodeCacheDir,
	leakguard.InstallDir,
}
