# `envoy-infra barrier-read` and `step-read`

[Envoy infrastructure](../README.md) · [NATS writer hold](writer-hold.md)

Two prerequisite checks of one clustered hub stack, a `gcp:ClusteredNatsHub`, run before an apply.
`barrier-read` runs just before an apply that captures a stream barrier subject.
`step-read` runs first in each layout step's apply, before anything is switched.
Each starts its own census and reads the hub through the same explicit kubeconfig.
Neither takes a census reading from a file, changes the hub or restarts a pod.
The census creates and deletes its own Job.

```text
envoy-infra barrier-read --namespace <ns> --statefulset <name> --configmap <name> <census flags> [--deny <subject>]... [--rule <name>]... [--role-lease-keys]
envoy-infra step-read --namespace <ns> --statefulset <name> --configmap <name> <census flags> [--deny <subject>]... [--rule <name>]... --render-release <version> --render-floor <commit> --expected-render <file>
census flags: --kubeconfig <file> --census-namespace <ns> --broker-url <url> --credentials-file <file> --reader-service-account <email> --broker-audience <audience> [--hold-id <id>]
```

## Inputs and identity

Both commands run as the identity that applies `envoy-cluster/` on the stack.
The role-lease service's first-lease gate runs `barrier-read` as that identity too.
The kubeconfig's current context selects the cluster and its user selects the Kubernetes identity for both the census and the hub reads.
There is no ambient kubeconfig, `--context` or `--kubectl` selection.
The external-account credentials mint a Google ID token as the explicitly named census reader service account, solely for the broker's hold read.
They do not replace the Kubernetes identity.
The reader must be listed in `BROKER_NATS_HOLD_READERS` and its audience must match `BROKER_GOOGLE_OIDC_AUDIENCE`.
The broker must be the one that serves this hub: its answer on the hold names no hub, so neither command notices another stack's broker.

| Flag | Meaning |
| --- | --- |
| `--namespace` | The hub's namespace, also the census request's hub namespace. |
| `--statefulset` | The hub's StatefulSet, `<name>`. A stack without one is refused; a VM hub runs neither a layout step nor a barrier capture. |
| `--configmap` | The hub's ConfigMap holding `auth.conf`, `<name>-config`. One that the StatefulSet's pods do not mount is refused. |
| `--kubeconfig` | A kubeconfig file; both reads use its current context. A file whose server address carries user information is refused: its `users` entry holds the credentials. |
| `--census-namespace` | The namespace of CronJob `nats-census`. A stack without the census refuses. |
| `--broker-url` | The broker API URL, HTTPS except for loopback HTTP. |
| `--credentials-file` | The external-account credentials file for minting the broker reader's token. |
| `--reader-service-account` | The Google service account whose ID token reads the hold row. |
| `--broker-audience` | The audience of that ID token. |
| `--hold-id` | Optional: the caller's own writer hold, whose broker row must have this id and phase `prepare` or `held`. |
| `--deny` | Repeatable: a further denied subject, exactly as a committed login-level record names it. |
| `--rule` | Repeatable: a further sign-in rule, exactly as a committed login-level record names it. |
| `--role-lease-keys` | `barrier-read` only: also hold every static user to the three role-lease keys below. |
| `--render-release` | `step-read` only: the envoy-infra version that rendered `--expected-render`, not necessarily the version running this check or the apply. Its tag is `envoy-infra-v<version>`. |
| `--render-floor` | `step-read` only: a full commit of `main`, 40 lowercase hexadecimal digits, at or after which the render release must stand. |
| `--expected-render` | `step-read` only: the complete `auth.conf` that the apply will write, from that very render, not one rendered separately. |

Neither command reads a login service's Deployment, ReplicaSets, settings, logs or image revision.
No registry or Docker access is needed.

## What the commands judge

`barrier-read` requires all of the following:

1. The ConfigMap's `auth.conf` declares at least one static user, in its authorization block or an account, and each refuses both stream barriers and both context-record flow-control forms.
   The file must have the form that the hub's renderer writes.
   An allow that overlaps none of those subjects passes, as does a broad allow with explicit denies covering each subject in full.
   A deny covering only part of a subject does not pass.

2. On a stack with a callout, this run's census shows every server declared by the StatefulSet at the needed login level or higher.
   The needed level is the highest first level of the denies the check judges itself and the further denies and rules the caller names.
   A caller that names nothing still needs the check's own denies.
   An unrecorded name refuses; no caller supplies a level number.
   A server without a level in its file counts as level 0.
   The ConfigMap's `auth.conf` must set the needed level or a higher one too, since a server takes the level of that file when it restarts.
   Missing servers, missing answers, no servers and a census without `census-files-v1` refuse.
   So does a reading of another hub than the one that `--namespace` and `--statefulset` name, and a reading from before the last change of that StatefulSet.

3. Except under the caller's own `held` hold, no old client remains that a login service below the needed level may have signed in.
   Open clients count regardless of when they signed in.
   Ended clients count for one minute on a build marked `fix-closed-client-teardown`, and for 30 minutes on other builds.
   A full closed list that does not cover that interval gives no reading.
   A tagged client at or above the needed level passes even when it signed in before the raise.
   A missing, malformed, withheld or repeated level tag counts as no level.

