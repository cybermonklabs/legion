# Operating gcp:Dispatch

[gcp:Dispatch](gcp-dispatch.md) · [Configuration inputs](gcp-dispatch-inputs.md)

## The pods

The front door's pods are the tailnet nodes ([The front door](#the-front-door)). Each serves
`https://<hostname>.<tailnetDnsName>` for the Tailscale Service and proxies it to the app's
Service. Without `natsInCluster` it also offers tailnet egress as its own node through its
userspace SOCKS5 proxy, which binds `0.0.0.0:1055` since its callers are pods of their own rather
than containers beside it: the app and the listener reach the NATS hub at its tailnet name through
that proxy's Service, and the policy admits those two alone, since whatever reaches the proxy
leaves the cluster as a front-door node. With `natsInCluster` no pod runs the proxy, the app and
the listener dial `natsUrl` in their own cluster, and the front door serves the tailnet name
alone.

The app pod runs `envoy-dispatch` with the Cloud SQL Auth Proxy native sidecar, which listens only
on `127.0.0.1:5432` with `--private-ip`. The listener pod runs `envoy-listener` as its one
container, bound to `0.0.0.0:9020` rather than to loopback, so its API demands a bearer. It
verifies the app's own projected service-account token: `ENVOY_OIDC_ISSUER` is the cluster's
issuer (the `serviceAccountIssuer` output), `ENVOY_OIDC_AUDIENCE` the listener's own URL,
`http://<hostname>-listener.<namespace>.svc.cluster.local:9020`, and `ENVOY_OIDC_ACCOUNTS` and
`ENVOY_DISPATCH_PRINCIPAL` both `system:serviceaccount:<namespace>:<hostname>`, so that branch
admits the app's account alone, and every send's source `dispatch` and a send's role mark (the
role a message for a `role:` route is sent for) are taken from that account alone. The app pod
mounts that token, minted by the kubelet for the listener's URL with `expirationSeconds: 3600` and
rewritten before it expires, read-only at `/var/run/secrets/envoy-listener/token`, which
`ENVOY_ACCOUNT_TOKEN_FILE` names and Dispatch reads at every listener call. The component also
generates a shared bearer, keeps it in the Secret `<hostname>-listener`, and gives it to the
listener as `ENVOY_API_TOKEN` and to `envoy-dispatch` as `ENVOY_TOKEN`, which Dispatch presents
only on a read or an unsubscribe after two tries, on each of which the listener answered `401` or
Dispatch could not present the account token, because its file could not be read, was empty or held
a token expired or about to expire. The `401` can come in a roll: a
listener of the release before this one verifies no account token, and the app does not wait for
the listener's rollout (in the SOCKS5 mode the listener waits for the front door, which the app
must come back without), so while both roll a new app pod can reach an old listener pod, and such
a call is made again on the shared token rather than refused. No send is ever made on it: one an
old listener refuses fails its attempt, which the delivery records. The listener runs as machine
`<hostname>`, so the hub's user for this deployment sets `dispatchMachineId` to the component's
`hostname`, or, with `natsAudience`, the broker's two
`dispatch/<hostname>/*` entries name it ([Inputs](gcp-dispatch-inputs.md#inputs)). With
`ownReplyInbox`, `envoy-dispatch` gets the same machine id
([NATS workload identity](gcp-dispatch-inputs.md#nats-workload-identity)).
Dispatch's NATS user holds none of
the session consumers' calls and no read of their selection bucket, so the listener's environment
also carries `ENVOY_NO_SESSION_CONSUMER_GRANT=true`, and the listener sends none of them, each of
which the hub would refuse and log (`packages/envoy/deploy/README.md`); a listener image older than
that variable ignores it. Both Envoy containers mount the NATS
seed at `/var/run/secrets/envoy/nats-seed`, which `NATS_NKEY_SEED_FILE` names; the seed remains
outside Pulumi state. The seed reaches both through the Secret Manager add-on's CSI driver, and
the component sets only the fields the add-on's documentation names: the volume's driver,
`readOnly` and SecretProviderClass, and the class's `resourceName` and `path`. It sets no mode, file
permission or group for the seed, since the managed add-on documents none, and the kubelet applies
no `fsGroup` of its own to a read-only CSI volume (Kubernetes v1.36.5,
`pkg/volume/csi/csi_mounter.go`, `supportsFSGroup`), so the file's owner, group and mode are
whatever the managed driver gives, which nothing here measures. With the seed each pod runs
`seed-stat` first, the app's before the proxy, which prints those attributes before
`envoy-dispatch` or `envoy-listener` starts ([What a mounted seed shows](nats-seeds.md#what-a-mounted-seed-shows)).
With `natsAudience` each mounts in its place the projected token of its own
pod's ServiceAccount for that audience, `expirationSeconds: 3600`, rewritten by the kubelet before
it lapses, read-only at `/var/run/secrets/envoy/nats-token`, which `NATS_SERVICE_TOKEN_FILE` names,
and there is no seed and no `seed-stat`. With
`agentSecretsUrl` set, the `envoy-dispatch` container alone also mounts its projected
ServiceAccount token, read-only, at `/var/run/secrets/dispatch/agent-secrets-account-token`; with
`azureEmbedKeySecret`, the Azure key at `/var/run/secrets/azure-embed/key`; and with the keyless
Azure form, the projected token at `/var/run/secrets/azure-federation/token`.

With `replaceUnderHold` unset or false, each Deployment takes its update strategy from its own
replica count. At one pod it is recreated, stopping the old pod before the new one starts: a roll
would run the outgoing and the incoming builds together, which is safe only once the outgoing
build follows the rules for two builds running side by side and keeps its assets in the shared
store, and a one-pod release cannot know that of the build it replaces. Above one pod it rolls,
with `maxUnavailable: 0` and `maxSurge: 1` (or a `roles` entry's own `maxSurge` where it sets one), so a new pod is ready before any old one goes down: an
operator who runs a workload above one pod runs such builds and wants no gap in service. So at one
replica an input or image update recreates that workload's one pod, which is a brief outage, and
the front door, at its default of two, rolls. The one input that sets a strategy is
`replaceUnderHold`: with `true`, the app and the listener are recreated at any count and carry
`pulumi.com/skipAwait: "true"`, for a replacement under the writer hold, and the front door keeps
the strategy its count gives it
([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).

Every Deployment's pods carry two placement rules at any replica count. Required pod
anti-affinity on `kubernetes.io/hostname` puts at most one of them on a node, so a node's loss
takes one pod. A spread over `topology.kubernetes.io/zone` with `maxSkew: 1`, `whenUnsatisfiable:
DoNotSchedule` and `minDomains: 2` leaves a pod Pending rather than stacking a zone; `minDomains`
is what makes the spread hold on Autopilot, which creates nodes on demand while the scheduler
counts only zones that already have nodes, so without it two pods could satisfy the spread in one
zone. Old and new revisions count together, so a surge pod lands in another zone and on another
node than the pods it replaces. Autopilot raises a pod with pod anti-affinity to at least 500m CPU
and 512Mi memory, which is why the component refuses an app pod below that (above) and the
listener requests 500m and 512Mi.

A pod template whose Deployment has no PodDisruptionBudget carries
`cluster-autoscaler.kubernetes.io/safe-to-evict: "false"`: without it the cluster autoscaler
evicts the pod whenever it consolidates the pod's node. Autopilot honours the annotation as
[extended-duration](https://cloud.google.com/kubernetes-engine/docs/how-to/extended-duration-pods)
protection: for up to seven days, from scale-down and node auto-upgrade only (node repair, Compute
Engine maintenance and drains still evict), with each such pod on a node of its own whenever
possible and raised to at least 500m CPU and 512Mi memory. A template whose Deployment has a budget
(`appPdbMinAvailable`, `frontDoorPdbMinAvailable`, `listenerPdbMinAvailable`) carries no
annotation: the budget bounds every voluntary eviction, the autoscaler's among them, and lets the
autoscaler move those pods as far as the budget allows.

Every serving container has a startup and a liveness probe, and a liveness probe fails only when
the process does not answer at all. `envoy-dispatch`'s and `envoy-listener`'s run
`curl -sS -o /dev/null --max-time 8` against their own `/livez` on loopback (ports 8766 and
9020), with a 9-second timeout. `/livez` reads nothing: `envoy-dispatch` and `envoy-listener`
each answer it `204`. Without `-f`, curl exits 0 whatever the status, so any answer passes:
unlike `/healthz`, which reads Postgres (`envoy-dispatch`) or NATS (`envoy-listener`) on every
call, the probe neither fails during a
dependency outage nor waits on a slow hub, so neither restarts every pod. Liveness asks every 10
seconds, and three missed answers in a row restart the container.
With `migrateStep` off, startup asks the same question for 30 minutes for `envoy-dispatch` (180
tries 10 seconds apart), since the app migrates before it listens. With `migrateStep` on, the app
starts listening without doing that work: startup checks `/livez` every 2 seconds with a 2-second
timeout and 30 failures allowed (60 seconds); readiness checks `/readyz` after 2 seconds, then
every 5 seconds with a 2-second timeout and three failures allowed. Liveness is unchanged.
The listener's startup bound is 5 minutes (60 tries 5 seconds apart) in both modes.
The `cloud-sql-proxy` sidecar runs with `--health-check` and serves its health endpoints
on port 9801: its startup probe (`/startup`, 60 attempts with a 1-second period and a 5-second
timeout) gates `envoy-dispatch`'s start, and its liveness probe (`/liveness`, every 10 seconds, three failures)
restarts a hung proxy rather than leaving the pod unready for ever. The kubelet probes from the
pod's own node, which the app's NetworkPolicy does not fence, and no other pod reaches port 9801.

With `migrateStep` on, the app Deployment waits for the Job to complete.
With `roles` too, every Deployment of the component waits for it: each entry's, the merge-window worker's, the front door's and the listener's.
The Job shares the app's environment, image, secret checksums, volumes and service account; with `roles`, those of the entry that runs `api`.
It has no app probes or pre-stop hook, and the native proxy sidecar shuts down after `migrate` exits.
Any change to the shared part of the pod template replaces the Job; an unchanged apply does not run it again.
The Job's deadline is `migrateDeadlineSeconds`, 30 minutes by default, and its backoff limit is two.
If it fails, Pulumi updates no app Deployment, or with `roles` no Deployment of the component, and replaces the failed Job on the next apply.

The front door's `tailscale` container's liveness probe runs
`tailscale --socket=<socket> version --daemon`, which asks tailscaled's LocalAPI for its status,
answered in every backend state: a node logged out, waiting for login or unapproved is alive, and
a restart would not help it, so only a minute with no answer (every 10 seconds, six failures)
restarts the container. Its startup probe is containerboot's `/healthz`, which answers once the
node has its tailnet addresses, given 3 minutes for a first login. `cert-seed` runs to completion
before tailscaled starts, and `cert-publish` and the advertiser have no liveness probe: they serve
no traffic, their loops log a failure and try again, and `cert-publish` exits on the one state it
cannot recover from, a certificate cache it cannot read.

An apply that creates or updates the app Deployment, or with `roles` each entry's Deployment, waits for its rollout up to that Deployment's
Create and Update timeouts, which the component sets through Pulumi's `customTimeouts` resource
option. They add the app pod's `terminationGracePeriodSeconds`, 300 seconds for
`cloud-sql-proxy` startup (60 attempts with a 5-second timeout), `envoy-dispatch`'s startup
bound (1,800 seconds, or 60 with `migrateStep`) and a 600-second margin: 2,735 seconds with the
default grace period, 995 with `migrateStep`, and longer with a longer grace period. With
`replaceUnderHold: true`, each app Deployment carries `pulumi.com/skipAwait: "true"`: the timeouts
stay registered, but the apply does not wait for its readiness
([writer hold update rule](writer-hold.md#the-consumer-name-mode-and-the-writer-holds-update-rule)).
The margin covers scheduling, image pulls, readiness and any `minReadySeconds`. In a roll above
one replica it also covers the pods after the first, which run no migration; the budget does not
grow with the replica count, so at a high count those pods can need more than the margin. A
delete of an app Deployment keeps the provider's default timeout, and so does every other
Deployment. The timeouts are no part of the object: no Deployment and no pod template carries an
annotation for them, so a change to them rolls no pod.

With `migrateStep`, every app Deployment depends on the migrate Job, so an apply that creates or
updates the Job waits for it first, up to the Job's Create and Update timeouts, which equal its
`activeDeadlineSeconds` (`migrateDeadlineSeconds`, 1,800 seconds by default), and only then for
the app's rollout. The two waits add up: 2,795 seconds with the default grace period and deadline.
The Job's wait is not part of the app's `customTimeouts`, which would count it twice.
With `roles` and `migrateStep`, the component does not roll the listener before the servers: both wait for the Job and take the same `envoyImage`, so one apply cannot give the listener-first order that some releases ask for ([merge window](../../../../docs/site/src/content/docs/dispatch/server/merge-window.md)).

A consumer's apply job must budget for those waits: its deadline must exceed the app's wait, with
`migrateStep` the migrate Job's wait too, plus the job's Preview, its other work and the reserves
it keeps after the apply.
With `roles`, the Deployment of the entry that runs `api` waits for each other entry's Deployment, so its rollout wait starts only once theirs end: the deadline must cover the other entries' wait and then the `api` entry's, two of these waits in turn, after the migrate Job's with `migrateStep`.
With `roles` and `migrateStep`, the front door's rollout starts after the Job too, and the listener's after the front door's where NATS is outside the cluster: that chain runs beside the entries', so the deadline must cover the longer of the two.
Nothing bounds the rest of an apply, so a job with a finite deadline can still stop Pulumi in the middle of another operation and leave the stack's lock held.

With `migrateStep` off, the app readiness probe is `curl -fsS` of `/healthz` every 10 seconds,
with three failures allowed. With the step on, the app uses `/readyz` as described above.
A NATS outage does not make the app unready in either mode.
`envoy-listener` is ready while `curl -fsS` of its `/healthz` succeeds every 5 seconds, two
failures in a row taking it out; that endpoint answers within 5 seconds, so the probe allows 6.
A front-door pod is ready while it hosts the Service ([The front door](#the-front-door)).
Without `natsInCluster` the app and the listener reach NATS only through the front door's SOCKS5
proxy, so with no front-door pod ready the listener fails readiness within its probe's window (10
seconds) and leaves its Service, while the app stays ready, and the in-cluster `allowedNamespaces`
consumers keep it, with its NATS traffic paused (no outbox publish, no delivery intake) until it
reconnects through the proxy and the outbox catches up. It heals itself once a front-door pod is
ready again, since `internal/bus` reconnects without limit (`MaxReconnect = -1`) and no liveness
probe reads NATS. One case does not: a front-door pod whose advertiser spent all 6 certificate
orders waits unready for ever while its liveness probe passes, so if every front-door pod reaches
that state the SOCKS5 Service has no endpoint until someone deletes those pods (`kubectl -n
<namespace> delete pod -l app=<hostname>-tailnet`), whose replacements start over. With
`natsInCluster` neither one's NATS path passes through the front door, so a front door with no
ready pod takes the tailnet name down and leaves their NATS traffic alone.

A stopping app or listener pod keeps serving for a wait after it is told to stop, which is the window its removal from routing has to propagate, and is what its pre-stop wait (`sleep 5` by default) is for.
The app's wait is `preStopSeconds`, 5 seconds by default, and the listener's is its own 5 seconds.
The kubelet runs that wait inside the pod's one `terminationGracePeriodSeconds` and signals the container only once it returns, so each pod asks for the wait plus its own stop, and the two ask for different numbers.
The app asks for `terminationGracePeriodSeconds`, 35 seconds by default: the 5 of the wait added to the thirty `envoy-dispatch`'s own shutdown is built for (`stopGrace` in `packages/envoy/cmd/dispatch/shutdown.go`) rather than taken out of them.
The component refuses a `terminationGracePeriodSeconds` under `preStopSeconds` plus 30.
So a deployment whose load balancer needs a longer wait raises both: a wait the grace period does not cover is paid for out of the server's drain, which spends its document service's reserve and kills a slow write mid-commit.
The listener asks for 40 seconds: the five of the wait added to its own stop of 28 seconds, with a
margin of 7 seconds (`listenerGraceMargin`) for the kubelet's own latency between the pre-stop
hook's return and SIGTERM, the container's teardown and a late tick on a loaded node. Whether
five seconds is enough to lose no request across a real release is unmeasured; the consuming
stack's release measures it, with a poll every 250 milliseconds. The front door drains its node
instead ([The front door](#the-front-door)).

Above one replica the app runs that many `envoy-dispatch` processes against one Postgres and one
NATS, and a rolling update runs the previous build beside the new one: "Running more than one
process" in `docs/site/src/content/docs/dispatch/server/processes.md` holds the preconditions. The component meets
the first, since every pod reads the one `DISPATCH_SIGNING_KEY` in the Secret
`<hostname>-dispatch`. The second bounds what a migration may change, since the rolling update
runs the new image's migrations while the previous build is still serving; see
`packages/envoy/internal/dispatch/store/README.md` for the rule. The events outbox publishes from one process
at a time, under a hold another process takes over when its holder stops or loses it ("Running
more than one process" in `docs/site/src/content/docs/dispatch/server/processes.md`). A build from before that hold (#2395) takes none and publishes
beside the holder, so the roll that first brings the hold, at more than one replica, runs both
publishers until the last old pod stops; deploy that release at one replica, which recreates the
pod, and raise the count afterwards. Event writes on different issues commit out of id order, and
a process reads the event log for its live readers only up to the safe horizon below which every
event is final. A build from before that change (#2392) reads past an event still open below the
newest one, so during a roll that first brings the change, at more than one replica, an old pod's
live stream and delivery hub can skip an event a new pod commits out of id order; deploy that
release at one replica, which recreates the pod, and raise the count afterwards.
Adding a project to `parentStatusRuleProjects` makes a crossing too: a process whose list lacks
the project still takes writes that break the rule there until it stops, and the next start
repairs them; with `migrateStep`, the next migrate Job does, and each pod that runs `worker` once it
is ready, as every app pod does without `roles`.
Each process closes a client connection after its next response once the connection is 60
seconds old, so after a roll the front door's and the in-cluster callers' keep-alive connections
spread onto the pods that have just come up.

Every container reads its environment once, at start, and Dispatch reads the Azure key file and
the NATS seed once, at boot, as the listener reads the seed, so a pod boots on a secret's new value
only when it restarts. The component's own Secrets restart their readers by themselves: each pod
template carries a `checksum/<secret>` annotation holding the resourceVersion of every component
Secret its environment reads, `<hostname>-dispatch` and `<hostname>-listener` on the app,
`<hostname>-listener` on the listener, and `<hostname>-tailnet-auth-key` on the front door only
with `tailnetAuthKey`. The Kubernetes provider updates Secret data in place, so the fixed-name
Secret remains available to starting pods. Its new resourceVersion rolls the pods that read it
after the update; an unchanged Secret never rolls a pod.
When the new Secret value is known at preview (for example, a new `signInClientSecret`,
`tailnetAuthKey`, or `databasePassword`), the preview shows the Secret update but not the rollout
of the Deployments that read it; applying the update still rolls those Deployments.
The listener's bearer, `ENVOY_API_TOKEN` in `<hostname>-listener`, is on both templates,
since the listener serves with it and `envoy-dispatch` sends it as `ENVOY_TOKEN`:
the two Deployments roll in the same update. The app presents its own ServiceAccount token first,
which a listener pod of this release takes, whatever `ENVOY_API_TOKEN` it holds, while it can reach the issuer, so until both have rolled, a call
that falls back on `ENVOY_TOKEN` can be refused. `DISPATCH_AGENT_TOKEN` is also the `agentToken`
output, so a consumer that hands it to its agents passes them the new value too. With
`sharedAgentToken: false` there is no such value: no Secret and no container carries
`DISPATCH_AGENT_TOKEN`, and `agentToken` is the empty string.
`<hostname>-tailnet-tls` carries no checksum: a renewed certificate rolls no pod.

Only the `envoy-dispatch` container reads `DISPATCH_PUSH_VAPID_KEY` from `<hostname>-dispatch`.
The `checksum/<hostname>-dispatch` pod annotation makes the app roll when the key is first added.

### Rotating Dispatch's session key

`DISPATCH_SIGNING_KEY` rotates by a roll too, but the variable holds a key set rather than one
key, and which keys it holds is [`signingKeyGenerations`](gcp-dispatch-inputs.md#signing-keys-and-agent-tokens): the list's
generations' keys, in the list's order, one space between them. Only the Secret
`<hostname>-dispatch` carries that variable, so the `checksum/<hostname>-dispatch` annotation on
the app's pod template is what rolls the app's pods when the set changes; the listener's and the
front door's templates do not carry it, and their pods do not roll. A rotation from the single
key a deployment already has is three applies — `[0]` to `[0, 1]` to `[1, 0]` to `[1]` — each
replacing the app's pods alone, and nobody is signed out at the add or the promote:

1. `[0, 1]` adds generation 1. The app's pods roll onto a set holding both keys: every pod still
   signs with generation 0, and every pod now verifies generation 1.
2. `[1, 0]` promotes it. The pods roll again, signing with generation 1 and still verifying
   generation 0, so every cookie and every refresh token made under the old key keeps working.
3. `[1]` drops generation 0, no sooner than 30 days after step 2, and signs out whoever still
   held a cookie under it.

Each apply leaves the incoming pods' key set sharing its current key with the pods still serving,
which is what lets the roll pass the check that refuses a server whose keys a running server does
not share. These are the three steps of
[Changing the session key](https://cybermonklabs.github.io/legion/dispatch/running-dispatch/#changing-the-session-key),
which states the server-side rule the applies implement.

The component sees one state and never the one before it, so the rest is the operator's to keep:
these are preconditions of that procedure, not guarantees the component makes.

- Never skip the add step. `[0]` to `[1]` gives the incoming pod a key set sharing no current key
  with the pods still serving, which refuse to start beside each other, so above one replica the
  roll stalls and the new pod crash-loops while the old ones keep serving; at one replica, whose
  Deployment strategy is `Recreate`, the running pod is gone before the new one starts, so that
  apply signs everyone out instead. `[0, 1]` to `[1]` is the same skip from the other end: the
  old key is dropped in the very apply that promotes the new one.
- Never drop the old generation sooner than 30 days after the promote, a session cookie's whole
  life: every cookie and every refresh token still under that key dies with it.
- A generation the list drops is destroyed, and the random provider never brings its key back, so
  a rollback to that generation is not possible: an apply naming it again registers a new key,
  not the one that signed those cookies.
- What the component does refuse, before it registers a resource, is only a list holding a
  negative generation or a repeated one.

The projected tokens need no restart either: the kubelet rewrites them in place, and Dispatch
reads the broker token on every call, and the keyless Azure form's token on every exchange with
Entra; with `natsAudience` each pod's NATS connection moves to the newer copy of its token
ten minutes before the one it connected with lapses. The secrets the component does not own carry
no checksum, so after rotating one, restart
the Deployments that read it, once the synced Kubernetes Secret or the mounted file holds the new
value:

- the NATS seed: the app's `envoy-dispatch` and the listener's `envoy-listener` each read it once,
  at start
  (`kubectl -n <namespace> rollout restart deployment/<hostname> deployment/<hostname>-listener`);
- the GitHub App key and the Azure key: the app alone reads them, each once at boot
  (`kubectl -n <namespace> rollout restart deployment/<hostname>`). Rotate the App key by adding a
  new key to the App and writing it to the Secret Manager secret SecretSync copies, restarting the
  app, and only then deleting the old key from the App: GitHub accepts every key the App holds,
  and a pod keeps signing with the key it booted with until it restarts.

With `roles`, `deployment/<hostname>` is only the entry that runs `api`, and every entry's pods read
these secrets at boot. Restart the Deployment of each entry, and wait for each one
(`kubectl -n <namespace> rollout status deployment/<entry>`) before you delete the old key:
otherwise the other entries keep signing with a key that is gone.

The front door reads none of these. A region change replaces the component's networked
resources. Keep `deletionProtection` enabled outside deliberate teardown-and-rebuild work:
deleting the Cloud SQL instance deletes its backups. A teardown therefore takes an `up` with
`deletionProtection: false` before `destroy`.

### Restoring the database

Stop every Dispatch process before restoring the database.
Restore it.
If it still has the tables of the one-time fills, run the query in [Migrations](https://github.com/cybermonklabs/legion/blob/main/docs/site/src/content/docs/dispatch/running-dispatch.md#migrations) on it before any build starts, and follow that section where the query does not answer `0`: a build that drops the tables does so in its `migrate` or at its first start, and no release can finish the fills after that.
Otherwise start Dispatch on a build that raises event ids at start: `legion-envoy-v56.0.0` or later.
Before an older one starts, raise them by hand with the statement in that guide.
Each start raises the event sequence to the database's clock in milliseconds when it stands more than sixty seconds behind, above every lost event id, so NATS and readers do not treat new events as duplicates.
No id repeats after a restore as long as Dispatch draws at most 500 ids in any one second, rolled-back draws included, and never 60,000 while one raise runs; at least three minutes lie between the last start before the backup and the start after the restore; more than a second lies between the last start of all and that start; a start counts from the moment its raise reads the database's clock, after its migrations, and that clock does not go back; and the first process that writes after the restore runs this build.
A first start with the sequence ahead of its clock is outside this limit.
If you do not know when the last start raised its ids, start Dispatch three minutes or more after the last process of Dispatch stopped.
A start whose raise fails writes no event and exits: a raise waits at most 30 seconds for another one, and all of it ends within 45 seconds.
Kubernetes starts a server pod again. The `migrateStep` Job has a limited number of retries, so read its log if it gives up on `raise event ids`.
The same rule applies to repeated restores, including another restore of the same backup.

### Checking migration versions before an image update

The `migrateStep` Job is part of `pulumi up`; the command below is a separate, read-only check.
Before an image update, you can run `envoy-dispatch versions` against the database, which writes
nothing: it says what the image's migration runner would do with each recorded version and exits 1
where a version would be refused or has no file in that image, or where the table records no
version or is not on the connection's search_path (`NOTHING CHECKED`). Dispatch has no pre-deploy
migration census: `envoy-dispatch census` with no flag exits 2. The command reaches the database
as the app does, so run it in a one-off pod built from the app's own pod template: its account,
its Cloud SQL Auth Proxy sidecar, the init container `cloud-sql-proxy`, and `DATABASE_URL` as the
app's container reads it. The one-off pod mounts none of the app's volumes, so it takes that init
container alone and not the seeded app's `seed-stat`, which mounts the seed. Run it with a login
that may create pods in `<namespace>`, `IMG` the image by
its digest, and `RUN` the subcommand. The pod gets a name of its own (`generateName`), so a pod
an earlier run left is never read as this one; nothing runs after a failed create; and once the
pod exists, its logs and its exit code are printed and it is deleted:

```sh
IMG=<envoyImage> RUN=versions
P=$(kubectl -n <namespace> get deployment <hostname> -o json | jq --arg img "$IMG" --arg run "$RUN" '
  .spec.template.spec as $app
  | {apiVersion: "v1", kind: "Pod",
     metadata: {generateName: ("dispatch-" + $run + "-"), namespace: .metadata.namespace},
     spec: {serviceAccountName: $app.serviceAccountName, restartPolicy: "Never",
       activeDeadlineSeconds: 600, securityContext: $app.securityContext,
       initContainers: [$app.initContainers[] | select(.name == "cloud-sql-proxy")],
       containers: [$app.containers[] | select(.name == "envoy-dispatch")
         | {name: $run, image: $img, command: ["/usr/local/bin/envoy-dispatch", $run],
            securityContext, env: [.env[] | select(.name == "DATABASE_URL")]}]}}' |
  kubectl create -o name -f -) && P=${P#pod/} && {
  until phase=$(kubectl -n <namespace> get pod "$P" -o jsonpath='{.status.phase}') &&
    { [ "$phase" = Succeeded ] || [ "$phase" = Failed ]; }; do sleep 5; done
  kubectl -n <namespace> logs "$P" -c "$RUN"
  kubectl -n <namespace> get pod "$P" \
    -o jsonpath='{.status.containerStatuses[?(@.name=="'"$RUN"'")].state.terminated.exitCode}{"\n"}'
  kubectl -n <namespace> delete pod "$P"
}
```

### A role entry that somebody changed by hand

Each release that changes an entry's Deployment sets every field that it gives, the replica count included, whatever somebody set by hand before it.
The component puts the annotation `pulumi.com/patchForce: "true"` on the Deployment of each entry of `roles` for that.
Without it, a release that gives another count than the last `kubectl scale` stops with a field conflict, unless that scale was to 0.
A release that changes nothing on the Deployment sends nothing, so a count set by hand stays until the next change.
An entry with an `autoscaler` gives no count, so its releases leave the count to the autoscaler.

### Activating controller delivery reservations

Merging the code does not change the running deployment.
Once the classified writer and listener are running with `DISPATCH_CONTROLLER_DELIVERY_GATE=off`, deliberately addressed sends can proceed while routine delivery waits for admission.
Routine automatic sends stay owed or parked until the reservation authority can admit them. Origin-size notices use the listener log while the gate is off.
Leave controller feed writes off until their separate rollout checks pass.

An older Dispatch writer omits the delivery class on direct sends and role publishes.
During a transition, give the old workload's account to `ENVOY_LEGACY_DISPATCH_PRINCIPAL` and give the classified workload a distinct `ENVOY_DISPATCH_PRINCIPAL`.
Bind each account to its workload's image and list both accounts in the listener's verified identity configuration.
Two images that present one account cannot be distinguished at the listener.
The listener names the below-floor identity in its startup log and refuses to start with reservations on while that identity is configured.
An authenticated Dispatch direct send or role publish that omits its delivery class receives HTTP 503 with `Retry-After: 1` and stores no copy.
An explicitly invalid class receives HTTP 400.
During a swap from Dispatch 59.3.0, preserve pending sends under their original keys.
The released worker stops scheduling retries when its next delay would cross 24 hours from the intent's creation, so compare the remaining cutover time to the age of the oldest affected intent.
New Search writers send to `/v1/messages/send/search-v1` with `search_intake: true`.
A listener that lacks this route leaves the Search intent pending. The writer will not resend it to `/v1/messages/send`.

New deliberate publications place `dispatch_deliberate: true` on the broker envelope and leave `controller_delivery` absent.
Readers that ignore the new field see the same unguarded wire shape they saw before.
An intermediate reader that interprets every present `controller_delivery` value as guarded can withhold a previously published `controller_delivery: "deliberate"` copy that has no epoch.
Resolve those exact retained copies before that reader takes custody.
New architect custody needs one compatible Dispatch service and listener set.
An older Dispatch replica on the request queue can answer a custody operation as unknown, and an older listener can acknowledge an architect copy without its acceptance record.
Replace all listeners that share role takeover records, session handover records, or kept-role cursors before relying on routine-copy recovery.
An older listener can omit retry positions, refused copies, or kept-role progress when it rewrites those records.
On a kept-role cursor the earlier copy remains owed, but an older writer that drops the progress can send an already delivered deliberate copy to a new holder.
Before rolling back those listeners, use compatible listeners to drain deferred takeover and handover copies, ordinary kept-role copies, and the owed copies in kept-role cursor `progress` records.

Before applying the new writer, take a read-only backlog sample from the Dispatch database:

```sql
select count(*) as unpublished_events,
       count(*) filter (where publish_error like '%while DISPATCH_CONTROLLER_DELIVERY_GATE is off%') as events_blocked_by_gate,
       min(created_at) as oldest_unpublished
from events
where published_at is null
  and (payload ->> 'pending') is distinct from 'true';

select reason, count(*) as pending_intents, min(created_at) as oldest
from delivery_intents
where state = 'pending'
group by reason
order by reason;
```

These counts cover PostgreSQL debt.
They include work unrelated to the gate, and `events_blocked_by_gate` counts the subset that has already reported that refusal.
Use `envoy_dispatch_outbox_oldest_unsent_seconds` to track its age across retries.
Read the kept role lanes separately if the listener reports a deferred role copy.
An absent metric sample or an unreadable queue means the backlog is unknown.

1. Apply the compatible schema and stream configuration before starting new writers.
   Verify the notification stream supports atomic publication on its leader.
2. Establish the floor with a complete list of writer identities and immutable running image digests.
   List Kubernetes contexts with `kubectl config get-contexts -o name`.
   For each deployment's contexts, use `kubectl --context <context> -n <namespace> get deployment,replicaset,pod,job,cronjob -o json` to read the workload specs, current pod `status.containerStatuses[].imageID` and configured service accounts.
   Include deployments that can restart a writer, outbox and recovery workers, and old listener role writers.
   Compare each digest with the release record for classified publication and compatible custody.
   Verify the legacy HTTP account receives 403 when the classified listener serves the route, and verify a classified request succeeds with its own account.
   A raw JetStream message stores no authenticated publisher identity.
   Read the active hub grants for every direct writer and the permissions that reconnect or restart can restore.
   Retire the old publisher grant and verify that every existing connection holding it has disconnected.
   A grant reload does not change the grant of an already connected client.
   If old and new writers share a NATS seed or service grant, separate their identities or replace the old grant for every holder before treating the floor as established.
   Prove old writer credentials cannot store a marked test copy and a current writer can, using an isolated probe session.
   Resolve or drain already retained unclassified direct copies with their original authority before replacing their intake.
   For any unreadable writer, credential, queue or context, leave the gate off and record which evidence is missing.
3. Start the compatible worker with `DISPATCH_CONTROLLER_DELIVERY_GATE=on` and `DISPATCH_WORKER_OUTBOX_HOLD=on` while the dedicated listener has no serving replicas.
   The worker reads or initializes the controller membership projection and serves the `envoy.dispatch.controller-delivery.state` NATS request while its outbox is held.
   Check that `dispatch-outbox` has no live publisher and that pending intents have not been taken.
   Use the authenticated NATS state request with `{"session_id":"<session>"}` to read a settled nonzero epoch for a known recipient.
   Admit the compatible listener with the delivery gate on, then confirm the same state through `GET /v1/registry/<session>/controller-delivery`.
   Compare the HTTP decimal epoch string to the NATS epoch without rounding, and keep the original NATS state for the release request.
   Read each held worker's `process` identifier from its `dispatch: worker outbox held` log.
   Use the same authenticated NATS caller and reply subject family to request `envoy.dispatch.controller-delivery.release-outbox-<process>` with `{"session_id":"<session>","expected":<state>}`.
   Confirm the returned `worker_id` and `state` match the verified process and membership.
   Repeating the same release for that process returns `already_released: true` with the first release's state.
   A restarted worker with the hold setting on starts held again and reads the existing durable membership projection.
   Verify the epoch and release the replacement before counting it as a publisher.
   Unset the hold setting in a later worker rollout once the listener is serving.
   Prove a guarded routine copy reaches an eligible ordinary session and a deliberately addressed message still reaches a controller.
4. Re-read the pending counts and age while the new worker drains the lanes.
   If gate errors persist, check worker startup, role-writer authority and atomic stream permissions before retrying.
   Keep pending rows and parked copies in custody while correcting the failure.

Delivery intents stop retrying at 24 hours and then record failure.
A kept role copy is usually eligible for an hour, with requested windows up to three hours, after which its expiry path handles it subject to broker retention.
Guards do not extend the stored copy's retention.
The ordinary event outbox backs off and logs at its dead-letter threshold, and that threshold itself does not delete or settle its row.
With continuing input an unresolved event backlog can keep growing over a day or a week, even after its oldest intents and parked copies have expired.
An owed definition side question keeps its existing answer window and can expire before activation.
Sample debt before a delay and again before the shortest relevant retention window ends.

## The front door

The front door is built only where the tailnet group is set: `tailnetDnsName`, `tags`,
`tailscaleImage`, `frontDoorToolsImage` and exactly one of `tailnetAuthKey` and `tailnetIdentity`.
With that group unset the component registers none of the front door's pods, Services, policies,
accounts, Secrets or ConfigMap. The rest of this section is about a deployment that has one.

`tailscaleImage` is the image of each front-door pod's `cert-seed`, `tailscale` and `advertiser`
containers, and the `tailscale` container's tailscaled serves the front door. Pin
`ghcr.io/cybermonklabs/legion/frontdoor-tailscale` at a digest that
`.github/workflows/frontdoor-tailscale-image.yaml` pushed from `main`, not upstream's
`tailscale/tailscale`. Upstream's Serve proxy keeps Go's transparent decompression on
(`ipn/ipnlocal/serve.go`, `reverseProxy.getTransport`, in v1.104.7 to at least v1.107.0-pre).
For a client that sends no `Accept-Encoding`, it asks the app for gzip, decodes the answer and
keeps the gzip representation's `ETag` on the identity bytes. A conditional read of an answer
with a strong `ETag`, such as `GET /api/v2/openapi`, then gets the wrong `304` or `200`. That
image is upstream's image at the same version
(`packages/envoy/infra/frontdoor-tailscale/frontdoor-tailscale.Dockerfile`), with only tailscaled
rebuilt with that decompression off, by upstream's own Go toolchain, whose version output the build
holds to upstream's, and built for linux/amd64 only, where upstream's index carries other
platforms too. Its build runs a test that reads each representation through the tailscaled it
built. Rebuild it, and move this pin, at each Tailscale upgrade.

The front door's `frontDoorReplicas` pods each run a tailnet node of their own, registered under
the pod's name (`TS_HOSTNAME` from `metadata.name`), and all of them host one Tailscale Service,
`svc:<hostname>`, so `https://<hostname>.<tailnetDnsName>`, and without `natsInCluster` the SOCKS5
proxy too, answer while any one pod serves. No node holds the name `<hostname>`: it belongs to the
Service. Each pod keeps its node's state (machine key, node key, certificate cache) on its own
`emptyDir`, with `TS_KUBE_SECRET` set empty so containerboot keeps no Kubernetes state Secret,
which every pod would share: a restarted `tailscale` container comes back as the same node, and a
new pod is a new node. Every container of the pod runs as uid 999, since tailscaled writes its
state and certificate cache readable by its own uid alone and grants LocalAPI write access to its
own uid, and drops every Linux capability, since tailscaled runs in userspace.

With `tailnetAuthKey`, each new node logs in once with the key (`TS_AUTH_ONCE`). Mint it reusable,
since every new pod logs in with it, preauthorized, since a node waiting for an admin's approval
never serves, and ephemeral, so the control server removes a node that stopped without logging
out. Mint it with `tags`, which the Service's auto-approval names. Note its expiry and re-mint
it before then, since a pod started after it cannot join. A new `tailnetAuthKey` updates the
Secret `<hostname>-tailnet-auth-key` in place and rolls the front door through the pod template's
checksum of that Secret. The Secret and its checksum exist only with `tailnetAuthKey`.

With `tailnetIdentity`, each new node logs in once by the federated identity. Containerboot reads
`TS_CLIENT_ID` and `TS_AUDIENCE` instead of `TS_AUTHKEY`. The component sets `TS_CLIENT_ID` to
`<clientId>?ephemeral=true&preauthorized=true`, adding both attributes, and `TS_AUDIENCE` to
`audience`. Containerboot gets the pod's Google identity token from the GKE metadata server as
the account named in the ServiceAccount's `iam.gke.io/gcp-service-account` annotation. There is
no stored auth key to expire or re-mint.

Before the first apply with `tailnetIdentity`, provide the following. The component creates
neither the Google IAM binding nor the Tailscale federated identity.

- The cluster runs Workload Identity Federation for GKE. Autopilot always runs it.
- The Google service account `googleServiceAccount` exists and grants
  `roles/iam.workloadIdentityUser` to
  `serviceAccount:<cluster project>.svc.id.goog[<namespace>/<hostname>-tailnet]`.
  GKE gives the account's tokens to every container in the pod: `cert-seed`, `tailscale`,
  `cert-publish`, and `advertiser`. Each container could mint auth keys for `tags` and get an
  access token for any IAM role the account holds. Use an account made only for this federation,
  with no IAM roles.
- A Tailscale federated identity with client ID `clientId` and audience `audience` trusts the issuer
  `https://accounts.google.com` and uses the Google service account's unique ID as the subject.
  It holds the `auth_keys` scope and may mint an auth key for every tag in `tags`.

To move a running stack from the key to the identity, meet those three prerequisites first.
Set `tailnetIdentity` and unset `tailnetAuthKey` in one update. The tailscale container's
environment changes and the checksum annotation goes. The Deployment uses `Recreate` at one
pod and `RollingUpdate` with `maxUnavailable: 0` and `maxSurge: 1` above one. Each new pod
is a new node because its state is on its own `emptyDir`, and each old pod's preStop hook logs
its node out. Pulumi deletes the now undeclared Secret `<hostname>-tailnet-auth-key` at the end
of the update, after the Deployment replaces its pods. The key you minted remains in Tailscale
until you delete it.

In either mode the component declares the Service itself. The Serve ConfigMap and the Deployment
are registered after it, so no apply creates a pod before the Service exists. Set the tailnet
policy's auto-approval for `tags` before that apply ([Inputs](gcp-dispatch-inputs.md#inputs)).

No pod advertises the Service by itself (`TS_EXPERIMENTAL_SERVICE_AUTO_ADVERTISEMENT` is `false`).
Each pod's advertiser, a script on the Tailscale image in a container of its own, advertises it
once the pod's certificate gate lets it (below), watches every 5 seconds for the control server's
approval, then orders the Service name's certificate (up to 6 failed orders, with a jittered
backoff; a pod whose orders are spent drains the Service and stays unready), and writes the ready
file once the node is approved and tailscaled holds the certificate. The `tailscale` container's
readiness probe passes only while that file exists, so a pod counts toward a rolling update and
the budget, and receives SOCKS5 traffic where that proxy runs, only while it hosts the Service. A
node still unapproved after 120 seconds is drained, and advertised again 15 seconds later, its
bound doubling up to 16 minutes: that recovers a node that advertised before the Service existed.
The advertiser removes the ready file and starts over when the node changes, logs out or stops
advertising the Service.

Every pod serves the Service name's certificate, and Let's Encrypt issues at most 5 certificates
for one exact set of names in 7 days, from every account together
([Rate limits](https://letsencrypt.org/docs/rate-limits/)). tailscaled caches the certificate in
its state directory and renews it at two thirds of its life, but a new pod starts with an empty
`emptyDir`, so without more every roll would order one per pod. The Secret
`<hostname>-tailnet-tls` keeps one for the pods instead:

- `cert-seed`, an init container on the Tailscale image, copies the published certificate, its key
  and the ACME account key into tailscaled's cache before tailscaled starts;
- the claim gate, in `cert-publish`, lets the pod advertise only with a certificate for the
  Service's name more than 31 days from its end (one no pod renews yet), cached or published, or
  with one of 3 claims per 7 days recorded in the Secret's `legion.dev/certificate-claims`
  annotation, each write conditional on the resourceVersion it read so two pods never take one
  claim. Three leaves room under Let's Encrypt's five for an operator's own order or a retried
  apply. A pod that finds no claim left does not advertise, so orders nothing, and stays unready,
  asking again every 30 seconds. The gate also records each pod's node in the
  `legion.dev/front-door-nodes` annotation. Its read every 30 seconds asks for the Secret's
  metadata alone (`PartialObjectMetadata`), never its certificate key;
- `cert-publish`'s loop, every 60 seconds, writes the pod's own cached certificate into the Secret
  when it ends later than the published one for the same name, so the next pod finds it. The
  claim gate runs beside that loop in the same container, and the first pass that finds the gate
  gone, within about 60 seconds, ends the container with status 1, so the kubelet restarts both
  and the pod's restart count shows it, rather than leaving the pod with nothing deciding. Until
  `cert-publish` runs again (a repeated restart waits longer, under CrashLoopBackOff) the pod is
  not ready, so without `natsInCluster` it leaves the `<hostname>-tailnet` SOCKS5 Service's
  endpoints and the app's and the listener's NATS connections move to the other pods, while its
  advertiser may still host the Tailscale Service.

A renewal is outside the claim budget: each pod's tailscaled renews its own cached certificate at
two thirds of its life, and pods seeded from one certificate reach that point together, so
`frontDoorReplicas` pods order that many certificates at about the same time. Above 5 pods, or
fewer in a week whose orders were already spent, Let's Encrypt refuses some of them; a refused pod
keeps serving its old certificate, which still has a third of its life, and tailscaled tries again
later. Raise `frontDoorReplicas` above 5 only with that in mind.

Without `natsInCluster`, every front-door pod runs tailscaled's SOCKS5 proxy on `0.0.0.0:1055`,
and the Service `<hostname>-tailnet` sends the app's and the listener's NATS connections to
whichever pods are ready. Readiness, which hosting the Service decides, gates the proxy too, so a
pod that cannot host the Service (its claims spent, the Tailscale Service missing or unapproved)
also carries no NATS traffic. That coupling is accepted where it holds: in steady state at least
one pod is ready, and `natsInCluster` ends it, since the app and the listener then dial the hub's
in-cluster Service themselves and no front-door pod runs a proxy or carries NATS traffic.

The front door's grace period is 60 seconds. Its `tailscale` container's preStop hook takes the
node out of the Service and off the tailnet before the pod goes, so a replaced pod leaves no
offline node approved behind: it marks the node as draining and removes the ready file, runs
`tailscale serve drain svc:<hostname>` (at most 5 seconds), waits 20 seconds for clients to stop
choosing this host (containerboot's own figure: about 15 for the control server to choose a new
primary and 5 to spare), and runs `tailscale logout` (at most 5 seconds). Those 30 seconds and
containerboot's own shutdown, at most 25, leave 5 seconds of the 60 for tailscaled to exit before
the kubelet's SIGKILL.

## First deployment

The first Google Cloud deployment proves the Autopilot admission of both native sidecars, the
Secret Manager CSI mount, the Auth Proxy's private-IP connection, the cluster's IP allocation,
tailnet Serve for HTTPS and websockets, the SOCKS5 connection to the hub (the NATS path without
`natsInCluster`), the non-root image user, and the exec-plugin credentials on the machine that
runs Pulumi. It also verifies that the pod is ready, Dispatch reports a schema version, the site
signs in through the configured client, and the database retains backups and point-in-time recovery.

## Moving from a single front-door node

A deployment applied before the front door hosted a Tailscale Service runs one front-door pod
whose node holds the name `<hostname>` and keeps its state in the runtime Secret
`<hostname>-tailscale-state`. The move is an outage, from the moment the old node is gone until a
new pod hosts the Service. The update itself deletes the Role and RoleBinding
`<hostname>-tailscale-state` and changes Deployment `<hostname>-tailnet` in place, since its name
and selector are unchanged. Before it:

1. Prepare the tailnet policy: an auto-approval for `svc:<hostname>` to the front door's `tags`,
   and access for every client of Dispatch. A Tailscale Service is a grant destination of its
   own, so a grant reaches it with `dst: ["svc:<hostname>"]` and `ip: ["443"]`; the Service
   carries no tags, so a grant whose `dst` names `tags` does not reach it. Without a grant of
   that shape, no client reaches Dispatch after the move.
2. Delete the tailnet machine that holds the name `<hostname>`: Tailscale refuses a Service whose
   name a machine holds. Dispatch is off the tailnet from here on.
3. Pass the stack a `tailscale` provider for the tailnet: the component declares `svc:<hostname>`
   itself, with its port `tcp:443` and no tags, after the Cloud SQL instance, and the Serve
   ConfigMap and the front door's Deployment wait for it.
4. Set `frontDoorToolsImage`. Set either `tailnetAuthKey` to a key minted as the front door needs
   it or `tailnetIdentity` after meeting the prerequisites in [The front door](#the-front-door).
5. Optionally seed `<hostname>-tailnet-tls`, so the first pods order no certificate; unseeded,
   they spend one or two of the three weekly claims. The component creates that Secret empty, and
   its provider does not adopt one made by hand, so create it first with an update that targets it
   alone (`pulumi up --target '<the Secret's URN>'`), then write into it, from
   `<hostname>-tailscale-state`, the value of `<hostname>.<tailnetDnsName>.crt` as `tls.crt`,
   `<hostname>.<tailnetDnsName>.key` as `tls.key` and `acme-account.key.pem` as
   `acme-account.key.pem` (the keys tailscaled writes them under in a Kubernetes state Secret).
   The component ignores the Secret's contents, so the full update keeps them.
6. Before the update that sets `appPdbMinAvailable`, delete any budget made by hand named
   `<hostname>` (`kubectl -n <namespace> delete pdb <hostname>`): the component's app budget takes
   that name, and its provider does not adopt an object that already exists.
7. Back up, then delete, the runtime Secret `<hostname>-tailscale-state`, which Pulumi never owned
   and no pod reads any more.
8. Before switching `databaseAvailabilityType` in the same update, set `databaseTier` to the tier
   the instance actually runs, so the instance update does not also resize it.

## Moving a stack that declares the Service itself

Every release with a `tailnetService` input had the consumer declare `svc:<hostname>` in its own
program and pass that Service's `Name`. This release declares the same Service inside the
component, so one tailnet Service would have two owners. Make the move in this order, and never
in one apply:

1. On the old pin, set `retainOnDelete: true` on the consumer's own `tailscale.Service` and
   apply. If that resource is protected, set `protect: false` on it in the same program change
   (`false`, not just no `protect`, when it inherits protection from a protected parent): a
   protected resource is not deleted even with the retain, so the apply that removes it would be
   refused, and a `pulumi state unprotect` run before this apply does not last, since every
   apply writes the program's `protect` back to state. Nothing changes in the tailnet here; the
   stack still owns the Service, and now its delete would drop the state entry alone.
2. In the next apply, remove that resource and the `tailnetService` argument from the program and
   pass the component a `tailscale` provider. The component registers the Service without the
   consumer's dependency, its create is an upsert, so it adopts the live `svc:<hostname>` and
   writes the component's comment and port `tcp:443` over it, sending no tags; the consumer's
   retained delete then removes its own state entry and leaves the Service where it is.

Do not reach for `pulumi state delete` on the consumer's Service instead. A stack that passed
that Service's `Name` as `tailnetService` has the component depending on it — the SDK puts the
input's dependency in the Construct request's `Dependencies`, which becomes the component's own
`DependsOn` — and `pulumi state delete` refuses a resource something in state depends on. The
`--target-dependents` the CLI suggests there removes the Dispatch component and every child of
it from state, which is far worse than the problem.

Removing the consumer's declaration without the retain deletes the Service in that same apply,
after the component has adopted it: readers lose `<hostname>.<tailnetDnsName>`, and the
component's state still records a Service that is gone, so the next `up` plans nothing until a
`pulumi refresh`. Keeping both declarations is no better: two resources then own one Service and
each apply overwrites what the other declared.

## Moving a running stack onto a cluster and a database instance it does not make

A stack that runs on the component's own cluster and Cloud SQL instance can move onto a cluster
and an instance that another program makes. The move takes two or three applies. This section
says what each apply registers, and what Pulumi then does.

**Before the switch.**

- Give every identity that previews or applies the stack `container.clusters.get` on the new
  cluster. The lookup runs in each preview and each update.
- Make sure that the new cluster passes the lookup and runs on the component's Network, or on the
  network `existingNetwork` names ([A cluster and a database instance the component does not
  make](gcp-dispatch.md#a-cluster-and-a-database-instance-the-component-does-not-make)). On a Standard cluster
  with node auto-provisioning off, give the pods a node pool or a compute class that fits them.
- Create the PriorityClass that `priorityClassName` names in the new cluster. With
  `existingNamespace`, create the namespace there too, since the component then makes none.
- With `natsInCluster`, make sure that `natsUrl` names an address that the new cluster resolves
  and reaches, and that the hub admits the namespace of the pods there to its client port. The
  pods dial `natsUrl` with the DNS of the cluster they run in, so the name of a Service in the old
  cluster does not resolve in the new one.
- Move each caller in a namespace that `allowedNamespaces` names to the new cluster, or give it
  another way to Dispatch. The app's Service and its NetworkPolicy move to the new cluster, so a
  pod in the old cluster no longer reaches Dispatch at that Service.
- Make sure that the new instance holds the database `databaseName` and the login `databaseUser`,
  each `dispatch` when unset, with the password `databasePassword`, or the component's password
  when `databasePassword` is unset, on a private IP that the pods reach. A promoted replica of the
  component's own instance holds the database and the login `dispatch` with the component's
  password.
- Make every federated credential that trusts `serviceAccountIssuer`, such as the Azure
  embedder's, trust the new cluster's issuer too. The new issuer is
  `https://container.googleapis.com/v1/projects/<project id>/locations/<location>/clusters/<name>`.
- With `rbacSecurityGroup`, set the security group on the new cluster in the program that makes
  it: the component's input reaches only the cluster the component makes.

**What the switch stops registering.** Naming `existingCluster` stops the component registering
its Cluster. Naming `existingDatabaseInstance` stops it registering its DatabaseInstance, Database
and User. Naming `existingNetwork`, beside both, stops it registering its Network, Subnetwork,
Router, RouterNat, GlobalAddress and Connection. Pulumi deletes what a program no longer
registers. With `deletionProtection` true, each of those deletes is refused or does harm:

- The Cluster's `deletionProtection` refuses its delete.
- The instance's `deletionProtection` and `deletionProtectionEnabled` refuse its delete. So does a
  `protect` option that a consumer sets on it with a resource transform (`transforms`, or
  `register_resource_transform` in Python).
- The Database's `deletionPolicy` `PREVENT` refuses its delete.
- The User's delete drops the login `dispatch` from the old instance.
- The six network resources carry no deletion protection, so the apply deletes each one: while
  the old cluster or the old instance still runs on that network, keep them in state too.

With `deletionProtection` false, the apply deletes them. So keep them in state, by adoption or by
retention. `pulumi state delete` alone does not work: it refuses a resource that others in state
depend on. The Kubernetes objects depend on the Cluster, and the Database and the User depend on
the instance.

- **Adoption.** In the switching change, the consumer's program declares each of these resources
  at its root, with an alias to the child's old URN and with a `protect` option of its own.
  Nothing leaves state. The consumer's transforms on those children move onto the root
  declarations.
- **Retention.** An apply before the switch gives each of these resources `retainOnDelete: true`
  and `protect: false`, through a resource transform the stack registers
  (`register_resource_transform` in Python, which reaches a component's children; the legacy
  `register_stack_transformation` does not). Pulumi refuses to remove a protected resource
  even with `retainOnDelete`, so `protect` must go too. The switch then drops them from state, and
  they keep running.

**The applies.**

1. With retention only: the apply that sets `retainOnDelete` and lifts `protect`, as above. It
   changes nothing in Google Cloud.
2. The switch: set `existingCluster`, `existingDatabaseInstance` or both, and beside both, to run
   on a network that another program owns, `existingNetwork`. With `existingCluster`, unset
   `rbacSecurityGroup`, which the component refuses beside it; the old cluster keeps its
   security group, since the provider's field is computed. With `existingDatabaseInstance`,
   unset `databaseVersion`, `databaseTier`, `databaseAvailabilityType` and `databaseWaitsFor`,
   which the component refuses beside it. With `existingNetwork`, unset `regionalNetwork`. With
   adoption, add the root declarations in this same change.
3. Later, with `existingCluster` set and once nothing uses the subnetwork: set
   `regionalNetwork: false`. That apply deletes the Subnetwork, Router and RouterNat `<hostname>`.
   It keeps the Network, the GlobalAddress and the Connection.

**What the switch replaces.** Naming `existingCluster` changes the cluster that the kubeconfig
names. So pulumi-kubernetes replaces the component's Kubernetes provider, and every Kubernetes
object on it. Pulumi creates each object in the new cluster first and deletes it from the old
cluster last. Both clusters run the objects for the length of the apply. In that apply:

- The component creates the front door's Secret `<hostname>-tailnet-tls` empty in the new
  cluster, so the front door there orders a new certificate ([The front door](#the-front-door)).
- Pulumi deletes a Namespace that the component made (without `existingNamespace`) from the old
  cluster, with everything in it.
- A consumer that builds its own Kubernetes provider from the stack's last `kubeconfig` output
  still reaches the old cluster.

Naming `existingDatabaseInstance` alone replaces no Kubernetes object. It changes the
`cloud-sql-proxy` argument, which replaces the app's pods as any change to its pod template does.

**After the switch.**

- `clusterName`, `kubeconfig` and `serviceAccountIssuer` name the new cluster.
- `databaseInstance` is the value of `existingDatabaseInstance`.
- `principal` stays the same for a cluster in the same project.
- With `agentSecretsUrl`, the secrets broker's `BROKER_K8S_OIDC_ISSUER` must name the new issuer,
  since Dispatch's account token now comes from the new cluster.
- With `natsAudience`, the broker that runs the hub's NATS auth service must name the new issuer
  as its `BROKER_K8S_OIDC_ISSUER` too, since both pods' NATS tokens now come from the new cluster.
- With `oidcAudience` and no `oidcIssuer`, `DISPATCH_OIDC_ISSUER` is the new issuer, so a caller's
  token must come from the new cluster.

**Before each apply.** Run `pulumi preview` on the stack. Then check two things in its output:

- The Network, the GlobalAddress and the Connection show no step, unless the apply first sets
  `existingNetwork`, whose deletes are named above.
- The preview deletes or replaces only the resources that this section names.

The transition tests (`gcp/dispatch_network_test.go`) derive these operations from the
component's registrations, an inference about the Pulumi engine, so the real stack's preview is
the check.

## YAML

```yaml
resources:
  gcp:
    type: pulumi:providers:gcp
  random:
    type: pulumi:providers:random
  tailscale:
    type: pulumi:providers:tailscale
  dispatch:
    type: envoy-infra:gcp:Dispatch
    properties:
      region: <region>
      hostname: example-dispatch
      tailnetDnsName: example-tailnet.ts.net
      tags: [tag:example-dispatch]
      tailnetAuthKey: ${tailnetAuthKey}
      envoyImage: example/envoy@sha256:<digest>
      tailscaleImage: example/tailscale@sha256:<digest>
      cloudSqlProxyImage: example/cloud-sql-proxy@sha256:<digest>
      frontDoorToolsImage: example/envoy@sha256:<digest>
      natsUrl: ${hub.natsUrl}
      natsSeedSecret: projects/example-project/secrets/example-nats-seed
      signInClientId: <client-id>
      signInClientSecret: ${signInClientSecret}
      signInDomain: example.com
    options:
      providers:
        - ${gcp}
        - ${random}
        - ${tailscale}
```

A deployment whose NATS hub answers at an address the app's and the listener's own cluster
resolves sets `natsInCluster` and points `natsUrl` at that address instead, and may set the two
JetStream numbers both containers carry; every other property above is unchanged:

```yaml
      natsUrl: nats://envoy-hub.envoy.svc.cluster.local:4222
      natsInCluster: true
      natsReplicas: 3
      streamMaxBytes: 1073741824
```

A deployment whose `envoyImage` supports the migrate command can move release work out of app
startup:

```yaml
      migrateStep: true
```

A deployment whose Google Workspace owns other domains beside `signInDomain` lists them; every
other property above is unchanged:

```yaml
      signInWorkspaceDomains: [example.net, example.org]
```

Its app then also carries `DISPATCH_SIGNIN_WORKSPACE_DOMAINS=example.net,example.org`.

A sandbox stack sets neither the tailnet group nor the sign-in group, and sets the two inputs the
mode then requires: `natsInCluster`, since no front door runs a proxy to a tailnet hub, and
`allowedNamespaces`, which is the app's only ingress.

```yaml
resources:
  gcp:
    type: pulumi:providers:gcp
  random:
    type: pulumi:providers:random
  dispatch:
    type: envoy-infra:gcp:Dispatch
    properties:
      region: <region>
      hostname: example-dispatch
      envoyImage: example/envoy@sha256:<digest>
      cloudSqlProxyImage: example/cloud-sql-proxy@sha256:<digest>
      natsUrl: nats://envoy-hub.envoy.svc.cluster.local:4222
      natsInCluster: true
      natsSeedSecret: projects/example-project/secrets/example-nats-seed
      allowedNamespaces: [example-agents]
    options:
      providers:
        - ${gcp}
        - ${random}
```

Its `url` output is `http://example-dispatch.dispatch.svc.cluster.local:8766`, and the pods of the
namespace `example-agents` are the only readers the app's NetworkPolicy admits. They read it with
agent tokens: its app has no `DISPATCH_SIGNIN_*` setting, so nobody signs in through a browser and
every request that needs a person answers `401 NO_IDENTITY`, one carrying a `dsession` cookie from
a stack that ran sign-in before included.

A stack behind the IAP door sets no tailnet input and no Google client, and sets `publicOrigin`,
the origin its own load balancer serves, `loadBalancerSourceRanges`, the ranges that load
balancer's proxies and health checks reach the app's pods from, `networkEndpointGroupName`, the
group its backend service takes as its backend, `iapAudience`, the audience of that backend
service, and `signInDomain`, the domain whose accounts may use Dispatch:

```yaml
resources:
  gcp:
    type: pulumi:providers:gcp
  random:
    type: pulumi:providers:random
  dispatch:
    type: envoy-infra:gcp:Dispatch
    properties:
      region: <region>
      hostname: example-dispatch
      envoyImage: example/envoy@sha256:<digest>
      cloudSqlProxyImage: example/cloud-sql-proxy@sha256:<digest>
      natsUrl: nats://envoy-hub.envoy.svc.cluster.local:4222
      natsInCluster: true
      natsSeedSecret: projects/example-project/secrets/example-nats-seed
      publicOrigin: https://dispatch.example.com
      loadBalancerSourceRanges: [35.191.0.0/16, 130.211.0.0/22]
      networkEndpointGroupName: example-dispatch
      iapAudience: /projects/<project number>/global/backendServices/${backendService.generatedId}
      signInDomain: example.com
      allowedNamespaces: [example-agents]
    options:
      providers:
        - ${gcp}
        - ${random}
```

Its `url` output is `https://dispatch.example.com`, and its app carries `DISPATCH_IDENTITY=iap`,
`DISPATCH_IAP_AUDIENCE` and `DISPATCH_SIGNIN_DOMAIN=example.com` and no other `DISPATCH_SIGNIN_*`
setting. The app's NetworkPolicy admits the two ranges to port 8766 beside the pods of
`example-agents`, and the app's Service carries the `cloud.google.com/neg` annotation that has GKE
make the group `example-dispatch` in each zone of the cluster's region. The load balancer, its
backend service with IAP on, whose backends are that group in each zone, and its certificate are
the stack's own ([Inputs](gcp-dispatch-inputs.md#inputs)).

One `pulumi up` cannot build all of this. Pulumi registers a component only once each of its
inputs resolves, so Dispatch waits for the backend service whose id `iapAudience` holds. The
backend service's backends are the group in each zone, which GKE makes only once Dispatch's
Service carries the annotation, within a few minutes of it, and Compute Engine answers a reference
to a group that does not exist with
`Error 404: The resource '…/networkEndpointGroups/<name>' was not found`. A backend that waits for
Dispatch instead closes a dependency cycle. So the stack applies twice:

1. The first `pulumi up` creates the backend service with no backend yet, and then Dispatch with
   the inputs above. GKE then makes the group `example-dispatch` in each zone of the cluster's
   region. Until the second apply no request through the load balancer reaches Dispatch, since its
   backend service has no backend.
2. Once `gcloud compute network-endpoint-groups list --filter=name=example-dispatch` lists the
   group in every zone of the region, add one backend per zone to the backend service in the
   stack, and run `pulumi up` again. Each backend names its zone's group by URL in `group`,
   `projects/<project>/zones/<zone>/networkEndpointGroups/example-dispatch`, and sets
   `balancingMode: RATE` and a `maxRatePerEndpoint`, since a network endpoint group does not take
   the provider's default mode, `UTILIZATION`
   ([Utilization balancing mode](https://cloud.google.com/load-balancing/docs/backend-service#utilization_balancing_mode)).
   Dispatch's inputs do not change, so this apply leaves Dispatch as it is.

Do not create the groups in the stack instead: GKE syncs no endpoint into a group of that name
that it did not make itself
([NEG is not synced with Service](https://cloud.google.com/kubernetes-engine/docs/how-to/standalone-neg#neg_is_not_synced_with_service)).

A stack that runs Google sign-in at its own origin instead sets the sign-in group in place of
`iapAudience`, and its Google client lists `https://dispatch.example.com/auth/callback`.

## Moving from the tailnet address to a load balancer's address

A stack that serves Dispatch at its tailnet name can serve a load balancer's address beside it, and later serve the load balancer's address alone.
The load balancer, its certificate, its DNS name, its backend and a NetworkPolicy that admits it to the app's pods on port 8766 are the stack's own.
Steps 1 and 3 are each one `pulumi up`.

1. Serve both addresses.
   Set `publicOrigin` to the load balancer's address, and keep every tailnet input of the stack in the YAML above:

   ```yaml
         publicOrigin: https://dispatch.example.com
         trustedProxyRanges: [10.129.0.0/23]
   ```

   The canonical address, the `url` output and the app's `DISPATCH_SERVER_URL` are then `publicOrigin`.
   The front door's name, `https://example-dispatch.example-tailnet.ts.net` for the hostname and tailnet name above, is a served address, rendered as `DISPATCH_SERVED_ORIGINS`, so Dispatch serves both addresses.
   List the callback of each address in the Google client before this apply: `https://dispatch.example.com/auth/callback` and `https://example-dispatch.example-tailnet.ts.net/auth/callback`.
   Set `trustedProxyRanges` to the load balancer's proxy-only subnet, so that Dispatch reads the client address the balancer appends.
   Set `preStopSeconds` and `terminationGracePeriodSeconds` where the load balancer needs more than the default 5 and 35 seconds to stop sending requests to a stopping pod.
   The front door renders as before, so no front-door pod restarts, and the app's pods roll once, since their environment changes.
   `iapAudience`, `loadBalancerSourceRanges` and `networkEndpointGroupName` are refused beside the tailnet inputs.
   `envoy-dispatch` keeps an idle client connection open for 650 seconds, above the 600 seconds an internal Application Load Balancer keeps an idle connection to a backend, so no input sets that timeout.

2. Read the access log.
   Each `dispatch: request` line names the `Host` the request came to in its `host` field (`docs/site/src/content/docs/dispatch/server/access-log.md`), so the lines show which callers still use the tailnet name.

3. Serve the load balancer's address alone.
   When no caller that matters uses the tailnet name, unset the tailnet inputs, and list the tailnet name in `formerOrigins`.
   A stack without the tailnet inputs requires `natsInCluster`, with a `natsUrl` its own cluster resolves (above):

   ```yaml
         publicOrigin: https://dispatch.example.com
         natsUrl: nats://envoy-hub.envoy.svc.cluster.local:4222
         natsInCluster: true
         formerOrigins: [https://example-dispatch.example-tailnet.ts.net]
         trustedProxyRanges: [10.129.0.0/23]
   ```

   A link written at the tailnet name stays a reference, and Dispatch serves no sign-in, no cookie write and no proof there.
   The component builds no front door, so this apply deletes the front door's objects.
   With `deletionProtection` true, its default, the Tailscale Service `svc:<hostname>` is protected, and Pulumi refuses to delete a protected resource: unprotect that one resource first, with `pulumi state unprotect` and its URN.
   `loadBalancerSourceRanges`, `networkEndpointGroupName` and `iapAudience` are allowed beside `publicOrigin` again.
