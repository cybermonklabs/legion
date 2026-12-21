<a id="issue-pods-in-microvms"></a>
# Pods in microVMs

A project's issue pods and its controller's pod run under gVisor unless `runtime.kubernetes.sandbox` names the other sandbox for them.
The other sandbox is a GKE Sandbox microVM: the pod runs under a microVM RuntimeClass, `microvm` unless the block names another, with the guest memory the block names, which the pod asks Kata for, on the nodes of a ComputeClass the operator names.
The block can put every issue pod of the project in a microVM, or only the pods of a list of its issues, for a canary.
The controller's pod (`controller: daemon`) follows `type` alone: it runs in a microVM where `type` is `microvm`, and in gVisor otherwise, since `canary_issues` names issues and the controller has none.
One daemon serves one project, so the block is that project's (`readSandbox`, `packages/daemon/internal/config/kubernetes.go`).
`deploy/kubernetes/daemon/legion.yaml.example` carries it, commented out:

```yaml
runtime:
  kubernetes:
    sandbox:                                # optional
      type: gvisor                          # gvisor (the default) or microvm
      canary_issues: [WIDGETS-12]           # issues whose pods run in the sandbox type does not name; default []
      microvm:                              # where a microVM pod runs
        compute_class: example-microvm      # required while type is microvm or canary_issues names an issue
        runtime_class: microvm              # default: microvm, GKE Sandbox's own RuntimeClass
        default_memory: 256                 # default: 256, the MiB the guest boots with (below)
        storage_class: example-microvm-disk # default: runtime.kubernetes.storage_class
        keep_volume: false                  # true keeps a microVM pod's volume past the pod (below)
        metadata:                           # optional: the pod-local metadata endpoint (docs/kubernetes/the-pod-local-metadata-endpoint.md)
          workload_pool: example-project.svc.id.goog
          identity_provider: https://container.googleapis.com/v1/projects/example-project/locations/us-central1/clusters/example-cluster
```

- `type` is the sandbox of every issue pod of the project and of its controller's pod: `gvisor`, the default, or `microvm`.

- `canary_issues` lists the issues whose pods run in the sandbox `type` does not name: in a microVM on a gVisor project, and in gVisor on a microVM project.
  Each entry is one exact issue key, named once.
  It never moves the controller's pod.

- `microvm.compute_class` is the ComputeClass whose nodes run the microVM pods.
  It is required while `type` is `microvm` or `canary_issues` names an issue.

- `microvm.runtime_class` is the RuntimeClass every microVM pod runs under, an issue pod's and the controller's.
  Left out, it is `microvm`, GKE Sandbox's own.
  A gVisor pod runs under `gvisor` whatever it says.

- `microvm.default_memory` is the memory, in MiB, that each microVM pod's guest boots with before its container's memory limit is added: a whole number above 0, and 256 when left out.
  The pod asks Kata for it by the annotation `io.katacontainers.config.hypervisor.default_memory` ("Where a microVM pod runs", below), and a gVisor pod carries no such annotation.
  The node keeps room for a pod's guest beyond the pod's requests by its RuntimeClass's fixed overhead (`overhead.podFixed`), and a `default_memory` above that overhead lets the guest outgrow that room.
  The class `microvm` reserves 130Mi, below the default of 256 MiB, so under memory pressure the node's kernel can kill the whole microVM, its `cloud-hypervisor` process, where the guest's own kernel would have stopped one process ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).
  Only a class with room for it, such as one with 1Gi of fixed overhead, keeps a guest's out-of-memory kill inside the guest, so name such a class in `runtime_class`.

- `microvm.storage_class` is the StorageClass of a microVM issue pod's workspace volume.
  Left out, it is `runtime.kubernetes.storage_class`.
  The controller's disk stays on `runtime.kubernetes.storage_class` in either sandbox ("The disk", below).

- `microvm.keep_volume` makes a microVM issue pod's workspace volume a claim that the issue's Sandbox owns, which outlives the pod ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
  It is `false` by default, and a gVisor pod's volume ends with its pod whatever it says.