4. The StatefulSet's status is current, every pod in its declared ordinal range is running on its update revision, and that revision's template carries the deny digest of the ConfigMap's `auth.conf`.
   A different revision names a rollout restart as the remedy, which the command never runs.
   A ConfigMap without a callout refuses where that revision's template carries the annotation `envoy-infra.sjawhar.dev/auth-callout`: the hub's servers then read another file.
   A missing or different digest needs an apply of the hub's render: a restart preserves the template's digest.

The census identifies an admitted client by `authorizedUser` of the form `<kind>/<id>`.
The kind is 1 to 32 lowercase letters, digits or hyphens.
An ended client also needs a nonempty `name_tag`.
Its close reason and class do not prove admission: an admitted client can end as `Authentication Failure` with class `no-user`.
Static users, the login service's own connection, refused sign-ins, ClickHouse's reader and catch-up's store do not count as old clients.
A pending sign-in can hold the check back for at most two seconds.
The judgement uses only totals for each server, kind and level tag: its open count and its latest end time.
A refusal names the server, kind and number, never an individual client's id or address.
The census preserves those totals for 30 minutes while retaining all open and guarded recent connection rows for its other readers.

`step-read` requires a callout, the same per-server level proof and the expected render's static-user denies.
The expected render must also set the needed login level or a higher one; a render without a level counts as level 0.
Its apply would else let login services below that level sign clients in again.
It also checks that the tag of `--render-release` names a full commit at or after `--render-floor`, and that the floor is on `main`.
An unstamped `0.0.0-dev` or a malformed version refuses.
GitHub resolves the release tag when the check runs, so a moved tag can misname the rendering release.
The held command's post-apply proof still bounds that residual.

## Holds and census evidence

A supplied hold id is accepted only while it matches the broker's verified row in `prepare` or `held`.
A wrong, released or never-used id refuses, even when no hold stands.
Before deleting any census Job but its own, the starter checks the hold row.
Without an id, an active hold refuses.
In `prepare`, old clients still refuse; only `held` lifts that rule.
Every declared server must answer in either phase.
A recovery, restored store or held stand-up runs the check in `held`, after its servers run again and just before capture.

The census reads the StatefulSet before and after its Job.
Any change of the StatefulSet meanwhile refuses.
Only a hold changes the range using `replicas` and `ordinals.start`, and a server leaves the count only once its pod is gone and the controller reports the new count.
The one-minute guard on a server's start or configuration load stays one minute, in addition to the census's own elapsed time.
A hold needs a patched server build, in `prepare` too; an ordinary census does not.
The 30-minute stock-server bound assumes the hub's rendered `max_pending` is at most 64 MiB and `write_deadline` at most 10 seconds.

`census-files-v1` also keeps the login services' connection names in two separate lists.
`auth` contains only connections the closing round found open and subscribed to `$SYS.REQ.USER.AUTH`.
`authEnded` contains every other one seen open or ended since the census began, including one not yet subscribed or refused by the hub.
Only the first list proves that a service answers.
Before a raise, at least one service has to answer, and every name in both lists has to offer the new level.
A withheld name offers no level.
Neither command checks this, so a pass is no proof that the login services are ready for a raise.

## Results and rights

A pass exits 0 and prints:

```text
Prerequisites passed. Effective flow-control protection is not verified. Post-apply proof is required before dependent operations or hold release.
```

A refusal exits 1 and names its cause on standard error; a usage error exits 2.
`--help` exits 0 without opening the stack.
The census has its own bound of fifteen minutes, and a refusal at that bound names what the census waited for.
The reads after it have five minutes.

A pass proves which login services each running server accepts.
A pass of `barrier-read` also proves the static rules of the hub's `auth.conf` and that their revision rolled.
A pass of `step-read` proves the static rules of the expected render, and does not look at the roll.
Neither proves the static permissions a running server enforces: a reused revision can rest on reloads that nats-server refused.
The held command must prove the live configuration or this run's forced and observed restart after apply, before dependent operations and hold release.

The Kubernetes identity needs:

- `get` on the hub's ConfigMap, StatefulSet, ControllerRevisions and pods;

- `get` on the census CronJob, `list`, `get`, `create` and `delete` on census Jobs, and `list`, `get` and log reads on their pods.

`step-read` also needs `gh api` with access to `cybermonklabs/legion`, for the render floor, release tag and commit comparison.

## Role-lease keys

With `--role-lease-keys`, `barrier-read` also requires every static user to refuse `$KV.envoy_role_leases.dropped.rebuilt.>`, `$KV.envoy_role_leases.hold.barrier` and `$KV.envoy_role_leases.accounts.moved`.
Its pass adds a line naming all three.
The first-lease gate uses this flag; the writer hold's command does not.
A hand-written user that admits a key needs an explicit deny covering it: changing denies changes the digest and rolls the hub, whereas narrowing an allow only reloads.
