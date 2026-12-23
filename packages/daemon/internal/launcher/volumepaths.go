package launcher

import "github.com/sjawhar/legion/daemon/internal/leakguard"

// VolumeRoot is the issue pod's volume, the one filesystem the cache trimmer reads and the root
// of every path below it: the pod's own generic ephemeral volume, mounted whole at this path in
// the roles container (internal/runtime/sandbox's TreeRoot). The trimmer carries it as a constant
// of its own, as it carries every path below, because the launcher's process is told none of
// them: a roles container's own environment is the image's own and the variables the kubelet
// resolves, the pod's uid among them, and TMPDIR, GOCACHE, XDG_CACHE_HOME and
// BUN_INSTALL_CACHE_DIR reach a role only in the start environment the daemon renders for each
// generation (roleEnvironment, internal/runtime/sandbox/manifest.go), which this process never
// holds. Reading them out of a generation's environment instead would make what the trimmer may
// delete depend on which role started last, and a pod whose roles have not started yet is
// exactly the pod whose caches are already full from the generation before.
const VolumeRoot = "/legion"

// EntryRule says what one entry of a reclaimable root is.
type EntryRule string

const (
	// GoBuildTrees: one directory of the root named `go-build` and one or more decimal digits,
	// removed whole. Go names these and owns them, and makes one for every `go build` and every
	// `go test`, because the pod sets no GOTMPDIR (isGoBuildTree, volumetrim.go).
	GoBuildTrees EntryRule = "go-build tree"
	// GoCacheEntries: one name ending `-a` or `-d` inside a shard directory of the root, with
	// its own modification time, deleted on its own; one that is a directory is removed whole.
	GoCacheEntries EntryRule = "go build cache entry"
	// ImmediateChildren: one immediate child of the root.
	ImmediateChildren EntryRule = "immediate child"
)

// ReclaimableRoot is one root the trimmer may delete entries of. Except names immediate
// children that are never entries, by base name.
type ReclaimableRoot struct {
	Path   string
	Entry  EntryRule
	Except []string
}

const (
	playwrightRegistryDir = "ms-playwright"
	claudeCodeCacheDir    = "legion-claude-code"
)

// ReclaimableRoots are the four roots of the pod's volume whose entries the cache trimmer may
// delete, in the order it lists them. Each root itself is never unlinked — a role's tool makes
// its cache directory once and locks it, and the trimmer removing the inode under a waiting
// `flock` would hand two roles the same lock — and nothing outside these four is touched at all:
// the workspaces, the shared clone, the state and data homes, the module cache and uv's cache and
// Pythons are a role's work or a role's own state, the shared public leak check is software every
// role's push runs, and all of them are named in ProtectedPaths so that a reader of either list can
// see the whole volume accounted for.
var ReclaimableRoots = []ReclaimableRoot{
	{Path: VolumeRoot + "/scratch/tmp", Entry: GoBuildTrees},
	{Path: VolumeRoot + "/go/build", Entry: GoCacheEntries},
	{
		Path: VolumeRoot + "/scratch/cache", Entry: ImmediateChildren,
		Except: []string{playwrightRegistryDir, claudeCodeCacheDir},
	},
	{Path: VolumeRoot + "/scratch/bun/install/cache", Entry: ImmediateChildren},
}

// ProtectedPaths are the paths of the pod's volume the trimmer never deletes anything at or
// under. Together with ReclaimableRoots they account for the whole volume, and that is the rule
// a test in internal/runtime/sandbox holds these two lists to: every path the pod renderer puts
// on the volume is named by one of the two lists — by the reclaimable list as that path itself,
// or by the protected list as that path itself or as an ancestor of it. Coverage by a
// reclaimable root never counts, because $TMPDIR and the cache home are roots of which only part
// is eligible: a renderer that put a new directory under either would otherwise be accounted for
// by a root that deletes none of it, or worse, by one that deletes all of it. A path added to
// the volume must therefore be added to one of these lists by hand, which is the point: the edit
// that forgets it fails that test rather than losing a role's work.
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
