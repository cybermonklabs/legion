package api

// 20261219182905 virtual-workspace-pod: the pod of an issue that mounts a virtual workspace. Where
// `runtime.kubernetes.sandbox.virtual` names an issue, or its repository, and the issue's pod runs
// in a microVM, the pod gains a first init container `vws`, a native sidecar that runs
// `/opt/lattice/bin/vwsd pod` privileged as root (sandbox's issuePod.vwsSidecar); `workspace-init
// provision`'s command line gains `--virtual`, and `--listing lazy` where the block's listing is
// lazy (sandbox's issuePod.initContainers); the launcher's command line gains `--workspace` with
// the workspace under `/vws/workspaces`, and its container works in `/legion` (sandbox's
// issuePod.launcherContainer); and every role's LEGION_WORKSPACE is that workspace, whose shim
// starts a fresh Oh My Pi session with `--session-id <id>` of its own choosing. The image probe of
// a deployment that names the block passes `legion probe-image --virtual-workspace`, which refuses
// an image whose jj takes no `jj workspace add --working-copy` or whose Oh My Pi takes no
// `--session-id` (sandbox's probeManifest). Every other pod's command lines and environment are
// unchanged.
//
// The floor does not rise: a pod made before this entry never becomes virtual, since a launch that
// keeps a live pod tells its role the workspace that pod was built with, so no older pod meets a
// surface it cannot read. An older `workspace-init` refuses `--virtual`, an older launcher refuses
// `--workspace` and an older `probe-image` refuses `--virtual-workspace`, so a daemon of this
// release must never render one into a pod whose image predates it: the image probe pairs a daemon
// with an image by their daemon API contract (`runtime/sandbox/probe.go`), so a daemon of this
// release is paired only with an image of this release. The image of a virtual pod must also hold
// vwsd at `/opt/lattice/bin/vwsd` and lattice's jj, which the deployment's worker image copies in.
// No frame between the daemon and the launcher moves, and no shape the plugin parses.
const virtualWorkspacePodContract = 20261219182905

func init() {
	registerEntry(contractEntry{id: virtualWorkspacePodContract, slug: "virtual-workspace-pod"})
}
