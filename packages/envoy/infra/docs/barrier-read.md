# `envoy-infra barrier-read` and `step-read`

[Envoy infrastructure](../README.md) · [NATS writer hold](writer-hold.md)

Two read-only checks of one clustered hub stack, a `gcp:ClusteredNatsHub` and its auth service, that the writer hold's command runs before an apply: `barrier-read` just before an apply that captures a stream barrier subject, and `step-read` first in each layout step's apply.
Each judges what the hub renders and runs, and writes nothing: it makes no Kubernetes write and starts no restart.

```text
envoy-infra barrier-read --namespace <ns> --statefulset <name> --configmap <name> --auth-deployment <ns>/<name> --auth-floor <commit> [--role-lease-keys] [--context <kubeconfig context>] [--kubectl <path>]
envoy-infra step-read --namespace <ns> --statefulset <name> --configmap <name> --auth-deployment <ns>/<name> --auth-floor <commit> --render-release <version> --expected-render <file> [--context <kubeconfig context>] [--kubectl <path>]
```

| Flag | What it is |
| --- | --- |
| `--namespace` | The hub's namespace. |
| `--statefulset` | The hub's StatefulSet, `<n>`. A namespace that holds none is refused by name: a `gcp:NatsHub` runs no layout step and no barrier capture, so neither read runs there. |
| `--configmap` | The hub's ConfigMap that holds `auth.conf`, `<n>-config`. |
| `--auth-deployment` | The auth service's Deployment, as `<namespace>/<name>`, since it runs in a namespace of its own. |
| `--auth-floor` | The commit the auth service must run, or a later one: a full commit of `main`, 40 lower-case hex digits, never a branch or a tag. The read checks only that it is a commit of `main`, and trusts its caller for the rest. |
| `--role-lease-keys` | `barrier-read` only, off by default: also hold every static user to the three role-lease keys (below). `step-read` refuses it as a flag it does not take. |
| `--render-release` | `step-read` only: the version of the envoy-infra plugin the step's apply runs, whose release tag is `envoy-infra-v<version>`. The unstamped build's `0.0.0-dev` names no commit, and is refused with any value that is no release version. |
| `--expected-render` | `step-read` only: a file holding the complete `auth.conf` the step's apply writes into the hub's ConfigMap, the text of that very render, never one rendered apart. |
| `--context` | The kubeconfig context kubectl reads, its current context when unset. |
| `--kubectl` | The kubectl to run, `kubectl` on `PATH` by default. |

`barrier-read` passes only when all of these hold:

