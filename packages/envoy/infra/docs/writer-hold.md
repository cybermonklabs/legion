# NATS writer hold

[Envoy infrastructure](../README.md) · [Operator grant](nats-permissions.md#operator-grant) · [Restore a lost hold row](../README.md#restoring-a-lost-hold-row) · [Rotate a hold signing key](../README.md#rotating-the-hold-signing-key)

## The consumer-name mode and the writer hold's update rule

Two optional inputs prepare a deployment for a replacement under the writer hold, which refuses
every NATS client but the operator's. `gcp:ClusteredNatsHub` takes them under `listener` or
`tailnet.listener`, and `gcp:Dispatch` takes them as its own inputs. With neither set, creators use
fixed consumer names, each Deployment keeps its default update strategy, and the provider waits
for each Deployment.

`consumerNames` is how each consumer creator names the JetStream consumers it creates: `fixed`,
one name for each consumer, or `fresh`, a new physical name at each creation behind a selection
record. The component renders it as `ENVOY_CONSUMER_NAMES` on each creator: the hub's listener
container, and Dispatch's `envoy-dispatch` and `envoy-listener` containers. Dispatch's front door
creates no consumer and gets nothing. Unset, the component renders nothing, and a creator runs
`fixed`. A creator reads the setting only at its start, so a change rolls its pod; a creator built
before the setting existed reads no such variable and runs as it always did. The component refuses
any other value before it registers anything, with an error that names the input and quotes the
value, as `tailnet.listener.consumerNames "Fresh" must be "fixed" or "fresh"
(ENVOY_CONSUMER_NAMES); leave it unset for fixed`. Case and surrounding whitespace count. With
`fresh` the listener's durable is a fresh name, `listener-<machineId>~` and 22 characters, so the
component holds the listener's `machineId` to that name within NATS's 255 bytes: a plain id fits
up to 223 bytes rather than 246, and the listener's start refuses the same id, naming the mode.

`replaceUnderHold`, `false` by default, is the update rule of each creator's Deployment for that
replacement. Under the hold a new pod cannot connect to NATS, so it does not become ready: the hub
listener's startup probe passes only once its `/v1` serves, and a rolling update keeps the old pod
beside a new pod that never becomes ready. With `true`:

- each creator's Deployment uses `strategy: {type: Recreate}`, with no `rollingUpdate` block, at
  any replica count, so every old pod stops before a new one starts;
- each creator's Deployment carries the annotation `pulumi.com/skipAwait: "true"` on its own
  metadata, so the apply does not wait for its rollout. A check of the running pods, not the
  apply, shows the replacement.

The creators are the hub's listener, `<n>-listener`, and Dispatch's app, `<hostname>` (with
`roles`, each role entry's Deployment), and listener, `<hostname>-listener`. The pod template
does not change, so the rule by itself rolls no pod, except with Dispatch's `connectionBudget`: a
recreated Deployment starts no surge pod, so the rule changes `DISPATCH_CONNECTION_PROCESSES` where
the Deployment rolled before, and its pods are replaced. Dispatch's front door keeps the strategy its
replica count gives it. With `false`, each
Deployment uses its default strategy, and the provider waits for it: the hub's listener rolls
with `maxSurge: 1` and `maxUnavailable: 0`, and each Dispatch Deployment is recreated at one
replica and rolls with those bounds above one, or with a `roles` entry's own `maxSurge` where it
sets one. Each of those rolling strategies writes its bounds
itself, so the component's field manager owns `rollingUpdate`, and server-side apply removes it
when `true` stops rendering it. Set `replaceUnderHold` back to `false` once the hold is released:
under Recreate every later release stops every pod before its replacement serves.

## Operator clocks

Every `envoy-infra hold` command signs the row it writes with its own
machine's clock, and the broker refuses a row signed more than five minutes
(`signedrecord.SignedAtSkew`) before or after its own clock, or more than five minutes before the
latest signing time it has taken or the log's verified entries hold, which both replicas share:
409 `clock_skew`, naming both times and the gen compared with, with nothing stored. So the clocks
of every machine that runs these commands must agree with each other, and with the broker's,
within five minutes; two clocks each within five minutes of true time can be ten apart, so keep
them synchronized (NTP), not merely close. A signing time more than five minutes ahead of the
broker's clock (a row stored before this check, or read after the broker's clock jumped back) is
no genuine row's: the broker judges later rows against its own clock instead, so such a time holds
no correct clock back, and a refusal judged that way names that clock. A restart does not clear
such a time, since the log keeps it, and needs not. Each replica decides with its own clock, as
it reads, whether a time is that far ahead, so while one is in the log a row the writing replica
stores can read as unknown on the other, whose floor took the far time and whose clock does not
put it that far ahead, until the next move or until that replica starts again. Only clocks
outside this requirement reach that state (a broker clock that jumped back, or replicas or
operator machines more than five minutes apart), and it fails closed, on that replica alone.

## Ending a hold after a failed command

The hold's journal (`internal/holdrecord`) admits every
command of a hold through the broker's records, one command at a time: while one command's intent
is pending every other is refused, but its own pending intent admits it again, its rerun after a
crash, so the operator runs one command of a hold at a time (assumption A2), and the journal cannot
tell a rerun from a second process. A command whose own check refuses after its intent
writes a `stop` entry naming what it left, and `hold abort` ends the hold once a command has
stopped and no other command's intent is pending; `hold release` follows only a complete record or
one whose stops all left nothing changed. In `hub-restore`, before a done `hold prove`, `hold abort`
passes its disk check only with each target's disk its step-1 one. After a done prove, `hold abort`
is admitted only once the pending command's latest entry is a `stop` (a census that cannot read a
stream, say), or once its own latest entry is a stop, and is refused otherwise; it then releases
the row, its entry carrying the stop's record of what was left, after `envoy-infra hold abort`
compares each disk with the done prove's record. After a failed re-prove on a disk that moved,
restore that target back onto the done prove's disk, then run `hold abort`. If the proven disk is
gone (a 404 by name, or that name now has another numeric id), `hold abort` writes a stop naming
it: restore that target onto another disk, run `hold prove` there, and run `hold abort` again,
which reruns the reconcile for the stores its stop named and releases over the new prove's disks.
A `hold abort` whose process was killed before its release is run again: its own pending intent
admits it, and the rerun repeats the whole abort from its start, the disk check against the newest
done prove and then the reconcile over every store, trusting nothing the killed run wrote.
The residual: on this path clients reach the restored and proven hub before its census, until a
`streams-census` hold runs clean.

