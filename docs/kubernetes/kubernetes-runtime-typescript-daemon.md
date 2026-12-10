# Kubernetes runtime (TypeScript daemon)

This section is the retired TypeScript daemon's runtime, which it no longer runs:
it refuses `runtime: kubernetes` at config load (LEGION-286);
its sources were deleted on 2026-10-03 (commit `ed00df8b2`, "Legion runs on the Go daemon alone"), so the section names no live directory of its own and is kept for reference until someone removes it
— except its "Operator configuration" subsection and that subsection's "Network shares", which describe the pods Legion runs today.
With `runtime: kubernetes`, the daemon runs the tree's root architects and phase workers as one Kubernetes pod per process, on one disk volume per issue tree.
The controller always remains an interactive tmux pane on the daemon host: `runtime: kubernetes` selects where roots and workers run, never the controller.
Attach with `tmux -L legion-<project> attach -t legion-<project>`.
LEGION-25 Part B (`legion controller start`, [Operator-launched controller](operator-launched-controller.md#operator-launched-controller)) is unaffected and optional.

The daemon keeps owning retries, generations, the same-agent `--resume`, and the running-worker cap exactly as it does on a single machine;
Kubernetes only supplies the root or worker process, volume, and resource allowance.
Nothing in this mode uses a Job, a StatefulSet, or `activeDeadlineSeconds`.

## Configuration

This section is the retired TypeScript daemon's, which now refuses `runtime: kubernetes` outright, naming the Go daemon (LEGION-286);
what follows is the block it read before
— for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for the live settings [Configuration](configuration.md#configuration), the Go daemon's.
The Go coordinator (`packages/daemon`, LEGION-208) reads the same `runtime.kubernetes` key with different rules, and refuses the examples below as written:
`scheduling.node_selector` may not set `legion.dev/pool`, since Legion's pods share the cluster's general nodes and that label would set them apart on nodes of their own;
`resources` takes `issue` and, under `controller: daemon`, `controller`, with no `role_profiles`;
`storage_class` is required, and a `gateway` block is refused as removed (LEGION-270:
a pod's model route is the operator's `pod` in [Operator configuration](operator-configuration.md#operator-configuration)); every pod dials the worker stream at `tcp://<advertise_host, or bind with
none set>:<worker_stream_port>`, so that address must be one pods reach, never `0.0.0.0` or loopback
— `bind` itself may be `0.0.0.0` only once `advertise_host` names the address instead, so a daemon whose own pod restarts onto a new IP can still bind every interface and be reached through its Service;
and no Legion URL a pod is handed (`daemon_url`, `envoy_url`, `dispatch_url`, each `nats_urls` entry) may name a loopback or unspecified host (`packages/daemon/internal/config/kubernetes.go`).
It also reads `runtime.kubernetes.pod` — `env`, `volumes` (each one `secret`, `config_map`, `projected`, `persistent_volume_claim` or `nfs` source), `volume_mounts` (read-only unless `read_only: false`), and `service_account` — which it adds to every pod, the image probe's included, refusing any name or path of Legion's own or the worker image's, and `controller_service_account`, which the daemon-launched controller's pod alone runs as in place of `service_account`;
and the top-level `provider_keys` maps each variable Oh My Pi reads to a key of the providers Secret, of which every pod then mounts those keys alone, for the shim to export.
Legion holds no model route: everything a pod's Oh My Pi needs to reach a model
— a `models.yml`, a settings overlay in `PI_CONFIG_FILES`, a token — is the operator's, through `pod` and `provider_keys`.
`deploy/kubernetes/operator-route/` is an example of one (the Go live harnesses': the Hawk model gateway, keyed by a projected ServiceAccount token).
[Operator configuration](operator-configuration.md#operator-configuration) is what an operator gives it.

`runtime` is either the scalar `tmux` (the default) or a mapping whose single key selects the Kubernetes runtime and carries its settings:

```yaml
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:<64 hex>   # digest only
    storage_class: gp3           # optional; the cluster default when omitted
    tree_volume: 20Gi            # default 20Gi; one volume per issue tree
    kubeconfig: ./kind.kubeconfig  # optional; relative paths resolve against legion.yaml's directory.
                                   # Omitted: the in-cluster service account
    session_store: pvc           # never read by this daemon, and refused by the Go daemon (see Session store)
    session_dsn_secret: SESSION_DSN  # likewise: the Go daemon requires this key under session_store: postgres
    session_database:            # likewise: the Go daemon requires it under session_store: cloudsql-iam
      instance: example-project:us-central1:example-instance  # the Cloud SQL connection name, project:region:instance
      name: legion_sessions      # the database in that instance
      user: legion-sessions@example-project.iam  # the IAM login every pod signs in as
      impersonate_service_account: legion-sessions@example-project.iam.gserviceaccount.com  # optional: the service account every pod impersonates to sign in as user
    resources:                   # optional overrides of the profile table below, per quantity
      large:
        limits:
          memory: 24Gi
    role_profiles:               # optional overrides of the role -> profile map below
      planner: medium
    scheduling:
      node_selector: { legion.dev/pool: legion }
      tolerations: [{ key: legion.dev/pool, operator: Equal, value: legion, effect: NoSchedule }]
      priority_class: legion
daemon_url: http://<address pods reach the daemon at>:<the daemon's own port>   # required under kubernetes
bind: 0.0.0.0
envoy_token_file: /var/run/legion/providers/ENVOY_TOKEN       # required under kubernetes
```

The block's three `session_*` keys are historical twice over:
the TypeScript daemon read none of them, and the Go daemon that does read them takes only a store that keeps sessions in a database, refusing `session_store: pvc` and an omitted `session_store` with the same line ([Selecting the store](selecting-the-store.md#selecting-the-store)).
Copied into a live `legion.yaml`, that `pvc` is a boot refusal rather than a default, and the `session_store` clauses of the refusal list below are this section's history, not this release's rule.

A user block with `exec:` (the shape `aws eks update-kubeconfig` writes) is honoured:
the command runs with the daemon's environment plus `exec.env`, its `status.token` is cached until one minute before `status.expirationTimestamp`, and one 401 triggers one refresh-and-retry.
uid `legion` on the devbox receives the instance role through IMDS, so no credential file exists.

Every Legion pod is annotated `karpenter.sh/do-not-disrupt: "true"`, which stops consolidation and drift from evicting it;
a NodePool's `expireAfter` is forceful in Karpenter v1 and must be `Never` for every NodePool whose nodes run Legion's pods, provisioned by your infrastructure-as-code.

The block is file-only: there are no `LEGION_KUBERNETES_*` environment keys, and `LEGION_RUNTIME` never outranks the file (a disagreement is logged once and ignored).
Defaults (root spec §3):

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| profile | requests (cpu / memory / ephemeral-storage) | limits (cpu / memory / ephemeral-storage) |
| :--- | :--- | :--- |
| `small` | 500m / 1Gi / 2Gi | 2 / 3Gi / 8Gi |
| `medium` | 1 / 2Gi / 10Gi | 4 / 6Gi / 30Gi |
| `large` | 2 / 4Gi / 20Gi | 6 / 12Gi / 60Gi |

This table is the retired TypeScript daemon's; for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod).

| role | profile |
| :--- | :--- |
| architect, planner, reviewer, merger | `small` |
| implementer | `medium` |
| tester | `large` |

Startup refuses, naming the field, when:
`runtime: kubernetes` is given without the block (`runtime.kubernetes is required when runtime is kubernetes: …`);
`namespace` or `image` is missing; `image` is not pinned by digest;
`daemon_url` is missing; `envoy_token_file` is missing while `runtime.kubernetes.agent_secrets.exchange_audience` is unset (`envoy_token_file is required when runtime is kubernetes: every pod receives the Envoy bearer unless runtime.kubernetes.agent_secrets.exchange_audience is set, …`; see [The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file));
`omp_launch_prefix` (or `LEGION_OMP_LAUNCH_PREFIX`) is set
— provider keys come from the mounted Secret, so the prefix has no process to wrap;
`session_store` is anything but `pvc`, `postgres` or `cloudsql-iam`;
`session_store: postgres` comes without `session_dsn_secret`, or with one that is empty, is not a Secret data key (`[-._a-zA-Z0-9]+`), or is named `OMP_SESSION_STORAGE` or `OMP_SESSION_SQL_DSN_FILE` (see [Selecting the store](selecting-the-store.md#selecting-the-store));
`session_store: cloudsql-iam` comes without `session_database`, or with one that is not a mapping, names a member but `instance`, `name`, `user` and `impersonate_service_account`, leaves one of the three required members empty or `impersonate_service_account` blank, or whose `instance` is not a Cloud SQL connection name the connector uses whole (`project:region:instance`, or `domain:project:region:instance` for a domain-scoped project, with no whitespace), whose `impersonate_service_account` is not a Google service account's email, or whose `user` is not that account's IAM login (its email without `.gserviceaccount.com`);
`session_dsn_secret` is set under `pvc` or `cloudsql-iam`, or `session_database` under `pvc` or `postgres` (an inert key is refused, never ignored);
or the daemon runs neither with a `kubeconfig` nor inside a pod (`runtime.kubernetes.kubeconfig is not set and /var/run/secrets/kubernetes.io/serviceaccount/token
does not exist`).
Every one of those is a boot refusal before anything is spawned.
`session_store` outside the `runtime.kubernetes` mapping
— under `runtime: tmux` — is an unknown key (`Unknown config key "session_store"`): the setting exists only for pods.

Four prerequisites and caveats the configuration cannot check for you:

- **The `instructions` file must hold no secret.**
  Its text is part of every role's system prompt, which the daemon composes and writes to a file only that role's process reads: under tmux `<state_dir>/secrets/<claim>-system-prompt.md` on the daemon host, 0600 in a 0700 directory;
  under Kubernetes a 0600 file of the role's own generation directory, which the launcher writes from the start command ([Kubernetes runtime: the Go daemon on Agent Sandbox](kubernetes-runtime-the-go-daemon-on-agent-sandbox.md#kubernetes-runtime-the-go-daemon-on-agent-sandbox), the role's launch credentials).
  It is in no argv and no pod spec, but every agent of the deployment reads it, and an agent can repeat what it reads.
  Provider keys and tokens belong in the providers Secret only.
  The daemon reads it at boot and again before every launch, so an edit reaches the next launch with no restart, when the daemon reads the file from a volume its pod mounts whole: the kubelet updates a ConfigMap mounted as a directory in place, and never a file mounted by `subPath`, which the daemon would go on reading as it was at the pod's start.

- **The daemon host still needs the tmux runtime's toolchain.**
  Until the daemon itself runs in the cluster (LEGION-25), `runtime: kubernetes` changes where the *agents* run, not what the daemon boots with:
  it still resolves OMP and the `pi-legion` and `pi-envoy` plugins through mise for its two boot probes, and still needs `jj`, `git`, `gh`, and `tmux` on its PATH (the environment resolver and the plugin contract check run before the runtime is chosen).
  A host missing any of them refuses to start exactly as a tmux daemon would.

- **A runtime switch needs a fresh `state_dir`.**
  A `state.json` written under tmux records tmux locators (windows, panes, sockets) for its trees and worker claims;
  a Kubernetes daemon reading them probes each as `not-recorded-process`/gone and retires or resurrects them onto pods, and the reverse switch does the same with pod locators
  — a working copy on the daemon host and one on a PVC are never the same files.
  Start the other runtime on a new `state_dir` (or after every tree has closed), and never point the two at one state directory.
