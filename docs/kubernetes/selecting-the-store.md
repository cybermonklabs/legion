# Selecting the store

Three keys in `legion.yaml`, all inside the `runtime.kubernetes` mapping:
`session_store` chooses the kind, and each kind carries the one key that opens its store.
The store is required, and must be one that keeps sessions in a database:

```yaml
runtime:
  kubernetes:
    session_store: postgres          # or cloudsql-iam; pvc and an omitted key are both refused
    session_dsn_secret: SESSION_DSN  # the providers-Secret key that holds the connection URL
```

```yaml
runtime:
  kubernetes:
    session_store: cloudsql-iam    # every pod signs in to Cloud SQL over IAM, and no URL is held anywhere
    session_database:              # the database each pod signs in to: instance, name and user are required
      instance: example-project:us-central1:example-instance  # the connection name, project:region:instance
      name: legion_sessions                                   # the database in that instance
      user: legion-sessions@example-project.iam               # the IAM login a pod signs in as
      # optional: the Google service account that each pod's proxy impersonates and signs in as.
      # With it, user must be that account's IAM login: its email without .gserviceaccount.com.
      impersonate_service_account: legion-sessions@example-project.iam.gserviceaccount.com
      # optional: the audience of a token that only each pod's launcher reads, which impersonates that account.
      # It is a workload identity provider's full resource name, and it needs impersonate_service_account.
      writer_audience: //iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>
```

`postgres` and `cloudsql-iam` both keep every pod agent's conversation, each role's and a daemon-launched controller's, in Oh My Pi's table;
what differs is how a pod reaches that database and what it must hold to do so (`Store` and `Database`, `internal/ompsessions/store.go`), which for the second of them is [What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod).
`pvc`, which kept each conversation a file in the `sessions` directory of the issue's disk, is refused, and so is an omitted `session_store`, which settles to it:
the loader gives both the same line and its reason (`readSessionStore`, `internal/config/kubernetes.go`):

```
runtime.kubernetes.session_store must name a store that keeps sessions in a database, and is
required (INFRA-80): an issue pod's disk is the pod's own ephemeral volume, deleted with the pod,
so a session kept as a file on it ('pvc', also what an omitted session_store means) dies with it,
and the next launch finds no session to resume, so the claim starts a fresh agent without that
conversation (internal/supervise's startFresh)
```

