# Network shares

A volume may also be an existing network share, mounted into every pod beside Legion's own volumes — a team NAS, a build cache, a Filestore instance:

| source | what it names | `runtime: kubernetes` |
| :--- | :--- | :--- |
| `persistent_volume_claim: {name: <claim>}` | a PersistentVolumeClaim the operator made in the daemon's namespace, bound to the share's PersistentVolume: one whose access mode lets pods on many nodes mount it, `ReadWriteMany` (a Filestore instance through its CSI driver, an NFS export) | supported |
| `nfs: {server: <IP or DNS name>, path: <export>}` | an NFS export the nodes reach, mounted by the node's own NFS client | supported |
| an inline `csi` volume | — | not offered |

`runtime: tmux` runs no pods and has no `runtime.kubernetes.pod` block, so a share is a Kubernetes-runtime source alone;
under tmux the panes read whatever the host has mounted.

Every issue pod mounts the share at once, and Legion pins no pod to a node, so the claim must be `ReadWriteMany`:
a `ReadWriteOnce` disk attaches to one node, and pods on any other fail to attach it (`Multi-Attach error`), and a `ReadWriteOncePod` claim another pod holds refuses the boot in the image probe.
A `ReadOnlyMany` claim attaches when every mount of it is read-only, since the loader then sets `readOnly` on the claim's volume source too.

The mount is read-only unless its `volume_mounts` entry says `read_only: false`; the source itself takes no `read_only`.
A share no mount writes is read-only at its source as well:
the loader sets `readOnly` on the claim's or the NFS volume's source, so the node mounts the export `-o ro` and the kubelet changes no ownership on it.
A writable claim whose CSI driver's `fsGroupPolicy` is `File` has the group of every file on it set to the pods' `fsGroup` (1000) at each mount, as the kubelet does for any such volume;
the built-in `nfs` source and a PersistentVolume of it never do.
On GKE Autopilot both sources are among the volume types it admits (`persistentVolumeClaim` and `nfs`, [Autopilot security](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-security)), and a gVisor pod mounts both:
the node mounts the share and gVisor's gofer serves it to the sandbox.
An inline `csi` volume is not offered because a CSI driver runs outside gVisor's isolation with privileged access to the node ([GKE Sandbox, External dependencies](https://cloud.google.com/kubernetes-engine/docs/concepts/sandbox-pods#limitations)), so a pod naming an arbitrary driver would reach past the sandbox;
a share behind a CSI driver is mounted through a claim the operator made, whose driver the cluster's administrator chose.
`host_path` is refused too: Autopilot refuses a host path, and one would hand the agent the node's files.
A claim named as Legion's own claims are (`issue-legion-…`, `cache-legion-…`, an issue pod's own disk `legion-…-issue` and its test database's disk `legion-…-testpg`, and `tree-legion-…` of the earlier layout) is refused at load, since every pod would then mount an issue's workspace, one pod's test database or a repository cache.
The server must be an IP address or an ASCII DNS name with no scheme, port or path, and neither the node's loopback nor an unspecified address, and the export a clean absolute path;
the claim a Kubernetes name, named by one volume only (the kubelet mounts a claim's volume once per pod, so two volumes of one claim would let one's `read_only` decide the other's;
mount the one volume at each path instead).
A share the pods cannot mount refuses the boot in the image probe, naming the volume and the share:
a claim the scheduler cannot find, is deleting or has lost its volume (`persistentvolumeclaim "<name>" not
found`, `… is being deleted`, `… bound to non-existent persistentvolume …`, at once, never counted as a capacity wait), a mount the node ran and that failed (`… : mount failed: …`, refused on the kubelet's first report:
for a server that never answers or refuses the connection that report already stands for about two minutes of mount.nfs's own retries, and an export the server denies or lacks fails at once, so its first report is its one try;
or a CSI driver's `… : rpc error: code = …`, refused once the kubelet's retry, about half a second later, has met it again), and a share mounted but unreadable, which gVisor reports as the container's failed start (`reading mounts file: …`).
With two or more claims in the block, a claim's failure names its PersistentVolume and every claim it may be bound to, since the daemon reads no claim to tell which.
A CSI failure whose gRPC code says the operation may still be under way (`Aborted`, `DeadlineExceeded`, `Unavailable`, `ResourceExhausted`, `Canceled`, the codes the kubelet's CSI client does not treat as final) is left to the attempt's budget while the kubelet retries it, as is a failure the image pull after it shows a later try cleared.
The kubelet retries every failed mount with backoff;
a refused share is refused even when the network would have answered later, and the daemon exits, so whatever started it (its Deployment, or the operator) starts it again.
A claim that exists but is not bound yet is waited on through every attempt of the probe's budget, then fails as any probe that never completed does, and a `ReadWriteOncePod` claim another pod holds is refused at once.
The daemon needs no right on PersistentVolumeClaims for any of this: the pod names the claim and the kubelet mounts it.
An `nfs` volume is not among the Pod Security "restricted" profile's volume types, which GKE Autopilot's own policy extends with it:
a namespace that enforces `restricted` (`pod-security.kubernetes.io/enforce`) refuses such a pod, and takes the share through a `persistent_volume_claim` bound to an NFS PersistentVolume instead.
`scripts/e2e/share-volumes-kind.sh` is the live proof.