- `microvm.metadata` turns on the pod-local metadata endpoint ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).

An issue's sandbox is `type`, or the other one when `canary_issues` names the issue's exact key (`SandboxConfig.Of`, `packages/daemon/internal/runtime/sandbox/types.go`).
The daemon decides it each time a launch builds the issue's pod, from the issue the launch is for (`prepare`, `packages/daemon/internal/runtime/sandbox/manifest.go`).
The controller's sandbox is `type` (`SandboxConfig.Controller`, `types.go`), which `prepare` reads each time a launch builds the controller's pod.
A `microvm` block does nothing while no issue pod runs in a microVM.
The loader still checks its keys, but it requires no `compute_class` then and refuses none of the `scheduling`, `pod.env` and `agent_secrets` keys below, so a revert that empties `canary_issues` can leave the block in place.
`legion state --json` shows the block as the loader settled it, under `settings.runtime.kubernetes.sandbox`:
`canary_issues` is `[]` when the file names none, `microvm` is absent when the file names no such block, and its `storage_class` is the class the microVM issue pods' disks use.
The block's `keep_volume` is `false`, its `runtime_class` is `microvm` and its `default_memory` is `256` where the file names none.

The loader refuses each of these, naming the key, and `legion config check` shows each before anything starts:

- a `sandbox`, `microvm` or `metadata` that is not a mapping: `runtime.kubernetes.sandbox must be a mapping`, and likewise `runtime.kubernetes.sandbox.microvm` and `runtime.kubernetes.sandbox.microvm.metadata`.

- a key the block does not know: `unknown key runtime.kubernetes.sandbox.<key>`, and likewise under `microvm` and `metadata`.

- a `type` that is neither word: `runtime.kubernetes.sandbox.type must be 'gvisor' or 'microvm'`.

- a `canary_issues` that is not a list of non-empty strings: `runtime.kubernetes.sandbox.canary_issues must be an array of non-empty strings`.

- a `canary_issues` entry that is not an issue key: `runtime.kubernetes.sandbox.canary_issues entry <n> is not an issue key, such as LEGION-208`, the entry named by its place in the list, from 1, and named as written only where it has a key's shape (`runtime.kubernetes.sandbox.canary_issues entry "legion_208" is not an issue key, such as LEGION-208`).

- a `canary_issues` entry named twice: `runtime.kubernetes.sandbox.canary_issues names <KEY> twice`.
  If the key contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case, the message names the two entries by their positions instead: `runtime.kubernetes.sandbox.canary_issues entry <n> names the issue entry <m> names: an issue is named once`.

- no `microvm.compute_class` while an issue pod runs in a microVM: `runtime.kubernetes.sandbox.microvm.compute_class is required while runtime.kubernetes.sandbox.type is microvm or runtime.kubernetes.sandbox.canary_issues names an issue: the ComputeClass whose nodes run the microVM pods`.

- a blank `compute_class`, `runtime_class` or `storage_class`: `runtime.kubernetes.sandbox.microvm.<key> must not be empty`.

- a `runtime_class` that is not a string: `runtime.kubernetes.sandbox.microvm.runtime_class must be a string`.

- a `runtime_class` that is no RuntimeClass's name (not a DNS-1123 subdomain: lowercase letters, digits, `-` and `.`, starting and ending with a letter or digit, in at most 253 characters): `runtime.kubernetes.sandbox.microvm.runtime_class is no RuntimeClass's name: a RuntimeClass is named with lowercase letters, digits, '-' and '.', starting and ending with a letter or digit, in at most 253 characters`, which names the value too only where it has a key's shape (`runtime.kubernetes.sandbox.microvm.runtime_class "<value>" is no RuntimeClass's name: …`).

- a `default_memory` that is not a whole number, such as `256Mi`, `256.5` or the string `"256"`: `runtime.kubernetes.sandbox.microvm.default_memory must be an integer`.

