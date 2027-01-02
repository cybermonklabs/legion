# Envoy infrastructure architecture

The Go module `github.com/sjawhar/envoy/infra` deploys [Envoy and Dispatch](../ARCHITECTURE.md) through a Pulumi component plugin and supplies the `envoy-infra` command for operations outside Pulumi.
[README.md](README.md) lists the components and operator commands, and [AGENTS.md](AGENTS.md) has the development conventions.

## Layers and dependencies

- `provider` registers the component types that the `host`, `aws` and `gcp` packages implement.
  `core` holds shared validation and rendering, and the component packages turn that configuration into cloud or host resources.

- `core` defines the three webhook queues and which program can publish or consume each one.
  It defines the backlog thresholds for the two work queues.
  The AWS and Google Cloud components translate those roles into queue or topic permissions.
  The Amazon page counts visible and in-flight messages.
  On Google, Cloud Monitoring evaluates the sum of each work subscription's regional Pub/Sub backlog and pages separately when a subscription stops reporting.
  [Webhook intake](README.md#webhook-intake) lists the policy settings.
  The public receiver gets its own identity and can read only the signing secrets.
  The listener and operator command use separate identities to take pending and failed events, respectively.

- `eventstore` renders the ClickHouse server and its logins, the Keeper ensemble, the backup script and login, and the bus reader's configuration and environment without cloud SDK types.
  The AWS and Google Cloud components turn those outputs into their own resources, so both use the same files and the bus reader runs the configuration exercised by Envoy's store tests (`internal/dispatch/telemetry` in the parent module).

- Go allows this module to import the parent module's internals because its import path is nested under Envoy's.
  Packages reached by `go list -deps ./cmd/...` are release inputs, so `core` keeps small listener rules local to avoid making the rest of the listener's implementation a release dependency.
  `core` imports Envoy's `natslayout` and its verifier so the layout ships at the infrastructure version that applies it.
  The verifier brings in NATS server subject validation for the plugin and command.
  `core` takes the names of the login levels from Envoy's `natslevel`, `census` the level tags of a client, and `barrierread` the records.

- `hubfile` is the one place in Go that knows which `auth.conf` and `nats.conf` a clustered hub's servers are told to run.
  It starts from the StatefulSet and reads what the pod template, or a pod, mounts as its volume `config` or `hub-file`, as the kubelet writes it.
  The two forms of a hub's file have a name each, so the StatefulSet alone says which form a hub has.
  So a caller names no ConfigMap, and gets the right file in the middle of a roll too.
  A server that a change took out of the declared range runs until its clients are gone, so the files of the pods are an error while such a server has a pod.
  The status cannot show it alone, because it does not count a pod that the controller has just made, so `hubfile` also gets the pods beside the range by name.
  The doc comment of `OfPods` names the two cases in which a server far above the range is still left out.
  A StatefulSet that changes while `OfPods` reads its pods is an error too, and another call can pass.
  It guesses nothing: a volume that does not name one whole file, or a ConfigMap whose name holds the hash of another text, is an error that names the object.
  Programs of other repositories call it, so it takes a Kubernetes client and needs no more than `get`.
  The legacy-subjects gate is a shell script, so it repeats the rules for `auth.conf`, for its ConfigMap's name and for the servers that the StatefulSet declares, in `packages/envoy/scripts/lib/hub-file.sh`: change the two together.

- `accountgate` compares a hub's accounts in a deploy, with Envoy's `natsproof` and `natscensus`.
  Its two halves share no access: the deploy reads and writes Kubernetes objects and reaches no server, and the Job reads the servers' monitoring ports, may only `get` and signs in nowhere.
  The Job judges only a complete reading of the hub and else reads again, because each state of a server that it takes for complete by mistake fails a right deploy or passes a wrong hub.
  `natscensus.ReadMonitoredAccounts` says whether a server answered and was ready, `natsproof` whether each declared server and no other answered, from one start and with the hub's file, and `accountgate` what the StatefulSet has to show beside them.
  The Job prints a digest and the deploy writes the proof, so an account that can start pods with the Job's identity can write no proof.
  The Job finds the servers by the Endpoints of a Service and not by the pods, because its identity holds no right on pods.
  It reads no EndpointSlices, though Kubernetes deprecates Endpoints for them: their names are generated, so a Role could not name the ones of one Service.
  The Job also looks for a reader whose deliveries a store takes, or will take after the deploy.
  Only the release that makes the stores knows which subjects they will take, and it can be another one than the comparison's.
  So an init container of the Job asks that release's own `envoy-infra`, in the image of the Job that makes the stores.
  It always succeeds, because the deploy reads the log of the comparison alone: of a container that failed before it, the deploy can show the exit code and Kubernetes' reason, and not what it printed.

- `fanoutcmd` is the operator's repair of a stop of fan-out.
  It takes the judgement of one server's answer from fan-out's `signkey`, the decision on the entries of `envoy-lacking-servers` from Envoy's `topology`, and the servers of each store from `topology.ServersOf`.
  Its own rules are the decision over one or three servers, and which of them gets an entry for a wrong message.
  That entry is a person's, because a comparison of counts finds such a server equal to the others and may end an entry of any other kind but a recovery's.
  The command names no server for a repair while it could not read a note or not tell which store the note is about, because each server can hold the last copy of that note's message.
  Each set of servers has its own namespace and its own `envoy-lacking-servers`, whose readers refuse an entry that names a server of another set.
  It imports nothing else of fan-out, because every package that `cmd/envoy-infra` reaches is an input of its release.
  The operator may ask for no information of the mailboxes or of `envoy_fanout`, so the command reads from the refusal of a step-down which server leads, and takes the names of the servers from their StatefulSet or from `--servers`.
  The operator may read a note only by a direct get, which any server answers, also one that is behind.
  So the leader has to confirm the note's number: it names that number as it refuses a write that it can never take.
  A leader that cannot open the note's storage block answers as if there were no note.
  So the command asks several times before it believes that there is none, and no answer takes back a number that a server has shown.
  No answer to a read names its server, so a reading counts only between two such refusals that lie closer together than an election.
  Its entry goes out before a note does: an interruption between the two leaves a note, and the next run asks the servers again.
  For a hub outside Kubernetes the operator names one server that stands alone, or the three of a cluster, with `--servers`.
  Only these names are compared with those of the servers that hold the log, because a person can leave a server out or misspell its name, and a StatefulSet cannot.
  The command writes no entry there, because nothing reads one, and it refuses no hour, because only the machines of a hub in Kubernetes restart at night by plan.
  A server that stands alone refuses every step-down, so the command sends it none, and a reading counts only if the connection is to the server of that name before and after it.
  One name for a server of a cluster is an error, because another server could give the answers.

- On a clustered hub with accounts, a server takes a new file only by a restart.
  A server that takes an account in at a reload does not learn what clients on the other servers follow in it, and a message that no store keeps then gets lost.
  So nobody changes a file that a server may still start with: each text of `auth.conf` has an immutable ConfigMap of its own, and `nats.conf` stands in the pod template beside its name.
  A roll that is held keeps each held server's file with no code of ours, because Kubernetes gives that server the template from before.
  The name holds the text's hash and is not random, so the way back from the middle of a roll restarts no server that never left the file.
  That name can exist already, and Pulumi's Kubernetes provider refuses to make an object that exists.
  So this object alone has a provider that takes it over, since the same name means the same text.
  The text does not stand in the pod template, because all annotations of a pod hold 256 KiB together and a hub's file is larger.
  A hub has accounts from its first start or never, so nothing moves the file of a running server from one form to the other.
  A deploy that would do so fails, in a preview too, at a Pulumi hook that reads Pulumi's record of the old inputs and asks the cluster nothing.
  The hook stands on `<release>-config` as well as on the StatefulSet, because that ConfigMap is written first, and a running server without accounts starts with its text.

- A clustered hub's server starts with the file that the pod's first container chooses, `recovery-switch`: the normal one, or the recovery file, which admits the administrator alone.
  The choice stands in the ConfigMap `<name>-recovery`, whose content no deploy changes, so an administrator closes and opens the servers without one.
  That container runs the reloader's image, because NATS's own image has no shell, and the server keeps its own entrypoint, so that each signal reaches it.
  It looks for the mount itself before it reads the switch, because a switch that is not mounted yet must not count as an empty one.
  The entry `administrator` closes the servers by being there, whatever it holds: a pod starts NATS with the normal file only where the entry is absent.
  Where it holds no bcrypt hash, the server does not start, since an administrator who made a mistake with the hash still means to close the hub.
  NATS would also take plain text there as the password itself.
  The chart renders both files from the same values, so they cannot differ in the cluster or in JetStream.
  On a hub with accounts the recovery file stands in the pod template, because the name of the ConfigMap there is the hash of `auth.conf` alone.
  So it leaves out what the accounts export to each other: the administrator signs in to each of them.

## Component contracts

- Resolve and validate inputs in a pure function, such as `host.resolveListener` or `gcp.newSettings`, before checking providers or registering resources.
  Before registering the component or any child, call `providers.Require` for each provider package the component will use.
  Every child inherits an explicit provider from the component, with no fallback to a default provider.

- Plain Go fields take values the consumer knows when its program runs.
  An output of another resource reaches a component through a `pulumi.*Input` field.
  Fields that hold secrets carry `provider:"secret"`.

- Report invalid input fields with `core.InputError`.
  Refuse a NATS NKey seed at the input boundary with `bus.HoldsSeed` and `core.SeedRefusal`, which names the input path and keeps the seed out of the error.

- `aws:NatsService` checks the version of the consumer's explicit AWS provider before registering resources.
  The consumer selects the patched version and its download URL on that provider, and the children inherit it.
  Provider selection comes from that explicit registration, independent of component SDK pins and child resource versions.

- A component asks the Kubernetes API itself, beside its Pulumi provider, only where a change could harm what runs in the cluster and neither its inputs nor Pulumi's record shows that.
  It asks in a hook before the write that could do the harm, and ends the deploy there where the API does not answer or refuses.
  The one case is the hook of `gcp/clusteredhub_proofs.go`, on a hub with accounts, which takes the proof of them away, because none may stand while a server changes.
  It writes, so it runs in an update alone, and it needs `get` and `update` on that ConfigMap.

- A kubeconfig that `gcp:Dispatch` renders, or that `gcp:ClusteredNatsHub` renders from `gkeCluster`, reaches the component's Kubernetes provider plain (`pulumi.Unsecret`), also where the CA certificate came as a secret.
  A preview's event log writes a secret provider input as `[secret]`, so a reader of the log, such as a check that names the cluster that a refused Kubernetes write goes to, can read only a plain kubeconfig.
  A rendered kubeconfig holds no credential: it holds the cluster's endpoint, CA certificate and name, and its user runs `gke-gcloud-auth-plugin`.
  Dispatch's CA certificate comes secret because the Google provider marks the cluster's whole `masterAuth` secret for the client key in it, which no rendered kubeconfig takes.
  The hub checks each `gkeCluster` value before it renders, so no value adds a line to the kubeconfig or brings a private key into it.
  A kubeconfig that a caller writes can hold a token, a password or a client key, so it reaches the provider as a secret, however the caller gave it.

- The calls a `seed` store mode makes determine the secret-store permissions an operator must grant.

- The `aws:Dispatch` bootstrap runs as the server's master login against a database owned by Dispatch's login.
  It excludes `public` from its search path so a function another login defines there cannot run as the master, and it names `public` as the schema for each extension it creates.
  A server below PostgreSQL 17 fails bootstrap before the service, backup or restore changes.

- `gcp:Dispatch` renders one Deployment for each entry of its `roles` input from a copy of the server's role and pool table, which a test holds equal to the server's; the entry that runs `api` is the one the app Service selects, and its Deployment waits for every other entry's.
  With `roles`, every Deployment of the component waits for the migrate Job unless `migrateStep` is false, so a migration that fails changes none of them.
  It refuses an entry that runs `api` without `rooms` or `rooms` without `api`, because no Service routes the document socket apart from the API, and a document room's state does not yet survive the loss of its process.

- `gcp:Dispatch` replaces its migrate Job on any change and never updates it in place, because Kubernetes refuses a change of a Job's pod template.

- `aws:Dispatch` runs `envoy-dispatch migrate` in the server's own container, before the server.
  A container of its own would have to end within 120 seconds, the longest that Fargate lets another container wait for it, and a migration can take longer.
  The shell that starts the two passes a stop on to the step, and sends it a second time one second later: a signal that reaches a shell's child before the child runs the program is lost.
  The container's health check reads `/readyz` until it has answered 200 once, and then `/livez`: a server answers `/livez` while it still waits for its database, and a server on a tailnet has no target group to hold it back.

- `gcp:EnvoyLogin` stands beside the hub and not inside it, because its program also answers hubs that this component library did not make.
  It takes the hub's own `authCallout` and the user's entry, so that the program compares its keys with the public keys that the hub has.
  `core.EnvoyLoginConfig` holds what is the same on every platform: the copies, the ports and times of a rollout, the tokens, the settings, and the command that makes the tables where there is no Cipher.
  The seeds are files, and the address of the database is an entry of a Secret or, where it holds no password, a plain setting.
  So `EnvoyLoginWorkload.Env` gives each setting as a value or as the name of an entry.
  The tokens with which services sign in to the hub are those of Kubernetes or those of AWS roles, and `gcp:EnvoyLogin` always takes the first.
  `core` takes the names of the program's settings from Envoy's `internal/envoylogin/settingnames`, which imports nothing.
  The package that reads the settings would make Cipher's configuration, and with it each change there, an input of this module's releases.

- `gcp:Fanout` stands beside the hub and not inside it: one fan-out serves the whole log, whoever runs the servers that hold it and the mailboxes.
  `core.FanoutConfig` holds its size, rollout, stop time and environment, so that a component for another platform gives the program the same; `gcp` renders the objects.
  Its rollout adds a new replica before it takes an old one, because the slices of a replica that goes stand still until another takes them.
  A replica has to stay ready for 30 seconds before the next one goes, because the program can end itself in its first 15.

- `gcp:Dispatch.sourceCheck`, each clustered hub listener's `sourceCheck` and `gcp:Fanout.sourceCheck` are optional booleans, off by default.
  The first two render `ENVOY_LISTENER_SOURCE_CHECK=true` in the listener's environment alone, and only when enabled.
  Fan-out's renders `ENVOY_FANOUT_SOURCE_CHECK=true` in the same way.
  The one-machine hub and AWS components expose no such input; one-machine Dispatch refuses it as cluster-only.

## NATS authorization

- The AWS and Google hub assemblies build static grants in `core.HubAuthorization` and refuse static users whose publish rules admit a protected stream barrier or flow-control subject.
  A custom grant passes when its denies cover the protected subjects its allow entries admit.
  The AWS component adapts Pulumi inputs and `envoy-infra` decodes authorization JSON.
  Both call the same grant builder in `core`.

- The AWS message cluster runs one Fargate service per member.
  Each service owns its own data directory, task definition, route identity and Cloud Map entry.
  New services use three members.
  The original service and its data directory carry a standalone store during a compatible upgrade.

- AWS CloudWatch and Google Cloud Monitoring use the same listener log conditions in `core`.
  AWS scopes filters to the service log group.
  Google scopes them to a cluster, namespace, deployment and container, with the labels that the deployment writes.

- One function reads a hub's `auth.conf` that the caller did not render itself, for the deny digest, the barrier reads and the login level alike.
  It takes only a text that `natslayout.PrepareConf` takes, with only the keys that the render writes and the entry `envoy-file` that the component adds, because nats-server has other names for some keys and keeps one of two equal ones.
  A file of another form is refused, so no reader takes a rule for absent that nats-server enforces.

- The deny digest has one input, the static users' names and nonempty deny sets read from the hub's `auth.conf` with the NATS server parser.
  The held marker and layout step have their own pod-template annotations and do not change that digest by themselves.
  The writer hold checks effective flow-control protection after apply.

- The provider's census gate starts no external work during preview and checks a fresh reading on every update.
  Its live mode and the census command share one UID-fenced Job starter, while its output mode binds a reading to the consuming run, attempt and commit.
  Both modes use the same connection and guarded-window evaluator.

- `envoy-infra census readers` starts no Job and holds no rule of its own: it asks each server's monitoring port, and `natscensus.FindStoredReaders` judges the answers.
  It takes the servers from its caller, because only the server that holds a direct consumer reports it, and an answer does not show that a server was left out.
  A finding is a report, not a refusal, so it exits zero, while a reading that is not complete exits one and says nothing of the consumers.

- The deployed-grant checks take the login level from what each declared hub server reports in the same census run.
  The level that they need comes from the records of `natslevel`: a caller names denies and rules, and never a number.
  A census reading names the hub that it read, and each check compares that name, so no other hub vouches for the one it judges.
  `barrier-read` also refuses where the hub's own `auth.conf` sets a lower level, since a server that restarts would take that one.
  Except in a hold that is `held`, it also refuses while an old client is left.
  A render or a roll of the login service's Deployment proves no server's level, so the static rules and roll checks remain prerequisites only.

- The provider's account gate compares after the hub's StatefulSet is written, and the component of a hub with accounts takes the proof away before that write, by a resource hook.
  A hub without accounts has neither: a proof in its namespace is another hub's, so its deploy must not touch it.
  A resource before the StatefulSet could not do it: it would run in each update, also in one that changes no server, and the proof would be gone with nothing to compare.
  The hook does not run where Pulumi writes nothing, and its failure stops the write.
  The gate's state is the StatefulSet's UID and generation at the last pass, not a hash of the template, because a template that comes back after another one is a new generation, and a server can still run what was between.
  The Job that makes the stores shows by an annotation of its pod template what it was told to make, which cannot change in place, so the gate needs no record of its own to know that this work was done.
  Its state holds the Job of the last pass all the same: a deploy that was killed before it replaced that Job leaves the one of before, which has succeeded, and the way back to it is a change.
  Its state also holds the mark of the run that passed, which stands beside the proof: a deploy that was killed before Pulumi saved that state leaves a proof that the state does not know, and the next deploy compares.
  The component refuses the hub's own session listener beside accounts, because the listener starts with the servers and makes the stream of all messages, or waits for it, before the gate can compare.
  A roll that a setting holds passes without a comparison, since a deploy that failed there could not bring the change that ends the hold; the absent proof keeps the stores closed.

- The StatefulSet of a hub with accounts shows, outside its pod template, a hash of all that the component gives the NATS chart, and the account gate fails where that is not the hash of its own deploy.
  The text of `nats.conf` exists only once the Kubernetes provider has rendered the chart, so the component cannot give the gate that text to compare.

- The census reads writer holds through the broker, not its database.
  The broker admits a listed Google hold reader only on the literal hold-row GET and answers a verified row with the database clock from its transaction.
  Every census hold read requests verified-snapshot mode through `natsholdwire.SnapshotHeader` (`X-Envoy-Hold-Snapshot: 1`) and requires the matching acknowledgment before accepting a `200` row or `404 no_row`.
  Marked reads verify signatures and the shared floor for every admitted role: a listed reader, Google operator or Kubernetes operator.
  A census read against an older broker fails closed as `hold_unreadable`.
  The hold row is the census's only evidence of a pause: it reads no ConfigMap and no pod of the hub, and no hold excuses a server that the hub's StatefulSet declares from answering.
  `natsholdwire` defines those additive read and no-row responses and snapshot header constants without importing broker or infrastructure code, and effective phase metadata never replaces the stored signed fields.

## Build and deploy

- The repository's `go.work` gives this module and its workspace peers the dependency versions Bazel uses.
  A workspace local to this module would select versions outside that shared build.
  The front-door Docker build alone runs `frontdoor-tailscale/servetest`, a Go module kept outside that workspace so its newer Go and Tailscale dependencies do not change the shared selection.

- The [infrastructure release workflow](../../../.github/workflows/release-envoy-infra.yaml) publishes the plugin and command under `envoy-infra-v<version>`, which `provider/provider.go` uses to advertise Pulumi's download URL.
  The URL and archive names form the installation contract.
  The Envoy image also carries `envoy-infra` so a deployment's Kubernetes Jobs can use the image they already pin, including for `envoy-infra buckets create`.
  The image builds it in a workspace containing the Envoy and infrastructure modules, with the image's other binaries built from Envoy's module.

- `aws-provider/` builds the corrected Pulumi AWS provider from pinned upstream sources.
  The infrastructure release workflow publishes its platform archives and corresponding source with checksums and provenance under `envoy-infra-aws-v<version>`, separately from the component.
  A published archive is immutable and the same version cannot publish a changed build identity.

- `frontdoor-tailscale/` builds the Dispatch tailnet front door that `gcp:Dispatch` selects through `tailscaleImage`.
  The [front-door image workflow](../../../.github/workflows/frontdoor-tailscale-image.yaml) publishes it from `main`.
  It rebuilds `tailscaled` with upstream's Go and a patch that passes the client's `Accept-Encoding` and the app's coding and validators through the Serve proxy unchanged.
  That preserves conditional reads with a strong `ETag` when a client sends no `Accept-Encoding`.

[Envoy infrastructure component note](../../../.dispatch/architecture/envoy-infra.md)