## Broker replica floors

Each broker replica keeps a floor of the
hold row (`holdRowFloor`, a `signedrecord.Floor`, in `internal/cipher/api`): the highest verified
gen it has served or written, with the digest of that row's signed lines and the latest time the
operator signed a row it took. A row put back below that gen, or another row at it, reads as
unknown, and so does a row at a higher gen signed more than five minutes before that time
(`signedrecord.SignedAtSkew`, the clock-skew allowance between operator processes): a row of an
earlier history of the tables, put back after a database restore or a log emptied or cut back,
whose gens started again below the old ones. A move or restore is judged by the same time before
it is written, so the broker never stores a row it would read as unknown. No move is made
from such a row, no route's 409 carries it as the row it refused against (it answers `below_floor`
instead), and a row a write's statement answers changed (a trigger, say) raises no floor, so the
operator never signs a move from a row a hold has moved past (a prepare row put back mid-hold, say).
It keeps a floor of each hold record it has written or served too (`recordFloors`): an older signed
record put back, or a record gone that no route deleted, reads as unknown, and the command that
reads it stops. The one record the routes delete, the cohort that `hold abort` from `prepare`
deletes, goes with the operator's signed delete kept beside the records in the same statement
(`nats_hold_record_deletes`), so every replica reads it as deleted, refuses a write of its key
again, and the abort's rerun passes on whichever replica serves it. A cohort gone with no delete
that verifies, or with one signed over an earlier gen than a replica saw, reads as unknown on each
replica that saw it, and so does a hold's journal gone or older: the cohort delete on a released
row reads a missing journal as no journal only on a replica whose floor never saw that hold's done
record, and refuses a journal older than one its floor saw. The residual: every floor is per
replica and lasts as long as its process, so a replica that starts again, or one that has not
served the row or a record since its newer gen, serves an older signed one put back as it would
the genuine one; production runs two replicas. Records carry no signed history of their own, but
a journal is bound to the row's signed log: each of its entries names the hold row it was written
under, so the restore reads a journal as unknown when an entry names a row this log does not hold
as a verified entry, as another history's journal put back alone does once that history wrote an
entry under a row it moved to (its release's done entry, written under its `released` row). It
does not refuse a journal from a fork taken while the row was `held` when the writer also puts
back that history's later log entries: every row its entries name is then the `held` row both
histories share or a row of that history's the writer put back, so it binds (one of the cases
that [still store](../README.md#restoring-a-lost-hold-row)). The other records (a
cohort, a conversion's saved set, the selection inputs) carry no such binding: after a database
restore, a replica that starts again reads them as the restore left them, an older signed version
or one gone included. A floor both replicas share, kept outside the database, is the fix if that
acceptance changes.

## Audit access to the operator identity

Run [`operator-token-minters.sh`](../scripts/operator-token-minters.sh) before applying the broker's
`operator` entry in `BROKER_NATS_SERVICES` and again before go-live. It reads declared and live
Kubernetes and Google Cloud grants to find non-human principals that can act as the operator,
reach the broker's credentials, or write the hold records. Use the shell's existing `kubectl`,
`gcloud` and `agent-secrets` sign-ins. The audit requests no new credential, does not impersonate
anyone, and writes only its working files and the requested report. It needs Bash 4.4 or later,
`jq` and `curl`.

From the repository root, pass the operator's project, cluster and Google service account, the
guarded broker workload and its storage, and the inputs from each program that declares grants:

```sh
bash packages/envoy/infra/scripts/operator-token-minters.sh \
  --project <project> --cluster <cluster> --gsa <operator-service-account> \
  --agent-namespace <agent-namespace> \
  --broker-account <broker-service-account> --broker-workload <namespace>/<service-account> \
  --sql-instance <instance> --db-secret <namespace>/<name> \
  --broker-state gs://<bucket>/<path> --signing-secret <secret-name> \
  --rbac-render <rbac-json> --iam-preview <pulumi-json> --report <report-json>
```

`--rbac-render` takes the JSON render of role-based access control (RBAC) objects;
`--iam-preview` takes `pulumi preview --json --show-sames` output. Give each flag once per input
file. Specify `--location` when the project has two clusters with the same name and
`--pool-project` when the workload identity pool is in another project. Add `--guarded` for each
additional namespace and Kubernetes ServiceAccount pair. Pass `--fleet none` only when the
pool project has no fleet, and `--rbac-only-member` only for a non-GKE member whose cloud grants
no access beyond Kubernetes RBAC.

| Exit | What the audit found |
| --- | --- |
| `0` | No finding and no unread evidence. Inspect `credited`, `residuals` and `allowances` in the report; they are not findings. |
| `1` | At least one finding naming a principal and right. `UNKNOWN` lines may also be present. |
| `2` | No finding, but at least one unknown, an incomplete run or a usage error. This is not a clean audit. |

The script removes an old report at the start of a run. A finding does not authorize a change;
read the indicated grant or the scope the audit could not read before using the result. The audit
credits the [broker pod fence](../scripts/operator-token-minters/broker-fence.json) only when both
the declared and live policies and bindings match and the surrounding workload checks pass.
That credit covers access to the broker's pods alone. Access through other pods in the namespace
can still reach the hold tables and appears in `residuals`. Use the
[audit script](../scripts/operator-token-minters.sh) for its checks and flags and the
[test script](../scripts/operator-token-minters.test.sh) for local test invocation.