- a `default_memory` of 0 or less: `runtime.kubernetes.sandbox.microvm.default_memory must be a positive integer`.

- a `keep_volume` that is not `true` or `false`: `runtime.kubernetes.sandbox.microvm.keep_volume must be true or false`.

- a `metadata` block without `workload_pool`: `runtime.kubernetes.sandbox.microvm.metadata.workload_pool is required: the cluster's Workload Identity pool, <PROJECT_ID>.svc.id.goog`.

- a `metadata` block without `identity_provider`: `runtime.kubernetes.sandbox.microvm.metadata.identity_provider is required: the cluster's identity provider, https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>`.

- a `workload_pool` in another form: `runtime.kubernetes.sandbox.microvm.metadata.workload_pool must be the cluster's Workload Identity pool, <PROJECT_ID>.svc.id.goog`, which names the value too only where it has a key's shape (`runtime.kubernetes.sandbox.microvm.metadata.workload_pool "<value>" must be …`).

- an `identity_provider` in another form: `runtime.kubernetes.sandbox.microvm.metadata.identity_provider must be the cluster's identity provider, https://container.googleapis.com/v1/projects/<PROJECT_ID>/locations/<LOCATION>/clusters/<CLUSTER>`, which names the value too only where it has a key's shape (`runtime.kubernetes.sandbox.microvm.metadata.identity_provider "<value>" must be …`).

- a `scheduling.node_selector` key `sandbox.gke.io/runtime` while an issue pod runs in a microVM: `runtime.kubernetes.scheduling.node_selector must not set sandbox.gke.io/runtime while an issue pod runs in a microVM (runtime.kubernetes.sandbox): the RuntimeClass places the pod`.

- a `scheduling.tolerations` key `sandbox.gke.io/runtime` while an issue pod runs in a microVM: `runtime.kubernetes.scheduling.tolerations[<n>].key must not be sandbox.gke.io/runtime while an issue pod runs in a microVM (runtime.kubernetes.sandbox): the RuntimeClass places the pod`.

- a `pod.env` entry `GCE_METADATA_HOST` or `GCE_METADATA_IP` while `metadata` is set and an issue pod runs in a microVM: `runtime.kubernetes.pod.env must not set GCE_METADATA_HOST while runtime.kubernetes.sandbox.microvm.metadata is set and an issue pod runs in a microVM: that pod's launcher sets it to the metadata endpoint it serves`.

- an `agent_secrets.audience` or `agent_secrets.exchange_audience` equal to `workload_pool` while `metadata` is set and an issue pod runs in a microVM: `runtime.kubernetes.agent_secrets.audience must differ from runtime.kubernetes.sandbox.microvm.metadata.workload_pool (both <pool>) while an issue pod runs in a microVM: the cluster projects one volume per audience, so the two tokens would be one`, and likewise `runtime.kubernetes.agent_secrets.exchange_audience`.
  The refusal names the pool only where the part before `.svc.id.goog` is a Google Cloud project id that holds no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits, as a token does; otherwise it says `(the two are one value)` in place of `(both <pool>)`.

**Where a microVM pod runs.**
The daemon renders the placement of a microVM pod, an issue pod or the controller's, from the block (`placement`, `manifest.go`):

- `runtimeClassName: <runtime_class>`, `microvm` where the block names none, in place of `gvisor`.

- The annotation `io.katacontainers.config.hypervisor.default_memory: "<default_memory>"`, `"256"` where the block names none, by which the pod asks Kata for the memory its guest boots with (`podTemplate`, `manifest.go`).

- The annotation `io.katacontainers.config.hypervisor.kernel_params: "virtio_net.gso=0"`, by which the pod asks Kata to turn off its guest NIC's TCP segmentation offload (`podTemplate`, `manifest.go`).
  On GKE Sandbox nodes the host drops each segmentation-offload packet a guest sends to another node, while single packets pass, so with the offload on the pod's TCP sends to another node stall.
  With it off the guest's own stack cuts each packet to the MTU, which costs the guest CPU and caps a pod's sends below those of a gVisor or runc pod.
  No key of the block changes it, and it is not part of the pod's recorded shape ("Drift", below), so a microVM pod built before it carries it only from its next build.