1. The `auth.conf` in the hub's ConfigMap declares a static user, as every hub's render does, and every static user of it, in the authorization block or in an account, refuses every stream barrier, those of role mail among them, and both flow-control forms of the context records.
   The file must be in the form that the render writes: a file with another key or another spelling of one is refused, though nats-server reads it.
   It judges each user as the hub's render does ([The hub's users](nats-hub.md#the-hubs-users)): an allow that overlaps none of these subjects passes, and so does an allow of `>` beside an explicit deny of each, a hand-written user's as any other's.

2. On a stack with a callout, whose `auth.conf` holds an `auth_callout` block, the auth service's rollout has ended, and every running pod of its Deployment runs `--auth-floor` or a commit GitHub compares as ahead of it.
   The commit is read from the images each pod runs, never from the Deployment's reference: every platform of each image must name one revision, the same for each container of a pod and for every pod.

3. The hub's StatefulSet status is current, every pod of its declared replicas is running, on its update revision, and that revision's pod template carries the deny digest (`envoy-infra.sjawhar.dev/deny-render`) of the `auth.conf` the ConfigMap holds; on a stack with a callout, every pod also started after the auth service's rollout ended.
   Its refusal of a pod of another revision, or of one that started before the auth service's rollout ended, names the remedy, a rollout restart of the hub's pods once that rollout has ended, which the read never runs.
   Its refusal of a pod template without that digest names no remedy: a restart keeps the template's annotation, and only an apply of the hub's render writes it.
   Its refusal of a pod that is not running names none either.

`step-read` passes only on a stack with a callout, since a layout step places every client the callout admits, when the auth service passes the same floor rule, the release tag of `--render-release` names `--auth-floor` or a commit GitHub compares as ahead of it, and `--expected-render` holds an authorization block with an `auth_callout` block and at least one user, each of which refuses the same subjects.
An earlier auth service reads no step tag and would place every client in one account, and the step's render, with its static users' denies, comes from that plugin release.
The read takes the release's commit from its tag, as GitHub resolves `envoy-infra-v<version>` when the read runs, so a moved tag could misname the release that the step's apply runs.
That residual is accepted: the held command's post-apply proof (below), which shows what the servers enforce, bounds it.

A pass prints one line on standard output and exits 0:

```text
Prerequisites passed. Effective flow-control protection is not verified. Post-apply proof is required before dependent operations or hold release.
```

A pass proves rendered rules, the floor and the roll, never the permissions a running server enforces: a pod of a reused revision can rest on reloads, which nats-server can refuse, and a callout connection keeps the grant it was given across a reload ([A reload, not a replacement](nats-hub.md#a-reload-not-a-replacement)).
Neither read certifies effective flow-control protection.
That proof is the held command's, after the apply and before any dependent source, capture or service is enabled and before the hold is released: a read of the live configuration, or that run's forced and observed restart.
A custom static allow stays supported where its rendered denies refuse these subjects.

A refusal prints `envoy-infra <command>: refused: <cause>` on standard error and exits 1, naming the condition and, for a static user, the user and each subject it admits.
A cluster, registry or GitHub read that fails is a refusal too.
A usage error exits 2 with the usage: a flag the command does not take or a value it cannot parse, which it does not echo, a required flag left out, a word after the flags, or an `--auth-deployment` that is not `<namespace>/<name>`.
`--help` prints the usage and exits 0.
Each run's reads stop after five minutes.

**The role-lease keys.**
`$KV.envoy_role_leases.dropped.rebuilt.>`, `$KV.envoy_role_leases.hold.barrier` and `$KV.envoy_role_leases.accounts.moved` are written by the held operator alone, under a hold: every grant `natsgrant` builds whose publish allow overlaps one denies it, but the held render's grant of a `permissions` user (`natsgrant.HeldAPI`), which keeps that user's own denies ([Permission sets](nats-permissions.md#permission-sets)).
No hub refuses to render a static user over them.
With `--role-lease-keys`, `barrier-read` also refuses each rendered static user, a hand-written one included, whose publish rules admit one of the keys, by the first condition's rule, naming the user and each key, and its pass prints a second line:

```text
Every static user refuses the role-lease keys $KV.envoy_role_leases.dropped.rebuilt.>, $KV.envoy_role_leases.hold.barrier, $KV.envoy_role_leases.accounts.moved.
```

Without the flag it holds no user to the keys and its output names none of them; the writer hold's command never passes it.
The role-lease service's first-lease gate runs it with the flag, and with `--auth-floor` at the first commit of `main` that carries these denies.
It proves rendered rules and the floor only.
So a hand-written user that admits a key is fixed by an explicit deny of each key it admits, which changes the deny digest and rolls the hub's pods, never by a narrower allow alone, which only reloads.

Each read needs:

- `kubectl`, through the caller's kubeconfig context, which may `get` the hub's ConfigMap, its StatefulSet, the StatefulSet's ControllerRevisions and the hub's pods, and the auth service's Deployment, and `list` that Deployment's ReplicaSets and pods by its selector: `get` on `configmaps`, `statefulsets`, `controllerrevisions` and `pods` in the hub's namespace, and `get` on `deployments` and `list` on `replicasets` and `pods` in the auth service's.
  It first reads which cluster that context names, so kubectl's errors never show the cluster's credentials.

- `docker buildx imagetools inspect`, with a registry read of the auth service's image, to read each running auth pod's `org.opencontainers.image.revision` on every platform of its image.

- `gh api`, with a GitHub token that reads cybermonklabs/legion, to compare the floor and each revision with `main` and to read the commit a release tag names.
