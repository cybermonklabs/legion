# gcp:Dispatch inputs

gcp:Dispatch · Deployment and operations

## Inputs

The schema requires `region` and `hostname` alone. Sixteen inputs that configure Dispatch itself
are optional in the schema, and the resolver is what requires them while `clusterOnly` is off.
Three of them — the digest-pinned images `envoyImage` and `cloudSqlProxyImage`, and `natsUrl` —
every deployment sets, and each missing one is refused by name as it always was. Of
`natsSeedSecret` and `natsAudience`, the pods' NATS credential, every deployment sets exactly one,
and with neither `natsSeedSecret` is refused by name, as `natsSeedSecret is required unless
natsAudience is set` (below). The other eleven are two groups, each set whole or left wholly unset:
the tailnet group `tailnetDnsName`, `tags`, `tailscaleImage`, `frontDoorToolsImage` and exactly one
of `tailnetAuthKey` and `tailnetIdentity`, which builds the front door and serves Dispatch at its
tailnet name, and the sign-in group `signInClientId`, `signInClientSecret` (or
`signInClientSecretName` and `signInClientSecretKey`) and `signInDomain`,
which runs people's browser sign-in. With the tailnet group and `publicOrigin` unset the component
is the sandbox (below). With the sign-in group unset Dispatch takes agent tokens alone and
nobody signs in through a browser: no `DISPATCH_SIGNIN_*` variable is rendered, and the app refuses
every `dsession` cookie, one minted while sign-in was on included, since the deployment's own
`DISPATCH_SIGNING_KEY` goes on verifying such a cookie for its thirty days and nobody is left to
confirm the person is still a member. A personal agent token a person minted in Settings while
sign-in was on keeps acting for that person. With no sign-in nobody can sign in to revoke it,
so revoke those tokens before a stack drops its sign-in inputs. Such a stack also pins an
`envoyImage` built from a cybermonklabs/legion `main` commit at or after this change.
`envoy-dispatch` in an older image exits 1 when it is given
no `DISPATCH_SIGNIN_*` setting, so the app's pods never start.

A group set in part is refused by the per-input refusal, followed by a clause that names every
input of that group still unset. For example, when only `tags` and the credential are missing:
`(the tailnet inputs are set together or not at all; unset: tags,
tailnetAuthKey or tailnetIdentity)`.
The sixteen are optional in the schema because a generated SDK's constructor refuses a nil
required input. A cluster-only consumer, which sets none of them, could not call the component
while they stayed required. `tailnetAuthKey`, `natsUrl`, `natsSeedSecret`, `signInClientSecret`,
`iapAudience`, `databaseWaitsFor`, `databasePassword`, `existingDatabaseInstance` and the five
fields of `eventStore` are Pulumi inputs and may come from another resource or stack.
`signInClientSecret`, `databasePassword`, `eventStore.schemaPassword` and
`eventStore.readPassword` are secrets. The tailnet
group's two credential inputs are:

| Input | Default | What it is |
| --- | --- | --- |
| `tailnetAuthKey` | with the tailnet group, exactly one of `tailnetAuthKey` and `tailnetIdentity` | A secret: the Tailscale auth key the front door's nodes join with. |
| `tailnetIdentity` | with the tailnet group, exactly one of `tailnetAuthKey` and `tailnetIdentity` | The federated identity the front door's nodes join with: `clientId`, the bare Tailscale federated identity's client ID, `audience`, the audience that identity trusts, and `googleServiceAccount`, the Google IAM service account's email. Each field is a required plain string and none is secret. |

### Merge window and merge bot

`mergeWindowRepos` is an optional list of GitHub repositories (`owner/name`).
The component renders the list in `DISPATCH_MERGE_WINDOW_REPOS`, in order and separated by commas.
An empty list is the default: the component omits the variable and the merge window stays off.
A non-empty list requires the digest-pinned `mergeWindowImage` and is refused with `clusterOnly`.
The component refuses invalid repository names and any entry that contains commas or whitespace.
Dispatch lowercases the names and ignores duplicates.
A window that reads GitHub through the broker instead of a GitHub App is set up in
"Broker-backed GitHub reads" below, which also gives the rules that reader puts on this list.

`mergeWindowQueueCaps` is an optional map of a repository's `owner/name` to its configured merge queue cap, a whole number of at least 1.
The cap applies only while the recorded required checks of the base branch include the exact name `merge-window`.
While it applies, the merge window frees a pull request for entry into that repository's queue only while the queue holds fewer entries than its cap, ready ones first, the highest delivery rank first.
Otherwise the effective cap is 0, and `envoy-dispatch merge-window-tail` and `GET /api/v1/merge-window/repos/{owner}/{name}/tail` plan no removal.
The component renders the caps in `DISPATCH_MERGE_WINDOW_QUEUE_CAPS` as `owner/name=<cap>` entries, in the order of the names, separated by commas.
An empty map is the default: the component omits the variable and no repository has a cap.
Each name must be one of `mergeWindowRepos`, compared without case as Dispatch compares them, and named once; the component refuses any other name, a cap below 1, and the map with `clusterOnly`.
A change of a cap is a change of the app's environment, so the next update rolls the app, and the window judges by the new cap from its first pass after the restart.

`mergeWindowRunningHolderLimits` maps each configured repository to a duration of at least `1m`, such as `90m`. The default is empty, which disables running holders.
A higher-ranked pull request that waits only for its current head's CI can hold lower work that would conflict with it. The limit starts at the first required check's recorded start. The bot does not take the running holder until it is ready.
The component sets `DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS` as comma-separated `owner/name=<limit>` entries in repository name order. It rejects duplicate or unconfigured repositories and rejects the map with `clusterOnly`.

`mergeWindowCIGateRepos` lists the repositories where Dispatch writes the `merge-window:held` label to match its verdict. It defaults to empty, so Dispatch writes no labels.
The component renders the names in input order as a comma-separated `DISPATCH_MERGE_WINDOW_CI_GATE` value. Each name must be a unique member of `mergeWindowRepos`, ignoring case. The component rejects this setting with `clusterOnly`.
Dispatch needs the secrets broker's `GITHUB_MERGE_WINDOW_LABEL` profile for each listed repository at startup, and waits, not ready, while the broker does not answer. If an operator removes a repository from the list, Dispatch clears the labels it last added to its open pull requests.

`mergeBotModes` is an optional map of a repository's `owner/name` to its merge bot mode, `off`, `print`, `stage`, `land` or `drain:<id>`, a drain with a drain id of its own of 1 to 64 letters, digits, `.`, `_` or `-`: in `print` Dispatch records proposed groups and queue outcomes without writing to GitHub.
Stage also builds, pushes and reads staging groups.
Stage records the results of the repository's configured staging CI for each pushed staging ref.
Land also merges each passed group itself, with no merge queue, one unit at a time: right before a unit merges, the bot posts `merge-bot` success on its heads, then squash-merges a pull request pinned to its tested head, or a GitHub stack through one asynchronous squash merge of its top layer pinned to that layer's tested head; after the last merge the default branch's tree must be the tree the staging tested, and the bot starts and cancels no workflow run.
A stack merge with no recorded request can still run at GitHub. Land holds new stagings where the repository's rules allow landing. The bot leaves the unit's checks alone until every layer merges at its tested head or a recorded push proves the top moved after the possible send window.
Drain sends no new merge call. It waits for pending merges to settle, posts `merge-bot` failure on the unmerged heads where its success stands, and keeps the success of heads that merged. Landing and drain can wait two minutes from an unanswered failure POST while the bot looks for the existing check before retrying.
Move a repository from land to drain with an ID the repository's journal has never used. Wait until no staging is in flight and the newest row of `GET /api/v2/merge-bot/journal?drain_ids=true` is a `drained` row with that ID and an `intended_at` at or after the start of this drain. Then move the repository to off or print.
If the row for that ID predates this drain or a later row has superseded it, apply a fresh ID and record the start of the new drain.
The component renders the modes in `DISPATCH_MERGE_BOT_MODES` as `owner/name=<mode>` entries, in the order of the names, separated by commas.
An empty map is the default: the component omits the variable and every repository's bot is off.
Each name must be one of `mergeWindowRepos`, compared without case as Dispatch compares them, and named once; the component refuses any other name, any other mode, a `drain` with no drain id, and the map with `clusterOnly`.
Production stays in off or print mode until the owner's cutover approval.
A change of mode needs an apply and a restart. To stop a repository's landings at once, with neither, any person or the owner proxy sets the operator's stop with `dispatch merge-bot-stop` (`PATCH /api/v2/settings`), and `dispatch merge-bot-resume` clears it; a stop or a resume that changes the state wakes the bot, and a resume makes the repository's next staging step due at once. Right before each call goes out, the bot reads the stop once more, so a stop that committed after its earlier reads still refuses the call. The stop answers 200 only with proof that no merge call or `merge-bot` success post that the bot began before the stop can still begin: each such send returned before its deadline or sent nothing, and each registered Dispatch process runs a release that obeys the stop. Then the bot begins no new one while the stop stands. Otherwise the answer is `503 MERGE_BOT_STOP_UNCONFIRMED`, which names each reason, and the stop is saved all the same. A process of an earlier release does not obey the stop, so a stop answers that 503 while one is registered, as during a rolling release or a rollback below this release. Dispatch keeps the 503 under the request's key: after it, or after a failed or timed-out command, read `GET /api/v2/settings?include=merge_bot` (its `removed_sends` counts the send records that a stop removed, each of which may have reached GitHub), check the sends in the merge bot's journal and on GitHub, and run `dispatch merge-bot-stop` again, which sends a new stop under a new key. The stop blocks the bot's new sends only: a `merge-bot` success posted before it can stand on an unmerged head until the bot takes it back, so remove the ruleset's `merge-bot` requirement only after a stop that answered 200 and still stands. The [merge bot site guide](https://cybermonklabs.github.io/legion/dispatch/merge-bot/#an-operators-stop) describes it.

`mergeBotGroupSizes` is a map of repository names to their fixed maximum N, rendered in `DISPATCH_MERGE_BOT_GROUP_SIZES` as name-sorted `owner/name=<N>` entries.
Each name must be in `mergeWindowRepos`, named once without regard to case, and N must be from 1 through 2147483647.
Stage, drain and land repositories require N at most 43, so a stack's unit, which takes a group to N plus half of N, fits the staging worker's 64 members.
The component refuses any other entry and the map with `clusterOnly`.
Every repository in print, stage, drain or land mode needs N: cybermonklabs/legion uses 4.
With every repository off, an empty map is allowed and renders no variable.
GitHub's queue capacity, concurrent builds and the merge-window queue cap are separate settings; neither GitHub's maximum nor failed groups change N.

`brokerUrl`, `brokerProxyUrl` and `brokerCaConfigMap` name the secrets broker the merge bot takes its GitHub tokens from, set together or not at all.
The component renders `brokerUrl` in `DISPATCH_BROKER_URL` and `brokerProxyUrl` in `DISPATCH_BROKER_PROXY_URL`, as given.
It mounts the key `ca.crt` of the ConfigMap `brokerCaConfigMap` names, in Dispatch's namespace, read-only at `/etc/dispatch/broker-ca/ca.crt`, and renders that path in `DISPATCH_BROKER_CA_FILE`: the airlock authority's certificate, which the proxy's certificate for each GitHub host chains to.
With the three inputs unset, the component mounts no broker certificate and sets no broker environment variables.
Each URL must be an absolute HTTP or HTTPS URL with no user, password, query or fragment.
`brokerUrl` must use HTTPS or loopback HTTP, with no path.
`brokerCaConfigMap` must be a Kubernetes object name.
`brokerServiceAccount` identifies the Google service account that the broker already serves as `dispatch-writer`.
Set it only with all three broker inputs, and use a nonblank value.
The component trims surrounding whitespace and sets `DISPATCH_BROKER_SERVICE_ACCOUNT` in the app container, not the migration job.
Omit it to leave that variable unset.
It grants no permissions.
The input stays optional for the component, but Dispatch names no default account: while the three broker inputs are set, a merge window that writes with the GitHub App's key refuses to start without `DISPATCH_BROKER_SERVICE_ACCOUNT`, naming the setting, so a deployment that runs such a window sets this input too, on its current image, before it pins an image that requires it.
The read-only merge window, `dispatch config check` and `dispatch migrate` open no writer session at the broker, so they need no account, and the migration job carries none.
The component refuses any broker input with `clusterOnly` and reports invalid inputs by name, without their values.
Dispatch reads and checks the three settings at startup, and the merge bot writes to GitHub only with the broker's profiles: a repository in stage, drain or land mode needs them. Dispatch refuses to start when the broker refuses a profile that its mode needs, and waits, not ready, while the broker does not answer (the merge bot site guide describes the profiles).

`mergeBotStacks` is an optional list of the repositories whose stack route is proven, rendered in `DISPATCH_MERGE_BOT_STACKS` as the names in their order, separated by commas.
Until a repository is in it, land mode leaves every layer of a GitHub stack, its bottom layer included, out of its groups with the reason `stack_not_proven`; print and stage take stacks whatever it says.
Name a repository only after one asynchronous squash merge of a stack's top layer, made as land mode makes it, landed every layer as tested in a throwaway repository with the same rules.
An empty list is the default: the component omits the variable.
Each name must be one of `mergeWindowRepos`, named once without regard to case; the component refuses any other name and the list with `clusterOnly`.

`mergeBotProfiles` is an optional map of a repository's `owner/name` to the prefix of its merge bot's secrets broker profiles, rendered in `DISPATCH_MERGE_BOT_PROFILES` as `owner/name=<prefix>` entries, in the order of the names, separated by commas.
The bot of a named repository takes `<prefix>_STAGE`, `<prefix>_STAGE_WORKFLOWS`, `<prefix>_LAND` and `<prefix>_LAND_WORKFLOWS` in place of the `GITHUB_MERGE_BOT_*` profiles; a repository the map does not name keeps them, and every repository keeps `GITHUB_DISPATCH_CHECKS` and `GITHUB_MERGE_WINDOW_LABEL`.
An empty map is the default: the component omits the variable.
Each name must be one of `mergeWindowRepos`, named once without regard to case, and each prefix capital letters and digits in words joined by single underscores, from a letter, as the secrets broker's names are; the component refuses any other entry without echoing its prefix, and the map with `clusterOnly`.