There is no silent default, because a default would be a deployment that boots and then loses every conversation at the first pod replacement.
A kept volume ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)) does not change this rule: a reset and each suspension of the issue delete that volume, and the issue's sessions must outlive both.
**So the deployment names its store and that store's key before this release boots**, and the database is reachable from the pods:
an upgrade that applies the image first has a daemon that refuses its own configuration at load ([Cutting over to the pod-owned disk](cutting-over-to-the-pod-owned-disk.md#cutting-over-to-the-pod-owned-disk)).
The session database's server must be PostgreSQL 16.4 or later in 16, or any 17 or later (16.4 is the first 16 release with `restrict_nonsystem_relation_kind`, which every transaction Legion runs on that database sets, and the opening for a server below 17 also sets `debug_parallel_query` and `enable_presorted_aggregate`, which PostgreSQL 16 added), or every session read and write fails with `unrecognized configuration parameter`.

Each kind names its own key and refuses the other's, an inert key being refused and never ignored:
`runtime.kubernetes.session_dsn_secret is not used when runtime.kubernetes.session_store is
cloudsql-iam; remove it`, and `runtime.kubernetes.session_database is not used when
runtime.kubernetes.session_store is postgres; remove it`.
`postgres` without its key is refused (`runtime.kubernetes.session_dsn_secret is required with runtime.kubernetes.session_store postgres:
the key of the providers Secret that holds the session database's postgres:// URL`), and so is a value that is no Secret data key (`[-._a-zA-Z0-9]+`), naming it.
`instance`, `name` and `user` are required, since no pod reaches the database without them;
`instance` must be a connection name the Cloud SQL connector uses whole
— `project:region:instance`, or `domain:project:region:instance` for a legacy domain-scoped project, with no whitespace anywhere, which its own parser (`instance.ParseConnName`) accepts and reads back as exactly that string, so a longer string it would take only part of is refused too (`ValidInstance`, `internal/ompsessions/store.go`, which the pod's proxy holds to as well);
and a member the mapping does not model is refused by name (`readSessionStore` and `readSessionDatabase`, `internal/config/kubernetes.go`).

`impersonate_service_account` is optional when `writer_audience` is unset.
A non-empty `writer_audience` requires it.
The GKE federated principal described below cannot itself be a Cloud SQL IAM login, so that deployment sets the member.
The loader refuses a value of it that is not a Google service account's email:
`runtime.kubernetes.session_database.impersonate_service_account must be a Google service account's email, such as <name>@<project>.iam.gserviceaccount.com` (the value is not quoted, since a key pasted there would print).
When the member is set, the loader also refuses a `user` that is not that account's IAM login:
`runtime.kubernetes.session_database.user must be "<login>": Cloud SQL's IAM login for the service account impersonate_service_account names is its email without .gserviceaccount.com` (the message does not quote the supplied `user`).
The message also omits the expected login if it contains a run of 8 or more hex digits, or a run of 10 or more letters or digits that contains a digit or spans at least 16 bytes, ignoring case.
In that case it says `runtime.kubernetes.session_database.user must be Cloud SQL's IAM login for the service account impersonate_service_account names, its email without .gserviceaccount.com`.
Both checks use `ompsessions.ServiceAccountLogin` (`internal/ompsessions/store.go`), and the pod's proxy holds to the same rule.

**What a pod signs in as, and what a deployment grants for it.**
Every Legion pod runs as the Kubernetes ServiceAccount that `runtime.kubernetes.pod.service_account` names (`ServiceAccountName`, `manifest.go`), the daemon-launched controller's pod excepted where `runtime.kubernetes.pod.controller_service_account` names another, and a repository cache's pod excepted while `runtime.kubernetes.repository_cache.bucket` is set, which runs as the cache's own account and signs in to no session database ([The repository cache](the-repository-cache.md#the-repository-cache), "The bucket").
Under Workload Identity Federation for GKE, the pod's cloud identity is the principal of that ServiceAccount, a federated principal with no email address.
Cloud SQL takes only a user, a service account or a group as an IAM database login, so that principal cannot have a login.

`impersonate_service_account` names a Google service account for the pods to sign in as.
Each pod's proxy impersonates that account for both of the connector's token sources, and signs in as it (`connectorOptions`, `internal/sessionproxy`).
It impersonates the account with the pod's own credentials, or, where `writer_audience` is set, with a token that only the launcher reads (below).
Both sources must be the account's, because Google says that "the IAM account that you use to start the connector must be the same account that authenticates to the database" ([Log in using IAM database authentication](https://cloud.google.com/sql/docs/postgres/iam-logins)).
A deployment that sets the member makes these four things true in Google Cloud:

- The principal of the pods' Kubernetes ServiceAccount holds a role on the account, and that role holds `iam.serviceAccounts.getAccessToken`.
  `roles/iam.workloadIdentityUser` holds it.
  Where `runtime.kubernetes.pod.controller_service_account` names an account of its own for the daemon-launched controller's pod, that account's principal holds the role too, since that pod's proxy impersonates with that pod's own credentials.

- The account holds `roles/cloudsql.instanceUser` and `roles/cloudsql.client`.

- The account has an IAM database login on the instance, and the name of that login is `user`.

- The IAM Service Account Credentials API (`iamcredentials.googleapis.com`) is enabled in the cluster's project.
  GKE's Workload Identity prerequisites say to enable it ([Authenticate to Google Cloud APIs from GKE workloads](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity)).
  A workload's `GenerateAccessToken` calls count against the quota of that project, unless the Kubernetes ServiceAccount names another quota project ([Use quota from a different project with Workload Identity Federation for GKE](https://cloud.google.com/kubernetes-engine/docs/how-to/workload-identity#quota-project)).

Use an account that has no other purpose.
Every process that has the pods' cloud identity can impersonate the account with any scope: every role in every pod of the deployment, and a `kubectl exec` shell in such a pod.
So each of them can do all that the account's roles let it do in Google Cloud, not only sign in to the session database.
Give the account the two Cloud SQL roles above and no other role.

For the GKE federated-principal setup described here, set `impersonate_service_account` in the same change that turns `cloudsql-iam` on.
A pod keeps the session flags it was created with for its whole life.
A role that signs in to the session store from an issue pod goes on doing so as that pod's flags say.
A launch into an issue pod whose flags differ from the configured ones is refused: the role waits, its wait opens the pod's update round, and the role starts in the new pod.
The controller's pod has no update round, so the next launch into it replaces it when its flags differ from the configured ones.

A refused impersonation, such as a missing grant or a disabled API, fails the proof dial.
The generation's start error then names the instance and carries Google's refusal, as any refused start does ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).

A daemon before this release refuses `impersonate_service_account` as an unknown key.
The worker image moves with the daemon at this release's daemon API contract.
So a rollback takes back the file, the daemon and the image together.

**A token that only the launcher reads.**
`writer_audience` is optional, and it needs `impersonate_service_account`.
Its value is the full resource name of a workload identity provider: `//iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/providers/<provider>`.
With it, each pod carries a projected ServiceAccount token of that audience, and only the pod's launcher reads it.
Each pod's proxy exchanges that token at Google's Security Token Service and impersonates the account with the federated token, in place of the pod's own credentials.
The proxy's socket then admits only the launcher and the generation's Oh My Pi process ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).

The loader holds the value to `ompsessions.ValidWriterAudience` (`internal/ompsessions/store.go`), and the launcher and the proxy hold to the same rule.
The project is its number in decimal digits, never its id.
The pool and the provider are each 4 to 32 characters of `a-z`, `0-9` and `-`, and neither starts with `gcp-`, which Google keeps for itself.
`legion config check` and the daemon's boot load refuse the same files with the same words (`readSessionDatabase` and `checkWriterAudienceAgainstRoleTokens`, `internal/config/kubernetes.go`):

- the member without `impersonate_service_account`:
  `runtime.kubernetes.session_database.writer_audience needs runtime.kubernetes.session_database.impersonate_service_account: the writer token signs in to Cloud SQL only by impersonating that service account`

- a value of another form:
  `runtime.kubernetes.session_database.writer_audience must be a workload identity provider's full resource name, //iam.googleapis.com/projects/<project number>/locations/global/workloadIdentityPools/<pool id>/providers/<provider id>, each id 4 to 32 characters of a-z, 0-9 and - that does not start with gcp-`

- a blank value:
  `runtime.kubernetes.session_database.writer_audience must not be empty`

- the member under `postgres`, where `session_database` as a whole is refused:
  `runtime.kubernetes.session_database is not used when runtime.kubernetes.session_store is postgres; remove it`

- a value that is also the audience of a token every role of a pod reads: `agent_secrets.audience`, `agent_secrets.exchange_audience`, or the `audience` of a projected `service_account_token` source of a `pod.volumes` entry:
  `runtime.kubernetes.session_database.writer_audience must differ from runtime.kubernetes.agent_secrets.audience (both <value>): the broker's tokens are mounted where every role of a pod reads them, and the writer token is the launcher's alone`, and likewise `runtime.kubernetes.agent_secrets.exchange_audience`.
  The refusal names the value only where its pool id and its provider id hold no run of 8 hex digits, no run of 10 letters and digits that holds a digit and no run of 16 letters and digits, as a token does; otherwise it says `(the two are one value)` in place of `(both <value>)`.
  For a pod volume, the refusal names the source, such as `runtime.kubernetes.pod.volumes[0].projected.sources[0].service_account_token.audience`, and says `every pod carries the operator's pod volumes, and a volume_mounts entry shows one to every role of the pod`.
  The loader refuses such a volume whether or not a `volume_mounts` entry names it.
  All these tokens have the pod's ServiceAccount as their subject.
  Every role of a pod that enrolls with the broker reads the broker's two tokens (`podTokenMounts`, `manifest.go`), and every role reads a pod volume that a `volume_mounts` entry mounts.
  With equal values, a role's process could exchange such a token as the writer token and sign in as the account.

- a value whose `https:` form, `https://iam.googleapis.com/projects/<number>/…`, is the audience of such a token:
  `runtime.kubernetes.session_database.writer_audience must differ from runtime.kubernetes.agent_secrets.audience (https://iam.googleapis.com/…), which a provider whose allowed audiences are empty takes as the same audience, its full resource name with the https: prefix: the broker's tokens are mounted where every role of a pod reads them, and the writer token is the launcher's alone`, and likewise for the other keys above.
  Where the pool id or the provider id holds such a run, the refusal says `(its https: form)` in place of the value.
  A provider whose allowed audiences list is empty takes a token whose audience is its full resource name with or without the `https:` prefix (`gcloud iam workload-identity-pools providers create-oidc`, `--allowed-audiences`), so such a token is a writer token too.

A deployment that sets the member makes these four things true:

- A workload identity pool has one OIDC provider that trusts the cluster's issuer.
  Its allowed audiences list names the member's value alone, so the provider takes no token of the `https:` form either.
  Left empty, the list also admits that form, which the loader refuses on every token a role reads, but not on a token the loader does not know of.
  Its attribute condition admits the Kubernetes ServiceAccounts that the pods run as.

- The account grants `roles/iam.workloadIdentityUser` to the principal, in that pool, of each Kubernetes ServiceAccount the project's pods run as, the controller's pod included:
  `principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<pool>/subject/system:serviceaccount:<namespace>:<service account>`.
  `<namespace>` is `runtime.kubernetes.namespace`, and `<service account>` is each such ServiceAccount.
  Every pod that signs in to the session database runs as the one that `runtime.kubernetes.pod.service_account` names (`ServiceAccountName`, `manifest.go`), except the daemon-launched controller's pod where `runtime.kubernetes.pod.controller_service_account` names an account of its own, so that is one principal, or two with that account; a repository cache's pod, which runs as the cache's own account while its bucket is on, signs in to none.
  This grant takes the place of the account's grant to the pods' own principals, the first item of the list under "What a pod signs in as, and what a deployment grants for it" above.

- The Security Token Service API (`sts.googleapis.com`) and the IAM Service Account Credentials API (`iamcredentials.googleapis.com`) are enabled.

- Where the cluster has an admission policy on projected tokens, a rule of that policy admits the member's audience in the daemon's Sandbox pods.
  The pods ask for each such token for 3600 seconds (`workloadIdentityTokenSeconds`, `manifest.go`).

Turn `writer_audience` on in this order:

1. Make the four things above true: the pool and its provider, the account's grant to the pool's principal, the two APIs, and the admission rule where the cluster has one.
   A pod whose exchange or impersonation Google refuses fails its proof dial, and the generation's start error names the instance and carries Google's refusal.

2. Set `writer_audience`, and restart the daemon on the file.
   A pod keeps the session flags it was created with, and a writer audience added is a moved session store.
   So each pod takes the writer token when it is replaced: an issue pod by the update round that the next start of a role in it opens, or when the pod ends, and the controller's pod at the next launch into it.

3. When every pod shows the writer setting, remove the account's grant to the pods' own principals, the controller's account's included where it has one.
   A pod shows it when its launcher container's command carries `--session-writer-audience`, and its proxy's start line ends `with the launcher's writer token`.
   Until that grant is gone, the pod's own credentials still impersonate the account, and every process that holds them can sign in as it.

A pod created under the member keeps `--session-writer-audience` in its launcher's command for its whole life, and its launcher refuses every Oh My Pi start that names no `agentExecutable` (`newSessionPeer`, `internal/launcher/sessionpeer.go`).
A daemon before the release that adds `writer_audience` sends no `agentExecutable`, and it refuses the member by name, as a key it does not know.
So turn `writer_audience` off on this release first, and roll back below it only after that, in this order:

1. On the release that carries the member, restore the account's grant to the pods' own principals, the controller's account's included where it has one, remove `writer_audience` from `legion.yaml`, and restart the daemon on the file.
   The grant comes first, because a pod created without the member impersonates the account with the pod's own credentials, and Google refuses them without the grant.
   Keep the writer pool, its provider and the account's grant to the pool's principal until step 2 is done: until its replacement, a pod that carries the fifth flag still exchanges the writer token, and each new generation in it proves a dial with that token.
   This release reads the fifth flag of every pod (`sessionProxyFlagsIn`, `internal/runtime/sandbox/addresses.go`), so each pod that carries it holds a moved session store.
   An issue pod is replaced by the update round that the next start of a role in it opens, whose workers can still answer it, since this release names `agentExecutable` in every Oh My Pi start.
   The controller's pod is replaced at the next launch into it, whatever that launch installs (`movedInPod` in `addresses.go`, and `replace` in `internal/runtime/sandbox/relaunch.go`).

2. When no pod's launcher command carries `--session-writer-audience`, roll back the daemon and the worker image together, with the file that no longer names the member.
   This prints nothing then:
   `kubectl -n <namespace> get pods -l legion.dev/project=<project> -o jsonpath='{range .items[*]}{.metadata.name}{" "}{.spec.containers[*].command}{"\n"}{end}' | grep -- --session-writer-audience`.
   `<namespace>` is `runtime.kubernetes.namespace`, and `<project>` is `legion.yaml`'s `project` lowercased with every non-alphanumeric removed (`claim.ProjectToken`), the value of every pod's `legion.dev/project` label: `ACME` reads `acme`.

A rollback that skips step 1 stops the controller and holds the issues whose pods carry the member.
A daemon before this release reads no fifth flag, so it sees no moved session store.
Where that daemon knows a plugin pair, every relaunch of an Oh My Pi claim recorded at this release's contract installs that pair (`stalePluginInstall`, `internal/daemon/specs.go`), and a launch that installs keeps its pod, whatever its image.
Each Oh My Pi start into such a pod is refused, and each refusal is charged as a launch failure, so the claim fails after `launch_failure_limit` refusals (3 by default), seconds apart.
A Claude Code start into such a pod is admitted: the launcher matches no agent's executable for a Claude Code generation, which its start environment names (`newSessionPeer`).

- The controller's claim fails, and the daemon's retry of it is again a launch that installs into the same pod.
  The controller stays down until its Sandbox is deleted (`kubectl -n <namespace> delete sandbox <name>`), and the next launch then makes a new one.

- An issue role's claim on Oh My Pi fails the same way, and a failed claim of the role that works the issue's phase holds the issue.
  The pod's update round asks no failed claim, and the replacement of the pod restarts none.
  So each such claim needs a retry once its pod is replaced: `legion claims retry --operator-token-file <file> --claim <token>`, or `--failed` in place of `--claim` for every failed claim.
  Use the daemon's own release of `legion` for `--failed`: another release can look for another state word, and then prints nothing, exits 0 and retries nothing.

`postgres` holds the whole connection URL, password and all, in one providers-Secret key.
The daemon never holds the connection string:
put it in the providers Secret (`legion-<project>-providers`) under the key `session_dsn_secret` names, as one `postgres://…` URL.
Every issue pod, the controller's pod and the image probe mount that key read-only at `/var/run/legion/providers/OMP_SESSION_SQL_DSN`, whatever the key is called, so a Secret without it refuses boot at the image probe, naming the Secret and the settings whose keys every pod mounts (`runtime.kubernetes.session_dsn_secret` among them), never a key of the Secret (`internal/runtime/sandbox/probe.go`, `providersMountFault`).

With the store settled, every generation a launcher starts gets two variables in its start command (`mainEnvironment`):
`OMP_SESSION_STORAGE=sql` and `OMP_SESSION_SQL_DSN_FILE=/var/run/legion/providers/OMP_SESSION_SQL_DSN`.
The pod baseline (`internal/podsafety`) keeps them, where it would otherwise set `OMP_SESSION_STORAGE=file`, and the worker shim, seeing the pointer in its environment, never exports the URL file into Oh My Pi's environment.
Neither variable may be the operator's (`pod.env`) or a provider key's, and neither may `OMP_SESSION_SQL_DSN`, the name the URL file is mounted under (`CheckPod`).

### Session database privileges

By default, Oh My Pi creates its session tables and indexes in `public` when they are missing.
That mode needs `USAGE, CREATE ON SCHEMA public`.
`CREATE` on the database does not grant `CREATE` on the schema.

To run pods without schema `CREATE`, have the database owner create the tables and indexes from the pinned Oh My Pi build's `docs/session.md`.
Grant the pod login `USAGE ON SCHEMA public` and `SELECT`, `INSERT`, `UPDATE`, and `DELETE` on the session tables.
Set `OMP_SESSION_SQL_CREATE_TABLE: "0"` in `runtime.kubernetes.pod.env` before revoking `CREATE` from the login.
Oh My Pi and the Claude Code session keeper then refuse a missing table instead of creating it.
Use the database owner's connection when `legion sessions import` needs to create missing tables.

**One login, every conversation: what that costs.**
Under `postgres` every Legion pod's launcher container (an issue pod's `roles`, the controller's `controller`) mounts the providers Secret with the session database's URL among its keys, for every role of the pod, and the agent is told where that file is (`OMP_SESSION_SQL_DSN_FILE`, [Session store](session-store.md#the-two-variables)), so every agent in the deployment holds the login the whole table sits behind.
Oh My Pi's two tables are keyed by the session's recorded path and carry no tenant, project or issue column, so rights over the table are rights over every conversation in it:
the controller's, and every role's of every issue of every tree.
An agent that obeys text it was handed can therefore read another issue's transcript and rewrite it
— and these agents read issue bodies, pull request comments and fetched pages by design, so text written to be obeyed reaches them as a matter of course.
A rewritten row is not an inert file: it is what that role's next resume replays into its own agent, so the write lands in another agent's head.
The party reachable this way is any other issue, role or tree **of this deployment**, never one outside it:
the database holds this deployment's sessions, and no pod of it mounts another's.

Under `cloudsql-iam` there is no such credential to hold:
what the agent reads carries a login and no password at all (`Endpoint.AgentURL`, `internal/ompsessions/store.go`), and what it names is a unix socket in the generation's own directory on the role's own memory-backed private volume, which the pod's one `roles` container mounts under that role's directory alone and which no other role's namespace is shown (`legion launcher role-init`).
Any process of the role's own generation can still dial that socket, as any process in a pod can read the URL file under `postgres`:
this store removes the password, not that trade, and the rights the login has in the database are still every conversation's.
With `writer_audience`, the socket admits only the launcher and the generation's Oh My Pi process, and closes every other connection ([What `cloudsql-iam` puts in a pod](what-cloudsql-iam-puts-in-a-pod.md#what-cloudsql-iam-puts-in-a-pod)).
That limits which process connects, not what a connection reaches: the login's rights still cover every conversation, and code that runs inside Oh My Pi uses Oh My Pi's own connection ([Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), "the session transcripts").

Under `pvc` a session was a file on a disk only its own issue's pod could mount, so no issue could reach another's at all, and this release widens that boundary rather than keeping it.
That is the trade LEGION-654's spec accepts for sessions that outlive their pods, and it is a trade to weigh before the rollout rather than after:
a deployment that cannot accept one agent reaching another's transcript has no setting in this release that stops it.
Where it is closed properly is `dispatch://INFRA-228` — a credential per issue, or a row-level policy the database itself enforces
— and nothing in this release anticipates that work.

The login is not narrowed here, and narrowing it would buy nothing.
A login restricted to `omp_session_files` and `omp_session_files_parts` still reads and writes every row of both, which is the whole of the exposure above;
isolation has to be per issue — a credential of its own, or a policy the rows are checked against — and no table-level grant is that.
The project also declined the same narrowing on this same store on `dispatch://INFRA-244`, so deciding the other way here would put two contradictory postures on one credential in one deployment.
What this release does ask of the login is unchanged:
give it no rights beyond the database of those two tables, and treat its URL as a credential every agent holds.

A resume is held to the table, and to nothing on a disk.
A role's launcher looks the recorded session up in the table before it starts the child (`internal/launcher`, `resumable`, `sessionWritten`)
— under `postgres` through the same URL file the child will read, and under `cloudsql-iam` through its own pgx client over the socket its proxy has just bound and proven, which is that generation's own (`Endpoint.ClientURL`)
— and refuses the start when the table holds no such session (`resume session <path>: the session table holds no such session`).
The daemon reads that refusal as `runtime.ErrSessionFileMissing` (`StartRefusal`, `internal/launcherconn/launchers.go`), forgets the session and starts a fresh agent in the same try, charged nothing (`startFresh` and `SessionLossGone`, `internal/supervise/machine.go`);
the loss is posted on the issue and told to its architect and to the new agent, as [Cutting over an instance from tmux to pods](kubernetes-runtime-typescript-daemon.md#cutting-over-an-instance-from-tmux-to-pods) says.
A database it cannot reach is asked again with a backoff (half a second, doubling to four seconds) for up to 30 seconds
— under `postgres` the URL file read afresh each time, since that file is a projection something else may replace — and only then refuses the start.
Each lookup is one read-only transaction of the session client (`internal/ompsessions`), which opens it with one message that sets each setting the client depends on, and which closes a server connection it cannot repair and runs the transaction again on a new one ([Copying file sessions before turning it on](copying-file-sessions-before-turning-it-on.md#copying-file-sessions-before-turning-it-on), step 3, says how).
A lookup by a session's id that picks a file from the id table, and finds that the table names more files after it, reads the headers of those in a second such transaction, for at most two seconds.
Neither `workspace-init` looks for a session file, and neither is told to expect one: there is no disk on which a session could be waiting.
A launch that creates the issue's pod provisions its workspace from the issue's pushed branch and continues its own session from the table;
a role launched into the pod already running provisions nothing and continues its session in the workspace the roles before it left.
Which launch is which, and what goes with a pod, is stated once in [The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod), and for a kept volume in [A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod).
A child issue re-admitted as a root of its own keeps its roles' sessions the same way (`Machine.Retree`): they are rows, so no session file is carried into the new tree (a kept volume, where the Sandbox has one, stays with the relabelled Sandbox).

An agent whose workspace is newer than its session is told so before its next turn.
Provisioning records when it created a workspace, in the workspace's own `.jj/legion-created`, which jj never snapshots (`workspace.RecordCreated`).
At every resume the role's launcher compares that record with when the session was last written:
the row's `mtime_ms`, which Oh My Pi moves on every write and `legion sessions import` sets to the copied file's.
A workspace created after that write starts the generation with `LEGION_WORKSPACE_RECREATED=true`;
every other generation gets `false`, whatever the container's environment says, and so does a resume into a workspace with no record (one provisioned before the record was kept).
A record that is empty or not one RFC 3339 instant, which an init container killed mid-write can leave, decides only that notice:
the launcher logs it, takes the workspace as not recreated, and resumes.
At session start a Legion session's plugin reads the variable and saves one message to the session, ahead of the next turn whatever starts it (a task, an Envoy event):
`Your workspace was recreated since your last turn. …`
(`packages/pi-shared/src/workspace-recreated.ts`, a steer that starts no turn), with an id of its own process in the message's `details`.
A prompt, the daemon's next task or a person's direct message that pi-envoy delivers as a user turn, first recovers a failed last turn, and Oh My Pi recovers an empty `length` stop by moving the branch back to that turn's parent, which takes the saved message off the branch with it.
The plugin's `before_agent_start`, which runs after that recovery on either path, sends the message again when the branch no longer holds this process's copy, a notice an earlier recreation saved not counting, and the turn saves it after the prompt.
The recovery leaves the first copy in the process's live context, so that process's requests keep its first copy alone, and an earlier recreation's notice stays where the history put it.
An Envoy card, a custom message sent to start a turn, goes through neither the recovery nor `before_agent_start`, so its branch keeps the saved message.
Measured on Oh My Pi `18.8.3-sami.20261009-045702`, with resumed sessions whose last turn was an ordinary reply, an empty `length` stop, or an empty `length` stop in a session already told at an earlier recreation (file storage for all three, and SQL storage for the first two):
the notice is in the stored session before the task arrives, the task's first model request carries this process's copy once, just after the history and before the task, and after the task the stored branch holds it, so a process lost in that turn resumes with the notice already there.
With the plugin before the re-send, the `length` case's stored branch had lost it; with the plugin before the id, so did the case of a second recreation.
A `task` subagent is never told.

A role on Claude Code keeps its conversation differently.
Its conversation is Claude Code's own transcript, under the agent's `CLAUDE_CONFIG_DIR` (`<agent state home>/claude`), which Oh My Pi never reads.
Its generation is told `OMP_SESSION_STORAGE` and `OMP_SESSION_SQL_DSN_FILE` as every role of its pod is (`sessionDSNFile`, `mainEnvironment`): Claude Code ignores both.
Under `postgres` the pointer is what keeps the shim from exporting the mounted URL, password and all, into Claude Code's environment, and under `cloudsql-iam` it names the password-less URL file the pod's launcher writes for every generation of the role it starts.
A relaunch continues the transcript with `--resume <session id>`, the id read from the recorded path.

**Where a Claude Code session lives across pods.**
The transcript, claude-envoy's list of source sessions, the phase reminder's record and the plugin's record of handled messages are files on the pod's disk, which dies with the pod ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)), or, on a kept volume, with the issue's Sandbox ([A kept volume on a microVM pod](a-kept-volume-on-a-microvm-pod.md#a-kept-volume-on-a-microvm-pod)).
The pod's launcher keeps all four in Oh My Pi's session table while the generation runs (`internal/launcher`, `claude.go` and `claude_save.go`).
The agent's state home is visible at the same path in the container and the role's namespaces, so the launcher reads and restores the files where Claude Code and the plugin write them.
This part of the launcher is the keeper.
Each Claude launch's start command carries `LEGION_CLAUDE_SESSION_ID`, the session its agent command starts or resumes, and nothing else carries it: no Oh My Pi role and no tmux pane.
Each file is a row of `omp_session_files`, keyed by its absolute path:

- the transcript, `<CLAUDE_CONFIG_DIR>/projects/<dir>/<id>.jsonl`;

- the source list beside it, `<id>.envoy-sources.ndjson`;

- the phase reminder's record, `<CLAUDE_CONFIG_DIR>/legion-phase-stall-<id>.json`;

- the handled-message record, `<CLAUDE_CONFIG_DIR>/envoy-host-records-<id>.ndjson`.

Every row has a `byte_len` and a `mtime_ms`, the file's mtime when it was saved, so the rows never stop an Oh My Pi process from loading its index.
`byte_len` counts UTF-8 bytes rather than characters, so an append can compare its expected byte offset without reading and concatenating every stored part.

**One keeper owns a session.**
Before restoring the files, the keeper records the claim, launch generation and an id of its opening in `.legion-keeper/<claim>/<id>` in the same table.
Each read and save checks that ownership in its own transaction.
An earlier opening can neither save nor confirm anything after a later generation takes ownership.
A start whose generation is not newer than the owner's is refused, and so is a start that changes a bound file's path.
The source-list path can be added to ownership established without one; the list then becomes incomplete if the transcript already holds conversation bytes.
A start command with no claim gets a keeper without ownership and without the plugin's socket below.

In the acquisition transaction, the keeper saves source evidence before it adds any unsaved local transcript lines.
It compares the original saved transcript and list with local bytes read before the transaction.
A missing or shortened list beside unsaved transcript bytes becomes durably incomplete rather than being restored as whole.
A transcript or list that diverges from its saved counterpart also makes the list incomplete.
An unreadable local transcript, unlike an absent one, makes the source list durably incomplete before restore; so does an unreadable local list whose row holds entries.
An unfenced transcript write invalidates completeness too.
A same-length rewrite by an old unfenced launcher is not detected by the length-only ownership record.
These decisions survive a retry or a later takeover.
The keeper then captures the transcript's and handled-message record's missing whole lines, up to the first line that is not valid UTF-8 or holds a zero byte.
The first unstorable line and every line after it stay in the local file; later saves do not skip that line to save its suffix.
A record's last line without its newline stays there too.
A transcript's last line without its newline goes from the file as well, since nobody was told that it was saved: cut inside a character, it would be a line that the table cannot take.
Acquisition and fresh transcript binding reserve the source row before the transcript row in the same transaction.

Each new opening adds an empty line to its rows, or creates a missing row, to invalidate older length-only writes.
A phase record starts as `{}`.
A source row that has never held a list contains only empty lines and is marked pending in ownership metadata.
It remains unknown to readers until the hook writes its first valid list.
An old empty source row is not pending: it stays incomplete.
The launcher strips the database row's empty fencing lines before writing the source list locally.
Each later owner write also leaves its row longer than before.
The keeper's transaction ends after 10 seconds without a message from its launcher.
Local files are read before it takes the locks, and content is sent in parts of at most 1 MiB.
Source-file reads stop after 1 MiB plus one byte; a larger file preserves its known valid entries but records incomplete evidence.

**When it saves.**
The keeper reaches the session database through the generation's proxy socket under `cloudsql-iam`.
It checks for changes every two seconds, and at once when the plugin asks.
Each pass runs synchronously with a ten-second timeout.
It reads the transcript's new bytes first, then reads and saves the source list, then saves exactly those captured transcript bytes, followed by the two records.
An adopted pending transcript write rechecks its full prefix digest and repeats that entire order; a rewrite or append during the source save is read on the next pass.
A source save without a confirmed answer leaves the transcript for the next pass.
Each transcript write checks the source row's length against the launcher's last confirmed length in the same transaction, locking the source row before the transcript.
The same check applies when confirming transcript bytes for a receipt.
A list is saved only as finished JSON lines.
Missing, divergent or unreadable source evidence gets a durable `complete:false` entry before the transcript advances.
A cut inside a saved line also records loss.
A shortened running list preserves known entries and records loss before more transcript bytes are saved.
A shorter list can be restored as whole only when the saved transcript already covers the local transcript.
No later complete list can erase an incomplete entry.
An unfenced keeper neither saves nor restores a source list; when it restores a transcript from its row, it removes the local list so the missing evidence remains incomplete.
New bytes are appended as parts; a rewritten transcript or phase record replaces its row, with empty-line padding when needed.
When another writer moves a row, the keeper stops saving that file and logs it.
It never overwrites the row.
Where that row is the list's, the keeper reads it again and reconciles it with every source entry it already saw before saving more transcript bytes.
A divergent list gets a durable incomplete entry, so neither a lost save answer nor a restored older database can make the transcript advance beside falsely whole evidence.
A save the database refuses is logged and tried again at the next save, and the agent runs on.

For an agent whose program the launcher runs itself (a role in `acp_roles`), the issue's architect hears when its conversation stays unsaved.
When each pass of one minute left new lines of the conversation unsaved, the launcher puts `unsaved` into the agent's state, with the time of the first failure and the error of the last one.
The daemon then queues one `message-refused` notice for the architect.
The same failure is told once, also after a restart of the daemon, and an agent causes at most one such notice an hour.
A conversation whose row another writer moved counts as unsaved until the generation ends, and one that a newer generation keeps does not.
When the saves of more than five agents of a project begin to fail within five minutes, the cause is not in one issue.
The project's controller then hears of them in one `conversations-unsaved` notice, and no further architect hears of them.
An architect who heard before the sixth agent failed keeps its notice.
A later group waits until the controller's last notice is an hour old.
Where the database cannot be reached but the agent wrote nothing new since a save, nothing is unsaved and nobody is told.
Before the first save of a start, the conversation counts as unsaved even when the agent wrote nothing.

The plugin asks over a socket that only the generation's own user can open, `claude.sock` in the generation's private directory, which `LEGION_CLAUDE_SAVE_SOCKET` names.
It names transcript rows, or a handled-message prefix, by position and SHA-256.
The keeper saves, reads the named bytes back from the table and compares them before answering that they are saved.
On one connection it reads back only records beyond the prefix it last confirmed; a new connection starts from the first byte because it can reach a restored database.

**The handled-message record only grows.**
A saved record is never replaced by a shorter or divergent local file.
At a start, the launcher restores the saved record and captures any matching unsaved suffix in the ownership transaction.
During a generation, it compares the file's length and the last 4096 saved bytes.
If those differ, it saves and confirms no record until the saved prefix is back.
The plugin then handles no messages until the saved prefix is back, which the next session start restores.
Where the table holds no record, the launcher leaves an empty line and the plugin reconstructs the record from the transcript and older state files.

A resume takes ownership before reading the transcript's write time for the recreated-workspace notice.
It restores the saved transcript and the whole lines of the matching local suffix, including those that the table cannot take.
The row keeps its `mtime_ms` where the file begins with exactly its bytes and holds no further line that the table can take.
Comparison ignores empty fencing lines wherever they stand.
A local transcript that ends inside the saved conversation gets the missing bytes back.
If the saved and local transcripts diverge, the newer one wins by file mtime and row `mtime_ms`; equal times keep the local file.
The launcher logs both lengths, times and its choice.
The phase reminder follows the same rule, and a session with no reminder gets no file.
The source list is restored only after its evidence has been reconciled with the original transcript and the acquisition's retained suffix.
A valid local source-list extension written after the initial local snapshot is retained and remembered rather than overwritten or forgotten.
A new divergence is recorded durably before the transcript can advance.
An incomplete witness remains in the restored list through later saves and takeovers.
Without ownership, no saved source list is read or written.
The launcher opens only regular files when restoring or saving, and when writing the saved marker.
A link, fifo or other non-regular file is refused by name and fails the start.
Only after the restores succeed does Claude Code start.
On a fresh session the launcher writes `<transcript>.legion-saved` beside the transcript once its first save has committed, and the claim boot of claude-envoy waits for that file as well as the transcript before it registers the session.
A transcript the daemon has recorded is then always in the table: otherwise the next pod's resume finds no session, and the claim starts a fresh agent that has lost the conversation.
After Claude Code exits, the launcher makes one last save before the generation's proxy closes.
Its deadline is the stop's grace less the proxy's 1 s drain.
This save is best effort: at the 6 s floor of `worker_stop_timeout_seconds`, a worker that spends its whole 5 s agent grace can leave it no time.
A last save that cannot save the list leaves the transcript as the save before it did.
A hard kill (a node lost, a SIGKILL) makes no last save.
The table then holds what the last committed save left: the transcript up to a newline.
Data written after that save can be lost.
The daemon sends an interrupted task again, behind a sentence that names what the relaunch ended (the turn, its tool calls and each kind of background work the process last reported) and says that the subagents and background jobs of that turn are gone, so the worker checks what that turn did and does the rest again.
A Claude Code worker reports only at its Stop hook, so its newest report is older than the turn cut off: the sentence adds that the daemon has no report of what that turn started, and a process that left no activity report at all is told that every subagent and background job it started is gone.

The recreated-workspace notice reaches a Claude Code role too:
its own MCP server (`packages/claude-envoy`) reads `LEGION_WORKSPACE_RECREATED` at start and writes the same text into the session over the bridge's inbox, once per launch, recorded beside the phase reminder's state so a restarted server does not repeat it.
A Claude Code role that takes its tasks by command always has `LEGION_WORKSPACE_RECREATED=false`: its launcher makes the same comparison with the conversation that the run goes on with, and says it once, in front of the next prompt.

The variables are a generation's, but the store a pod was created under is the pod's:
the providers volume's session item under `postgres`, and under `cloudsql-iam` the session-proxy flags the pod's launcher container carries: three, a fourth when `impersonate_service_account` is set, and a fifth when `writer_audience` is set (`sessionStoreInPod`).
A pod that holds another session store than a pod created now would holds a move (`movedSessionStore`, `internal/runtime/sandbox/addresses.go`)
— one created before this release, under a deployment whose sessions were still files, one created under the other kind or another key, or, under `cloudsql-iam`, a changed instance, database or login, a service account named, dropped or changed, or a writer audience named, dropped or changed
— and a launch into an issue pod waits, opens the pod's update round and starts in the pod that replaces it, while the controller's pod is replaced at the next launch into it ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
Under `postgres` the image probe's container is told `OMP_SESSION_SQL_DSN_FILE` too, so `legion probe-image`, which reads the providers directory as the shim does, never exports the URL into Oh My Pi's environment;
under `cloudsql-iam` the probe's pod mounts no session key and is told no pointer at all (`sessionDSNPointer`, `manifest.go`).

A resumed Oh My Pi session runs the model its launch names, not the one it last used.
Every launch of a pod's Oh My Pi names one with `--model`: the `model` of a role an issue's plan defines, or `@default` where the role names none (`agentArgv`, `internal/runtime/sandbox/manifest.go`).
The Oh My Pi `.omp-pin` names restores a session's saved model only for a launch that names none (`TestAResumeNamingItsModelOutlivesADroppedSavedModel`, `internal/runtime/sandbox/model_omp_test.go`, measures both on that build).
Only such a launch is refused, in `--mode rpc`, when the profile no longer has that model (`Could not restore model <provider>/<model>`, exit 1).
So a change to the pods' model route (`runtime.kubernetes.pod`, `provider_keys`) that drops a model a session last used fails none of its resumes.

## Recording staging session evidence

On a staging deployment with `session_store: postgres` and `agent_secrets.exchange_audience`, set `runtime.kubernetes.capture_session_evidence: true`.
Set the staging worker image to a version that includes the evidence writer, then replace or release every live issue pod before you enable capture.
An image update does not replace kept pods, and an earlier worker binary refuses the evidence flag.
The setting defaults to `false`.
Leave it off in production: the prompt and turn records can contain private data.

A role that the pod's launcher runs has no worker shim and records no evidence.
For each other Oh My Pi launch, the worker shim records one row in `public.legion_session_evidence` under the exact native `session_id` and a new `launch_id`.
The `composed_prompt` row has sequence `0` and holds the exact appended prompt file.
Subsequent `agent_end` rows start at sequence `1` and hold whole RPC objects, including any child session pointers, after transport reassembly and before normalization.
`payload` is `bytea`, and `captured_at` is the database's timestamp for the write.
Read only the authorized session and order each launch by `sequence`.
Do not combine different launches' prompts when a session resumed.
If a write fails, the shim reports an evidence failure and stops the opted-in launch.
It cancels pending evidence writes at the existing stdout drain deadline instead of extending the worker stop budget.
A launch into a kept pod without an exchange identity waits, with no launch failure charged, until an update round or an operator replaces or releases the pod.
Enabling evidence is no difference of a pod, so it opens no round by itself.
A launch that it makes wait can open one, and a round over a difference that breaks the pod replaces the pod even where its workspace holds unpushed work ([The disk dies with its pod](the-disk-dies-with-its-pod.md#the-disk-dies-with-its-pod)).
The setting does not grant additional database access or modify the native session tables.
Workers that hold the shared PostgreSQL login can read or change these records.
The session ID identifies a managed launch; it does not authenticate the records or restrict access to them.
Use this output only as evidence from the isolated staging run, not as proof against a worker that can write to the database.