- The node selector is a gVisor pod's, the operator's `scheduling.node_selector`, with `cloud.google.com/compute-class` set to `microvm.compute_class`.
  That entry replaces any class the operator's selector names, and every other entry stays.

- The tolerations are a gVisor pod's, the operator's `scheduling.tolerations`, less any whose key is `cloud.google.com/compute-class`, which tolerates the class being replaced.
  One toleration follows them: `cloud.google.com/compute-class=<compute_class>:NoSchedule`, operator `Equal`, the taint GKE puts on the nodes of a custom ComputeClass.

- The priority class is `scheduling.priority_class`, as on every pod.

- The pod names nothing of `sandbox.gke.io/runtime`.
  GKE's `microvm` RuntimeClass adds that node affinity and its toleration to the pod at admission, and a class that `runtime_class` names in its place must add them too, which is why the loader refuses an operator selector or toleration on that key (above).

The daemon never changes the operator's `scheduling` itself: every gVisor pod of the project keeps the selector and tolerations as the file writes them.

**The label.**
A microVM pod, an issue pod or the controller's, carries the label `legion.dev/sandbox: microvm`, and no gVisor pod carries it (`labelSandbox`, `names.go`).
It is the label a NetworkPolicy selects the microVM pods by: `podSelector: {matchLabels: {legion.dev/sandbox: microvm}}`.
It is on the pod template alone, so on the pod, and never on the Sandbox or its Secrets, which carry the labels they carry in gVisor.
A Sandbox is kept across its pods, and each of them can run in either sandbox, while the daemon builds the template again for each pod.
Under gVisor and in a microVM alike, each project controller pod and each issue pod whose record resolves to P0 also carries the pod-template label `legion.dev/gateway-class: high` beside its fencing counter annotation `legion.dev/gateway-class-seq` (`labelGatewayClass`, `gatewayClassSeqAnnotation`, `names.go`).
Both sit on `spec.podTemplate.metadata` alone — never on the Sandbox, its Secrets or any volume claim template — and no repository cache or image probe pod carries the label ([The gateway-class mark](anatomy-of-a-sandbox-pod.md#the-gateway-class-mark)).

**The disk.**
A microVM issue pod's workspace volume, its generic ephemeral volume, is of `microvm.storage_class`, else of `storage_class`, at `issue_volume` (`claimSpec`, `manifest.go`).
`claimSpec` is the one place an issue disk's claim takes its class from, for a launch (`diskSpec`) and for the boot census, so a source of the issue disk added later takes its class from the same place.
The kept volume is such a source: with `microvm.keep_volume: true`, the volume is a claim that the issue's Sandbox owns and that outlives the pod, of the class and size that `claimSpec` gives ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The controller's disk is always of `storage_class`.
That disk is the claim template the controller's Sandbox owns, and `spec.volumeClaimTemplates` is immutable in the CRD, so a class that followed the controller's sandbox would need a new Sandbox at each change of `type`, and the delete of the old Sandbox takes the controller's volume with it.
So a microVM controller pod mounts a disk of `storage_class` on a node of `microvm.compute_class`, and the nodes of that ComputeClass must attach disks of `storage_class` (dispatch://INFRA-3728).

**What stays in gVisor.**
Each repository cache pod and the image probe's pod run under gVisor whatever the block says, with the operator's `scheduling` as the file writes it (`probe.go`, `repocache.go`).
So the boot's image probe runs the image under gVisor, and never in a microVM.

**The roles' namespaces.**
A microVM pod's launcher tells each role-init, each cache trimmer sweep's deleter, its workspace read and each init of its git lock sweep's pack it starts `--microvm`.
A role there runs without a PID namespace or a `/proc` of its own, with its home layer on a 256 MiB memory filesystem of its own, and can signal every process of the pod: "Each role in namespaces of its own" in [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod) says what that changes and what it costs.

**The stop-eviction annotations.**
A microVM issue pod carries the annotations a gVisor issue pod carries, by the same rule: `karpenter.sh/do-not-disrupt: "true"` and `legion.dev/pod-shape` always, and `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` only while its reservation is `Guaranteed` (`podKind.asksExtendedRunTime`, `podkind.go`); a microVM controller's pod carries the three a gVisor controller's pod carries, its safe-to-evict annotation whatever its reservation.
The rule reads the pod's reservation and never its runtime, so a `Burstable` microVM issue pod carries no safe-to-evict annotation, as a `Burstable` gVisor issue pod carries none ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
Every microVM pod also carries two annotations that no gVisor pod carries, `io.katacontainers.config.hypervisor.default_memory` and `io.katacontainers.config.hypervisor.kernel_params` ("Where a microVM pod runs", above).
On the nodes of a custom ComputeClass neither stop-eviction annotation holds a node upgrade off the way GKE Autopilot's extended duration does ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod)).
The cluster's maintenance window decides when such a node is upgraded, and a pod the upgrade evicts ends as a pod whose node goes does ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
A kept volume stays through that end, and the issue's next pod mounts it ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).

**Drift.**
A microVM pod's recorded shape (`legion.dev/pod-shape`, [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)) holds a `sandbox` member: its RuntimeClass and its guest memory (`runtime_class` and `default_memory`, as the pod renders them), its ComputeClass and its metadata endpoint, and an issue pod's disk's StorageClass and `keep_volume` where it is `true` (`sandboxShape`, `drift.go`).
A microVM controller pod's member holds no StorageClass, since its disk stays on `storage_class` ("The disk", above), and no `keep_volume`, which changes nothing for the controller's pod.
A gVisor pod's shape holds no `sandbox` member, so it reads byte for byte as a shape recorded before the block existed, and adding the block drifts no gVisor pod.
The sweep compares each issue pod with the shape of the sandbox the configuration now gives the pod's issue (`storedShapeKey`, `drift.go`).
So a change of an issue's sandbox, through `canary_issues` or `type`, drifts each pod it moves, and no other pod.
The drift reads `sandbox null, now {…}` for a pod that moves into a microVM, and `sandbox {…}, now null` for one that moves back.
A change of `microvm.compute_class`, `microvm.runtime_class`, `microvm.default_memory`, `microvm.storage_class`, `microvm.keep_volume` or `microvm.metadata` drifts each microVM issue pod alone.
A shape with `keep_volume` off reads byte for byte as one recorded before the key existed, so the release that adds the key drifts no pod.
Every microVM pod's shape records its guest memory, so the release that adds `runtime_class` and `default_memory` drifts each microVM pod built before it, which carries no Kata annotation: each such issue pod drains as below, and a microVM controller pod moves at its next launch that installs nothing, as for a change of either key.
With `microvm.storage_class` left out, the microVM issue pods take `storage_class`, so a change of `storage_class` drifts each microVM issue pod, and still no gVisor pod.
The sandbox is drift that drains, so none of these changes opens an update round: each drifted issue pod keeps running in the sandbox it was made in until its idle release, and the issue's next pod is made in the sandbox the configuration then gives the issue ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), [Idle release](idle-release.md#idle-release)).
The controller's pod is in no round: its launch compares the pod's recorded shape with the shape that launch would build (`launch.shapeKey`, `drift.go`, and `relaunch`, `relaunch.go`).
A daemon boot's re-adoption of a running controller pod replaces nothing itself, and a change of the pod's shape alone does not make the pod stale.
Where the change also moved a facet that `movedInPod` reads of a pod no round covers, such as the mount of a file the controller's own `role_config_files` names, the re-adoption reports the controller `StaleAddress` (`verdict`, `observe.go`), and the relaunch after it replaces the pod whatever it installs (`forced`, `relaunch.go`; [A pod whose address moved](a-pod-whose-address-moved.md#a-pod-whose-address-moved)).
A launch that installs nothing replaces a live controller pod whose shape differs, so the controller moves into a microVM, or back into gVisor, at its first such launch after a change of `type`: when its process ends, or when the operator suspends and resumes its claim (below).
A launch that installs a stale-plugin pair replaces it only where its image differs (`podImageDrift`, [Pinning a release that drops what a running pod still uses](pinning-a-release-that-drops-what-a-running-pod-still-uses.md#pinning-a-release-that-drops-what-a-running-pod-still-uses)), and the fresh pod is built in the sandbox `type` names.
A change of `microvm.compute_class`, `microvm.runtime_class`, `microvm.default_memory` or `microvm.metadata` moves a microVM controller pod at its next launch that installs nothing, and a change of `microvm.storage_class` or `microvm.keep_volume` alone moves no controller pod.
Neither `canary_issues` nor a `microvm` block on a gVisor project moves it.
To move the controller at once, suspend its claim and resume it: `legion claims suspend --operator-token-file <file> --claim legion-<project>-controller`, then `legion claims resume --operator-token-file <file> --claim legion-<project>-controller`.
`legion claims suspend` ends only the controller's process and never suspends its Sandbox (`Runtime.Suspend`, `sandbox.go`), so the launch at the resume finds the pod live.
Where that launch installs nothing, the pod's recorded shape differs from the shape the launch would build, so it builds a new pod in the sandbox the configuration gives the controller, and it keeps the controller's Sandbox and its disk.
Where the launch at the resume installs a stale-plugin pair into a pod already on the configured image, it keeps the pod in its old sandbox, since such a launch replaces the pod only where the image differs (`podImageDrift`).
The controller then moves at its next launch that installs nothing.
A role launched into an issue pod that the launch keeps starts as that pod was built:
the launcher's `--microvm` and metadata flags and the projected token are fixed when the pod is created, and nothing the daemon sends a generation depends on the sandbox.
So a role of a gVisor pod whose issue joins `canary_issues` starts in gVisor until that pod's idle release, and the issue's next pod runs in a microVM.

**Upgrading.**
The release that adds the block, daemon API contract 151, refuses one volume name that the release before it took: `workload-identity-token` as a `runtime.kubernetes.pod.volumes[].name`.
The name is now the daemon's own, for the projected token volume of the metadata endpoint ([The pod-local metadata endpoint](the-pod-local-metadata-endpoint.md#the-pod-local-metadata-endpoint)).
The loader refuses it in every deployment, one that runs only gVisor pods and sets no `sandbox` block included:
`runtime.kubernetes.pod.volumes[<i>].name workload-identity-token is a volume Legion puts in every pod`, where `<i>` is the volume's place in the list, from 0 (`CheckPod`, `packages/daemon/internal/runtime/sandbox/operatorpod.go`).
A daemon of that release does not start on a file it refuses, so run that release's `legion config check` on the file before the rollout (`legion start --check-config` on a release from before that command).
Where the check refuses the name, give that volume another name, in `volumes` and in each `volume_mounts` entry whose `volume` names it.
The release that runs the controller's pod in the project's sandbox, the one with the entry for `dispatch://INFRA-4567` ("Rolling back", below), refuses one mount path that the release before it took: a `runtime.kubernetes.pod.volume_mounts[].mount_path` at or under `/var/run/legion/workload-identity`.
The path is now the daemon's own, where a microVM controller pod mounts the metadata endpoint's token (`ControllerWorkloadIdentityDir`, `names.go`).
The loader reserves it in every deployment, one that runs only gVisor pods included (`legionMountPaths`, `manifest.go`), and refuses such a mount at boot:
`runtime.kubernetes.pod.volume_mounts[<i>].mount_path <path> overlaps /var/run/legion/workload-identity, which Legion mounts in every pod: a mount may be neither at, under, nor above one of Legion's`, where `<i>` is the mount's place in the list, from 0, and `<path>` is its `mount_path` (`CheckPod`, `operatorpod.go`).
`legion config check` of that release shows the refusal, so run it on the file before the rollout.
Where the check refuses the path, mount that volume at another path.

**Rolling back.**
The release that adds the block is daemon API contract 151, whose entry in `packages/daemon/internal/api/version.go` is for `dispatch://INFRA-3729`.
A daemon below contract 151 refuses the key at boot (`unknown key runtime.kubernetes.sandbox`), so a rollback below that contract removes the `sandbox` block from `legion.yaml` before it pins the earlier release.
`legion start --check-config` of that release shows the refusal first.
An earlier daemon reads no `sandbox` member in a pod's recorded shape, so it replaces a microVM pod only for another drift.
Such a daemon opens an update round for every drift, the earlier image among them, so each microVM pod's update round brings its issue back to a gVisor pod.
Where a microVM pod's launcher connects to such a daemon before that round replaces the pod, the daemon's answer carries no `kernelKills`.
The launcher then drops each report of a process the pod's kernel stopped, with a line, and tells no role; the `ended` line stays in the container's log ([Memory in a microVM pod](memory-in-a-microvm-pod.md#memory-in-a-microvm-pod)).
A daemon of a release before `microvm.keep_volume` refuses that key at load, and it replaces the Sandbox of each kept volume at the issue's next launch, which deletes the volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
A daemon of a release before `microvm.runtime_class` and `microvm.default_memory` refuses each at load (`unknown key runtime.kubernetes.sandbox.microvm.runtime_class`, and likewise `default_memory`), so a rollback across that release removes both from `legion.yaml` before it pins the earlier release.
Such a daemon runs every microVM pod under `microvm` with no Kata annotation and reads no guest memory in a pod's recorded shape, so a microVM pod under another class drifts, and one under `microvm` keeps its annotation until another drift replaces it.
The worker image of a release before this one starts no role under role-init in a microVM pod on the guest kernel this release was measured on: its role-init mounts a `/proc` of its own, which that kernel refuses (`EPERM`), and puts the home overlay's upper and work directories on the volume, where they fail `EACCES`.
Those are every role of a microVM issue pod, and a microVM controller pod's role where `session_database.writer_audience` is set ([Daemon-launched controller](daemon-launched-controller.md#daemon-launched-controller)).
Where that member is set, its launcher also refuses every generation under it in a microVM pod, since it requires Yama there, which the guest has none of ("Who may use the socket under `writer_audience`" in [What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
So a rollback across this release puts every issue in gVisor (`type: gvisor` and an empty `canary_issues`), and the controller too where `writer_audience` is set, in the `legion.yaml` it rolls back with.
The release that runs the controller's pod in the project's sandbox is the one whose `packages/daemon/internal/api/version.go` carries the entry for `dispatch://INFRA-4567`.
Its daemon API contract is 217.
A daemon below it builds the controller's pod in gVisor whatever `type` says, and one of contract 151 or later reads the same `sandbox` block.
It re-adopts a running microVM controller pod at its boot, and its answer to that pod's launcher carries no `kernelKills`.
The launcher then drops each report of a process the pod's kernel stopped, with a line, and the controller is told nothing; the `ended` line stays in the `controller` container's log.
That daemon compares the controller's pod with its gVisor shape alone, so the controller returns to gVisor at the first launch that replaces its pod.
That is the daemon's next launch that installs nothing.
Under a daemon of the release that guards the controller's pod's memory, the launch that installs its plugin pair replaces the pod too where it runs another image, and a rollback that pins the earlier image has such a launch: the relaunch onto that daemon's plugins after its boot ([Contract discipline](contract-discipline.md#contract-discipline)).
Suspending and resuming the controller's claim returns it to gVisor at once where the launch at the resume installs nothing ("Drift", above).