The [merge bot site guide](https://cybermonklabs.github.io/legion/dispatch/merge-bot/) describes exact groups, staging refs, recovery, retries and landing.

`mergeBotRunnerGoogleServiceAccount` is an optional email of a project-owned Google IAM service account, `<account>@<project>.iam.gserviceaccount.com`.
The component renders the merge bot runner's ServiceAccount `merge-bot-runner` in its namespace whatever this input holds.
Set, that ServiceAccount carries `iam.gke.io/gcp-service-account` naming the account, so a pod that runs as it acts as that account through Workload Identity Federation for GKE.
The deployment grants the account to it outside this repository: `roles/iam.workloadIdentityUser` on the account, for the member `serviceAccount:<project>.svc.id.goog[<namespace>/merge-bot-runner]`.
Empty is the default: the ServiceAccount carries no annotation.
The component refuses a person's address, a Compute Engine default account or any other value that is not such an email, and the input with `clusterOnly`.

### Cloud SQL defaults and namespace

`databaseVersion` defaults to `POSTGRES_18`, `databaseTier` to `db-custom-4-15360`, `namespace`
to `dispatch`, and `deletionProtection` to `true`; it sets both Pulumi's own guard and the Cloud SQL
instance's `deletionProtectionEnabled`, which refuses a delete from the API or the console too,
and the `dispatch` database's `deletionPolicy` `PREVENT` (otherwise `DELETE`), which keeps an
instance replacement from deleting the database first.
It guards only what the component makes: its own cluster, its own Cloud SQL instance and `dispatch` database, the Tailscale Service, and the Web Push key.
A cluster that `existingCluster` names, an instance that `existingDatabaseInstance` names, its database, and a network that `existingNetwork` or `adoptedNetwork` names keep only the protection that their own program gives them.
`existingNamespace`, `false` by default, makes the component use
the namespace as it exists in the cluster rather than create it, for a deployment where another
program owns the namespace. On a stack that has already applied, turning it on removes the
Namespace from the program, and the next update deletes the namespace and everything in it, the
front door's certificate Secret included: first remove the Namespace from the stack's state
(`pulumi state delete <the Namespace's URN>`), so the update leaves it in the cluster. The flag is
for a cluster that already exists. Without `existingCluster`, a first apply creates the cluster,
so no other program can have made the namespace yet. With `existingCluster` the cluster exists
before the first apply, so another program may own the namespace from the start.
`allowedNamespaces`, empty by default, each a DNS label, names the in-cluster namespaces the
NetworkPolicy admits on port 8766.

### NATS workload identity

`natsAudience`, unset by default, a plain string, moves both pods' NATS connections behind the
hub's NATS auth service. Unset, the app and the listener connect as the NATS user whose seed
`natsSeedSecret` holds. Set, each pod presents a projected token of its own ServiceAccount for that
audience instead, the app's `<hostname>` and the listener's `<hostname>-listener`, as user
`service`, and nothing of the seed is registered: no SecretProviderClass `<hostname>-nats-seed` (`mountedSecrets`, `packages/envoy/infra/gcp/dispatch_kube.go`)
and no grant of the seed, by name or by uid (`natsSeedGrantsByName`, `packages/envoy/infra/gcp/dispatch.go`).
The broker that runs the hub's auth service lists both accounts in its `BROKER_NATS_SERVICES`, for one machine id, `<hostname>`, and each with `*`:

```text
dispatch/<hostname>/*=system:serviceaccount:<namespace>:<hostname>
dispatch-listener/<hostname>/*=system:serviceaccount:<namespace>:<hostname>-listener
```

The app gets Dispatch's grant (`natsgrant.Dispatch`).
The listener gets what it uses (`natsgrant.DispatchListener`), with the right to read who serves a role and to call the role service in its own name.
Neither can act as the other: the app cannot claim a role as a listener, and the listener cannot speak as Dispatch or write the list of private projects.
Of Dispatch's lane, `notifications.dispatch.>`, the listener may publish `notifications.dispatch.agent.<project>.<session>`, on which it stores Dispatch's sends to a session with `DISPATCH_SESSION_COPY_FORM=on`.
The hub refuses it each other family of that lane that `contracts.SubjectProjectFamilies` names.
Of a family that the table lacks, it refuses each subject but those with as many tokens as these copies have.
Before you turn that setting on, read `publish.deny` under `dispatch-listener` in the `listener-grant.json` of the auth service's release: where it holds `notifications.dispatch.>`, NATS refuses each of these copies and the send answers `403`.
Keep the machine id of the two the same, since the listener's durable consumer, its queue group and its delivery lease carry it.
A `listener` entry does not fit this listener: it also grants the session consumers' calls and the role service's hand-overs, which it does not use.
With `-` in place of `*` the auth service refuses the connection, since it cannot hold the grant to projects.

A stack whose listener still has a `dispatch` entry runs as before: that listener gets Dispatch's whole grant, and no right to read who serves a role.
Change the entry in this order:

1. Move every program of the stack that reads `BROKER_NATS_SERVICES` to a release that knows the kind `dispatch-listener`.
   An older one refuses the whole setting and does not start, and then no program that signs in through it can connect to the hub.

2. Where the stack runs the [audit reader](../../cmd/audit-reader/README.md), add `--maker dispatch-listener/<hostname>` to it, beside `--maker dispatch/<hostname>`.
   This listener raises the copies of streams, and its name at the hub changes with its entry.

3. Change the listener's entry from `dispatch` to `dispatch-listener`, and let the auth service roll out with it.
   The listener gets the new grant when it next signs in, within 15 minutes, or at once after a restart.
   Where the stack places its `dispatch` clients in a NATS account of their own, name `dispatch-listener` in that setting in the same deploy.
   Otherwise this listener signs in to the hub's default account, `$G`, apart from the streams that it reads.

4. Only then deploy a listener that reads who serves a role: without the right, it ends at its start.
   `listener-grant.json` of each release holds the rights of a `dispatch-listener` entry, so a deployment can compare the listener's release with the auth service's first.

Go back in the other order: first the listener, then the old entry, and the auth service's release last.
Where the auth service must go back to 79.2.0 at once, the hub's other listeners go on serving, and only the listener beside Dispatch has to go back before it.
Under 79.2.0 the hub's other listeners lack one right that they use, the write of the record `_listeners` in the presence store, as long as they run without the intake settings.

`natsAudience` must be the broker's `BROKER_NATS_K8S_AUDIENCE`, the broker's
`BROKER_K8S_OIDC_ISSUER` must be the issuer of the cluster Dispatch runs in, the
`serviceAccountIssuer` output, since the auth service picks a token's verifier by the token's own
`iss` and refuses both pods' tokens on a broker of another issuer, and `envoyImage` must be
`legion-envoy-v32.9.0` or later, the first release whose `envoy-dispatch` and `envoy-listener` read
`NATS_SERVICE_TOKEN_FILE`: an older one ignores the variable and connects with no credential, which
a hub with a session user admits as that user. The component reads neither the broker's settings
nor the image's release. Add both entries to the broker, and let it roll out with them, before the
update that sets `natsAudience` and unsets `natsSeedSecret`. That update rolls both Deployments onto
the token, and Pulumi deletes the seed's SecretProviderClass and its four grants, which the
component no longer registers. With `callerOwnsNetworkAdmissionAndSeedIam` the component holds
none of those grants, so that update deletes only the SecretProviderClass, and the other program
drops its own grants of the seed. The component refuses `natsAudience` beside `natsSeedSecret`, with
`clusterOnly`, holding whitespace or a control character, and equal to another audience the
component renders or to `oidcIssuer` (below). The cluster's own issuer, the `serviceAccountIssuer`
output, is known only once the cluster resolves, so the component does not compare `natsAudience`
with it: do not give it as `natsAudience` either.

`ownReplyInbox`, `false` by default, sets `ENVOY_MACHINE_ID` to `<hostname>`, the machine id of
Dispatch's grant, on `envoy-dispatch`, and on the migrate Job with `migrateStep`. A Dispatch image
that reads the variable then takes the replies to its outbox's sends under Dispatch's own reply
prefix, `_INBOX_envoy.dispatch.<hostname>`, which no session's grant reaches. Before you turn it on,
let the hub grant that prefix: the brokers behind `natsAudience`, or the program that renders the
hub's static user for `dispatchMachineId`, must run a release whose `natsgrant.Dispatch` holds it.
Without the grant, the hub refuses the subscription, no new Dispatch pod that runs `worker`, as each
does without `roles`, becomes ready, and its outbox sends nothing. False leaves the variable unset: such an image starts, takes those replies
under `_INBOX.`, and sends one event at a time. An image that does not read the variable ignores it.
Each change of the input replaces the app's pods once. `clusterOnly` refuses it, since that mode
runs no Dispatch.

`nativeNatsUrls`, a list of plain strings and empty by default, names a second set of NATS servers,
for agents that do not connect to `natsUrl`'s. The component joins the list with commas in
`DISPATCH_NATIVE_NATS_URLS` on `envoy-dispatch`, and Dispatch's live view of an agent then reads
both sets. It uses `natsUrl`'s login and proxy, so the second set must admit the same identity. The
URLs are not secret, so write no user name or password in them. The component refuses a URL that
holds a seed, names a local server, is empty, holds a comma or a control character, or that Dispatch
could not read. The migrate Job of `migrateStep` gets the variable too. An image that does not know
it ignores it, so the live view then reads `natsUrl`'s servers alone, and its migrate Job does what
`roleDelivery` (below) says of a name that it does not know. Each change of the input replaces the
app's pods once. `clusterOnly` refuses it, since that mode runs no Dispatch.

`roleDelivery` says who delivers what Dispatch sends to a role: `listener`, the default, or `service`,
Envoy's role service. At `service` the component sets `DISPATCH_ROLE_DELIVERY=service` on
`envoy-dispatch` in the Deployment of every `roles` entry, and on the migrate Job with `migrateStep`.
At `listener`, or unset, it leaves the variable unset. It refuses any other value, and `clusterOnly`
refuses the input, since that mode runs no Dispatch.
Before you set `service`, set `envoyImage` to an image that knows `DISPATCH_ROLE_DELIVERY`. The
component does not read the image's release, and an image that does not know the name goes on sending
through the listener. With `migrateStep`, that image's migrate Job logs
`dispatch: migrate goes on past a setting this build does not know`, or, where the image is older than
that line, refuses the name, and the update stops there. An image that knows the name gives the
setting's value as `role_delivery` on `/healthz`.
Turn `ownReplyInbox` on first too. An image that knows the setting refuses to start at `service`
without `ENVOY_MACHINE_ID`, and the component does not check that both inputs are set.
Each change between `listener` and `service` replaces the app's pods once.

`sessionDelivery` says how Dispatch reaches sessions: `listener`, the default, through the listener's
routes, or `envoy`, through Envoy's public interfaces. At `envoy` the component sets
`DISPATCH_SESSION_DELIVERY=envoy` on `envoy-dispatch` in the Deployment of every `roles` entry, and on
the migrate Job with `migrateStep`. At `listener`, or unset, it leaves the variable unset. It refuses
any other value.
`dispatchEndpoints`, `false` by default, sets `ENVOY_DISPATCH_ENDPOINTS=on` on `<hostname>-listener`, which
then answers what Dispatch asks at `envoy`. It needs `natsAudience`: only the login that `natsAudience`
gives the listener may read the list of private projects, and the endpoints do not start without that
list. `clusterOnly` refuses both inputs.
Turn them on in this order, each in an update of its own:

1. Images of this stack's listener and of Dispatch that know both settings, and `legion-envoy` 95.0.0 or
   later on every other listener that serves the hub's sessions, so that each writes presence records.
2. `ownReplyInbox`, as above, and `dispatchEndpoints`. Wait until `dispatch_endpoints` on the listener's
   `/healthz` says that it serves them.
3. `sessionDelivery: envoy`. The component does not check that the first two are done. An image that
   knows the setting refuses to start at `envoy` without `ENVOY_MACHINE_ID`.

The update is done once `/readyz` of each new Dispatch pod names nothing in `missing`, and one message to
a running session has arrived once. Without `migrateStep` the pods' readiness probe reads `/healthz`, whose
status does not change for a missing right, so read `/readyz` yourself, and alert on the ERROR
`dispatch: NATS access is missing`. Turn them off in the other order.
At `envoy`, Dispatch stores what it sends to one session on `notifications.dispatch.agent.<project>.<session>`,
also while `DISPATCH_SESSION_COPY_FORM` is unset, so go back to no image of a listener that does not read that
subject.
Each change of `sessionDelivery` replaces the app's pods once, and each of `dispatchEndpoints` the
listener's.

`existingCluster`, `existingDatabaseInstance` and `existingNetwork` run the component in a cluster,
on a Cloud SQL instance and on a VPC network that another program makes, and `regionalNetwork`
controls the regional part of its network (A cluster and a database instance the component does
not make). `existingCluster`,
unset by default, is a plain object, `{name, location}`. `existingDatabaseInstance`, unset by
default, is a Pulumi input and may come from another resource or stack. `existingNetwork`, unset
by default, is a plain string, the network's name or self link, taken only beside both of the
other two. `regionalNetwork`, `true` by default, is a plain boolean. Beside
`existingDatabaseInstance` the component refuses `databaseVersion`, `databaseTier`,
`databaseAvailabilityType` and `databaseWaitsFor`, each by name, since each configures the
instance the component no longer makes. Without `existingCluster` it refuses
`regionalNetwork: false`, since the component's own cluster takes its addresses from that
subnetwork, and beside `existingNetwork` it refuses `regionalNetwork` set at all.

Set `adoptedNetwork` to use a caller-owned VPC and subnet while this component manages the
Autopilot cluster and Cloud SQL instance. Set `network` to
`projects/<project>/global/networks/<name>` and `subnetwork` to
`projects/<project>/regions/<region>/subnetworks/<name>`. Compute self links are also accepted.
The subnet must be in the network's project and the cluster's region. This component registers
no network, subnet, router, Cloud NAT, private services access range, or connection. Keep the
subnet, network admission, and private services access connection ready for both resources.
Use plain strings for both paths and leave `existingCluster`, `existingDatabaseInstance`,
`existingNetwork` and `regionalNetwork` unset.

To transfer an existing network, use the stack that runs this component as the source and the stack that will own the network as the destination.
Keep `adoptedNetwork` unset until step 4, since enabling it drops the source declarations and can delete live network resources.

1. Before you change either stack, show that the component can take the network back.
   No live run has yet shown that the return procedure below works, so preview it and apply nothing.
   In a disposable stack that runs this component version with `adoptedNetwork` unset, add the return procedure's `transforms` callback with `import` set to the physical IDs from a source export, and run `pulumi preview`.
   Continue only if the preview lists every network child as an import of its recorded physical ID, with no create, replacement or deletion of a network child.
   Otherwise stop: the component cannot take the network back, so the transfer could not be reversed.

2. Export the source stack to record the original physical IDs.
   Use the component's `transforms` resource option to set `retainOnDelete` on every network resource it will stop registering.
   Run a preview and apply only if it shows no changes other than setting `retainOnDelete` on those registrations.
   If it shows any other change, apply or remove that change separately and preview again.
   Export the source stack again after applying.
   Verify that each affected registration has `retainOnDelete` set and keeps its original physical ID, even if the preview reports zero resource changes.

3. Declare the imports in the destination stack.
   Set `retainOnDelete: true` on each import declaration so reverting the declarations leaves the live resources in place.
   Run a preview.
   Apply only if the preview shows exactly those imports, with zero creates, updates, replacements, or deletions.
   If it shows other operations, correct the destination settings to match the live resources and preview again.
   After applying, confirm that a second preview shows zero resource changes.
   Export the destination stack and verify that each physical ID matches the source checkpoint.

4. After the retention and import checks pass, enable `adoptedNetwork` in the source stack and preview the release.
   Apply only if the network registrations leave with retention set, the cluster and Cloud SQL instance stay registered without changes, and the preview shows no other resource changes.
   Export both stacks after the apply.
   Check that the source no longer holds the transferred registrations and that the destination still holds every original physical ID.
   Run `pulumi preview --refresh` on the destination stack and confirm it succeeds with zero resource changes.

Keep `adoptedNetwork` set after the transfer and use a component version that supports it.
Unsetting the input on its own or downgrading to a version without it makes the component declare a new network and plan a cluster replacement.

To return ownership to the component, leave the destination declarations in place with `retainOnDelete` set and export the destination stack to record their physical IDs.
In one source update, unset `adoptedNetwork` and add a `transforms` callback to the component.
Use the original source export to match each returning network child by resource type and logical name.
Set its `import` option to the recorded physical ID and preserve its other options.
Apply only if the preview shows exactly those child imports and no other resource changes, including to the cluster and Cloud SQL instance.
Export the source stack and verify that each child has its original physical ID under the component.
Remove the temporary `import` options and confirm `pulumi preview --refresh` on the source succeeds with zero resource changes.
Then remove the destination declarations.
Apply the destination change only if its preview shows that the transferred registrations leave with retention set and shows no other resource changes.

`rbacSecurityGroup`, unset by default, a plain string, is the security group of Google Groups for
RBAC, `gke-security-groups@<domain>`. With it, the Autopilot cluster that the component makes
carries `authenticatorGroupsConfig.securityGroup` with that address, so a RoleBinding or a
ClusterRoleBinding whose `Group` subject names a Google group nested in that security group grants
that group's members ([Configure Google Groups for
RBAC](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/google-groups-rbac)). Without
it, the component sends the cluster no `authenticatorGroupsConfig`. Unsetting it on a cluster that
names a security group keeps that group: the provider's `authenticator_groups_config` is computed,
so a later apply leaves it, and no value of the input clears it. The component refuses it beside
`existingCluster` (above), since the program that makes that cluster sets its security group, and
refuses a value that is not `gke-security-groups@` followed by a lowercase domain name of two
labels or more, since GKE takes only the group named `gke-security-groups`:
`rbacSecurityGroup "<value>" must be gke-security-groups@ followed by a lowercase domain name of
two labels or more, such as gke-security-groups@example.com: GKE takes only the group named
gke-security-groups`. A seed in it is refused, as in every plain string input. Set on a stack whose
cluster exists, it updates that cluster in place: `pulumi-gcp` v10.1.0 bridges
`terraform-provider-google-beta` v8.6.0, whose `authenticator_groups_config` is not `ForceNew` and
is updated with one `UpdateCluster` call, the update that Google's page gives as
`gcloud container clusters update --security-group`. Google's page also says that a change of group
membership takes a few minutes to reach the cluster, and that the cluster caches a user's
credentials for about one hour.

### Cluster-only and sandbox deployments

`clusterOnly`, `false` by default, builds the cluster alone: the VPC, its subnetwork, the router,
Cloud NAT and the Autopilot cluster, and nothing else. It registers no private services access
range and no peering, no Cloud SQL instance, database or user, no generated password, no Secret
Manager grant, no Kubernetes provider and no Kubernetes object, so it requires a `gcp` provider
alone and no `random` one. Only `region`, `hostname`, `deletionProtection`, `regionalNetwork` and
`rbacSecurityGroup` come with it. `deletionProtection` guards the cluster, and `rbacSecurityGroup`
names its security group, as in the default mode. `regionalNetwork` shapes the network that
both modes build, but this mode always makes its own cluster on the subnetwork. So `true` changes
nothing, and the component refuses `false` as `regionalNetwork false leaves the cluster clusterOnly
builds no subnetwork: unset regionalNetwork`. It refuses every other input by name, as `<input>
configures Dispatch, which clusterOnly does not build: unset it, or unset clusterOnly`.
`existingCluster`, `existingDatabaseInstance`, `existingNetwork` and `adoptedNetwork` are among
them, since this mode always makes its own cluster on its own network and uses no database. So are `databaseName`,
`databaseUser` and `databasePassword`. It also refuses `tailnetAuthKey` and `tailnetIdentity` by
their own names. For example: `tailnetIdentity configures Dispatch, which clusterOnly does not
build: unset it, or unset clusterOnly`. `clusterName`, `kubeconfig` and `serviceAccountIssuer` carry the
cluster's own values; `url`, `databaseInstance`, `principal`, `agentToken`,
`serviceAccountSubject`, `serviceAccountUid`, `listenerServiceAccountUid`, `signInFrontendService`
and `signInFrontendClusterIp` are an explicit empty string, and `signInFrontendPort` is 0,
which is the same value in a preview and in an update. A stack already running Dispatch
cannot turn it on: such a
stack sets the inputs the mode refuses, so the update is refused before anything it would no
longer build is deleted.

With the tailnet group and `publicOrigin` unset the component is the sandbox: it builds its
network and its app as it always does, on its own cluster and database or on the ones
`existingCluster` and `existingDatabaseInstance` name, and no front door at all. The mode requires
`natsInCluster`, since the pods reach a tailnet NATS hub only through the front door's SOCKS5
proxy and no front door runs one here, and at least one `allowedNamespaces` entry, since the app's
NetworkPolicy is then its only ingress and a policy with no rule admits nobody; each missing one
is refused by name. It
refuses `frontDoorReplicas` and `frontDoorPdbMinAvailable`, which size and protect a front door it
does not build, and every sign-in input, since browser sign-in needs a redirect origin an OAuth
provider takes and an in-cluster `http://` address is not one. The `url` output and the app's
`DISPATCH_SERVER_URL` are then `http://<hostname>.<namespace>.svc.cluster.local:8766`, the app's
own ClusterIP Service, which terminates no TLS, so Dispatch is reached inside its own cluster
alone, by the pods of the namespaces `allowedNamespaces` names, with the agent tokens its API
takes. Its app gets no `DISPATCH_SIGNIN_*` setting, so nobody signs in through a browser and every
request that needs a person answers `401 NO_IDENTITY`, one carrying a `dsession` cookie minted
while a stack ran sign-in included: the deployment's own `DISPATCH_SIGNING_KEY` still verifies that
cookie for its thirty days, and no membership check is left behind it. A sandbox stack pins an
`envoyImage` built from a cybermonklabs/legion `main` commit at or after this change: `envoy-dispatch` in
an older image exits 1 when it is given no `DISPATCH_SIGNIN_*` setting, so the app's pods never
start.

### Public origins and browser identity

`publicOrigin`, unset by default, is Dispatch's canonical address where the deployment serves it from an entrance of its own, such as a Google load balancer, which the deployment builds.
It is an `https` origin written as a browser writes it: lowercase, no `:443`, no leading zero in
the port, and no path, user, query or fragment (a trailing slash is trimmed). It is the `url` output
and the app's `DISPATCH_SERVER_URL`. With Google sign-in its host must be one Google takes in a
[redirect URI](https://developers.google.com/identity/protocols/oauth2/web-server), and the Google
client lists `<publicOrigin>/auth/callback`.
Without the tailnet group the component builds what the sandbox builds, requires `natsInCluster`,
and refuses `frontDoorReplicas` and `frontDoorPdbMinAvailable`. It still takes the sign-in group and
`signInWorkspaceDomains`.
`allowedNamespaces` is optional there: the entrance forwards to the app's Service `<hostname>` on port 8766, or straight to the app's pods, labelled `app=<hostname>`, through a network endpoint group of that Service.

Beside the tailnet group, `publicOrigin` is the canonical address too, and the front door's name, `https://<hostname>.<tailnetDnsName>`, is a served address, the first entry of `DISPATCH_SERVED_ORIGINS`.
Dispatch then serves both addresses. The move from one address to the other, and the step that unprotects the Tailscale Service before the last apply, are in [More than one address](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#more-than-one-address).
No object of the front door reads Dispatch's address, so each one renders as it does without `publicOrigin`, and no front-door pod restarts.
The load balancer that serves `publicOrigin` there, its backend and the policy that admits it are the deployment's own.
So `loadBalancerSourceRanges` and `networkEndpointGroupName` are refused beside the tailnet group, each naming itself, and so is `iapAudience` (below).
With the sign-in group the Google client lists the front door's callback, `https://<hostname>.<tailnetDnsName>/auth/callback`, beside `<publicOrigin>/auth/callback`, since a sign-in at either address comes back to that address.

`servedOrigins` and `formerOrigins`, unset by default, list Dispatch's other addresses.
Dispatch serves a list of addresses, and the first is the canonical one: `publicOrigin` where it is set, else the front door's name, else, in the sandbox, the app's own Service.
The `url` output is that canonical address, and so is the app's `DISPATCH_SERVER_URL`.
Each entry of the two lists is an origin written as a browser writes it, `http` or `https` (a trailing slash is trimmed), since Dispatch compares the `Origin` a browser sends with it as a string.
With the sign-in group, each `servedOrigins` entry must also be `https`, as `publicOrigin` must, and its host one Google takes in a redirect URI.

`servedOrigins` lists the other addresses Dispatch serves.
It renders `DISPATCH_SERVED_ORIGINS` right after `DISPATCH_SERVER_URL`, the entries comma-joined in the order given, after the front door's name where that is served too.
A request whose `Host` names one of them is answered as that address: a browser write from a page there passes the origin check, the Google sign-in comes back to `<address>/auth/callback`, and a signed agent request may name it.
The session cookie there is the canonical address's cookie, host-only on that host.
A link at one is a reference.

`formerOrigins` lists the addresses Dispatch served before and serves no more.
It renders `DISPATCH_FORMER_ORIGINS` right after `DISPATCH_SERVED_ORIGINS`, or right after `DISPATCH_SERVER_URL` where that renders none.
A link written at one is still a reference, so it keeps its target.
A request at one is not served: `/auth/start` and `/auth/callback` answer 404, every write that carries a session cookie or an Identity-Aware Proxy assertion answers 403 `invalid request origin`, and a proof that names it is refused.
So a former address passes no cookie check, no sign-in and no proof check, and the Google client lists no callback of it.

No two of the canonical address, the front door's name, `servedOrigins` and `formerOrigins` share a host, compared by name at any port, as Dispatch compares them when it starts.
Dispatch refuses to start on each such pair, and on an entry spelt otherwise, so the component refuses each of them first, naming the input it resolves later, and renders no pod with a setting that stops it.
Each list is refused beside `clusterOnly`, as every input that configures Dispatch is, and an entry that holds an nkey seed is refused without echoing it.
With both unset, and no `publicOrigin` beside the front door, the component renders exactly what it rendered before they existed.
An `envoyImage` whose `envoy-dispatch` predates the two settings ignores them, and serves its canonical address alone.

`trustedProxyRanges`, unset by default, lists the proxies whose `X-Forwarded-For` Dispatch trusts, such as an internal Application Load Balancer's proxy-only subnet.
It renders `DISPATCH_TRUSTED_PROXY_RANGES` on the app's container, the entries comma-joined in the order given, after `DISPATCH_SERVER_URL` and any served or former origin lists.
For a request whose connection comes from inside a listed range, Dispatch takes the client address that the proxy appended, the second entry from the right of the one `X-Forwarded-For` line, and an IPv6 client by its /64.
That address keys the broker token's introspection limit and is the `address` of the request's log line.
A request from such a proxy whose header the proxy could not have written is answered `400 FORWARDED_FOR_INVALID` (see [`DISPATCH_TRUSTED_PROXY_RANGES`](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/#dispatch_trusted_proxy_ranges)).
Every other connection keeps the rightmost entry.
Each entry is a CIDR written as the network it names (`10.0.0.0/8`, not `10.0.0.1/8`), with a prefix longer than `/0`, as Dispatch refuses to start on any other.
An IPv4-mapped IPv6 prefix (`::ffff:10.129.0.0/119`) is refused too: Dispatch reads each peer's address as the IPv4 address it holds, so no peer is ever inside one; write it as an IPv4 prefix.
A range of `/0` (`0.0.0.0/0` or `::/0`) would trust every peer's `X-Forwarded-For`, so any caller would pick its own address.
Each refusal names `trustedProxyRanges` and the entry's index, and `clusterOnly` refuses the input.
Unset, it renders nothing, and Dispatch trusts no proxy.
An `envoyImage` whose `envoy-dispatch` predates the setting ignores it.

`conversationFrameOrigins`, unset by default, lists the sites that may frame an issue's conversation page (`/issues/<key>/conversation`), such as a dashboard that shows that page in a panel.
It renders `DISPATCH_CONVERSATION_FRAME_ORIGINS` on the app's container, the entries comma-joined in the order given with one trailing slash trimmed, in every mode that runs the app, right after `DISPATCH_TRUSTED_PROXY_RANGES`, or after the last of Dispatch's address settings where no range renders.
That page's `Content-Security-Policy` then holds `frame-ancestors` with these origins alone, and it sends no `X-Frame-Options`, and every other page answers `frame-ancestors 'none'` and `X-Frame-Options: DENY` whatever the input holds (the `DISPATCH_CONVERSATION_FRAME_ORIGINS` row of `packages/envoy/cmd/dispatch/settings_server.go`).
Each entry is an `https` origin written as a browser writes it, on a host of none of Dispatch's own addresses (the canonical address, the front door's name, `servedOrigins` and `formerOrigins`, compared by name at any port), as Dispatch refuses to start on any other.
Each refusal names `conversationFrameOrigins` and the entry's index, and `clusterOnly` refuses the input.
Unset, it renders nothing, and the conversation page refuses every frame, as every other page does.
An `envoyImage` whose `envoy-dispatch` predates the enforced policy leaves that page open to every frame then.
An `envoyImage` whose `envoy-dispatch` predates the setting ignores it, and sends no frame protection on any page.

`loadBalancerSourceRanges` and `networkEndpointGroupName`, unset by default, describe the entrance that serves `publicOrigin` without the tailnet group, and each needs `publicOrigin`.
Beside the tailnet group or in the sandbox each is refused,
naming it. `loadBalancerSourceRanges` is the CIDRs the entrance reaches the app's pods from, which
the component renders as `ipBlock` peers on port 8766 in the app's own NetworkPolicy, beside the
`allowedNamespaces` peers, so one policy selects the Dispatch pods; for a Google load balancer they
are its proxies' and health checks' ranges, `35.191.0.0/16` and `130.211.0.0/22`. Each is a CIDR
written as the network it names (`130.211.0.0/22`, not `130.211.1.2/22`). Unset, the app's policy
admits the `allowedNamespaces` alone, none when it names none, and a deployment admits its entrance
with a NetworkPolicy of its own, since policies add up. `networkEndpointGroupName` names the
[standalone network endpoint group](https://cloud.google.com/kubernetes-engine/docs/how-to/standalone-neg)
GKE makes for the app's Service on 8766, which the load balancer takes as its backend: the Service
carries `cloud.google.com/neg: {"exposed_ports":{"8766":{"name":"<name>"}},"zones":["*"]}`. The
`zones` wildcard has GKE pre-provision the group, empty until a pod runs there, in every zone of the
cluster's region, so the load balancer's backend service can name the group in each zone; without
it GKE makes the group only in zones that have nodes, and a backend naming another zone's group
names one that does not exist. Pre-provisioning needs GKE 1.36.2-gke.3104000 or later and is a
Preview feature; each empty group counts against the project's regional quota for network endpoint
groups. The name is a Compute Engine resource name, a lowercase letter, then up to 62 lowercase
letters, digits or hyphens, the last not a hyphen. With both unset, the component renders what it
rendered before they existed.

`iapAudience`, unset by default, turns on the IAP door: a browser reaches Dispatch through
[Identity-Aware Proxy](https://cloud.google.com/iap/docs/signed-headers-howto) on the
deployment's load balancer, and Dispatch names the person from the signed header IAP adds to
each request it lets through, `x-goog-iap-jwt-assertion`, which Dispatch verifies itself. It is the
audience that header's token carries for a backend service,
`/projects/<project number>/global/backendServices/<backend service id>`, both numbers, and may
come from another resource or stack, such as one built from the backend service's own id; once it
resolves, a value of any other form is refused naming `iapAudience`, and one holding an nkey seed
is refused without echoing it. It needs `publicOrigin`, the origin that load balancer serves, and
`signInDomain`, the Workspace domain whose accounts may use Dispatch, which Dispatch holds the
token's `hd` claim to.
The component refuses it beside the tailnet inputs, since the front door would serve Dispatch at its tailnet name too, where no request carries IAP's signed header.
It refuses `signInClientId`, `signInClientSecret`, `signInClientSecretName`,
`signInClientSecretKey` and `signInWorkspaceDomains`, since IAP signs a
person in and a browser reaches Dispatch through it alone. It renders `DISPATCH_IDENTITY=iap`,
`DISPATCH_IAP_AUDIENCE=<iapAudience>` and `DISPATCH_SIGNIN_DOMAIN=<signInDomain>` on the app's
container, in the place the sign-in variables hold, right before `DISPATCH_SERVER_URL`, and no
other `DISPATCH_SIGNIN_*` variable; the Secret
holds no client secret. Its `envoyImage` must be built from a cybermonklabs/legion `main` commit
whose `envoy-dispatch` takes `DISPATCH_IDENTITY=iap`: an older one refuses that identity mode at
boot, so the app's pods never start. With `iapAudience` unset none of the three variables
renders, and Dispatch keeps its default identity.

IAP guards only the requests that come through the load balancer. The pods of `allowedNamespaces`,
and the addresses of `loadBalancerSourceRanges`, reach the app's Service on 8766 directly, without
passing IAP, since the app's NetworkPolicy admits them there. So behind the IAP door a person's
identity is only as strong as Dispatch's own check of `x-goog-iap-jwt-assertion`: every request
without a header IAP signed for `iapAudience` is refused by that check, and nothing in front of the
app refuses it first. Keep `allowedNamespaces` to the namespaces whose pods call Dispatch, and
`loadBalancerSourceRanges` to the load balancer's own ranges; a `/0` range is refused.

The component refuses `outsideOrigin`, `signInOutside` and `signInPasskey`; remove them from
existing stacks.

`signInWorkspaceDomains`, unset by default, lists the other domains the Google Workspace owns
beside `signInDomain`. It renders `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` on the app's container, the
entries comma-joined in the order given, right after `DISPATCH_SIGNIN_DOMAIN`. `envoy-dispatch`
reads none of it, and its `config check` and `migrate` commands accept it. The setting belongs to
Google sign-in, so the input needs the sign-in group, though it is not in that group. It is
refused without that group, with the clause naming each sign-in input still unset; the sandbox
and `iapAudience` refuse it by name. Each entry must be, once trimmed of surrounding whitespace,
lowercase, taken by IDNA lookup, written in Unicode
(`bücher.example`) or as its A-labels (`xn--bcher-kva.example`), and then a DNS name of two labels
or more, each of at most 63 characters, at most 253 characters in all
(`packages/envoy/cmd/dispatch/testdata/signin-domain-vectors.json` lists entries the rule takes
and refuses). The entries render trimmed. An empty entry, or any other, is refused naming its
index. With it unset the component renders exactly what it rendered before it existed. An
`envoyImage` whose `envoy-dispatch` predates the setting ignores it.

### Sign-in frontend for staging test persons

`signInFrontend`, unset by default, renders a second Deployment that signs people in through an
OpenID Connect issuer of its own, for a staging deployment's test persons.
It is for staging alone: every login the issuer issues in the group it names signs in to Dispatch
as a person, with the same event store, the same people store and the same signing keys as the
deployment's ordinary frontend.
Never set it on a production deployment.

`signInFrontend.stagingOnly` must be `true`, and the component refuses the input otherwise.
The input also needs `roles` with an api entry, and it is refused beside `iapAudience`, where
Identity-Aware Proxy already signs every person in, and under `clusterOnly`.

The frontend's pod is the api entry's pod: the same image, command, resources, volumes, init
containers, service account and probes, and the environment the component renders for the api
entry, with these changes.
A setting that a stack adds to the api entry's Deployment, for example with a transform, is not in
the frontend's environment.
`DISPATCH_SIGNIN_CLIENT_SECRET`, `DISPATCH_SIGNIN_ISSUER`, `DISPATCH_SIGNIN_CLIENT_ID` and
`DISPATCH_SIGNIN_GROUP` take the place of the api entry's Google sign-in block, so
`DISPATCH_SIGNIN_DOMAIN` and `DISPATCH_SIGNIN_WORKSPACE_DOMAINS` are not rendered.
`DISPATCH_SERVED_ORIGINS` is the frontend's own origin alone.
`DISPATCH_ROLES` is `api`.
No `DISPATCH_COMMAND_BAR_MODEL_*` and no `DISPATCH_DECISION_MODEL*` setting is rendered, so the
frontend runs no command bar and no change planner.
The change planner claims the command-bar run of any person and confirms that person's sign-in
with its own process's issuer.
At the frontend that issuer is the frontend's, which refuses a Google refresh token, and the
refusal ends every session of the person.
A stack that adds those settings to the frontend's Deployment, for example with a transform,
turns that path on again: keep them off the frontend.
`DISPATCH_SERVER_URL` stays the deployment's canonical address, so a link the frontend writes
points at the ordinary frontend.
A browser write that carries a session cookie and whose `Origin` header is the canonical origin is
refused at the frontend: for a request to the frontend's host, Dispatch compares the `Origin`
header with the frontend's own origin, not with the canonical origin.

A session cookie the frontend writes is host-only at the frontend's origin, so a browser sends it
to the frontend alone.
Dispatch accepts that cookie at the ordinary frontend too, while the session lives and the test
person's membership was confirmed less than an hour before, by either frontend.
The frontend confirms the membership again at its issuer when it finds it an hour old, so the
ordinary frontend can accept the cookie for longer than an hour.
When a process of the ordinary deployment finds the membership an hour old, it ends the test
person's sign-in at both frontends, since that sign-in recorded no Google account to confirm.
This harms test persons alone, who then sign in again at the frontend, as long as the issuer never
gives a login in the group the email address of a real person of the deployment.

If the issuer does give a login in the group a real person's email address, the frontend signs
that login in as the real person.
It stores the issuer's refresh token in place of the person's Google refresh token, marks the
membership confirmed, and ends none of the person's sessions.
Within an hour the ordinary frontend sends that token to Google, which refuses it, and every
session of the person ends.
No input of the component prevents this: the issuer's operator must keep self-registration off,
put no new user in the group by default, and build `cognito:username` from an attribute that no
user can change.

A real person's session cookie presented at the frontend makes the frontend confirm that person's
membership with the frontend's issuer once the confirmation is an hour old.
The frontend then sends the person's Google refresh token to that issuer, which refuses it, and
the refusal ends every session of the person.
A browser never sends that cookie to the frontend, since the cookie is host-only at the ordinary
frontend's origin.
The NetworkPolicy admits only the namespaces in `signInFrontend.allowNamespaces`, so only a client
in those namespaces that holds the cookie can do this.
The frontend also serves the whole API, not only sign-in: it accepts every bearer credential the
ordinary frontend accepts, from those namespaces, without the front door.
Keep `signInFrontend.allowNamespaces` narrow.

`signInFrontend.issuer` must be an https URL with a host and no user, query or fragment.
The component refuses Google's issuer `accounts.google.com`, every host under `googleapis.com`,
which are Google's workload issuers, and the host of any `oidcIssuer` entry, of `agentSecretsUrl`
and of `brokerUrl`.
Those issuers name agents, pods, service accounts and brokers, and none of them may sign in as a
person.
`signInFrontend.group` is the group the issuer's tokens must name; Dispatch's group rule accepts
any email address in that group, so the issuer alone decides who can sign in.
Dispatch reads the claims of Amazon Cognito's ID token, so the issuer's ID tokens must carry them:
`cognito:groups`, a list of group names that holds the group; `identities`, a list of objects
whose `providerName` names an identity provider; and `cognito:username`, one of those provider
names, an underscore and the person's email address, which becomes the person's login.
A refreshed ID token must carry them too: each confirmation reads them again, and ends the
sign-in when they no longer name the same address in the group.
The issuer must return an ID token with each refresh: without one, Dispatch keeps the sign-in but
refuses each request of the person until the person signs in again.
A Keycloak realm issues none of these claims by default, so its client needs a claim mapper for
each, and every login is refused until it has them.
The mapper of `cognito:username` decides which email address signs in: build it from an attribute
that no user can change.

Give the client's secret with `signInFrontend.clientSecret`, which the component writes to its own
Secret `<hostname>-dispatch` under the key `DISPATCH_SIGNIN_FRONTEND_CLIENT_SECRET`, or name an
existing Secret with `signInFrontend.clientSecretName` and `signInFrontend.clientSecretKey`.
Exactly one of the two is required, and the named Secret may not be the component's own.

`signInFrontend.origin` is the frontend's https origin, and the issuer's client takes
`<origin>/auth/callback` as its redirect URI.
Its host must be a host of no other address of Dispatch's: the front door's, `publicOrigin`'s, a
`servedOrigins` entry's or a `formerOrigins` entry's.

The Dispatch server serves plain HTTP, so a container named `tls` in each pod terminates TLS for
the origin.
It runs the image `signInFrontend.tlsImage`, a ghostunnel image pinned by digest, listens on port
8443 and forwards to `127.0.0.1:8766`, the port Dispatch listens on in the same pod.
It serves `tls.crt` and `tls.key` from the `kubernetes.io/tls` Secret
`signInFrontend.tlsSecretName`, such as the Secret of a cert-manager Certificate, mounted read-only
at `/var/run/secrets/signin-frontend-tls`, and reads both files again every five minutes, so a
renewed certificate is served without a roll.
Its status server answers on port 8444, which is its readiness probe.
It runs as a non-root user with a read-only root filesystem, no privilege escalation and every
capability dropped.

A ClusterIP Service named `signInFrontend.name` maps port 443 to the container's 8443, and a
NetworkPolicy admits port 8443 from the namespaces in `signInFrontend.allowNamespaces` alone.
The frontend gets no Ingress, no Gateway route, no load balancer and no disruption budget, so it
is reached from inside the cluster only.
`signInFrontend.replicas` is 1 unless set.
The outputs `signInFrontendService`, `signInFrontendPort` and `signInFrontendClusterIp` name the
Service, its port and its cluster IP; they are the empty string and 0 when the input is unset.

Where `connectionBudget` is set, it needs `connectionBudget.roles.<signInFrontend.name>`, as it
needs a budget for each role entry, and `connectionBudget.previousReplicas` takes the frontend's
name as a key.
The frontend's demand is the api role's demand, and it runs no migrate Job.

### PostgreSQL version and extension

`databaseVersion` defaults to `POSTGRES_18`; envoy-infra v2.9.1 and every release before this
change defaulted to `POSTGRES_16`. A stack that leaves `databaseVersion` unset is upgraded in place
from its current major version to PostgreSQL 18 at its first `pulumi up` after its `envoy-infra`
pin moves to a release that carries this default: the first `envoy-infra-v*` tag cut from a `main`
commit that contains sjawhar/legion#2364. That is a Cloud SQL major-version upgrade: Cloud SQL
makes the instance unavailable while it performs the upgrade, so Dispatch is down for that time,
and the upgrade cannot be reversed in place. Cloud SQL makes a pre-upgrade backup immediately
before it starts, and the way back to the earlier version is restoring that backup to a new
instance running it ([Upgrade the database major version
in-place](https://cloud.google.com/sql/docs/postgres/upgrade-major-db-version-inplace)).
Dispatch needs `POSTGRES_17` or later:
Cloud SQL offers no `cloudsql.enable_pg_textsearch` on `POSTGRES_16`,
so an instance on it cannot take the flag the component declares
(A cluster and a database instance the component does not make).
The component refuses a `databaseVersion` that is not `POSTGRES_17` or later by name before it
registers a resource.
A stack that sets `databaseVersion: POSTGRES_16` moves it to `POSTGRES_17`
or later, a major-version upgrade as above, before it moves the pin.

The component declares the Tailscale Service itself, so no input names it and a consumer has one
thing to apply: `svc:<hostname>`, the name the certificate and the URL carry, with its one port
`tcp:443`, no tags, and a comment naming the tailnet name it serves,
`<hostname>.<tailnetDnsName>`. What a consumer passes instead is a `tailscale` provider, which
the component requires wherever it builds the front door — every deployment but the sandbox and
`clusterOnly`, neither of which builds one — and the tailnet that provider is configured for is
the tailnet the Service is declared in. The Service is parented on the component, not on the
cluster, and its `protect` follows `deletionProtection`, the input that already guards the
component's own cluster and database, rather than being fixed: a child's explicit `Protect`
overrides what it would inherit, so a fixed one could be changed only by a resource transform on
the component (`transforms`, or `register_resource_transform` in Python; see
Providers and transformations) or by a state edit, and a consumer that unprotects a Dispatch unprotects the Service with it.
The Serve ConfigMap `<hostname>-serve` and the front door's Deployment are both registered after
it, so on a fresh stack no pod advertises the Service before it exists: a node that advertises a
Service before it exists is not approved when the Service appears.

**The component adopts a Service that already exists under that name.** The Tailscale provider's
create is an upsert (`VIPServices().CreateOrUpdate`, a `PUT` of the Service), so a first apply
does not fail on a live `svc:<hostname>`: it takes the Service over and overwrites its comment
and its ports with the component's. It sends no tags: the provider's `tags` defaults to the
empty set, and its client leaves an empty list out of the request (`tags,omitempty` in
tailscale-client-go-v2 v2.9.0). Tailscale's API reference does not say whether a `PUT` without
`tags` keeps the tags a live Service already carries; the component's state records none either
way. A stack that declared that Service itself must therefore hand it over before the apply that
moves the pin, with `retainOnDelete: true` on its own declaration rather than a state edit
(Moving a stack that declares the Service itself); removing the declaration without that, while the component's own Service is in the same
apply, deletes the Service the component has just adopted, and readers lose
`<hostname>.<tailnetDnsName>`.

**The Service requests no tags.** Tailscale refuses a Service whose requested tags the OAuth
client creating it may not set (`requested tags ... are invalid or not permitted`), so a
consumer whose `services` client may set no tags could not create a Service that requested any.
The component's `tags` input is unchanged and still reaches the front door's nodes, which is
where it is needed: the nodes' own tag is what the tailnet policy's auto-approval names.

The tailnet policy is still the operator's. The Service's hosts are approved there, so give
`tags` an auto-approval for `svc:<hostname>` before an apply creates the front door's pods; that
auto-approval only lets those nodes host the Service, and gives no client access. A Tailscale
Service is a grant destination of its own
([Tailscale Services](https://tailscale.com/kb/1552/tailscale-services),
"Configure Service access"), so the tailnet policy also needs a grant that reaches it for every
client of Dispatch: one with `dst: ["svc:<hostname>"]` and `ip: ["443"]`. A grant whose `dst`
names `tags` does not reach a Service the component creates, which carries none, so name the
Service in the grant for an adopted Service too.

`frontDoorToolsImage`, one of the tailnet group and pinned by digest like the other three
images, is the image the front door's `cert-publish` container runs on. Its scripts call
`/bin/sh`, `curl`, `openssl` 3, `base64`, GNU `date`, `sed`, `grep` and `tr`, so the image must
carry them all; the envoy image does, and the Tailscale image, which is busybox with neither
`curl` nor `openssl`, does not. It is an input of its own rather than `envoyImage` so a release
of the app's image never rolls the front door: pin the envoy image here at a digest that moves
only on purpose. The container runs as uid 999, the envoy image's `envoy` user, which every
container of a front-door pod shares, since tailscaled writes its certificate cache readable by
its own uid alone.

`databaseTier`, `db-custom-4-15360` (4 vCPU and 15 GB) by default, is sized by connections.
Cloud SQL's default `max_connections` follows the instance's memory, and from 15 to under 30 GB it is 500 ([Configure database flags](https://cloud.google.com/sql/docs/postgres/flags), `max_connections`).
An app pod running all roles at their default pool sizes opens up to `ConnectionsPerProcess` connections (142), among them a shared pool of 42 (`store.sharedPoolSize` less `store.IndexBuildConnections`), which the server divides into a request pool of 4 (`store.requestPartSize`) and a system pool of 38, the background index builds' pool of 6 (`store.IndexBuildConnections`), which holds the sessions and lock watches of the owed and search index builds and the session of the meaning graph pass, the document checks' pool of 3 (`store.DocumentChecksPoolSize`), the delivery relay's pool of 4 (`store.relayPoolSize`), two GitHub GraphQL lanes of 4, `LeasePoolSize` lease connections (52), a health retirement allowance of 1, dedicated Postgres listener connections and the direct HNSW freeze connection.
An entry's `poolSizes.shared` is 48 by default (`store.sharedPoolSize`), whatever its roles.
An entry whose roles include `worker` counts the background index builds' pool in that size, set or not: its shared pool is the size less `store.IndexBuildConnections`, and the component, like `envoy-dispatch`, refuses a size below 11 there.
An entry whose roles leave out `worker` opens no background index builds' pool, its shared pool is that size, and the floor of the size is 5: 2 for the request pool and 3 for the system pool.
The listener and front door open none.
With `roles`, each entry counts only its roles' pools and dedicated connections at their configured sizes.
Use the fixed replica count or the autoscaler's maximum as the pod count for each entry.
For a rolling update, count that many new pods, the entry's `maxSurge` pods (one by default), and as many terminating pods as the larger of that count and the count an apply lowers it from.
Count the new pods of an autoscaled entry at the larger of the two as well: its autoscaler changes only after the roll, which so runs under the old maximum.
For `Recreate`, including under `replaceUnderHold`, count only the pods, as many as the larger of the same two counts.
Multiply each entry's peak pod count by its per-pod demand and add the results.
With `migrateStep`, count two more pods in the entry that runs `api`: the migrate Job, and the one that an interrupted apply can leave beside it, each run that entry's pod beside the entry's pods, at the same per-pod demand; without `roles`, that demand is `ConnectionsPerProcess`.
Choose a `databaseTier` whose `max_connections`, less PostgreSQL's three superuser-reserved slots,
can fit that total and the connections used by any other clients.
On an instance that `existingDatabaseInstance` names, every Dispatch and every other program on
the instance share its `max_connections`, and the component cannot set the tier there: the
program that owns the instance sizes it for all of them, each Dispatch's total, counted as above,
added to the rest.
The previous default was `db-custom-1-3840` (3.75 GB, 100 connections), whose one vCPU served
every query. A deployment that left `databaseTier` unset moves to the new default on its next
update; one whose instance runs another tier, set by hand, sets `databaseTier` to that tier so the
update does not resize it.

The component creates the instance in the `ENTERPRISE` edition. The provider's default for PostgreSQL 16
and later is `ENTERPRISE_PLUS`, which refuses a custom machine type such as `db-custom-4-15360`.

`databaseAvailabilityType` is the Cloud SQL instance's availability type: `ZONAL`, the default and
the instance's value before the input existed, keeps it in one zone, and `REGIONAL` keeps a
standby in a second zone that Cloud SQL fails over to. Any other value is refused by name before
the component registers a resource. Switching changes the instance in place, since the bridged
Terraform provider declares `settings.availability_type` without ForceNew
(`terraform-provider-google-beta` v8.6.0, which pulumi-gcp v10.1.0 bridges,
`google-beta/services/sql/resource_sql_database_instance.go:449-462`): Cloud SQL restarts the
instance once, which is a brief database outage, and the change cannot be stopped once started.
`REGIONAL` roughly doubles the instance's cost, since Cloud SQL bills the standby's CPU, memory
and storage as well ([Cloud SQL pricing](https://cloud.google.com/sql/pricing)).

`databaseWaitsFor`, unset by default, is a value of the resource whose update the Cloud SQL
instance's must follow, so that a step of the consumer's own — deleting the old tailnet device
before the front door comes back, for instance — runs before the instance restarts. The component
never reads the value and the value reaches no resource: only the resources it came from are
used, which is what the instance's `dependsOn` takes off it. It is refused once it resolves when
it holds an nkey seed, naming the input and never echoing the value, and `clusterOnly` refuses it
by name with every other input that configures Dispatch. Use `databaseWaitsFor` to order the
instance after a resource in the consumer's stack. A consumer's `pulumi.DependsOn` option on
the component applies to the component itself.
[`TestConstructOrdersTheDatabaseInstanceAfterDatabaseWaitsFor`](../gcp/dispatch_construct_test.go)
checks that setting `databaseWaitsFor` adds the resource to the instance's dependencies and
keeps it out of the instance's property dependencies. With the input unset, the test checks
that the instance has no dependency on that resource.

`databaseName` and `databaseUser`, `dispatch` by default, are the database and the login that
`DATABASE_URL` names on an instance that `existingDatabaseInstance` names. Each is a plain string
and a Postgres identifier: a lowercase letter, then lowercase letters, digits and underscores, at
most 63 characters, which `DATABASE_URL` carries as written. The component refuses any other value
by name before it registers a resource, as `<input> "<value>" must be a Postgres identifier: a
lowercase letter, then lowercase letters, digits and underscores, at most 63 characters`. The
component registers neither on that instance: the program that owns the instance makes the
database and the login, and these two inputs name them. Changing either on a running stack points
Dispatch at that other database or login on its next roll, and deletes nothing.
`databaseUser` cannot be `dispatch_app`, `dispatch_open`, `dispatch_row_limited` or
`dispatch_reader`: Dispatch's migrations use these roles, and the login that owns the tables is none
of them.

Without `existingDatabaseInstance` the component refuses both inputs, set at all, the name
`dispatch` included. Its own instance holds Dispatch's tables in the database `dispatch`, owned by
the login `dispatch`. Another name there would replace the Database with an empty one, or the User
with one that owns no table, while `DATABASE_URL` moved the pods onto it in the same update, and no
apply can carry the tables across. The refusals are `databaseName names the database on the
instance existingDatabaseInstance names; the instance the component makes holds Dispatch's tables
in the database dispatch, which another name would replace with an empty database: set
existingDatabaseInstance, or unset databaseName` and `databaseUser names the login on the instance
existingDatabaseInstance names; the instance the component makes holds the login dispatch, which
owns Dispatch's tables and which another name would replace with a login that owns none: set
existingDatabaseInstance, or unset databaseUser`.

`databasePassword`, unset by default, is a secret Pulumi input: the password of `databaseUser` on
the instance `existingDatabaseInstance` names, which `DATABASE_URL` then carries in place of the
generated one. The component refuses it without `existingDatabaseInstance`, since the login on the
instance the component makes holds the generated password. `DATABASE_URL` carries it escaped as a
URL's userinfo, so any character is safe: pgx's parse, the one envoy-dispatch reads `DATABASE_URL`
with, gives it back as it was given. Once it resolves, the component refuses a blank value and one
that holds an nkey seed,
naming the input and never echoing the value. `clusterOnly` refuses all three inputs by name.

### Database roles on an instance of your own

A Dispatch release that holds the migration `20261225163000_request_roles` needs the roles `dispatch_app` and `dispatch_row_limited`.
One that holds the migration `20261229080400_open_role` also needs `dispatch_open`.
Where `databaseUser` holds `CREATEROLE`, each migration makes the role that is missing; where it doesn't, the start stops at that migration.
When `databaseUser` on an `existingDatabaseInstance` lacks `CREATEROLE`, a database administrator must provision `dispatch_app`, `dispatch_open`, `dispatch_row_limited` and the read role `dispatch_reader`, and grant `SET` membership in `dispatch_app` and `dispatch_open`, before the migration Job or first server startup (connected to `databaseName` with psql variable `dispatch_service` set to `databaseUser`):

```sql
BEGIN;
SET LOCAL search_path = pg_catalog, pg_temp;
SELECT format('CREATE ROLE %I NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS %s', role_name, inheritance)
FROM (VALUES ('dispatch_app', 'NOINHERIT'), ('dispatch_open', 'NOINHERIT'), ('dispatch_row_limited', 'INHERIT'), ('dispatch_reader', 'INHERIT')) AS roles (role_name, inheritance)
WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = role_name) \gexec
SELECT format('GRANT %I TO %I WITH SET TRUE, INHERIT FALSE', role_name, :'dispatch_service')
FROM (VALUES ('dispatch_app'), ('dispatch_open')) AS request_roles (role_name)
WHERE NOT pg_has_role(:'dispatch_service', role_name, 'SET') \gexec
COMMIT;
```

Keep the `SET LOCAL` line: without it, a function `format` that another login made in the schema `public` would choose the statements that the administrator runs.

`dispatch_open` sees every row by design, so grant it to `databaseUser` and to no other login.

Before running that SQL on a server that already has `dispatch_app`, `dispatch_open` or `dispatch_row_limited`, inspect its attributes (none of them may log in), memberships, `public` schema ownership and `CREATE` grants (including any legacy `PUBLIC` `CREATE` grant on `public`), and `TRUNCATE`, `TRIGGER` or `REFERENCES` grants on row-secured tables: row security does not hold a role with any of those, and the migrations do not check for them.
Each start of Dispatch checks `dispatch_app` and `dispatch_open`, and not `dispatch_row_limited`, for what lets a role pass the row policies.
While row security is off and nobody is limited, a server that finds a fault in one of the two logs it, and runs its requests as the tables' owner until it starts again.
Otherwise it refuses to start.

**The database's own settings.** From the release that holds the migration `20261230125920_one_process_maintenance` on, the migrations set a default of the database `databaseName` (`ALTER DATABASE … SET`), which needs the owner's rights.
So `databaseUser` must own that database, or be a member of the role that owns it with `INHERIT`: on Cloud SQL, `cloudsqlsuperuser` owns a database made through the API, and a login made through the API is its member.
A `databaseUser` with neither stops the migration Job at that migration with `must be owner of database`, or, with `migrateStep` off, each new server's start.

**More than one Dispatch database on an instance.** `dispatch_app` and `dispatch_open` belong to the whole instance, and each Dispatch database grants them that database's tables.
PostgreSQL lets every login connect to every database until `PUBLIC` loses `CONNECT`.
So the login of one Dispatch could connect to another's database, take one of these roles there and read and write its rows.
Before a second Dispatch database on an instance holds these roles, let only its own logins connect to each of them, the read login and the export login included:

```sql
REVOKE CONNECT, TEMPORARY ON DATABASE <database> FROM PUBLIC;
GRANT CONNECT ON DATABASE <database> TO <service login>, <read login>, <export login>;
```

`REVOKE` stops new connections only.
So end the ones that any other login already holds to each of these databases (`pg_stat_activity` lists them, `pg_terminate_backend` ends one) before a second database holds these roles.

**A dump by a login that does not own the tables.** From the release that holds the migration `20261225194950_issue_row_security` on, the table `issues` has row security, and from the release that holds `20261229080407_content_policy_other` on, so does every table of content and every table that no request uses.
`pg_dump` switches row security off by default and then fails on the first such table, for example with `query would be affected by row-level security policy for table "issues"`.
Pass `--enable-row-security`.
While every project is public, the policies admit every row to such a login.
A dump by the tables' owner needs no option.

A login that inherits `dispatch_row_limited` alone and may not read `projects` and `project_privacy_preparations` gets `permission denied` on `going_request_sources`, `going_request_posts` and `going_events`, also while every project is public, because the policy of these three tables reads both.
So give such a login `SELECT` on the two.

While a project is private or is being made private, a dump login that inherits `dispatch_reader` or `dispatch_row_limited` also needs the role `dispatch_dump_reader`.
Without it the dump lacks every row of `going_request_sources` and `going_request_posts` and each row of `going_events` whose `name` is `item`, and `pg_dump` still ends with exit code 0.
No migration and no bootstrap makes the role, so a database administrator makes it and gives it to the dump login before anyone starts to make a project private:

```sql
CREATE ROLE dispatch_dump_reader NOLOGIN;
GRANT dispatch_dump_reader TO <dump login> WITH INHERIT TRUE;
```

The migration `20261229080403_role_for_build_step_two` lets `dispatch_dump_reader` run `dispatch_privacy_active()`, which answers whether a project is private or is being made private.
Only that function answers a login that sets `row_security = off`, since `projects` and `project_privacy_preparations` have row security too.
Where the role is made after that migration ran, the owner of the tables gives it the right:

```sql
GRANT EXECUTE ON FUNCTION public.dispatch_privacy_active() TO dispatch_dump_reader;
```

A dump login that inherits neither of the two roles needs no `dispatch_dump_reader` for its rows.

On AWS, the administrator bootstrap creates `dispatch_app`, `dispatch_open` and `dispatch_row_limited` where they are missing and lets `databaseUser` take the first two.
Apply the component version that makes these roles before moving `image` to a Dispatch release that needs them.
The bootstrap refuses a pre-existing `dispatch_app` or `dispatch_open` that holds, or can switch into a role that holds, `LOGIN`, `SUPERUSER`, `CREATEROLE`, `REPLICATION` or `BYPASSRLS`, rather than altering that role.
It grants each of the two with `SET TRUE, INHERIT FALSE` where the login cannot switch into it yet; a membership that already allows the switch stays as it is.

### Replicas and graceful shutdown

Without `roles`, `replicas` sets the app's pod count (1 by default).
`frontDoorReplicas` and `listenerReplicas` set those workloads' pod counts (2 and 1 by default).
The component refuses each count below 1 before it registers a resource.
Each Deployment takes its update strategy from its own count (`dispatchStrategyFor`, `packages/envoy/infra/gcp/dispatch.go`),
except when `replaceUnderHold` applies to the app or listener (`heldReplacement`, which `newDispatchKubernetes` in `packages/envoy/infra/gcp/dispatch_kube.go` calls).
The front door runs two by default, since with one pod every node drain, upgrade or scale-down that moves it takes Dispatch off the tailnet until its replacement is ready.
Raise `replicas` above 1 only on an envoy image that meets "Running more than one process" in `docs/site/src/content/docs/dispatch/server/processes.md` (below).
Raise `listenerReplicas` above 1 only on an envoy image whose listener does all of this
(dispatch://INFRA-6344/comment/93e9ef91-4bbd-4861-9068-1614cce244a4 lists items 4 to 7, as its points 1, 4, 2 and 3):

1. It holds a delivery lease (cybermonklabs/legion#2404).
   A standby pod is then ready and serves `/v1` and the webhooks while only the lease holder delivers, a stopping holder hands the lease over in about a second, and a killed holder's lease is taken over in about six.

2. Its session relays and its consumer deletes end with the pod's delivery term (cybermonklabs/legion#17818, which supersedes #6206).

3. Its relay restart keeps the session's consumer (cybermonklabs/legion#14818),
   a restart that still deletes the consumer stores the session's floor first (cybermonklabs/legion#16509),
   and the pod that takes over finishes a restart that a stop cut before its create (cybermonklabs/legion#17887).

4. After a take-over from a lost node, an idle session gets its next message in time and in order:
   the lost pod's pull requests deliver to the new holder (cybermonklabs/legion#17842, which adds "A lost pod's relay pull requests" to `packages/envoy/cmd/listener/README.md`).

5. A take-over that loses one answer of NATS still delivers within 15 seconds (cybermonklabs/legion#17757).

6. Every pod agrees on which projects are private after the private-projects bucket is lost:
   a listener holds back private frames over a missing bucket from its first read (cybermonklabs/legion#17741).
   Until then, of this component's inputs, only `streamsOperatorMade` (below), an input for a hub behind the NATS auth service, has the listener do so
   (`privateProjectsFor`, `packages/envoy/cmd/listener/private_projects.go`).
   Without it, a pod that starts after the loss reads no project as private, and a take-over by that pod relays the frames that the old pod held back.

7. The guard that keeps a role with its live holder sees every pod's failed renewals (cybermonklabs/legion#17896):
   `roleOwnSessionVerdict` (`packages/envoy/cmd/listener/role_holder.go`) reads the pod's own record and then the key `renewal.<durable>.<digest>` in `envoy_listener` that every pod of the machine writes
   (`RenewalFailedFor`, `packages/envoy/internal/store/role_renewal_shared.go`; `packages/envoy/cmd/listener/README.md`, "State the pods share").

This repository's listener meets 1, 5, 7 and the first two parts of 3 (#2404, #14818, #16509, #17757 and #17896).
The rest waits for open pull requests: item 2 for #17818, the last part of 3 for #17887, 4 for #17842 and 6 for #17741.
Until a released envoy image meets all seven, keep one replica per machine id in production.
For item 6 alone, a deployment behind the NATS auth service may set `streamsOperatorMade` in the meantime, once the hub holds every store that the listener and Dispatch need;
the input also has Dispatch's own container open its webhook redelivery bucket without creating or raising it ([NATS routing, replicas and consumers](#nats-routing-replicas-and-consumers)).
A pod that stops while it restarts a relay can leave that session without messages until its next registration
(`packages/envoy/cmd/listener/README.md`, "Two builds of the listener").

A staging deployment may run two pods on an image with the delivery lease, to measure the hand-over and the take-over
(dispatch://INFRA-4808/comment/9e1be2f5-6e82-4558-8b4e-9a49f6042943).
Such a deployment is open to the faults of the items it does not meet.
An image without the delivery lease runs a second pod that waits 135 seconds to bind the durable, exits, and restarts again and again
(`packages/envoy/infra/docs/nats-hub.md`, "The session listener").

With two or more pods, one is active and the others are Ready standbys when:

- The Deployment rolls with `maxSurge` 1 and `maxUnavailable` 0, so a new pod is Ready before an old one stops.
  The component gives the listener that strategy above one replica (`dispatchStrategyFor`, `packages/envoy/infra/gcp/dispatch.go`),
  unless `replaceUnderHold` applies, which recreates every pod at once (`heldReplacement`, `packages/envoy/infra/gcp/writer_hold.go`).

- `listenerPdbMinAvailable` is `listenerReplicas` less 1, so a node drain evicts one pod at a time.
  At `listenerReplicas` the budget refuses every eviction.

- The pods run on different nodes and spread over two zones or more:
  every Dispatch pod carries pod anti-affinity on `kubernetes.io/hostname` and a spread on `topology.kubernetes.io/zone` with `maxSkew` 1, `minDomains` 2 and `DoNotSchedule`
  (`dispatchSpread`, `packages/envoy/infra/gcp/dispatch_kube.go`).

- The listener's NATS user may read and write its machine's keys in the bucket `envoy_listener`:
  the lease, the hand-back and standby marks, the delivery ledger and the renewal records (`natsgrant.ListenerState`).
  It may also read and write every session's record in the bucket `envoy_last_seen` (`natsgrant.LastSeen`).
  The hub's renderer gives these grants to a static user, and the NATS auth service gives them to a pod behind it under a `dispatch` entry (`natsgrant.Dispatch`), since both read `natsgrant`;
  the envoy image does not (`packages/envoy/infra/docs/nats-hub.md`, "Updating a hub").
  Under a `dispatch-listener` entry the auth service's grant (`natsgrant.DispatchListener`) holds the same calls of both buckets but the create of `envoy_last_seen`.
  No session registers at this listener.
  A role claim sent to it refreshes the claimant's entry and its last-seen record.
  Deploy an auth service that gives the calls of `envoy_last_seen` before the listener: under an older one the listener logs `last-seen bucket refused by the NATS grant; keeping last-seen in process and retrying`, and each pod keeps its sessions' last-seen times in its own memory.
  A pod that starts before its user holds the grant logs `listener lease unavailable` once and delivers without a lease until it restarts.

`preStopSeconds` and `terminationGracePeriodSeconds`, 5 and 35 by default, are the app pod's pre-stop wait and its termination grace period (`newDispatchDrain`, `packages/envoy/infra/gcp/dispatch.go`).
A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it.
The kubelet spends the wait and then the 30 seconds of `envoy-dispatch`'s shutdown inside the one grace period.
So the component refuses a `terminationGracePeriodSeconds` under `preStopSeconds` plus 30, set or defaulted, naming `terminationGracePeriodSeconds`.
It refuses a `preStopSeconds` below 1, or one whose sum with 30 overflows, naming `preStopSeconds`.
The listener's and the front door's pods keep their own, and `clusterOnly` refuses both inputs, as it refuses every input that configures Dispatch.
With both unset the app pod renders as it did before they existed.

### Connection budget

`connectionBudget`, unset by default, renders `DISPATCH_CONNECTION_BUDGET` and `DISPATCH_CONNECTION_PROCESSES` on each Deployment's `envoy-dispatch` container ([Configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/)) and checks at preview that Dispatch fits the database instance.
Its fields:

- `maxConnections`, at least 1: the instance's `max_connections`.

- `otherDatabases`, 0 or more: the connections the instance keeps for its databases other than Dispatch's.

- `roles`: each Deployment's budget, at least 1, for all of its pods together, and for the migrate Jobs that count with them (below). Use each role entry's name as the key, except that the entry which runs `api` uses `server`. Without role entries, the single app Deployment uses `server`.
  The matching budget is required for each Deployment and renders as `DISPATCH_CONNECTION_BUDGET`. A budget with no matching Deployment counts only against the instance.
  A non-API entry cannot be named `server` when `connectionBudget` is set: that key is reserved for the API entry.

- `otherProcesses`, optional: one entry for each other kind of Dispatch process that opens connections to the database, with its `kind`, the `count` that hold connections at one time and the `connections` one of them opens, each at least 1, such as the migration runner's lock watch, each migration run's shared-key session and a file backfill Job.

- `previousReplicas`, optional: under the key that `roles` gives a Deployment, the replicas that an apply lowering that Deployment's replicas lowers from, at least 1; for an autoscaled entry, the maximum it lowers from.
  Set it in such an apply: the Deployment's old pods in their grace period are counted at the larger of the two counts.
  A Deployment with no key counts them at its own count, and a key that names no Deployment is refused.
  An apply that moves an entry from an autoscaler to fixed replicas deletes the autoscaler only after the roll, and the component does not see it.
  To lower such an entry, first lower its autoscaler to the new count in an apply of its own.

`DISPATCH_CONNECTION_PROCESSES` is the most processes of that Deployment that hold connections at one time:
its pods under its update rule (`dispatchRolePods`, `packages/envoy/infra/gcp/dispatch_roles.go`, which takes `heldReplacementStrategy` under `replaceUnderHold` and `dispatchStrategyFor` otherwise)
and, with `migrateStep`, in the Deployment of the entry that runs `api` or the single app Deployment, the two migrate Jobs below.
Rolled, the pods are the new replicas, the `maxSurge` pods, and the old pods still in their grace period, as many as the larger of the replicas and the Deployment's `previousReplicas`.
The new replicas of an autoscaled Deployment count at the larger of the two as well, because its autoscaler changes only after the roll.
Recreated, including under `replaceUnderHold`, the pods are one set, as many as the larger of the two counts.
An autoscaled Deployment uses its minimum to select the update rule and its maximum to count the pods.
With `migrateStep`, the Deployment of the entry that runs `api`, or the single app Deployment without role entries, counts two migrate Jobs as two more processes in either rule: the Job, and the one that an interrupted apply can leave beside it, whose pod keeps its connections until it ends.
They run beside the earlier build's pods before the roll, and can run beside a roll that an earlier apply left unfinished.
Each Job runs that Deployment's pod, so it counts at that Deployment's demand per pod: the entry's with role entries, and `dispatchConnectionsPerPod` (`store.ConnectionsPerProcess`, which `TestDispatchConnectionsPerPodIsTheServers` holds it to) for the single app.
The migrate Job copies that Deployment's container, its two variables included, so the Job's own start check counts the Deployment's pods and both Jobs.
The component refuses `connectionBudget.roles` if an entry's peak pod count times its demand per pod, with the migrate Jobs' connections in the entry that runs `api`, exceeds the entry's budget, naming the least budget that fits. Demand uses that entry's roles and configured pool sizes, or all roles at default sizes when there are no role entries.
It refuses `connectionBudget` if the sum of all role budgets and each other process's count times its connections exceeds `maxConnections` less `otherDatabases` less the 3 connections PostgreSQL reserves for a superuser.
The refusal shows the account, naming every term, its count and its connections. It also refuses out-of-range fields, missing required budget keys, empty role names and a `previousReplicas` key that names no Deployment.
Unset, neither variable renders and nothing is checked, and `clusterOnly` refuses it, as it refuses every input that configures Dispatch.

For an apply that lowers a Deployment's possible connections, keep its `connectionBudget.roles` budget at or above the larger of its old and new demand.
This applies to a new build, a change of `roles`, or smaller `poolSizes`.
The component calculates per-pod demand from the new configuration.
Old pods keep their old build, roles and pool sizes until they stop.
Lower the budget only in a later apply, after the old pods have stopped.
When splitting an all-role Deployment into separate API/rooms and worker Deployments, budget the old all-role pods at their old build's `dispatchConnectionsPerPod` and configured pool sizes until they stop, not at the new API pods' demand.

An example deployment, whose instance has `max_connections` 800 with 3 reserved for a superuser, counts each process that connects at the most connections it is configured to open:
the other databases keep 171, four Legion daemons at a pool of 32 each, the secrets broker's 39 during its roll (two replicas and a surge pod, each at 10 pooled connections, two `LISTEN`s, one for the end of a pod or an account) and 1 for its lock watch, and 3 of `cloudsqladmin`.
The app runs 2 replicas rolled with a `maxSurge` of 1, so 5 pods hold connections at one time.
Budget each process at the larger of `dispatchConnectionsPerPod` and the most connections that a compatible bridge release opens, so both a roll and a rollback fit.
The bridge releases 65.7.0 to 65.9.0 open 145 connections and no other opens more than 144, so 145 sets the larger bound in this example: five processes need `roles.server: 725`.
This account assumes `migrateStep` off.
With it on, the two migrate Jobs are a sixth and a seventh process: budget seven times that larger bound, `roles.server: 1015` with the bridge, and raise `maxConnections` by twice that bound, from 910 to 1200 in the block below.
The app pods and the migrate Job then render `DISPATCH_CONNECTION_PROCESSES=7`.
The other Dispatch connections in this step-off baseline are the migration runner's lock watch (1), each migration run's shared-key session (3, one for each new or surge pod), the backend of each concurrent index build that runs on after its worker process stopped (4: the search index build and the owed index build, each kept to one at a time by the advisory key its backend holds, and two meaning graph builds for each CPU of `meaningGraphBuildCpus`, 1 by default), `versions` (1) and the operator's read login (2), which are 11 together.
With the migrate step on, replace the shared-key session count with 2, for the two migrate Jobs.
Each shared-key session has a 60-second idle timeout renewed every 20 seconds and ends when the run finishes.
Also count two Jobs, each while declared: `backfill-files`, during a file move or restore, and `backfill-graph-store`, during the graph-store backfill.
Each migrates the database before it runs, so its shared pool of 42 (`store.sharedPoolSize` less `store.IndexBuildConnections`, the default of a store opened with every role, as each operator command opens its own) and two GitHub GraphQL lanes of 4 (`store.githubGraphQLLanePoolSize`), which open only if it calls GitHub's GraphQL API, one detached migration connection, one lock watch and one migration-run-key session total at most 53, though `backfill-files`'s loop holds about 2 of the pool, and nothing stops the deployment from declaring both in one apply.

Declare each concurrently running operator in `otherProcesses`, with its command as `kind` and its process count.
`lens-kind-add` can open only the shared pool and the lanes and migrates nothing, so declare it with `connections: 50`, though it holds one connection for its one transaction.
These operators are not included in the baseline below; declare them before running them and make the account fit, as for a backfill Job.

The instance's budget is 800 less 171 less 3, 626.
With no backfill Job or other operator declared the account holds `roles.server` + 11, or 736 at the bridge bound, above 626, so at that `max_connections` the component refuses the account until `maxConnections` covers it (below).
The following block budgets for five processes at that larger bound and is accepted:

```yaml
connectionBudget:
  maxConnections: 910
  otherDatabases: 171
  roles:
    server: 725
  otherProcesses:
    - { kind: migration-lock-watch, count: 1, connections: 1 }
    - { kind: migration-run-key, count: 3, connections: 1 }
    - { kind: outlived-index-build, count: 4, connections: 1 }
    - { kind: versions, count: 1, connections: 1 }
    - { kind: dispatch-read, count: 1, connections: 2 }
```

With one of the two Jobs declared, `- { kind: backfill-files, count: 1, connections: 53 }` or `- { kind: backfill-graph-store, count: 1, connections: 53 }` adds 53 to the account, and with both 106; the preview refuses each account that passes the instance's budget, naming each kind with its count and connections, the total and the budget.
The other databases' backends also pass 171 while the daemons roll: over 24 hours the four daemon databases each reached 53 to 63 and all the other databases together 193, which at 800 leaves a budget of 604.
So the deployment either raises the instance's `max_connections` to cover the account beside the other databases' backends and PostgreSQL's 3, with each declared Job's 53 on top;
or lowers the app's shared pool with `roles` and an entry's `poolSizes` (Dispatch role Deployments), setting `shared` to the `requests` pool's peak (the server's system pool) that a measurement under the deployment's own load reads, plus the 4 connections of the request pool (`store.requestPartSize`), or 2 in an entry that runs `worker` alone, and plus `store.IndexBuildConnections` in an entry whose roles include `worker`, while the `leases` pool stays at its entry's lease callers, its floor;
or does both.
Keeping the daemons' pools within the 171 keeps the other databases' backends within what `otherDatabases` declares; it does not change the account.

Once the account fits, the app pods render `roles.server` as `DISPATCH_CONNECTION_BUDGET`, and `DISPATCH_CONNECTION_PROCESSES=5`.

### NATS routing, replicas and consumers

`natsInCluster`, `false` by default, has the app's `envoy-dispatch` and the listener's
`envoy-listener` dial `natsUrl` themselves, at an address their own cluster resolves, rather than
through the front door's SOCKS5 proxy. Neither container then carries `ENVOY_NATS_SOCKS5_PROXY`,
the front door's pods run no proxy (no `TS_SOCKS5_SERVER`), the `<hostname>-tailnet` Service on
port 1055 is not registered, the front door's NetworkPolicy admits nothing, since port 1055 was
its only rule, and the listener's Deployment no longer waits for the front door, which the proxy
was the only reason it did (the app's waits for it in no mode). Both containers still carry
`NATS_URLS` and `ENVOY_ALLOW_REMOTE_NATS=1`. A `natsUrl` that names a local server is refused
once it resolves, naming `natsUrl`: the pods dial the URL themselves, so a loopback address would
have them dial themselves. Point it at the hub's own Service, such as
`nats://envoy-hub.envoy.svc.cluster.local:4222`, and change `natsUrl` in the same apply that sets
`natsInCluster`: with no proxy the pods resolve the URL with their cluster's own DNS, which answers
no tailnet name unless the cluster forwards it to Tailscale's. The hub must also admit the
namespace the pods run in to its client port before that apply (for `gcp:ClusteredNatsHub`, list
it in `clientNamespaces`): otherwise `envoy-listener` stays up and retries without becoming ready,
while `envoy-dispatch` goes ready and serves without the bus. Unset, the SOCKS5
path renders exactly as it always did, for a deployment whose NATS hub is outside this cluster.

`natsReplicas` renders `ENVOY_NATS_REPLICAS` on both the app's `envoy-dispatch` and the listener's `envoy-listener`.
It is the number of copies JetStream keeps of the listener's streams and buckets and of Dispatch's webhook redelivery bucket.
It is not `replicas`, the app Deployment's pod count: more than one copy needs a clustered NATS hub.
Set no more copies than the hub has servers (`gcp:ClusteredNatsHub` runs three).
JetStream refuses a stream with more copies than that, so the listener stays up, not ready, and retries rather than keeping fewer, naming `ENVOY_NATS_REPLICAS=<n>` in each log line.

`streamMaxBytes` renders `ENVOY_STREAM_MAX_BYTES` on the dispatch-listener alone because Dispatch's server no longer owns the notification stream.
The listener never lowers a deployed limit, so listeners with different limits leave the largest.
Before registering any resources, the component refuses `natsReplicas` outside 1 to 5 and `streamMaxBytes` below 1.
An unset input renders no environment variable: the replica count defaults to one copy, and the listener sets no byte limit, leaving a deployed stream's limit unchanged.
Both inputs are independent of `natsInCluster`.

`streamsOperatorMade`, `false` by default, renders `ENVOY_STREAMS_OPERATOR_MADE=1` on the same two containers, for a hub behind the NATS auth service.
The listener then reads its streams and buckets without creating or raising them, and Dispatch opens its webhook redelivery bucket without creating or raising it.
Dispatch never creates or changes `ENVOY_NOTIFICATIONS`, with this input on or off.
Its bounded startup check still refuses a confirmed missing notification stream in either mode; an unavailable connection or read leaves it serving.
The hub must hold every store that these programs need before you turn the input on.
Set the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE=true` only after every program beside the auth service runs in that mode.
The auth service then removes stream create, update, delete and restore permissions from every client's grant but the operator's and the topology Job's.
The topology Job (`envoy-infra topology apply`) keeps the create and update of each stream in its table and the update of `ENVOY_NOTIFICATIONS`, by name, and holds no restore and no delete of a stream but `ENVOY_CI_REVISIONS`, [a leftover](nats-hub.md#the-auth-service).
The two audit drills, `audit-drill` and `audit-drill-control`, keep the delete of `audit/drill`, a stream that cannot exist.
[The auth service](nats-hub.md#the-auth-service) says how to make a store that the Job does not make.
Unset or `false` renders no `ENVOY_STREAMS_OPERATOR_MADE` variable.
The deployment sets the input together with the hub's callout.

Dispatch takes no `notificationsRetention`: the listener beside Dispatch holds no retention durable and leaves the stream's retention to the session listener (`gcp:ClusteredNatsHub`'s `notificationsRetention`).

`senderMessagesPerMinute` and `senderMessageBurst` are the listener's sender limit
(The listener's sender limit): `ENVOY_SENDER_MESSAGES_PER_MINUTE`
and `ENVOY_SENDER_MESSAGE_BURST`, each rendered only when its input is set, on the listener's
`envoy-listener` container alone, since the app does not read them. The rate is from 1 to 60000,
and the burst is at least 1 and only with a rate. Unset, the rate sets no limit and the burst
equals the rate. Each of the `listenerReplicas` pods keeps its own count for each session, so a
session whose requests reach more than one pod can send more than the rate in all. The component
refuses a rate outside 1 to 60000, a burst below 1 and a burst with no rate, each by name, before
it registers a resource, and `clusterOnly` refuses both inputs by name.

`consumerNames` and `replaceUnderHold` prepare a replacement under the writer hold
(writer hold update rule):
`consumerNames`, `fixed` or `fresh`, is `ENVOY_CONSUMER_NAMES` on the app's `envoy-dispatch` and
the listener's `envoy-listener`, the two containers that create JetStream consumers, rendered only
when it is set. `replaceUnderHold`, `false` by default, recreates the app's and the listener's
Deployments at any replica count and lets the apply finish without waiting for them; the front door
keeps its own strategy. The component refuses a `consumerNames` other than `fixed` or `fresh` by
name before it registers a resource, and `clusterOnly` refuses both inputs by name.

`sourceCheck`, `false` by default, sets `ENVOY_LISTENER_SOURCE_CHECK=true` on the listener alone when enabled.
It enables the publisher-source and stored-topic checks and rolls the listener when changed.
The component refuses this input on a one-machine deployment.
Set it to `false` or remove it to turn both checks off; the update rolls the listener.
These conditions also apply to every listener position of `gcp:ClusteredNatsHub`.
Turn the check on in one change at every listener of one hub: the shared listeners, the webhook listener and the one beside Dispatch.
A listener without it still delivers what the others refuse.
Turn the check on only when every writer uses a subject its source may stand on, including every build and setting a rollback can restore, and both waits below have ended on that stack.
Each build that judges, the running one and the one a rollback restores, must hold a table of publishers and subjects with every writer's row: `native.PublisherSourceTableVersion` 10 or later.
Sessions need the plugin release that leaves a publisher's name out of the sender it shows, because the check does not change what an older plugin shows for a message that no listener judged.
With the check on, the send and publish routes answer `400` naming `source` or `source_session` and its value before storing, waking or handing over a message that a reader would refuse.
A program sending a session's message must use source `agent` or name no source, and must name a session's id in `source_session` or leave it out.
Before turning the check on, search every caller of both routes for the sources `envoy` and `human`, including scripts and programs outside the deployment.
The listeners' request lines of the last 75 hours name the `route`, `principal` and `source` of each caller that sent something.
A program that sends only when something fails is not in them, so read its build.
A pod keeps the image it was made with, also while it is paused, so a new release of a writer does not reach the pods that already exist.
Look for pods on an older image of each writer, and replace them before both waits start.
A changed setting that moves a writer to another subject starts both waits again, as a new build does.
Dispatch must set `DISPATCH_SESSION_COPY_FORM=on` and send its role messages by another way than the listener's role publish route, which refuses them with `400`.
This release of Dispatch has no setting that changes that way, so the check cannot be turned on beside it yet.
A Dispatch message that the role service hands to a listener passes the check, which judges it on the subject that Dispatch sent it on.
A listener of an earlier release judges it on the role's topic and answers `400`, so update every listener of the stack before you turn the check on.

- **Messages to a role: wait 75 hours** from the latest of: the end of the last Dispatch process that stored role messages itself instead of sending them through the role service; the last role message stored without its origin header under a publisher's source; and the last request to a role under source `envoy`, shown by `listener send` or `listener publish` with `source` and `role` or `topic`.
- **Messages to one session: wait 72 hours** from the latest of: the last message a publisher, including the listener's own notices, wrote on a session's agent subject; the last such copy handed over to a successor, logged at INFO as `listener handed over a publisher's copy that was first published on an agent subject`; and the last such message stored without its origin header under a publisher's source.

The WARN line `listener sends a copy without the header that names the subject it was first published on, since only that header took it past the server's max payload` names each copy sent without its header.
`envoy_origin_headers_dropped_total{path,source}` counts them before the send.
Where that line starts a wait, add one hour: wait 76 hours for a role and 73 hours for one session.
Have `BROKER_ENVOY_WAKE_LANE=brokerwake` on for 72 hours first, and keep it on while the check is on: the listener refuses a wake that the broker sends to a session's agent subject.
The broker's old path logs at INFO `broker: a wake went out on its session's agent subject, through the listener`.
A deployment must first add `notifications.envoy.brokerwake.>` and `notifications.envoy.notice.>` to the stream's subjects, as the topology Job does where `ENVOY_TOPOLOGY_ADD_LANES` names them; consumer filters alone do not store either lane.
Keep both in the stream while the check is on.
With the source check on, the listener keeps a kept letter and a pending handover notice owed until the stream takes the notice lane.
A letter whose session name has no notice subject is refused without blocking the role's next message.
For a message it did not keep, the listener drops the letter with one ERROR naming the event, the sender's session and why.
Each reader counts its own refusal on `envoy_source_messages_refused_total{reason,source,path}`, so one message can count more than once: ask only whether the count is zero.
Before turning the check off, close the grants that let sessions publish messages to NATS themselves, and wait 72 hours.

### Signing keys and agent tokens

`signingKeyGenerations`, `[0]` by default, is the ordered key set `DISPATCH_SIGNING_KEY` holds
where `signingKeys` is unset. Beside `signingKeys` it has no default and neither signs nor
verifies: it only keeps replaced keys for one more update
([Values in Secrets of your own](#values-in-secrets-of-your-own)). As the key set,
the first generation in the list signs every new session cookie and seals every new refresh
token, and every generation in it verifies a cookie and opens a seal. A generation names one
generated key: generation 0 is the `RandomPassword` `<hostname>-signing-key`, the key a running
deployment already has, and generation `n` above 0 is `<hostname>-signing-key-<n>`. One
generation renders that key alone; several render the generations' keys in the list's order, with exactly one space between them.
Only the generations the list names are registered, so one it drops is destroyed and that
key cannot come back. Before it registers a resource the component refuses a negative generation,
which names no resource, and a repeated one, which would render the same key twice and which the
server refuses at its boot; each refusal is a `core.InputError` naming `signingKeyGenerations`
and the position and generation it refuses. Rotating the key is three applies of this input,
under [Changing the session key](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#changing-the-session-key).

The component generates the Web Push key unless `pushKeySecretName` names one (below); `keepGeneratedPushKey: true` beside that name keeps the generated one for one more update.
It generates 32 random bytes once per Dispatch deployment and stores them as unpadded base64url in `DISPATCH_PUSH_VAPID_KEY` in the Secret `<hostname>-dispatch`.
Signing-key rotation does not replace the Web Push key.
The Web Push key has a fixed length and no inputs that cause Pulumi to replace it.
`deletionProtection` protects the key against deletion or replacement by default.
Turning off that protection for a deliberate teardown allows Pulumi to delete the key.
A new key invalidates every existing push subscription.
If Dispatch rejects `DISPATCH_PUSH_VAPID_KEY` on the first rollout, before anyone turns on notifications, run `pulumi state unprotect <urn>` for the key resource and then `pulumi up --replace <urn>` to generate a new key.
With `migrateStep` off, an `envoyImage` whose `envoy-dispatch` predates the setting ignores it.

`sharedAgentToken`, `true` by default, gives Dispatch the shared agent token: the `RandomPassword`
`<hostname>-agent-token`, which the Secret `<hostname>-dispatch` holds as `DISPATCH_AGENT_TOKEN`,
the app's `envoy-dispatch` container reads and the `agentToken` output carries. `false` declares
no random password `<hostname>-agent-token`, puts no `DISPATCH_AGENT_TOKEN` in the Secret
`<hostname>-dispatch` or in any container, and makes the output `agentToken` the empty string, so
Dispatch accepts no shared agent token and every caller presents a credential of its own: a
personal token, a service-account token, a broker-issued token or a signed-in person's cookie.
Unset or `true`, the component renders exactly what it rendered before the input existed. On a
stack that has applied, turning it `false` deletes `<hostname>-agent-token` and rolls the app's
pods, and an agent that still sends the former token gets `401`, as any unknown bearer does;
turning it back generates a new token rather than the former one. An `envoyImage` whose
`envoy-dispatch` still requires `DISPATCH_AGENT_TOKEN`, one built before the Dispatch release that
makes the setting optional (its `envoy-dispatch settings` marks the setting required), refuses to
start with the input `false`, so the app's pods never start: set it `false` only with an
`envoyImage` that carries that release. `clusterOnly` refuses the input by name.

### Values in Secrets of your own

Each of these plain inputs names a value in an existing Kubernetes Secret in the component's namespace, by the Secret's name and its key.
The app's pods then read the value there and not in the component's Secret `<hostname>-dispatch`.
The component refuses `<hostname>-dispatch` as such a name, since a value that you name leaves it.
An external sync such as GKE SecretSync creates the Secrets, and the consumer orders the component after it with `DependsOn`; a pod starts once each Secret that it reads exists.
Unset, the component renders what it rendered before these inputs existed.

| Input | In place of | What the app's container reads |
| --- | --- | --- |
| `signingKeys` | `signingKeyGenerations` | `DISPATCH_SIGNING_KEY`: the keys in the list's order, the first of which signs |
| `pushKeySecretName` and `pushKeySecretKey` | the generated Web Push key | `DISPATCH_PUSH_VAPID_KEY`: a 32-byte P-256 scalar in unpadded base64url |
| `signInClientSecretName` and `signInClientSecretKey` | `signInClientSecret` | `DISPATCH_SIGNIN_CLIENT_SECRET` |

An entry of `signingKeys` is `{secretName, secretKey}` or `{generation}`, a generation as `signingKeyGenerations` names it.
The list holds one generation at most, since `<hostname>-dispatch` holds the generated keys as one value.
Several entries render as numbered variables, such as `SIGNING_KEY_1`, which the setting joins with one space.
Dispatch splits the joined value at each whitespace character and refuses an empty entry, so a value in a list ends with no line feed.
Check that each Secret holds a value before you name it: Dispatch reads past an empty value at either end of the list, and the first two lists below would not show that it is missing.

A running pod keeps the value that it started with, and the component does not see a value change inside a Secret of yours.
Give each new value a Secret name of its own: the changed name rolls the pods, and a pod of the roll's old side can still restart with the old value.

**Keep a replaced value for one more update.**
An update changes `<hostname>-dispatch` before the migration Job and the roll.
So a value that leaves it at once is missing for each pod from before the update whose container restarts in between, and that container cannot start.
The old input beside the new one keeps the value there while no new pod reads it: `signingKeyGenerations` beside a `signingKeys` without a generation, `keepGeneratedPushKey: true` beside `pushKeySecretName`, and `signInClientSecret` beside `signInClientSecretName`.
Leave the old input out in the next update, once every pod from before is gone. Each of the two updates rolls the app's pods.
For the signing key this is step 3 of the four below, and never the first one.

To move a running deployment's signing key without signing anyone out, apply these in turn, each once every server runs the one before.
`<n>` is the generation that the deployment runs now: the entry of its `signingKeyGenerations`, or 0 where that was never set.
Any other number drops the key that signs today and signs everyone out.
A deployment that runs two generations finishes that rotation first.

1. `signingKeys: [{generation: <n>}, {secretName, secretKey}]`, without `signingKeyGenerations`: every server still signs with the generated key and accepts the new one.

2. `signingKeys: [{secretName, secretKey}, {generation: <n>}]`: every server signs with the new key.

3. `signingKeys: [{secretName, secretKey}]` and `signingKeyGenerations: [<n>]`: no server accepts the generated key any more.
   [Changing the session key](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md#changing-the-session-key) says how long to wait first.

4. `signingKeys: [{secretName, secretKey}]`: the generated key is destroyed.

`deletionProtection` protects the generated Web Push key, and Pulumi refuses to delete a protected resource.
So it refuses an update that sets `pushKeySecretName` alone.
The update with `keepGeneratedPushKey: true` beside it takes the protection off, and the next one, without `keepGeneratedPushKey`, deletes the key.
A key other than the generated one ends every existing push subscription.

`listenerSharedToken`, `true` by default, gives the listener the shared bearer token `<hostname>-listener-token` as `ENVOY_API_TOKEN`, and Dispatch the same token as `ENVOY_TOKEN`.
`false` makes no such token and no Secret `<hostname>-listener`.
The listener then admits only the service-account token that Dispatch presents, and a caller that sends the former token gets `401`.
Pulumi deletes that Secret after the roll. With `replaceUnderHold` it doesn't wait for the roll, so set the two in different updates.

`clusterOnly` refuses each input of this section by name.

### Pod resources and profiling

`appCpu` and `appMemory` size the app Deployment's `envoy-dispatch` container, and `proxyCpu` and
`proxyMemory` its `cloud-sql-proxy` sidecar: plain Kubernetes quantities (`2`, `1500m`; `8Gi`,
`6144Mi`), each rendered as both its request and its limit. `appCpu` and `appMemory` are 1 CPU and
`4Gi` by default, the size the container always had. `proxyCpu` and `proxyMemory` are 1 CPU and
`2Gi` by default: every database call of the pod passes through the proxy's TLS, up to the
connections of one pod's pools (above), and the proxy's own Kubernetes sidecar example requests 1
CPU, since its CPU use scales with the traffic between the database and the application, and
`2Gi`, since its memory scales with the active connections
([Run the Cloud SQL Auth Proxy as a sidecar](https://github.com/GoogleCloudPlatform/cloud-sql-proxy/blob/v2.26.3/examples/k8s-sidecar/README.md)).
One server pod's pools are that example's load. With the defaults the app pod requests 2 CPU and
`6Gi`. The front door and the listener keep their own sizes. Autopilot sizes the pod by the two
containers' sum, so before it registers a resource the component refuses, by name, a value that
is not a quantity, is empty or is not above 0, a decimal exponent outside `e-9` to `e18` (the
range the suffixes `n` to `E` cover; write a suffix instead), and sizes at which Autopilot would
not run the pod as rendered: a pod below `500m` or `512Mi` (the floor of a pod with pod
anti-affinity, which every Dispatch pod carries, and of a `safe-to-evict: "false"` pod) or outside
1 to 6.5 GiB of memory per CPU, which Autopilot raises, and a pod above 30 CPU or `110Gi`, which
Autopilot rejects; these are the bounds of Autopilot's default general-purpose compute class
([Resource requests in Autopilot](https://cloud.google.com/kubernetes-engine/docs/concepts/autopilot-resource-requests)).
The pod runs at exactly the rendered size only on a cluster that supports Pod bursting; on one
that does not, Autopilot also rounds the pod's CPU up to a multiple of 250m.
A change to any of the four replaces the app's pods as any change to its pod template does:
recreated at one replica, rolled above one.

`appEphemeralStorage` and `proxyEphemeralStorage` are the `ephemeral-storage` request and limit
of `envoy-dispatch` and of `cloud-sql-proxy`: plain Kubernetes quantities (`2Gi`, `256Mi`), the
disk a container's writable layer, temporary files and logs may use before the kubelet evicts the
pod. Each unset renders nothing, and Autopilot gives that container its default `1Gi`, so a
deployment that leaves both unset renders the pod it always had. Autopilot sizes the pod's
ephemeral storage by the two containers' sum, so before it registers a resource the component
refuses, by name, a value that is not a quantity, is empty or is not above 0, and a pair whose
sum, an unset container counted at Autopilot's `1Gi`, is below Autopilot's `10Mi` pod floor
(which Autopilot raises) or above its `10Gi` ceiling (which it rejects): `appEphemeralStorage` at
most `9216Mi` beside the proxy's default. A larger working set belongs in a
[generic ephemeral volume](https://cloud.google.com/kubernetes-engine/docs/how-to/generic-ephemeral-volumes),
not the container filesystem. A change to either replaces the app's pods as any change to its
pod template does.

`pprofPort`, unset by default, turns on `envoy-dispatch`'s Go profiler: the component sets
`DISPATCH_PPROF_PORT` to it on the `envoy-dispatch` container alone, and Dispatch serves
`net/http/pprof` on `127.0.0.1` at that port inside the pod. No Service, NetworkPolicy or other
container changes, so the profiler is reached only through `kubectl port-forward <pod>
<port>:<port>`, then `go tool pprof -seconds 30 http://127.0.0.1:<port>/debug/pprof/profile`
(`docs/site/src/content/docs/dispatch/server/running-locally.md`, "Profiling"). Unset, nothing is rendered, so a
deployment that leaves it unset renders the pod it always had. Before it registers a resource the
component refuses, by name, a value outside 1-65535 and the two ports the app pod already binds on
its loopback, `envoy-dispatch`'s `8766` and the `cloud-sql-proxy` sidecar's `5432`. Setting or
unsetting it replaces the app's pods as any change to its pod template does.

### Migration jobs and the event store

`migrateStep`, false by default, runs the image's `envoy-dispatch migrate` in a Kubernetes Job
before updating the app Deployment, or with `roles` every Deployment of the component, and sets
`DISPATCH_MIGRATE_STEP=on` on the Job and on every app workload. With `roles`, the Job runs the
pod of the entry that runs `api` (Dispatch role Deployments).
Set it only with an `envoyImage` that contains the migrate command.
The Job uses the app's database credentials and the Cloud SQL Proxy, not a transaction pooler.
Each migrate Job can use up to one pod's Postgres connections, of the entry that runs `api` or of the
single app, while the existing pods still serve: allow for that demand when sizing the instance.
With `connectionBudget`, the Deployment that `roles.server` budgets, the entry that runs `api` or
the single app, counts two migrate Jobs, the Job and the one that an interrupted apply can leave
beside it, as two more processes at that Deployment's demand per pod, so `roles.server` holds two
more pods' demand, two `dispatchConnectionsPerPod` for the single app, and the preview refuses a
smaller one, naming the Jobs' term ([Connection budget](#connection-budget)). With `clusterOnly`,
the component refuses `migrateStep: true`.

`migrateDeadlineSeconds`, 1800 by default, is the migrate Job's `activeDeadlineSeconds` and the
apply's Create and Update wait on that Job: one value for both, so the two cannot differ. The
deadline counts the Job pod's start, the wait for a node, the image pull and the Cloud SQL Proxy
sidecar's start, before `envoy-dispatch migrate` runs, so the component refuses a value below 120,
naming `migrateDeadlineSeconds`. It also refuses a value above 9,223,372,036, the longest wait
Pulumi's engine reads as a duration, and the input without `migrateStep`, whose Job alone it bounds.
A new value makes a new Job, so `envoy-dispatch migrate` runs again: Pulumi replaces the migrate Job
on any change of it and never updates it in place, because Kubernetes refuses a change of a Job's
pod template.

`eventStore`, unset by default, is the ClickHouse of Legion's event store, whose event schema
Dispatch applies and whose views it reads. It is an object of three required fields and an
optional pair: `url`, the base URL of ClickHouse's HTTP interface, such as
`http://<name>.<namespace>.svc.cluster.local:8123`; `schemaUser`, the ClickHouse user the schema's
migrations run as; `schemaPassword`, that user's password; and the read login, `readUser`, the
ClickHouse user Dispatch's reads of the store's views run as, a user of the role
`legion_dispatch_reader`, with `readPassword`, that user's password. Each password is a secret,
which is the empty string for a user with no password, as Dispatch reads it. Each field is a
Pulumi input, which a deployment takes from the outputs of the program that runs its store, such as
`gcp:EventStore`'s `httpUrl`, `schemaUser`, `schemaPassword`, `dispatchReaderUser` and
`dispatchReaderPassword`; that store meets "What a deployment must provide" in
`packages/envoy/internal/dispatch/telemetry/REFERENCE.md`. The component sets
`DISPATCH_CLICKHOUSE_URL` and `DISPATCH_CLICKHOUSE_SCHEMA_USER` to `url` and `schemaUser` on the
`envoy-dispatch` container alone, and `DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD` from the key of that
name it adds to the Secret `<hostname>-dispatch`; with the read login, it also sets
`DISPATCH_CLICKHOUSE_READ_USER` to `readUser`, and `DISPATCH_CLICKHOUSE_READ_PASSWORD` from a key
of that name in the same Secret.
With `roles`, an entry that runs `worker` gets the URL and the schema login, and the read login when configured, since only the `worker` role applies the schema.
An entry that runs `api` without `worker` gets the URL and the read login when that login is configured, and nothing otherwise.
Dispatch applies the schema in the background once its Postgres
migrations have run, and runs it again every 5 minutes until every migration has applied, so the
app starts and serves while the store is down or not yet made. With the read login, the Legion
board shows the store's numbers. Without it, as with
the three-field `eventStore` of envoy-infra v17.3.0, Dispatch applies the schema and reads
nothing: the board says `telemetry not configured` where the numbers would be. Before anything is
registered, the component refuses, naming the missing field, an `eventStore` missing one of its
three required fields, and one half of the read login without the other, such as
`eventStore.readPassword is required with eventStore.readUser`. Once each value resolves, the
component refuses, naming the
field, such as `eventStore.url`, and never quoting a URL or a password: a URL that is not an
absolute http(s) URL, or that carries a user, a password, a query or a fragment, and a blank
`schemaUser`, each of which Dispatch refuses at its start; a blank `readUser`, with which Dispatch
would read nothing; and a value that holds an nkey seed. In a preview where a value is unknown, as
it is while the store is made in the same update, the component judges it at the update. The
app's NetworkPolicy admits traffic in and fences none out, so nothing here admits the app to the
store: the store's own policy must admit Dispatch's namespace. `clusterOnly` refuses the input.
Unset, nothing is rendered, so a deployment that leaves it unset renders the pod and the Secret it
always had. Setting, changing or unsetting it or its read login replaces the app's pods as any
change to its pod template does, and a new password alone rolls them by the Secret's checksum. An
`envoyImage` whose `envoy-dispatch` predates these settings ignores those it does not know.

### Issue policies and cleanup

`parentStatusRuleProjects`, empty by default, lists the projects that Dispatch's parent-status
rule holds in: a list renders `DISPATCH_PARENT_STATUS_RULE_PROJECTS`, the keys joined by commas,
on the `envoy-dispatch` container alone, in every mode that runs Dispatch, right after
`DISPATCH_SERVER_URL` and the variables that follow it:
`DISPATCH_SERVED_ORIGINS` and `DISPATCH_FORMER_ORIGINS` where a list renders, then `DISPATCH_TRUSTED_PROXY_RANGES` with `trustedProxyRanges` and `DISPATCH_CONVERSATION_FRAME_ORIGINS` with `conversationFrameOrigins`.
With `migrateStep` the migrate Job takes it too, since it shares the app's environment.
In a listed project, a closed issue cannot have an open descendant, even in another project.
Dispatch refuses a close over an open descendant and a create or move that would put an open issue below a closed issue in a listed project.
Reopening an issue also reopens its closed ancestors in listed projects.
Before a release serves, Dispatch [repairs existing trees](../../../../docs/site/src/content/docs/dispatch/server/processes.md#parent-status-repair) without changing their links: the migrate Job does it with `migrateStep`, and the app's start without it; with `migrateStep` each pod that runs `worker` repairs again once it is ready, as every app pod does without `roles`.

List a project only after it requires proven sessions and each Legion daemon that writes to it can read the rule's refusals and accepts an architect's `todo` for an unstarted child.
Use a Dispatch image that reads the setting.
During an update that adds a project, a pod of the earlier list can close a newly listed issue over an open one until it stops; the next pod's start repairs it, and with `migrateStep` the next migrate Job or the next start of a pod that runs `worker`.
With `roles` and `migrateStep`, where the entry that runs `api` does not run `worker` too, its Deployment is updated after the `worker` one, so a tree that an old `api` pod breaks after the new `worker` pods repaired waits for that next Job or start.
Under a writer hold Pulumi does not wait until the `worker` pods are ready before it updates the `api` Deployment.
Pulumi preview rejects a malformed project key, including an entry with surrounding whitespace or a comma.
Dispatch checks at startup, and the migrate Job before its passes, that each listed project exists.
An empty list renders no variable, and changing the list replaces the app's pods.
Remove any `parentStatusRule` input and any nonempty `DISPATCH_PARENT_STATUS_RULE` value before deploying an image that reads the project list.

Removing a Legion issue's `legion` label needs a person or the project's proven controller in
every project, and in a listed project a Legion child's status write and a Legion root's move to
Backlog need the authority that [Statuses](../../../../docs/site/src/content/docs/dispatch/issues-and-projects.md#statuses)
describes. Where the project's proven sessions are on, taking work away from Legion needs a person
or the controller too, with the exceptions that
[Statuses](../../../../docs/site/src/content/docs/dispatch/issues-and-projects.md#statuses) names. These rules limit no
other status write or parent change of a Legion issue. A parent change that makes work P0
also needs the authority that [Priority](../../../../docs/site/src/content/docs/dispatch/issues-and-projects.md#priority)
describes.

`issueCreateScope`, `false` by default, renders `DISPATCH_ISSUE_CREATE_SCOPE=on` only when true.
It reaches the `envoy-dispatch` container alone in every mode that runs Dispatch.
With it on, both issue-create APIs, external imports and the Legion daemon's outage route require `person` or `issue-create` on the authenticated credential before writing an issue, parent link, graph node or event. A credential with `issue-create` but not `person` that names one project creates issues only in that project.
Holding neither scope, or `issue-create` without `person` on a credential that names another project, answers `403 ISSUE_CREATE_SCOPE_REQUIRED` naming `issue-create`.
Every other access, P0 and parent rule still applies.
False leaves the variable unset and existing pods unchanged; `clusterOnly` refuses it because that mode runs no Dispatch.
Leave it false until the rollout prerequisites in `packages/envoy/cmd/dispatch/settings_issue_create.go` hold.
An image predating the setting ignores it, so deploying the input alone does not establish enforcement.

`issueCreateOutageProjects` renders `DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS` on the `envoy-dispatch` container in every mode that runs Dispatch. It lists project keys separated by spaces.
While `issueCreateScope` is on, a named project's proven Legion daemon can open its own outage issue through `POST /api/v2/projects/{key}/legion-outages`. The grant does not allow either issue-create API or any other project. The daemon's broker token does not hold `issue-create`. If the project is absent, the daemon cannot open the outage issue and retries the join.
The component refuses invalid or duplicate project keys, and refuses this input in `clusterOnly` mode. An empty list leaves the variable unset. An image that predates the setting ignores it.

`requireOutsideTaskArchitectSession`, `false` by default, renders `DISPATCH_REQUIRE_OUTSIDE_TASK_ARCHITECT_SESSION=on` on the Dispatch container when true.
Set it after every daemon that takes outside tasks sends `architect_session` with those requests.
While the input is false, a proven daemon may omit the field only under the named run's active native plan grant and a proven current architect.
`clusterOnly` refuses the input because that mode runs no Dispatch.

`forwardMergeManualResults`, `false` by default, renders `DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on` on the Dispatch container when true.
While it is false, the merge gate counts a manual check's pass at the commit before a merge of `main` for the merge commit.
While it is true, such a check has no result at the merge commit until its decider records a new result or a carry, and the merge bot does not waive it there, also where it names no branch.
`clusterOnly` refuses the input because that mode runs no Dispatch.

### Pod priority and disruption budgets

`priorityClassName`, `appPdbMinAvailable`, `frontDoorPdbMinAvailable` and
`listenerPdbMinAvailable` protect the pods from being displaced; with none set the component
renders no priority class and no budget.

`priorityClassName` applies to the app, front door, listener and optional merge window worker.
It names a PriorityClass, a DNS subdomain, that already exists in the cluster. The component
reads the class once. Every Deployment waits for that read. Kubernetes refuses
every pod that names a class the cluster does not have, and at one replica `Recreate` would
already have stopped the old pod, so a missing class fails the update, and the preview too once
the cluster exists (on a first deploy the cluster's provider is unknown at preview, so the read
waits for the update), instead of leaving a workload down. Create the class before, or outside,
the program that sets the name. The `system-` prefix is refused: Kubernetes reserves it for
`system-cluster-critical` and `system-node-critical`, which outrank every workload so the
cluster's own components are placed first. A pod's priority decides which pods the scheduler may
preempt to place it, when its class allows preemption, and, among pods that alike exceed (or
alike stay within) their requests, decides which a node under memory or disk pressure evicts
first. Changing it replaces the pods of each Deployment.

`appPdbMinAvailable`, from 1 to `replicas`, registers the PodDisruptionBudget `<hostname>` over
the app's pods; `frontDoorPdbMinAvailable`, from 1 to `frontDoorReplicas`, registers
`<hostname>-tailnet` over the front door's; and `listenerPdbMinAvailable`, from 1 to
`listenerReplicas`, registers `<hostname>-listener` over the listener's.

With `roles`, use each entry's `pdbMinAvailable` instead of `appPdbMinAvailable`.
The front door and listener budgets do not change.

Each budget sets `minAvailable` and selects only its own Deployment's `app` label.
A Deployment with a budget loses the
`safe-to-evict` annotation (`dispatchPodAnnotations`, `packages/envoy/infra/gcp/dispatch_kube.go`): the budget bounds every voluntary eviction,
the cluster autoscaler's scale-down among them, and lets the autoscaler move those pods as far as
the budget allows. It also makes a drain wait, a manual upgrade, a node repair or an auto-upgrade
among them, and at its Deployment's replica count it refuses every voluntary eviction. So at one
replica with a budget of 1, every drain of that pod's node waits: `kubectl drain` waits with no
limit (until its own `--timeout`, if one is given), and a GKE upgrade waits up to an hour (below).
Each keeps Kubernetes' default `unhealthyPodEvictionPolicy`, `IfHealthyBudget`, so it holds a pod
that is not ready too while the budget is not met: `envoy-dispatch` reports not ready whenever
Postgres is briefly out of reach (a Cloud SQL failover, the proxy sidecar restarting) and
`envoy-listener` whenever NATS is (without `natsInCluster`, a front-door pod's own eviction in the
same drain is one way), and evicting one then would turn that into a cold restart. A front-door pod
is ready only while it hosts the Service (The front door), so the front door's
budget counts only pods that serve. A drain of a pod that stays broken waits the longer for it:
GKE respects a budget for up to an hour while it drains a node for an upgrade and then evicts anyway
([Autopilot cluster upgrades](https://cloud.google.com/kubernetes-engine/docs/concepts/cluster-upgrades-autopilot)).
A budget never slows its Deployment's own rollouts, which Kubernetes does not run through the
eviction API. Delete every budget made by hand over the component's pods (`kubectl -n <namespace>
delete pdb <name>`) just before the first update that sets the matching input, one already named
`<hostname>`, `<hostname>-tailnet` or `<hostname>-listener` included: the component's Kubernetes
provider does not adopt an object that already exists, so the update fails with the budget's
`AlreadyExists`, and a hand-made budget under another name would select the same pods, which makes
the eviction API refuse every eviction of them.

The component refuses, each by name, before it registers a resource, a `priorityClassName` that
is empty, not a DNS subdomain or has the `system-` prefix, and a budget below 1 or above its
Deployment's replica count.

Two optional groups each come as all their inputs or none. Neither takes a secret value: the
broker relay's credential is a token the kubelet mints and the App key is read at run time, so no
broker credential or App key ever enters the component or its Pulumi state. Both reach the app's
`envoy-dispatch` container alone; the front door and the listener are the same with them as
without.

`agentSecretsUrl` with `agentSecretsAudience` (both plain) turns on Dispatch's secrets-broker
relay: the URL must be absolute http(s) with a host and no path, as Dispatch requires of
`DISPATCH_AGENT_SECRETS_URL` (a trailing slash is trimmed, as Dispatch trims it), and is rendered
as that plain env var. Dispatch calls the broker as its own Kubernetes ServiceAccount,
`system:serviceaccount:<namespace>:<hostname>`, never with a bearer it shares with the broker: the
app pod gets a projected volume of its own, `agent-secrets-account-token`, whose one source is a
`serviceAccountToken` for the audience `agentSecretsAudience` names, with `expirationSeconds: 3600`
(the broker refuses a token living longer than an hour from its issue), written to the file
`agent-secrets-account-token` and mounted read-only into `envoy-dispatch` at
`/var/run/secrets/dispatch`; `DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE` names
`/var/run/secrets/dispatch/agent-secrets-account-token`. The kubelet rewrites that file in place
before the token expires and Dispatch reads it again within 30 seconds, so nothing stores the
token, no rotation restarts a pod, and no Secret Manager secret, grant or SecretProviderClass
exists for it.
The URL must be reachable from the app pod's own network, because Dispatch's broker client dials
it directly, never through the front door's SOCKS5 proxy, which only the NATS clients use and only
without `natsInCluster`: an Internet host through Cloud NAT, an in-cluster Service, or a name a
private DNS zone on the cluster's VPC resolves to one. A name only the tailnet resolves fails at
request time, not at boot. The URL is rendered as a plain environment variable, so one carrying a
user, a password, a query or a fragment is refused, and no refusal quotes it. An `http` URL is
taken here, an in-cluster Service among them, but not beside the inputs of "Broker-backed GitHub
reads" below: those refuse any URL that is not https, except `http` on a loopback host.

The broker accepts that token only once its own configuration names it, so the broker's
deployment changes in the same deploy as this component's:

- `BROKER_K8S_OIDC_AUDIENCE` lists the value given here as `agentSecretsAudience`;
- `BROKER_K8S_OIDC_ISSUER` is the issuer of this component's cluster, which GKE gives as
  `https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster name>`,
  the `serviceAccountIssuer` output (below);
- `BROKER_API_ACCOUNTS` lists Dispatch's account, as
  `dispatch=system:serviceaccount:<namespace>:<hostname>`, in place of the `BROKER_UI_TOKEN` it
  once shared with Dispatch.

A broker started with `BROKER_UI_TOKEN` or `BROKER_UI_TOKEN_FILE` set refuses it by name, as
Dispatch refuses `DISPATCH_AGENT_SECRETS_TOKEN` and `DISPATCH_AGENT_SECRETS_TOKEN_FILE`, and a
Dispatch whose account the broker does not list is answered 403 `ACCOUNT_NOT_LISTED` on every
call, so move the component, the Envoy image and the broker's configuration together. A stack that
set the removed `agentSecretsTokenSecret` sets `agentSecretsAudience` in its place; its next update
deletes the SecretProviderClass `<hostname>-agent-secrets-token` and the grant
`<hostname>-agent-secrets-token-accessor`, and the Secret Manager secret that held the old bearer
is the consumer's to delete.

`oidcAudience` (plain) turns on the other direction, Dispatch verifying a caller's own projected
ServiceAccount token: `DISPATCH_OIDC_AUDIENCE` is the audience such a token must carry and
`DISPATCH_OIDC_ISSUER` the issuers that sign one, which is this component's cluster
(`https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster name>`,
the `serviceAccountIssuer` output) unless `oidcIssuer` replaces it: one https issuer URL, another
cluster's, or comma-separated `<name>=<https issuer URL>` entries, one for each cluster Dispatch
trusts, which render as given. Beside named entries, each entry of Dispatch's
`DISPATCH_PROJECT_REPOSITORY_READERS` names its issuer, `<subject>=<issuer name>`, so a service
account of a listed name in another trusted cluster is refused. The resolver refuses an
`oidcIssuer` Dispatch would refuse at boot (a name that is not lowercase letters, digits and
hyphens, at most 64; two entries of one name or one URL; a bare URL beside named entries) and an
issuer URL that is not https or holds a user, a query or a fragment. Dispatch refuses
to boot holding one of the pair alone, so the component renders both or neither, and an
`oidcIssuer` with no `oidcAudience` is refused. The secrets broker's judge needs this: it reads
Dispatch with its own pod's token. Turning it on with one issuer URL opens Dispatch to every
workload that can get a token for that audience under that issuer. Such a caller is a service actor
that names no person, holds no scope and proves no session, so it reaches every route whose caller
rule admits a credential that names no person: `callerNone` and `callerSignedIn`, which admit every
caller that resolves, the writes among them (an issue's status, a message); `callerIssueCreator`,
an issue's create, which admits every caller with `DISPATCH_ISSUE_CREATE_SCOPE` off, and with it on
only a credential that holds `person` or `issue-create`, which such a token never holds;
`callerUnscoped`, which refuses only a credential that names one project; `callerBearer`, which
refuses only a person at a browser; `callerAuthor`, since a workload names an author;
`callerOwnSession` and `callerFollower`, for the session its body names; `callerNamedSession`, for
the session its request names; `callerLegionDaemon`, `callerRoleHolderDaemon` and
`callerStepWriter`, the writes of an issue's records, when its body names the daemon session of the
issue's project, `legion-daemon:<project>`;
`callerServiceAlone`, the read of the covered repositories; and `callerProjectRepositoryReader`,
`callerAccessAccount` and `callerSessionMoveConsumer`, where an entry of
`DISPATCH_PROJECT_REPOSITORY_READERS`, `DISPATCH_ACCESS_ACCOUNTS` or
`DISPATCH_SESSION_MOVE_CONSUMERS` names its subject and issuer. While no subject list names an entry,
Dispatch checks the subject against no list, so the audience is the whole of the bound; while a
list names any, Dispatch answers every subject no list names 401 on every route, and a listed one
401 on every route but those its list is for. Beside named entries, Dispatch admits a token only
as an entry of a subject list, so with none listed it admits no token of them.
Pick an audience no other workload of the cluster asks the kubelet for, and leave `oidcAudience`
unset where no caller needs it, which is the default: neither variable renders and no token is
verified.

`sessionMoveConsumers` lists the service accounts that may call `POST /api/v2/session-moves/consume`
and `POST /api/v2/session-moves/assign`. Each entry has the form
`system:serviceaccount:<namespace>:<name>=<issuer name>`. Set `oidcAudience` and name each issuer in
`oidcIssuer`; do not repeat a subject and issuer pair. The component passes the entries to Dispatch
in `DISPATCH_SESSION_MOVE_CONSUMERS`.

`projectOwnerFallback` (plain) renders `DISPATCH_PROJECT_OWNER_FALLBACK`: the lowercase email of a
full member, whom Dispatch makes, at boot, the owner of every project the migration left without
one. Unset, nothing renders.

### Broker-backed GitHub reads

`githubReadBrokerProfile`, `githubReadRepository` and `githubReadBrokerService` let Dispatch
read one GitHub repository through the broker. The reader uses the token projected for
`agentSecretsUrl` and `agentSecretsAudience` in place of the primary GitHub App key.

- `githubReadRepository` names the repository as `owner/name` and sets
  `DISPATCH_GITHUB_READ_REPOSITORY`.
  The broker reserves `none` as an owner name.
  The repository name must still be valid after removal of one trailing `.git`.
- `githubReadBrokerService` sets `DISPATCH_GITHUB_READ_BROKER_SERVICE`. Choose a service name
  other than `shared` or `person`. In `BROKER_SERVICE_LOGINS`, assign it to Dispatch's dedicated
  Kubernetes account, `system:serviceaccount:<namespace>:<hostname>`. Choose a `hostname` other
  than `default` so the broker can register that account.
- `githubReadBrokerProfile` names the broker profile and sets `DISPATCH_GITHUB_READ_BROKER_PROFILE`.
  Configure a direct broker release for the named repository with `github.value` set to
  `installations` or left at that default.
  Generated GitHub access words such as `github.example.read` return a bare token.
  Proxy-only profiles such as `DISPATCH_RESULTS_TOKEN` do not release the installation details
  Dispatch needs.

Use an `envoyImage` that supports broker-backed GitHub reads, including for deployments that
only serve results. Set all three reader inputs with `agentSecretsUrl` and `agentSecretsAudience`.
Leave the primary App private-key inputs unset.
The URL must name a DNS host or IP address.
A hostname made only of digits and dots must be a valid IPv4 address without a trailing dot.
Use HTTPS, or use HTTP on a loopback host.
Use the ASCII Punycode spelling of an internationalized hostname if its Unicode spelling produces different names for DNS lookup and the HTTP `Host` header.
An IPv6 zone identifier must use ASCII characters.
Omit the port for the scheme's default, or specify a port from 1 to 65535.
Kubernetes environment substitutions in the URL are refused.
Use a token audience without whitespace or control characters.
The component validates the inputs before rendering resources. The broker checks the account
binding and profile policy when Dispatch requests credentials.

For a merge window, list only that repository in `mergeWindowRepos`.
Set `mergeWindowContentsBrokerProfile` to a different direct profile with the same `installations`
response, scoped to that repository.
Limit the profile's GitHub permissions to `contents: read` and `metadata: read`.
The component sets `DISPATCH_MERGE_WINDOW_CONTENTS_BROKER_PROFILE` for the conflict worker's fetches.
Use a Dispatch image that also supports broker-backed fetches for the merge window.
Keep `mergeBotModes` off and leave `mergeWindowCIGateRepos` unset. Leave
`mergeWindowContentsBrokerProfile` unset when the reader has no merge window.

Set `verdictAppId` to the listener's verdict App ID. The component sets `DISPATCH_VERDICT_APP_ID`
on the serving Deployments. Dispatch uses it to exclude that App's `legion-verdict` run from
continuous integration (CI) evidence, including in results-only deployments.

### GitHub Apps

`appClientId`, `appId` (the App's numeric ID, as a string of digits), `appPrivateKeySecretName`
and `appPrivateKeySecretKey` (plain: the name and key of an existing Kubernetes Secret in the
component's namespace holding the App's PEM private key, as GKE SecretSync copies it from Secret
Manager, or the base64 of that PEM) turn on Dispatch's GitHub App: `DISPATCH_APP_CLIENT_ID` and
`DISPATCH_APP_ID` are plain env vars, and `DISPATCH_APP_PEM_B64` is a `secretKeyRef` to that Secret
and key. The component never creates that Secret and the Deployment does not wait on it: GKE
SecretSync creates it at run time from Secret Manager, so the pod starts once the Secret exists.
The key is never parsed here; Dispatch checks it at boot (an RSA private key, PKCS#1 or PKCS#8).
Setting the App also starts Dispatch's webhook redelivery sweep, which needs the NATS redelivery
bucket the hub's Dispatch user is granted (`DispatchPermissions`): a pod whose NATS user lacks it
exits at boot. With either group unset, nothing renders and the app's pod template is unchanged.

`githubLinkClientSecretName` and `githubLinkClientSecretKey` (plain, optional, set together with the App configured) name an existing Kubernetes Secret and its key in the component's namespace.
The key holds the GitHub App's existing OAuth client secret, which the account link's code exchange and refresh send to GitHub.
An external sync such as GKE SecretSync creates that Secret; the component never reads the value, creates the Secret or copies it into Pulumi config, outputs or state.
The app's container receives `DISPATCH_GITHUB_LINK_CLIENT_SECRET` as a `secretKeyRef` and `DISPATCH_GITHUB_LINK_CALLBACK_URL` as `<DISPATCH_SERVER_URL>/auth/github/callback`, using the same canonical origin as the `url` output.
Register that one callback in the GitHub App, even when Dispatch serves several origins.
The consumer orders the component after its SecretSync with `DependsOn`; the pod starts once the Secret exists.
Unset, neither variable renders and existing pod templates stay unchanged.
There is no `githubWebOrigin` input: Dispatch uses GitHub's own web origin by default.
Without the client secret, Dispatch refuses a link start with `503 GITHUB_LINK_UNCONFIGURED` rather than sending a browser to GitHub.

`verdictAppId` is an optional plain string with the primary App or a broker-backed GitHub reader.
It sets `DISPATCH_VERDICT_APP_ID` to the ID of the App that writes `legion-verdict`. Give it the
listener's verdict App ID from `aws:WebhookListener`'s `verdictAppId`, or `reviewerAppId` if the
listener uses that setting for verdicts. Where Dispatch and the listener consume `tester` and
`architect` checks as verdicts, they use this App identity to decide which checks to accept.

`mergeGroupCancels`, `cancelAppClientId`, `cancelAppId` (the cancel App's numeric ID), `cancelAppPrivateKeySecretName` and `cancelAppPrivateKeySecretKey` (all plain) turn on Dispatch's merge-group cancel.
Each entry of `mergeGroupCancels` is `<owner>/<repo>/<workflow file>`, such as `acme/widgets/ci.yaml`: a workflow whose runs of a replaced or removed merge group Dispatch cancels from GitHub's `merge_group` webhook.
The component renders the list in `DISPATCH_MERGE_GROUP_CANCELS`, in order, as given and separated by commas.
The cancel runs under a GitHub App of its own, never the App above: `DISPATCH_CANCEL_APP_CLIENT_ID` and `DISPATCH_CANCEL_APP_ID` are plain env vars, and `DISPATCH_CANCEL_APP_PEM_B64` is a `secretKeyRef` to the key `cancelAppPrivateKeySecretKey` of the existing Kubernetes Secret `cancelAppPrivateKeySecretName` in the component's namespace, which holds that App's PEM private key or the base64 of that PEM.
As with the App's key, the component never creates that Secret, the Deployment does not wait on it, and the key never enters Pulumi config, an output or the state: the component holds the Secret's name and key alone.
The component renders the three cancel App variables when it has the cancel App's inputs.
The four cancel App inputs are set all four or none, and a list needs them.
The cancel App renders without a list too, and Dispatch builds no cancel from it, so unsetting `mergeGroupCancels` alone turns the cancel off.
The component holds the list, whether the cancel App is set and its ID to the rules Dispatch's boot reads them by: the boot trims each value, counts a blank one as unset and takes a repeated entry once.
Two refusals of the list are the component's own, since each element of Pulumi's list is one entry: a lone blank element, which the boot reads as no list (it refuses a blank entry beside others), and an element holding a comma, which the boot splits at its commas.
The cancel App's key is never parsed here; Dispatch parses it at boot whenever the cancel App's three variables are set, with or without a list.
So after the cancel is turned off by unsetting only `mergeGroupCancels`, the Secret must still exist and its key must still parse, or Dispatch does not start.
The component renders these inputs whether or not the App above is set, but the cancel runs only where the Dispatch process also has its primary GitHub App, from the App's inputs or the data dir's `app.json`: that App's delivery intake records the `merge_group` events the cancel acts on, and without it the process logs `dispatch: merge group cancel off` and starts no cancel.
`clusterOnly` refuses each of the five.

### Azure embeddings and Legion state

The Azure embedder's inputs are another optional group, which takes no secret value either, and
which reaches the app's `envoy-dispatch` container alone. `azureEmbedEndpoint` turns meaning search
onto Azure AI Foundry: `DISPATCH_EMBEDDER=azure` and `DISPATCH_AZURE_EMBED_ENDPOINT`, the base URL
the embeddings route is appended to (`https://<resource>.services.ai.azure.com/models`). It comes
with `azureEmbedTokensPerMinute` (plain, a positive integer, the deployment's quota, rendered as
`DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE`), may come with `azureEmbedDeployment`
(`DISPATCH_AZURE_EMBED_DEPLOYMENT`; unset, Dispatch's default `embed-v-4-0`), and takes exactly one
credential form. The key form is `azureEmbedKeySecret`, a Secret Manager secret's resource path
holding the deployment's API key, read at run time as the NATS seed is: through the
SecretProviderClass `<hostname>-azure-embed-key` and its own CSI volume, mounted read-only at
`/var/run/secrets/azure-embed`, whose file `key` `DISPATCH_AZURE_EMBED_KEY_FILE` names, under a
grant of its own (`<hostname>-azure-embed-key-accessor`) the app Deployment waits for. The keyless
form is `azureTenantId` with `azureClientId`, an Azure managed identity's tenant and client ids,
rendered as `DISPATCH_AZURE_TENANT_ID` and `DISPATCH_AZURE_CLIENT_ID`: the kubelet projects a
service-account token for the audience `azureFederationAudience` (plain; unset,
`api://AzureADTokenExchange`), valid for an hour and rotated before it runs out, into the volume
`azure-federation` at `/var/run/secrets/azure-federation/token`, which
`DISPATCH_AZURE_FEDERATED_TOKEN_FILE` names, and Dispatch exchanges it with Microsoft Entra for an
access token on renewal. `azureEmbedEndpoint`, `azureChatEndpoint` and `azureRerankEndpoint` can each use that sign-in.
Without `azureEmbedEndpoint`, the embedder stays on Bedrock. The endpoint, deployment name,
key secret path and Azure IDs can come from other resources. Use a new `azureEmbedDeployment`
when changing the embedding model, because the vectors identify the deployment, not the model
([Search](../../../../docs/site/src/content/docs/dispatch/server/search.md)).

Three more inputs of the Azure embedder's group run a second deployment and a keep-warm.
Each is unset by default, and each needs `azureEmbedEndpoint`.
`azureEmbedHedgeDeployment` renders `DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT`: a second deployment
of the same model and version on the same endpoint, such as `eval-embed-v-4-0`, to which each
query embedding sends its second call with the same credential. Unset, both calls go to the
deployment `DISPATCH_AZURE_EMBED_DEPLOYMENT` names. The answer is compared as that deployment's
vectors whichever deployment answered, and the embedding queue never calls the second one.
`azureEmbedKeepWarmInterval` (plain) renders `DISPATCH_EMBED_KEEP_WARM_INTERVAL`, as written: a Go
duration of at least `1s`, such as `45s`, after which the endpoint's host, with no call from the
process for that long, gets one short query embedding, or `0` for no keep-warm. The component
refuses, naming the input, a value Dispatch would refuse at boot (no Go duration, negative, or
above 0 and below `1s`), one with whitespace at either end, and an empty one.
The component's floor of `1s` (`dispatchKeepWarmIntervalMin`) is a copy of Dispatch's own (`keepWarmIntervalMin` in `packages/envoy/cmd/dispatch/embedder.go`) that no test compares with it, so a change of one changes both.
`azureEmbedKeepWarmDeployment` renders `DISPATCH_EMBED_KEEP_WARM_DEPLOYMENT`, the one deployment
the keep-warm calls: the deployment `DISPATCH_AZURE_EMBED_DEPLOYMENT` names (`embed-v-4-0` when
`azureEmbedDeployment` is unset), which is also what unset means, or
`azureEmbedHedgeDeployment`'s. Dispatch refuses at boot a value that names neither, and checks but
does not use one while the interval is unset or `0`; the component does not check it, since both
deployments may be unknown until they resolve. The two deployments are Pulumi inputs and may be
another resource's outputs. Each of the three renders on the app's `envoy-dispatch` container only
when set, so with all three unset the keep-warm is off, both calls of a query embedding go to one
deployment, and the app's pod renders as it did before the three existed. Turning the keep-warm or
the second deployment on or off is one change of the inputs a stack gives the component, which
rolls the app's pods as any change of their environment does, and a stack's program passes the
component only the inputs it reads.

`azureRerankEndpoint` turns on the reranker of full searches. The app's `envoy-dispatch` container
alone then gets `DISPATCH_RERANKER=azure` and `DISPATCH_AZURE_RERANK_ENDPOINT`, the base URL of the
Azure account that holds the reranking deployment. It needs `azureRerankDeployment`, the
deployment's name (`DISPATCH_AZURE_RERANK_DEPLOYMENT`), `rerankTimeout`, a positive Go duration such
as `500ms` (`DISPATCH_RERANK_TIMEOUT`, which Dispatch refuses at boot from `15s` up), and the
keyless sign-in. Dispatch then reranks only a full search whose request asks for it. The optional
boolean `rerankEverySearch` renders `DISPATCH_RERANK_EVERY_SEARCH`: `true` renders `on`, which
reranks every full search, and `false` renders `off`; unset, nothing renders and Dispatch takes
`off`. After the timeout a search keeps the order it had. The endpoint and the deployment can come
from other resources; `rerankTimeout` and `rerankEverySearch` are plain. The reranker needs no Azure
embedder. To turn it off, unset the four inputs, and the sign-in too where nothing else uses it.

For a Dispatch image that supports the older answerer, set one form: Azure's `azureChatEndpoint`,
`azureChatDeployment` and `azureChatTokensPerMinute` with the keyless sign-in (and optional
`azureChatApiVersion` and `azureChatScope`), or `chatEndpoint`, `chatModel` and `chatTokenSecret`
for an OpenAI-shaped endpoint. The latter mounts the token from Secret Manager for the app alone.

`legionStateTokens` lists the read-only bearers Dispatch's Legion state intake presents when it
reads a project's Legion daemon whole (`GET /legion/v1/state?view=observed`), which a daemon
answers only for a credential of its own: one entry per project whose daemon Dispatch reads, the
project's key (`project`, a Dispatch project key named once), the daemon's URL as that project's
Legion daemon setting names it (`stateUrl`), and the Secret Manager secret's resource path
(`secret`) whose value is the bearer that daemon's `state_token_file` holds. Every entry is
mounted through the one SecretProviderClass `<hostname>-legion-state-tokens` and its CSI volume,
read-only at `/var/run/secrets/legion-state-tokens`, as the file named by its project key, the
directory `DISPATCH_LEGION_STATE_TOKEN_DIR` names, each under a grant of its own
(`<hostname>-legion-state-token-<key>-accessor`, the key in lower case) the app Deployment waits
for. Each `stateUrl` is bound to its project's bearer in `DISPATCH_LEGION_STATE_TOKEN_URLS`, and
Dispatch presents the bearer to that URL alone: a caller who may write a project's Legion daemon
setting need not be one who may hold its bearer, so a read of a setting that names another URL
fails before any request, and its log line names the project and both URLs. After a project's
daemon moves, change its entry's `stateUrl` with its setting. The CSI driver writes the files when
a pod starts, and the component's cluster turns on no Secret Manager rotation, so a new token
version reaches Dispatch only when its pods restart: after a rotation, restart the project's
daemon, which reads `state_token_file` at boot, and then restart the Dispatch app Deployment, or with
`roles` the Deployment of each entry that runs `worker`, the one role that reads the daemon. Between
the two restarts, Dispatch's whole reads of that daemon answer 403. The component refuses a key
that is no Dispatch project key, a key named twice, a `stateUrl` that a Legion daemon setting
cannot hold (an absolute http(s) URL with a host and no path, user, query or fragment), and an
entry with no secret. Unset, nothing of it renders, and the intake's reads present no credential.

### Meaning search

Seven optional plain inputs set how Dispatch searches by meaning and builds its meaning graphs.
Each renders one variable on the `envoy-dispatch` container, in every mode that runs Dispatch, and
only when given: with none given, nothing renders and existing pods stay unchanged.

| Input | Variable | Unset, Dispatch uses | What the component accepts |
| --- | --- | --- | --- |
| `meaningVectorArms` | `DISPATCH_MEANING_VECTOR_ARMS` | `off` | A boolean: `true` renders `on` and `false` renders `off`. |
| `meaningSlots` | `DISPATCH_MEANING_SLOTS` | `4` | An integer of at least 2, and at most a fifth of the system pool of the app that runs `api`, which is its shared pool less the 4 connections of the request pool: by default 8, or 7 where that app also runs `worker`. |
| `meaningPrewarmScope` | `DISPATCH_MEANING_PREWARM_SCOPE` | `graphs` | `graphs` or `rerank`. |
| `meaningPrewarmSessions` | `DISPATCH_MEANING_PREWARM_SESSIONS` | `1` | An integer of at least 1. |
| `meaningGraphBuildMemory` | `DISPATCH_MEANING_GRAPH_BUILD_MEMORY` | `1GB` | A whole number and `kB`, `MB`, `GB` or `TB`, such as `44GB`: at least `64MB`, at most `2147483647kB`, and at most `44GB` when `meaningGraphBuildWorkers` is above 0. |
| `meaningGraphBuildCpus` | `DISPATCH_MEANING_GRAPH_BUILD_CPUS` | `1` | An integer of at least 1 plus `meaningGraphBuildWorkers`. |
| `meaningGraphBuildWorkers` | `DISPATCH_MEANING_GRAPH_BUILD_WORKERS` | `0` | An integer from 0 to 8. Above 0, set `meaningGraphBuildCpus` too. |

The component refuses a value Dispatch would refuse at boot, naming the input, before it registers
a resource. As Dispatch does, it ignores whitespace around the two string inputs and takes a blank
one as unset. Its rules are a copy of Dispatch's own (`meaningGraphBuildBudget`,
`meaningVectorPrewarm`, `meaningSlots` and `checkMeaningSlotConnections` in
`packages/envoy/cmd/dispatch`) that no test compares with them, so a change of one changes both.

Size the three build inputs by the database, not by the pod: the builds run in PostgreSQL. The
settings' own descriptions in `packages/envoy/cmd/dispatch/settings_meaning_vectors.go` and
`settings_meaning_prewarm.go` give the sizing rules.

Changing any of the seven replaces the app's pods. `clusterOnly` refuses each of them, since that mode
runs no Dispatch.

Set `meaningVectorArms` to `true` only once the `meaning_vectors` fill is done and the graphs are
built and recorded warm. Until the graph of a large project's issues or asks is warm, a search that
runs out of its time for walks of such graphs leaves them out, and its answer is marked
`degraded: "meaning_partial"`.

### Web search

`webSearchKind`, unset by default, names the search service that the command bar's runs search
the web through, and renders `DISPATCH_WEB_SEARCH_KIND` in the app's `envoy-dispatch` container.
The component passes the kind as given: a Dispatch build refuses to start with a kind it does not
hold, and names the kinds it holds. `webSearchEndpoint`, optional, renders
`DISPATCH_WEB_SEARCH_ENDPOINT`, the service's address where it is not the service's own.
`webSearchKeySecret`, optional, is the Secret Manager secret's resource path whose value is the
service's key. The component mounts it through the SecretProviderClass `<hostname>-web-search-key`
and its CSI volume, read-only at `/var/run/secrets/web-search`, as the file `key` that
`DISPATCH_WEB_SEARCH_KEY_FILE` names, under the grant `<hostname>-web-search-key-accessor` that the
app Deployment waits for. Dispatch reads the file at each search. The CSI driver writes the file
when a pod starts, so a new key version reaches Dispatch when its pods restart. A kind whose
service needs no key, such as `model`, takes no key secret. The component refuses
`webSearchEndpoint` or `webSearchKeySecret` without `webSearchKind`, and an empty
`webSearchKind`. Unset, nothing of it renders, and Dispatch starts with no web search.

### Input validation

Every image must be pinned by SHA-256 digest. Verify an `envoyImage` digest from
`ghcr.io/cybermonklabs/legion/envoy` before pinning it, with the `gh attestation verify` command
[Running Dispatch](https://cybermonklabs.github.io/legion/dispatch/running-dispatch/) gives. The
component requires `hostname` to be a lowercase DNS label and refuses labels with `--` as their
third and fourth characters unless they are valid Punycode. The front door puts
`<hostname>.<tailnetDnsName>` on a certificate. The component checks the hostname before
registering any resources, in every mode, so a sandbox or cluster-only stack can add a front
door later. In every mode it also refuses the hostname
`merge-bot-runner`: the app runs as ServiceAccount `<hostname>`, so that hostname would make the
app's account the merge bot runner's. The component also refuses invalid tailnet DNS
names, tags, image references, a `signInDomain` Dispatch would refuse at its boot (any whose text,
trimmed of surrounding whitespace as Dispatch trims it, is not a lowercase DNS name in ASCII of two
labels or more, each of at most 63 characters, at most 253 in all, the rule `signInWorkspaceDomains`
entries are held to once IDNA lookup has made them ASCII; the domain renders trimmed), a
`signInClientId` of whitespace alone, which Dispatch trims to nothing and refuses to boot without,
namespaces, allowed namespaces, an `appCpu`, `appMemory`, `proxyCpu`, `proxyMemory`,
`appEphemeralStorage` or `proxyEphemeralStorage` outside
Autopilot's bounds for the app pod (above), a `pprofPort` outside 1-65535 or on a port the app pod
already binds (above), a `replicas`,
`frontDoorReplicas` or `listenerReplicas` below 1, a
`natsReplicas` outside 1 to 5 or a `streamMaxBytes` below 1, a `senderMessagesPerMinute` outside
1 to 60000, a `senderMessageBurst` below 1 or without `senderMessagesPerMinute`, a `consumerNames`
other than `fixed` or `fresh`, a `roleDelivery` other than `listener` or `service`, a `sessionDelivery` other than `listener` or
`envoy`, `dispatchEndpoints` without `natsAudience`, a `priorityClassName` that is empty, not a DNS subdomain or a
`system-` class, an
`appPdbMinAvailable`, `frontDoorPdbMinAvailable` or `listenerPdbMinAvailable` outside 1 to its
Deployment's replica count, a `databaseAvailabilityType` other than `ZONAL` or `REGIONAL`, a
`databaseVersion` that is not `POSTGRES_17` or later, a negative `signingKeyGenerations` entry,
which names no resource, or a repeated one, which would render the same key twice and which the
server refuses at its boot, a `signingKeys` with a second generation, with one beside
`signingKeyGenerations`, with a negative one or a repeated entry, or with an entry that gives
neither a generation nor a Secret or gives both, one half of a Secret's name and key without the
other, a name in one of these that is not a DNS subdomain or is `<hostname>-dispatch`, a key that
is no Secret's key, missing inputs, and nkey seeds in its own name and in plain inputs
before it registers a resource; it refuses the two NATS
credentials together and neither of them: `natsAudience` beside `natsSeedSecret`, naming
`natsAudience`, and neither, naming `natsSeedSecret` (`natsSeedSecret is required unless
natsAudience is set`); it refuses a `natsAudience` holding whitespace or a control character
anywhere, as a clustered hub listener's `oidcAudience` is refused (the broker trims its own
`BROKER_NATS_K8S_AUDIENCE`, so a token for an audience with leading or trailing whitespace would
never verify), and a `natsAudience` equal to another audience the component renders, since a
token minted for one would be spendable at the other, or to `oidcIssuer`, whose URL the API
server of its cluster takes as an audience on GKE, each naming `natsAudience`, the second also
naming the other: `agentSecretsAudience`, the
listener's own audience (its URL, `http://<hostname>-listener.<namespace>.svc.cluster.local:9020`),
`oidcAudience`, `oidcIssuer` or any issuer URL of its named entries, or the keyless Azure form's
(`azureFederationAudience`, or `api://AzureADTokenExchange` while that is unset); it
refuses an `agentSecretsUrl` or an `agentSecretsAudience` whose partner input is missing, an
`oidcIssuer` with no `oidcAudience`, an `oidcIssuer` that is neither one https issuer URL nor
named entries of such URLs that Dispatch reads, a `publicOrigin` that breaks the rule its own paragraph states or is set beside the
tailnet inputs and `iapAudience`,
a `servedOrigins` or `formerOrigins` entry that is not an origin written as a browser writes it or that shares a host name with another address of Dispatch's (the canonical address, the front door's name, or an entry before it in either list),
a `servedOrigins` entry that is `http` or whose host Google refuses in a redirect URI while the sign-in inputs are set,
a `trustedProxyRanges` entry that is no CIDR written as its network, is an IPv4-mapped IPv6 prefix or is `/0`,
a `conversationFrameOrigins` entry that is not an `https` origin written as a browser writes it or that shares a host name with an address of Dispatch's (the canonical address, the front door's name, a `servedOrigins` or a `formerOrigins` entry),
a `preStopSeconds` below 1, a `terminationGracePeriodSeconds` under `preStopSeconds` plus 30,
a `migrateDeadlineSeconds` below 120, above 9,223,372,036 or without `migrateStep`,
a `loadBalancerSourceRanges` or `networkEndpointGroupName` beside the tailnet inputs,
an `iapAudience` without `publicOrigin` or `signInDomain` or beside
`signInClientId`, `signInClientSecret`, `signInClientSecretName`, `signInClientSecretKey` or
`signInWorkspaceDomains`, and, once it resolves, an
`iapAudience` of another form than a backend service's, a `signInWorkspaceDomains` without the
sign-in inputs or with an entry its paragraph's rule refuses, an
`appClientId`, `appId`, `appPrivateKeySecretName` or `appPrivateKeySecretKey` set without the
others (each missing input named), an `appId` that is not digits or is outside 1 to
9223372036854775807 (Dispatch reads it as an int64), an
`appPrivateKeySecretName` that is not a DNS subdomain, an `appPrivateKeySecretKey` that is no
Secret's key (as `seedSecretKey`'s rule above), a `githubLinkClientSecretName` or
`githubLinkClientSecretKey` set without the other or without `appClientId`, a
`githubLinkClientSecretName` that is not a DNS subdomain, a `githubLinkClientSecretKey` that is no
Secret's key, a `verdictAppId` without a primary App or broker-backed GitHub reader, or a value
outside 1 through 9223372036854775807, blank, nonnumeric or with a leading zero,
a `mergeGroupCancels` entry (named by its index) that is blank, that is not `<owner>/<repo>/<workflow file>`, whose repository `mergeWindowRepos` would refuse, or whose workflow is no file name ending in `.yaml` or `.yml` (letters, digits, `_`, `.` and `-`, starting with neither `.` nor `-`, with at most 251 characters before that ending), each checked with the whitespace around it trimmed,
a `mergeGroupCancels` without the cancel App, a cancel App set in part (each missing input named, a blank value counting as unset), a `cancelAppId` that Dispatch does not read as a decimal number from 1 to 9223372036854775807 (a signed 64-bit integer), a `cancelAppPrivateKeySecretName` that is not a DNS subdomain, a `cancelAppPrivateKeySecretKey` that is no Secret's key,
and an `agentSecretsUrl` that is not an absolute http(s) URL with no path, which the inputs of
"Broker-backed GitHub reads" narrow to https, or http on a loopback host, along with the other
refusals that section lists; and,
of the Azure embedder's group, any `azureEmbed` input without `azureEmbedEndpoint`, an endpoint
without `azureEmbedTokensPerMinute` or with one below 1, both credential forms or neither, an
`azureEmbedKeepWarmInterval` that is empty, no Go duration as written, negative, or above 0 and
below `1s`, `azureTenantId` or `azureClientId` without the other, an `azureFederationAudience`
without them or empty, and any of the three without `azureEmbedEndpoint`, `azureChatEndpoint` or
`azureRerankEndpoint`; and, of the reranker's inputs, `azureRerankDeployment`, `rerankTimeout` or
`rerankEverySearch` without `azureRerankEndpoint`, that endpoint without either of them or without the keyless sign-in,
and a `rerankTimeout` that is not a positive Go duration below `15s`.

With the tailnet group otherwise complete, the component refuses these before registering
anything:

- Neither credential: `one of tailnetAuthKey or tailnetIdentity is required (the tailnet inputs
  are set together or not at all; unset: tailnetAuthKey or tailnetIdentity)`.
- Both credentials: `tailnetAuthKey and tailnetIdentity cannot both be set`.
- An invalid `tailnetIdentity` field: `tailnetIdentity.clientId must be nonempty and contain no
  whitespace, control characters, '?' or '&'`, `tailnetIdentity.audience must be nonempty and
  contain no whitespace or control characters`, or `tailnetIdentity.googleServiceAccount must be
  <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids`.
  Each ID has 6 to 30 characters: a lowercase letter first, a lowercase letter or digit last,
  and only lowercase letters, digits and hyphens between them.

An nkey seed in any `tailnetIdentity` field is refused even when the group is incomplete:
`tailnetIdentity.clientId holds an nkey seed (not echoed)`,
`tailnetIdentity.audience holds an nkey seed (not echoed)`, or
`tailnetIdentity.googleServiceAccount holds an nkey seed (not echoed)`.

Setting `tailnetIdentity` alone in an otherwise valid sandbox sets the tailnet group in part.
The component refuses it as `tailnetDnsName "" must match
^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.ts\.net$ (the tailnet inputs are set together or not at all;
unset: tailnetDnsName, tags, tailscaleImage, frontDoorToolsImage)`.

Once each Pulumi input resolves, before any child takes it, it refuses a seed in
`tailnetAuthKey`, `signInClientSecret`, `natsSeedSecret`, `databaseWaitsFor`, `databasePassword`,
`azureEmbedEndpoint`, `azureEmbedDeployment`, `azureEmbedHedgeDeployment`,
`azureEmbedKeepWarmDeployment`, `azureEmbedKeySecret`, `azureRerankEndpoint`,
`azureRerankDeployment`, `azureTenantId`, `azureClientId` and `existingDatabaseInstance`; a blank or
whitespace-only `tailnetAuthKey`, `signInClientSecret` or `databasePassword`, none of which can work
blank (the front door cannot join the tailnet, Dispatch refuses a blank sign-in secret at boot, and
no login takes a blank password) — each a
refusal naming the input and never echoing it; and a `natsUrl` that holds a seed, is local
(without `natsInCluster` the pods reach NATS only through the front door's SOCKS5 proxy, and
with it they dial the URL themselves, so a loopback address would have them dial themselves), is
empty, or holds a comma or a control character, each a refusal naming `natsUrl`. It requires
both `gcp` and `random` providers, a `tailscale` provider too wherever it builds the front door,
and with `clusterOnly` a `gcp` provider alone. It creates its Kubernetes provider from the
cluster's stable exec-plugin kubeconfig, so the machine running Pulumi needs
`gke-gcloud-auth-plugin`; with `clusterOnly` it creates no Kubernetes provider and needs no
plugin for one.
The kubeconfig carries no access token, because one from the `gcp` provider expires in about an
hour: each preview would then show the Kubernetes provider changing, and the token would be stored
in the stack's state.
The kubeconfig is the component's own cluster's, or the one it renders from the lookup of the
cluster `existingCluster` names. With `existingCluster` the provider also carries
`clusterIdentifier`, the cluster's issuer. The refusals of `existingCluster`,
`existingDatabaseInstance`, `existingNetwork` and `regionalNetwork`, and the reason for each, are
under A cluster and a database instance the component does not
make.

## Workload identity outputs and grants

The generated `principal` output is the Kubernetes service account's Workload Identity principal,
`principal://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<project id>.svc.id.goog/subject/ns/<namespace>/sa/<hostname>`,
built from the cluster's own Workload Identity pool, so it resolves only once the cluster that
creates the pool exists. The pool is the component's own cluster's, or the one the lookup reports
for the cluster `existingCluster` names, which exists already. The app's Cloud SQL Auth Proxy
needs `roles/cloudsql.client` on the
project for that principal, which the component does not write, since writing a project IAM
member needs `resourcemanager.projects.setIamPolicy`: the consumer grants it from a program whose
identity holds that permission, building the member from the principal's known form rather than
from the `principal` output, which resolves only once every child has registered, the app
Deployment's readiness wait included, and that wait needs the grant already in place. Whether IAM
accepts that member before the project's first Workload Identity cluster creates its pool is
unproven; if it refuses it,
the first apply stops at the app's readiness wait, and a grant made then lets the next apply
finish. The component itself grants that
principal `roles/secretmanager.secretAccessor` on the NATS seed secret, on the Azure key
secret when `azureEmbedKeySecret` is set, on `chatTokenSecret` when `chatEndpoint` is set, on `webSearchKeySecret` when it is set, and on each `legionStateTokens` secret, and grants the listener's own account, `<hostname>-listener`, the same role on the NATS seed
secret alone (`<hostname>-listener-nats-seed-accessor`). It grants each of the two accounts the
NATS seed a second time by its uid,
`principal://iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<project id>.svc.id.goog/kubernetes.serviceaccount.uid/<uid>`
(`<hostname>-nats-seed-uid-accessor` and `<hostname>-listener-nats-seed-uid-accessor`), a member
that only the account its cluster's API server gave that uid holds, where the member by name is
held by an account of that namespace and name in any cluster of the project's pool. Each takes its
account's `metadata.uid`, so it registers after that account, and an account made again under a
new uid replaces it. An update in which an account has no uid fails, naming the account. A preview
that cannot dry-run an account's create (a namespace the same update creates, as when Dispatch is
turned on after `clusterOnly`, on the move onto `existingCluster` without `existingNamespace` and
on a change of `namespace`; a cluster the preview cannot reach; server-side apply's
`AlreadyExists`) shows that grant's member as unknown. This release keeps the grants by name
beside them, so a running pod mounts the seed through either while a consumer moves; a later
release drops the grants by name. With `natsAudience` none of these four seed grants is
registered, by name or by uid, since no pod mounts the seed: neither account can read it, the
listener's account holds no grant at all, and the listener's uid is not read. With
`callerOwnsNetworkAdmissionAndSeedIam` none of the four is registered either, the consumer's other
program granting the seed, and with `natsSeedGrantsByUid: false` neither grant by uid is
(Network admission and the NATS seed's IAM that another program
owns). Without
`natsAudience`, the app and the listener, which mount the seed, each wait for their own account's
grants that the component registers, as
the app waits for the Azure key's and the chat token's. IAM can take minutes to apply
a new binding (Google cites typically two, sometimes seven or more), and a pod restarts until it
can mount. Each pod runs as an account of its own: the app as `<hostname>`, the listener as
`<hostname>-listener` and the front door as `<hostname>-tailnet`, so only the app's pods can
project a token naming `<hostname>`, the one account the listener takes a send's role mark from.
The app's and the listener's accounts hold no Role: no pod creates a Secret, since each front-door
node keeps its tailnet state on its own pod's `emptyDir`, and the front door's account's Role lets
it `get` and `patch` only the Secret `<hostname>-tailnet-tls`, so no account of the component may
create a pod or a service-account token.

The `serviceAccountIssuer` and `serviceAccountSubject` outputs are the issuer and subject of the
app's Kubernetes service-account tokens (the listener's and the front door's pods run as accounts
the subject never names): the cluster's own issuer,
`https://container.googleapis.com/v1/projects/<project id>/locations/<location>/clusters/<cluster name>`,
and `system:serviceaccount:<namespace>:<hostname>`. For the component's own cluster, `<location>`
is `region` and `<cluster name>` is `hostname`. With `existingCluster` they are the location that
the lookup reports and the name that `existingCluster` gives. The keyless Azure form rests on
them, for the embedder and the reranker: the
managed identity `azureClientId` names holds a federated identity credential whose issuer is
`serviceAccountIssuer`, whose subject is `serviceAccountSubject` and whose audience is
`api://AzureADTokenExchange` (or the `azureFederationAudience` set), which admits the app pods'
projected tokens and no other, and the identity needs a role on each Azure AI Foundry resource that
lets it call each deployment it is given: the embedding, the chat and the reranking deployment's.
The component writes nothing in Azure: the consumer's Azure program
declares the credential and the role from these two outputs.

The `serviceAccountUid` output is the `metadata.uid` of the app's ServiceAccount `<hostname>`, as
the cluster's API server gave it: in the uid form above it names the app's pods and no account of
the same namespace and name in another cluster of the project's pool, which `principal` names
too. Like every output of the component it resolves only once every child has registered, the
app Deployment's readiness wait included. So a consumer grants by it only a role the app does not
need to become ready; `roles/cloudsql.client`, which that wait needs, stays on the principal's
known form, as above. In a preview that creates the account it is the uid the API server's dry
run of the create answers, which the create replaces, or unknown where no dry run can be made.
With `clusterOnly` it is `""`.

The `listenerServiceAccountUid` output is the `metadata.uid` of the listener's ServiceAccount
`<hostname>-listener`, read as `serviceAccountUid` is, where the listener's pods mount the NATS
seed. A consumer that grants the seed itself names the listener's pods by it in the uid form above,
once an apply has finished: like `serviceAccountUid`, it resolves only after the Deployments'
readiness waits, which need the seed's grants by name already in place.
With `natsAudience`, where no pod mounts the seed and nothing reads that uid, and with
`clusterOnly`, it is `""`.
