---
title: Running Legion
description: What an operator needs to run the Legion daemon with its agents in Kubernetes, and how to configure, start, upgrade and watch it.
sidebar:
  order: 4
---

This page is for the operator: the person who runs the Legion daemon for a Dispatch project and
keeps it healthy. The daemon runs on a host (or in a pod) that the agents' pods can reach; each
issue it starts runs as one [Agent Sandbox](https://github.com/kubernetes-sigs/agent-sandbox) pod
in your cluster, from one published worker image, and every agent of that issue runs in it.

For an Amazon deployment, prepare the cluster and worker nodes with [Running Legion on Amazon EKS](/legion/legion/running-legion-on-amazon/).

## What you need

| Piece | What Legion needs from it |
| --- | --- |
| A Kubernetes cluster | Agent Sandbox installed, a gVisor runtime class, a namespace and a storage class ([below](#the-cluster)). |
| A host for the daemon | Agent Sandbox pods reach the API (`port`, 13370 by default) and the TCP worker stream (`worker_stream_port`, the API port plus one). |
| Postgres | Two databases: one for the daemon's record (`postgres_dsn`, or `LEGION_POSTGRES_DSN` in its environment), and one for the agents' conversations, which every pod reaches directly (`runtime.kubernetes.session_store`, required, with its key: `postgres` with `session_dsn_secret`, or `cloudsql-iam` with `session_database`; an issue pod's disk is deleted with the pod, so a conversation kept on it would die with it). The second may be another database of the same server; its login needs `USAGE, CREATE ON SCHEMA public`, since Oh My Pi creates its own two tables there. |
| [Dispatch](/legion/dispatch/) | Its URL and a bearer token for Legion's agents, and, for the issues that name no repository, the project's default repository, set in Dispatch ([below](#the-projects-repositories)). |
| The Envoy listener and NATS | The listener's URL and API token, and the NATS URLs. The daemon reads Dispatch events, Envoy wake reports and notices of unread role messages from Envoy's notification stream on NATS. It reaches agents through the listener. [Envoy](/legion/dispatch/envoy/) covers how a repository's webhooks reach the listener and the NATS subjects the daemon's user needs. |
| Three GitHub Apps | An **implement** App (the identity of the implementer, the merger and each role of the type implementation that an issue's plan defines), a **review** App (every other role's) and an **Envoy** App (the webhook that feeds Envoy, and Dispatch's GitHub reads), each installed on the owner of every repository Legion works, with its private key ([below](#the-github-apps)). |
| The worker image | `ghcr.io/cybermonklabs/legion-worker`, pinned by digest. |
| A model route | An Oh My Pi provider file and settings overlay, and the credential they read ([below](#the-model-route)). |

To serve HTTPS and the secure WebSocket worker stream on the API port, set `tls_cert_file` and
`tls_key_file` in `legion.yaml` to the PEM certificate chain and private key. Set `daemon_url` to
the HTTPS address with the certificate's host name, and make the signing authority trusted by
your API clients. Use HTTPS for the daemon's `/readyz` probe when TLS is enabled.
A launcher connecting to `wss://<host>:<port>/stream` opens one connection for each of its roles
and verifies the daemon's name and certificate with the PEM certificate bundle at
`LEGION_WORKER_STREAM_CA_FILE` alone. The worker shim does not dial `wss://`.
Do not terminate TLS before the daemon on this path. These settings do not change the TCP stream
used by Agent Sandbox pods or the Unix socket used by tmux.

## The project's repositories

`legion.yaml` names no repository of the project. Each issue targets the repository Dispatch
resolves for it: its own (the issue header's Repository picker, or `dispatch issue-update --repo
owner/name`), else its nearest ancestor's in its own project, else the project's default
repository, which is set in Dispatch. An issue may name any `owner/name`. The daemon records an
issue on that repository as Dispatch resolved it when the daemon read the issue (its event, or a
listing of the project), and its default branch as GitHub names it, when it first records the
issue.
A change of the issue's own repository sends an event, and once the daemon has applied that event, no listing read before it records the issue: when the daemon applies the edit's event before it records the issue, the edit is applied, and the issue is recorded where Dispatch resolves it at that event or later.
The daemon prepares an event, GitHub's answers for its repository included, before it applies it, so a listing read before the edit can still record the issue while the edit's event is being prepared.
Then the issue is recorded on the repository that listing showed, and the edit's own event, prepared while the issue had no record, carries no read of GitHub for the repository the edit names: when it applies, it moves the record nowhere and says nothing on the issue, and the daemon reads that issue again from Dispatch's listing and GitHub, as it does when GitHub does not answer a pass (below), with no other event of the issue and no restart, and applies the edit from what GitHub answers then.
The record follows Dispatch: a later change of the issue's repository is applied in the next pass that reads it,
which is a live Dispatch event of the issue, a hand-over, or the pass over every recorded issue
that runs once the daemon's boot is over. Each such pass reads both role Apps' installations on
the repository the change names and its name and default branch from GitHub at that moment, and
applies the change only from what GitHub answers then. Under `runtime: kubernetes` the daemon then
replaces the issue's pod, so its workspace, its GitHub token and its clone are of the new owner;
under `runtime: tmux` there is no pod to replace, and each pane works the repository the issue
left until its next launch, which provisions it a workspace of the new repository on the daemon's
host. When GitHub does not answer such a pass's reads (a failure, its rate limit, or no answer in
time), the pass applies nothing and says nothing on the issue, and the daemon reads that issue
again from Dispatch's listing and GitHub until GitHub answers, with no event of the issue and no
restart: the change is then applied, or waits as below.
That read comes at once unless one already owed covers the issue (one owed for it, or the read of
every recorded issue a boot asks for); otherwise, and after each read GitHub still does not answer,
it comes at the latest at the next run of one backoff all owed reads share, 30 seconds doubling to
10 minutes, which starts again at 30 seconds only once no read is owed.
A pass that read the record before another pass moved it applies nothing either, since two reads
of Dispatch at one sequence cannot be ordered (a hand-over, or an event that arrives late, after a
pass over the listing), and the daemon owes that issue the same read of Dispatch's listing and
GitHub, so the record ends on what Dispatch resolves then; a daemon that stops before that read
leaves it to its next boot, which reads again every recorded issue Dispatch resolves to another
repository than its record names. A change onto a repository a
role App is not installed on, or one GitHub does not have, is not applied; the record keeps what
it has, the daemon says so once on the issue, and the record carries the waiting change
(`repoChangePending` and `repoChangeReason` of `legion state --json`) until the issue's next
event or the daemon's next boot, the two passes that read the repository again: installing the
missing App starts no pass by itself. The daemon reads no repository
mapping from Dispatch, so nothing else reads such a repository again, and a change of the
project's default repository in Dispatch, which sends no event of the issues that inherit it,
moves such an issue at that issue's next event or at the next boot. An issue whose repository
resolves to none, or to one a role App is not installed on, is not admitted, and the daemon says
why on the issue. A claim an operator starts on an issue the
workflow does not record works the repository Dispatch resolves for that issue, read at the
claim's first launch and kept for as long as the issue holds its workspace. When that issue
resolves to no repository, the launch is refused: `<KEY> names no repository: set the repository
of <KEY>, or the default repository of project <PROJECT>, in Dispatch`. When Dispatch does not
answer, when a role App is not installed on the repository, or when GitHub does not answer its
read, that launch is refused too, naming the cause. The daemon stays up in each case.

The daemon boots for any project: one with no repository, one with no default repository, and
one with no record. The boot proves each role App's key with GitHub's read of that App's
installations: a refusal of that read stops the boot and names the App, and an App installed on no
account boots, with one log line that says so. The key proof under the App's JWT mints no token
for an owner; every other step of the boot that reads GitHub or writes a cache's credential mints
the token that step needs.
One such step fills a record that lacks its repository columns: one read per such record, bounded
at 15 seconds, and a read that fails leaves the record for the daemon to fill later. The one-time
rename pass of `repository_renames` (below) reads GitHub for a pair only while a stored row still
names the pair's `from`: then it reads both role Apps' installations on each of the pair's names
that the daemon holds no answer for (at boot, both) and, where the daemon holds no spelling of the
`to`, GitHub's spelling of it; once no row names a pair's `from`, the pass reads nothing of GitHub
for that pair. A boot of a project whose live
records name no repository, a fresh install's, logs one line at info: `workflow: no live record
of the project names a repository, so the daemon serves no repository until an issue names one`.
Once the API serves, the daemon prepares each repository its records name, beside the boot. It
also prepares a repository when the first issue on it is admitted, and when a launch works a
repository that no live record names. To prepare a
repository is to read both role Apps' installations on it, its name and default branch as GitHub
has them, and Dispatch's webhook App on it, and then, under `runtime: kubernetes`, to keep its
cache.

A repository that either App is missing from, or that GitHub does not have, changes no record:
`legion state` prints a `repository <owner/name>: <why>` line for it, `legion state --json` shows
it under `repositories.live` with its `apps` and `readError`, the log says it once, and an issue
on it is not admitted until the App is installed, when moving the issue to `todo` again admits
it. A repository whose installation GitHub does not answer for (any failure but a 404, a read
longer than 15 seconds included) is shown the same way, its `readError` naming the App, the
repository and GitHub's failure, and a repository GitHub answered for before keeps that answer.
The daemon reads each repository whose answer is bad again, 30 seconds doubling to 10 minutes
between reads, until GitHub answers, with no restart. While GitHub does not answer for the
repository of an issue the daemon does not record yet, an event of that issue is applied and
acknowledged with nothing said on it and nothing kept, so it holds up no other issue's
admission. Once GitHub answers for the repository, the daemon recovers it: it reads
Dispatch's project listing once and applies it as its boot does, to the issues it does not record
that are on that repository, under a parent on it, or whose event it applied silently for that
repository during the outage (one that took its repository from a parent or the project's
default, which changed meanwhile). Each ends where its events would have ended had GitHub
answered: a labelled root is admitted, a child of a live tree is recorded under it, parents
before children, and a person's issue is left as it is, with no one moving anything. A recovery
whose listing fails is tried again, 30 seconds doubling to 10 minutes; a restart's boot listing is
that recovery. When
every unrecorded issue up to the recorded one is `todo`, on any repository, no notice is sent
then: the recovery records the child, or, when a `todo` parent never gets recorded, names the
child in its one notice. Otherwise (a parent on that
chain is not `todo`) the architect gets a
`child-release-stalled` notice at once naming the parent to release first; a child the wave would
write `todo` under such a child is not written, and its notice says to release it again once that
child is recorded. When the repository is recovered, every child the release left to the recovery
that is still not recorded is named in one more `child-release-stalled` notice, with what to
release: a notice to the architect that owns the child's parent, or to the tree's architect when
that parent is not recorded in the tree. That notice waits while the recovery's listing is held
for the Dispatch consumer, but for five minutes at most from the first held read (the daemon times
its next recovery for it), however often the hold is released and made again
meanwhile: a hold that lasts or keeps coming back (an event that fails at every delivery, say) gets
the notice then, once, and the recovery still runs in full when the hold releases. If that read
fails, the daemon tries again on its usual backoff.

Beside the two role Apps, each preparation asks Dispatch whether its GitHub App, the Envoy App
whose webhook carries GitHub's events ([The GitHub Apps](#the-github-apps)), is installed on the
repository, and a read of the live records asks it of each repository the read adds that no
preparation checked. A repository it is not installed on is worked all the same, but GitHub sends
Legion none of its events and Dispatch has no delivery of it to redeliver, so nothing brings its
pull requests' changes in and its issues stand still. `legion state` names each such repository
on a `webhook App missing on <repo>: <reason>` line, and `--json` lists it with its `reason` under
`repositories.withoutWebhookApp`: the App is not installed, `the webhook App check failed:
<error>` (Dispatch holds no App key, `GITHUB_APP_UNCONFIGURED`, or its read of GitHub failed,
`GITHUB_UNREADABLE`), or `this Dispatch does not answer the webhook App check` (a Dispatch older
than the check). The check never leaves a repository out and never fails the boot. It reads only
the App's installation, so a repository whose events come through a repository webhook is listed
too. Install the Envoy App on the repository: the daemon asks Dispatch again with the other bad
answers, 30 seconds doubling to 10 minutes, and names the repository no more once Dispatch answers
that the App is installed.

## The GitHub Apps

Legion uses three GitHub Apps, each installed on the owner of every repository Legion works: an
implement App, a review App and an Envoy App. With App keys, the daemon mints each agent's token
on an owner's installation at its role's permission set. The token reaches every repository the
account selected when it installed the App. The role token sets are:

| App for role | Write | Read |
| --- | --- | --- |
| **review** (planner, tester, reviewer, architect, and each role of an issue's plan of another type than implementation or of none) | contents, pull requests, actions, issues, code scanning alerts, workflows | checks, metadata, statuses, attestations |
| **implement** (implementer, merger, and each role of an issue's plan of the type implementation) | contents, pull requests, issues, actions, workflows | checks, metadata, code scanning alerts, statuses, attestations |

With the daemon's key-mode mint sets, no role token can create a check run or a commit status.
A deployment using `token_command` must narrow its broker profiles to enforce the same limit.
A review never comes from the App that wrote the change. `gh api /apps/<app slug> --jq .permissions`
shows what an App asks accounts for, and `gh api /app/installations/<id> --jq .permissions`, under
the App's own JWT, shows what one account granted it. The mint reads that second set before each
token and asks for the role's permissions cut down to it: a permission the account has not approved
is left out of the request, and the daemon says so once on its stderr, naming the App, the owner
and the permission. An App registered before a permission joined its manifest lacks that permission
until you add it in the App's settings on GitHub and each account that installed the App
approves it. The controller, which works no repository, holds a read lease of the review App on
each account instead: read access to contents, metadata, pull requests, issues, Actions, checks,
commit statuses and attestations (`appauth.readPermissions`), cut down the same way. The daemon
itself reads GitHub with the implement App too, for a launch's role file and skills and for the
rate reading below. It reads no merge state, no merge queue, no conflict of a pull request and no
blocker's pull request.
Each launch uses its repository role file, `.legion/roles/<role>.md`, at the default-branch commit the daemon knows.
Where the webhook listener runs with `ENVOY_GITHUB_REPOSITORY_CACHE=on`, a push to that branch of that repository clears the head the daemon holds, so the next launch reads it again; without such a push, the daemon reads the head again once its last read is 30 minutes old.
When GitHub's rate limit refuses that head read, the daemon reads the head again only once the limit ends or a push clears it, as above.
The daemon takes the limit to end after the wait GitHub's `Retry-After` names (at most a day); with no requests left, at the `X-RateLimit-Reset` time (at most an hour away); otherwise after a minute.
It rechecks a repository's default branch on demand after a rename, transfer or default branch edit notification, or after 24 hours without a check.
The daemon logs a warning if its broker grant cannot subscribe to the cache notifications and continues to recheck on demand.
A 404 for a role file whose message is GitHub's `Not Found` means the repository holds none for that role; a 404 saying GitHub knows no such commit, as it can answer just after a push, is read once more a few seconds later.
If the second read answers the same, or fails before GitHub answers or with an HTTP error other than a 404, the launch carries the daemon's last answer for that repository, branch and role, the file or that there is none, and the daemon logs a warning; with no earlier answer, the launch fails and counts against the claim's launch failure budget.
A 404 with any other message gives the launch no file and logs a warning, and the daemon keeps no copy of it, so the next launch reads the file again.
The controller's launch also reads the `.omp/skills` and `.claude/skills` directories of the project's default repository at that commit, when it reads its role file at a commit it holds no skills of.
The GitHub API use messages below run each minute and make no GitHub requests.
Whether the merge happens is GitHub's to decide, under the rules that repository sets.

The daemon takes pull request state for its workflow from the issue's Dispatch snapshot
(`pull_requests[]`, `checks[]` and `ci_failures[]`) and the events that make it read that snapshot again.
The implementer's completion also reads no pull request from GitHub.

The daemon also logs a rate reading: one `github_rate_reading` line for each installation GitHub lists for each App the daemon can list.
The daemon lists installations with the App's key, or through Cipher for an App on `token_command` that sets `app_operations_url`.
Two roles of one App read it once, using a key if either role holds one.
A pass runs as the workflow runtime starts, and the next runs ten minutes later, or earlier, 45
seconds before the earliest counter reset the reading knows of that no pass has read in its last
minute. A reset already in its last minute when a pass ends, because the pass began outside it,
makes the next pass due at once. So each installation is read once in each counter's last minute
whenever the reading holds that counter's reset, which any reading of the installation in that
hour names, a failed one's where it read the counter before it failed; an installation no reading
has read since the counter last reset has no reset held, and no pass is due for that minute. A
pass due in a last minute that reaches the installation only after the reset has passed gives that
hour no line from its last minute. Each line names its writer
(`program`, `daemon` here; `process`, the host's name; `process_started_at`, when the daemon's
process started, in RFC 3339 with nanoseconds; `project`, the daemon's project key), the
App (`app_id`, and `app_slug`, the slug GitHub lists the installations with at that pass), the
installation (`owner`, `installation_id`), the permissions GitHub lists that installation granted
(`permissions`, as `GET /app/installations` answers them to the App's JWT, on an error line too),
how many installations the list held (`installations`), whether that installation was read in the
last minute before one of its known counters' resets, the ones that reading read or, where it read
none, the ones the reading holds from before (`before_reset`), GitHub's used count, limit
and reset of the installation's REST core counter (`core_used`, `core_limit`, `core_reset`) and of
its GraphQL counter (`graphql_used`, `graphql_limit`, `graphql_reset`), and the daemon's own calls
on each counter since its reset, by the code path that made them (`core_own`, `graphql_own`:
`pull_request_reads` (no read counts under it now: the daemon reads no blocker's pull requests), `outbox`,
`default_branch`, `role_file`, `launch` (a launch's spec and its credentials, a reviewer's base read
among them), `attestation` (a completion's
read of its inputs' ancestry), `repository_refresh` (the refresher's jobs), `intake_prepare` (an
intake fact's preparation, which reads the repository Dispatch resolves its issue to), `app_logins` and
`app_key_proof` (the boot's two reads under each App's own credential), `boot_rename` (the boot's
rename pass, which reads a configured pair's installations), `credential_refresh` (the
runtime's refresh of the pods' and panes' credentials), `orphan_sweep` (the repository cache pass
after boot and at each orphan sweep tick), `controller_credential`
(the API's build of an operator-run controller's GitHub credential),
`token_identity`, `leak_check`, and `rate_reading`).
A call without an explicit caller is grouped under `source:<function>` when Legion can identify the initiating function, or `UNKNOWN` otherwise.
A narrower explicit caller takes precedence, so a launch's role file read counts as `role_file`.
Only calls made with an installation's token reach `core_own` and `graphql_own`.
Calls under an App's own credential are reported separately.
The counter logs `github_call_untagged` warnings for up to 64 call paths without an explicit caller.
Each warning names the request's method, path, installation and caller stack.

The GraphQL points of the daemon's own calls are recorded by the same kinds:
`graphql_points_own`, how far each answer raised GitHub's used count over the largest the daemon's
earlier answers in that hour named, and `graphql_points_bound`, for each answer with no such count
before it, such as the first of an hour, the whole used count it named, which includes its own
cost. Both can include points other programs spent, so each is an upper bound of the points of the
answers it counts. Their sum is the largest used count the daemon's answers named in that hour, so
it bounds the points of every call of the daemon's that GitHub charged up to that answer. An error
line carries neither field.

The used count is the largest that the daemon's answers named for the line's own exact reset, not
necessarily the latest answer, and never a count of another reset, however near: GitHub can name
one counter's reset a second apart across answers, and each such reset keeps its own count. The
established window below decides only the conflict diagnostic, the own-call counts and the
last-minute schedule.
An answer with used zero is idle: it starts no window and moves none. A live window
accepts non-idle resets within five minutes of its first reset, so its stored expiry cannot move
beyond that bound. An accepted answer's own reset schedules its last-minute reading. Other
non-idle resets on the reading's own answers produce a separate `github_rate_conflict` diagnostic.
It carries `counter`, the raw `core_used`, `core_limit` and `core_reset` (or the `graphql_` fields),
and the reading's `program`, `process`, `process_started_at`, `app_id`, `owner` and `installation_id`.
The reason is in `conflict`, not an `error` field. Include those raw used counts in the owner's
hourly peak, even when the normal reading keeps a lower count. Keep installations and resets
separate, and do not add readings across processes.
A paid core reply with a later reset also supplies the core tuple on the regular
`github_rate_reading` line. That line omits `core_own`, because those calls belong to
another window. The conflict does not move the own-call ledger or its schedule. A new window
starts only after the stored reset passes.
The own counts include idle answers in the live window but exclude conflicting non-idle answers.
They count calls, not quota: GraphQL queries can spend several points, and GitHub can charge
nothing for a REST call, so subtracting own counts measures nobody's use. The reading mints a
read token of each installation and reads the
headers of `GET /repos/OWNER/REPO/actions/workflows?per_page=1` on the first repository the
installation lists, even when that call is refused; where the listing of its repositories names
no repository to read though GitHub answered it (a refusal, no repository, a name that is no
repository's, a body that is no JSON), it reads the counter from the listing's answer instead. It
reads the GraphQL counter from `GET /rate_limit`, which costs nothing. So each pass costs each
installation one core call, the workflows read, and two where the first repository is listed
first: on the installation's first pass, and on the pass after its repository answered 404; an
installation whose listing names no repository costs one, the listing, on every pass. The first
mint of each App also reads its bot user once under that installation's token. A reading whose
counter resets between the counter read and the read of the own counts is an error ("the reading
spans two rate windows"), since the two would be of different hours.

Each App's list has thirty seconds to finish, and each installation's mint and reads share a
separate thirty-second bound, so one stalled installation does not stop every later reading. An
installation the daemon reads whose token or read fails, or that GitHub lists as suspended, still
has its line,
carrying `error` and no counter; its `before_reset` is true where the failed try was in the last
minute of a reset the reading knows of the installation, so that minute shows as tried and read
nothing rather than as a minute no line came from. A suspended installation that GitHub lists
with no account has its line with no `owner`; one listed with no id has no line, since no line
could name it, and is not counted in `installations`; neither fails the list. A permission GitHub
lists with a value that is not text is left out of `permissions`. A failed installation list,
including a failure on a later page through Cipher, has one line with `error` for each installation the reading holds of the App, with the
`owner`, the `permissions` and the count its last list gave, and `before_reset` as above, so an
owner whose list fails in a last minute still has that minute's line; with none held, and for a
list that names no installation (`GET /app/installations listed no installation of the App`), it
has one line with `error` and no installation, so no pass is silent for an App. A failed reading
or a refused list keeps the resets the installation's last readings read, a failed reading's own
where it read the core counter before it failed, so the pass before them still runs; an
installation the list no longer holds is forgotten with them. A reading that fails in a counter's
last minute still counts as that minute's reading, so a failing installation is read once there
rather than pass after pass. An installation that a secondary limit holds, because GitHub
answered one of the daemon's calls with that installation's token with one, is sent nothing for
the full wait GitHub names: `Retry-After`, else until `x-ratelimit-reset` when the answer has no
requests remaining, else one minute.
Its line carries the hold as its `error`. A primary limit holds no reading, since its refusal still
names the spent counter. A line's `error` holds at most 1,024 bytes: a longer one, such as a refusal carrying
GitHub's whole body, is cut at a whole character and ends with the length it was cut from. Each
pass lists every App before it reads any installation, then reads the installations of every App
in a counter's last minute first, the soonest reset first, then the rest.
When the reading starts, the daemon names the Apps it can list and the interval.
The daemon also says when it skips an App on `token_command` because no App operations endpoint is configured for it and neither role holds its key.

**GitHub API use.**
At each whole minute the daemon also publishes one `github_rate` message for each scope of its
set, a quiet minute included, on Envoy's notification stream (`ENVOY_NOTIFICATIONS`), which stores
it for ClickHouse to read; no session reads it. The set is:

- each installation of each App the rate reading lists, one the daemon holds a key for or one on
  `token_command` that sets `app_operations_url`, as the reading's last list of that App's
  installations held it;
- each installation a `token_command` of one of the daemon's Apps released a token for in the last
  7 days. Each release writes every installation it names, with its App, its account and the
  time, to the table `github_rate_installations` in the daemon's database, so a restart keeps the
  set. Every daemon on a database writes there, and each reads the rows of its own Apps alone;
- each App, whose message carries the calls the App's JSON Web Token signed: its installations
  list, its `GET /app`, an installation's permissions read and its installed-on read, each under
  the caller kind that asked for it, and each mint's token request, under `token_mint`;
- the daemon's own scope, `none`, which carries its calls under no installation and no App.

An installation that leaves the set, one whose last release is more than 7 days old or that the
App's list no longer holds, gets one last message with `leaving: true`. Each message carries the
installation's live rate windows as the daemon's own answers from GitHub named them, one for each
resource and reset with the largest used count those answers gave for that reset, the daemon's
calls since that scope's last message by caller kind, rate resource and
status class (`2xx`, `304`, `3xx`, `4xx`, `5xx`, or `error` for no answer), and each secondary
limit the daemon met since then as a hold of
cause `secondary_limit`.
The caller list includes `token_mint` and an empty `other` row.
It makes no call to GitHub. Its subjects are
`notifications.envoy.github_rate.<account>._` for an installation,
`notifications.envoy.github_rate._app.<app id>` for an App and
`notifications.envoy.github_rate._none.legion-daemon` for the daemon's own scope. Its `program` and
envelope `source` are `legion-daemon`; `deployment` is the Kubernetes Deployment the daemon's pod
belongs to, or the host's name outside Kubernetes; `project` is the daemon's project key;
`process` is the host's name and the pid; and `process_started_at` is when the daemon's workflow
started at its boot. `seq` counts from 1 for each scope of each such start, so a missing `seq` is a
minute that was not stored.

The daemon publishes on its own NATS connection, the one its intake uses, through JetStream, and
never through the listener's HTTP route, which refuses the github_rate subjects. The grant the
NATS auth service gives a `daemon/-/*` or `daemon/-/-` entry of `BROKER_NATS_SERVICES` publishes
`notifications.envoy.github_rate.>`, those three forms, and no other notification subject. A
`daemon/-/*` entry receives the stream's acknowledgements on `_INBOX.>`. A `daemon/-/-` entry,
whose grant the auth service narrows to the account's exchange projects, receives them on
`_INBOX.<account>.>` alone, the account escaped to one NATS token. A message takes at most 65,536 bytes in the
stream, its subject, headers and checksum included: a minute whose one message would take more
goes as parts, each a message of its own under the next `seq`, the first with the windows, then
whole callers, then whole holds, every part with the minute's `read_at` and `leaving`. Each message
stays in an in-memory buffer until the stream acknowledges it. Each pass first reads ClickHouse's
durable `clickhouse-notifications` (the grant's consumer info on `ENVOY_NOTIFICATIONS`). Until a
filter covers `notifications.envoy.github_rate.>`, it buffers each minute's messages, then
publishes the
buffered messages in order with their original read times and sequence numbers when the durable
reads the lane. A message the stream does not take stays buffered with every message after it, and
the next pass sends it again under the same message id, so the stream keeps one copy even where it
stored the first send and its acknowledgement was lost. The buffer holds at most 1,024 messages and
16 MiB of accounted data; when full, it drops the oldest messages and leaves their sequence numbers
as gaps. It logs one WARN when it starts dropping (`github rate message buffer full; dropped
messages leave gaps in their seq`), and one WARN with the count once the buffer is empty again or
the daemon stops (`github rate messages dropped from a full buffer; each is a gap in its seq`). On a
normal stop the daemon keeps publishing until its API has drained and its workflow's loops have
ended, so the GitHub calls they make are in its last messages. It then waits up to five seconds
for the durable, and no later than the end of its stop budget, 10 seconds after the stop began,
and publishes the buffered messages and a final `leaving` message for each live scope, sending
again once a second what the stream does not take. If the durable is still not ready at that
bound, it logs how many buffered and `leaving` messages it did not send and exits without
publishing; a message the stream still has not taken at that bound is counted in one WARN
(`github rate shutdown could not deliver all messages`).
The daemon logs one WARN when it starts waiting (`github rate messages buffered until their reader
reads them`) and one INFO when it publishes. A hub whose `ENVOY_NOTIFICATIONS` does not carry
`notifications.envoy.github_rate.>` stores nothing, and one whose daemon grant lacks that
subject refuses each publish. The daemon logs one WARN when its messages start failing (`github
rate messages not published; they stay buffered and are sent again`) and one INFO when they are
taken again (`github rate messages published again`). Calls counted under a
scope outside the set are in no message: each pass lets them go, and the daemon names each such
scope once at WARN (`github rate calls of a scope outside the process's set are not published`).

**Scrape the daemon's live GitHub quota.**
Set `LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR` to a TCP `host:port` in the environment of
`legion start`. An unset or empty value opens no quota port. The daemon refuses to start if it
cannot bind the address or if it runs without its own workflow GitHub counting transport.
The daemon reserves the port before booting the workflow and releases it if startup fails.
Scrape `GET /metrics` on that separate listener.
It serves the quota metrics and, on a Kubernetes project whose issue Sandboxes keep volumes, the `legion_kept_volume_*` metrics, without authentication, so use an address reachable only from the scraper.
Do not expose it through the daemon API, the worker stream, or a public service.

The `github_api_rate_limit_*` metrics come from real upstream replies to the daemon's existing
GitHub traffic, including boot requests. Each reported reset keeps its highest observed
utilization with the used, limit, and remaining values from the same reply. An absent series
means no measurement for that installation and resource, not zero use or zero refusals.
A `window_slot` is local to its process, so never join two processes by a slot;
a `window_overflow` of 1 makes the observed peak a lower bound.
Scraping sends no GitHub requests and does not change the periodic reading above. It does not
measure the short-lived `legion gh` child or a separate proxy's upstream calls.

The daemon and Dispatch count a refusal from rate-limit evidence in a GitHub
reply, not from the pacing decision that controls when to retry. A permission
denial that only mentions rate limits does not count. If the body cannot be
inspected, `github_quota_inspection_gap` records the response time, status,
resource and known installation. Independently valid headers still count.

When `legion gh` can open the worker's log pipe, it logs usable direct GitHub
budgets as `legion_gh_quota_response` and confirmed refusals as `github_quota_refusal`.
No log pipe means no receipt, not no traffic. A `legion_gh_quota_gap` with
`uninspected` retains the response time, status, resource and known installation
without claiming a refusal. An `unwritten` gap counts receipts lost before logging;
it does not identify which replies were lost. The relay does not count cache replays.

**Native GitHub costs.**
The daemon's owned GitHub clients also emit `github-native-cost-receipt/v1` records through the
same `packages/envoy/githubrate` implementation that Dispatch uses. Its stream opens before the
token manager sends, uses an immutable execution ID, checkpoints every minute even with no
requests, and closes when the workflow stops. A restart gets a new execution ID. The old reading
fields above stay compatible: own calls are counts, not GraphQL points. Native receipts keep
HTTP-attempt counts, answered REST request units and received GraphQL primary points separate for
each caller and installation. REST units count answered requests, including 304 and `/rate_limit`;
they do not reconstruct charged REST points. The shared GraphQL hook records an explicit received
price, including zero, before an error return; no daemon-only charge accumulator or extra GitHub
read supplies it.

Build the canonical reader from its pinned checkout root and run its binary directly:

```sh
BIN=/absolute/owned/scratch/github-native-cost
MANIFEST=/absolute/path/manifest.json
go -C packages/envoy build -o "$BIN" ./cmd/github-native-cost
"$BIN" --manifest "$MANIFEST"
```

`github-native-cost-manifest/v1` fixes the prospectively approved half-open interval, source
revision, App, judged caller, repositories, installations and separate native budgets. The
manifest also points to independent membership evidence and every participant's receipt stream,
including zero-request processes and joins/leaves. Keep streams from their opening receipts through
their close or first checkpoint after the interval, including boundary-spanning attempts. The reader
checks supplied membership, sequences, pairing and coverage; it does not authenticate an
arbitrary population file. Missing participants or closing coverage, unknown installations,
unfinished or unpriced judged-caller attempts and unbounded timeout penalties produce
`UNKNOWN`/exit 4, with no passing budget verdict. With complete evidence, `PASS`/exit 0 requires
each upper amount within budget, and `FAIL`/exit 3 requires a lower amount above budget. Do not
run through `go run`, which loses those nonzero exit statuses. Other callers' evidence stays
separate, sampled installation-wide usage is never a caller charge, and old reading-only inputs
remain `UNKNOWN`.

`scripts/github-apps/create.ts` registers all three from the manifests beside it:
`scripts/github-apps/implement.json` and `review.json` carry no webhook. The implement App
declares checks and statuses at write for Dispatch's verification writer, while key-mode role
tokens request read. The review App declares those permissions at read.
`scripts/github-apps/envoy.json` is the App whose webhook carries GitHub's events to Envoy; its
manifest grants read access to checks.
To run the merge window, the deployment needs separate approval for Checks write, Merge queues
read and the `merge_group` event on the App that serves the window.
The script serves a page on this machine's loopback address with one Create button per App.
You click each and confirm on GitHub, and the script writes GitHub's whole answer for each App
(its id, private key, client secret and webhook secret) to `<out>/implement.json`, `review.json`
and `envoy.json`, readable only by you:

```sh
bun scripts/github-apps/create.ts --out <new dir> --name-prefix <prefix>- \
  --webhook-url https://<listener host>/webhook/github [--org <org>] [--public] \
  scripts/github-apps/implement.json scripts/github-apps/review.json scripts/github-apps/envoy.json
```

`--org` registers them under an organization, which only its owners and App managers can do;
without it they belong to the account that clicks.
The Apps are private unless you pass `--public`, and GitHub lets a private App be installed only
on the account that owns it.
Register them under the one owner whose repositories Legion works, and keep them private.
Pass `--public` only when Legion works repositories under more than one owner: then any GitHub
account can install them.
An install of the Envoy App sends that account's repository events to your listener and adds an
installation that Dispatch searches.
Each role App installation can give a role's bundle a credential for that account. The issue
does not have to name a repository of the account. The implementer, the merger and each plan
role of type `implementation` use the implement App. Other roles use the review App. The
controller uses a read-only credential.
Under the tmux runtime a running pane holds the new directory within a minute, at the daemon's
next refresh.
Under `runtime: kubernetes` the bundle is each role's Secret, and each role of a pod projects the
directories of its bundle as they were at the pod's creation.
An issue launch names the owners for which its slot can use credentials in the pod it starts
in. An owner that the pod lacks opens no update round. The next pod mounts the new owner's
files.
The controller has no update round. The daemon replaces its pod at the next launch when the
review App gains an owner that the pod lacks.
An uninstall opens no round and replaces no pod: the next bundle holds no directory for the
account, a pane loses its directory at the next refresh, and a running pod keeps one that the
daemon refreshes no more.
The one exception is the account that holds the role's own issue repository: that directory cannot
be left out, and its token is that owner's cached lease, which stays in use until its expiry is no
more than `refreshWindow` (20 minutes) away.
Until then every bundle built for that role succeeds and the refresh keeps writing all of its
directories, that one holding a token GitHub would no longer mint.
The first build that mints that owner for real fails, naming the owner; from then every bundle built
for that role fails, no refresh writes any of its directories, and the pane or pod keeps its last
tokens until they expire.
The controller's default owner is refused at once instead, because `ControllerCredential` reads the
installations before it mints anything.
All of that is true of a daemon that mints with its own App key (`private_key`,
`private_key_command` or `private_key_secret`).
A daemon that takes its tokens from the secrets broker through `token_command` gets a token only
for the accounts the profile its command names lists, each an account of the secret's
`github-owners` tag, so an install by any other account gives nothing there.

`--webhook-url` becomes the Envoy App's webhook. That App's webhook secret is the listener's
`ENVOY_GITHUB_WEBHOOK_SECRET`, its client id is Dispatch's `DISPATCH_APP_CLIENT_ID`, and its
private key, as the PEM GitHub gives or its base64, is `DISPATCH_APP_PEM_B64`. The implement App
writes `legion-verdict`: its id, from `<out>/implement.json`, is the listener's
`ENVOY_VERDICT_APP_ID` and Dispatch's `DISPATCH_VERDICT_APP_ID`; set both to it so the listener and
Dispatch's merge window accept `tester` and `architect` check runs from the same App.
Both leave out `legion-verdict` runs from every App, and the listener leaves the verdict App's
own check suites out of the CI record. While `ENVOY_VERDICT_APP_ID` is unset, the listener reads
the former name, `ENVOY_REVIEWER_APP_ID`, in its place; Dispatch reads no former name and warns
where `DISPATCH_REVIEWER_APP_ID` is set. Whatever those settings hold, the listener records only
the check suites whose App can hold a head: GitHub Actions' (App 15368) or a suite that names no
App, by the suite's own `app.id`. Any other App's suite, the Envoy App's
own among them, is left out. Other check runs are recorded from every App. Store the private keys where
`github_apps.<role>` and
Dispatch read them, delete the files, then install every App from
`https://github.com/apps/<slug>/installations/new` on the same repositories.

## The cluster

- **Agent Sandbox.** The daemon refuses to boot unless the CRD `sandboxes.agents.x-k8s.io` serves
  the version it speaks and the Deployment `agent-sandbox-system/agent-sandbox-controller` has an
  available replica. The refusal names every missing piece.
- **gVisor or a microVM.** Every pod runs with `runtimeClassName: gvisor`, except an issue pod or
  the controller's pod that `runtime.kubernetes.sandbox` puts in a microVM, which runs under the
  RuntimeClass `runtime.kubernetes.sandbox.microvm.runtime_class` names, `microvm` by default.
  Before you put pods in microVMs, or upgrade Legion while they run there, stop and ask the Legion
  owner which node versions may run them.
- **Placement on the cluster's nodes.** Legion's pods share the cluster's general nodes: a pod
  selects the node labels and tolerates the taints you set under `runtime.kubernetes.scheduling`,
  with its priority class, and a microVM pod also its ComputeClass's label and toleration. The
  selector may not set `legion.dev/pool`, the label of the retired Legion pool.
- **One reservation per pod, no affinity set by Legion.** An issue pod runs every role of the
  issue in one container, `roles`, each role's process in Linux namespaces of its own that keep
  its tokens out of its siblings' reads; the roles share the pod's own disk and network, so code
  one of them plants there can run in another with that one's credentials. Every container of a
  Legion pod carries a cpu and memory limit with a
  request no greater than it, and bounds its ephemeral storage — the node's disk: the image's own
  content and each role's home and `/tmp`, the issue's temporary directory, cache and data homes
  and bun install cache being one set its roles share on the pod's own disk instead, each role's
  state home a separate directory there, and the two Go caches one pair on that disk shared by the
  issue's roles — with a limit over a smaller request. `runtime.kubernetes.resources` takes two
  keys: `issue`, the one reservation of every issue pod (its `roles` container and both init
  containers), and `controller`, the daemon-launched controller's pod's (`controller: daemon`
  only). Each takes `cpu` and `memory` (the limits), `cpu_request` and `memory_request` (what the
  scheduler reserves of them), `ephemeral_storage` (the disk limit) and
  `ephemeral_storage_request` (what the scheduler reserves of it), each optional, each request at
  most its limit, and the daemon's defaults fill the rest: `issue` 2 CPU and 8Gi, request and
  limit alike, 80Gi of disk over a 6Gi request; `controller` 1 CPU and 4Gi, 10Gi of disk over 1Gi.
  A workflow role's key is refused (`runtime.kubernetes.resources.<role> is gone: an issue pod has
  one reservation, runtime.kubernetes.resources.issue`). Under gVisor every process of a pod already
  used whatever the pod had free, so the pod's peak must fit its reservation: an issue pod that
  still ran its own builds, measured at 1-minute resolution, used its whole 19Gi for minutes while
  its reviewer ran a review (2026-10-21). A cpu or memory request the file leaves out equals the
  limit, so a deployment that sets none runs only `Guaranteed` pods.
  A lower request — `issue: {memory: 32Gi, memory_request:
  8Gi}` for issues whose memory comes in bursts — makes the issue pod `Burstable`: more pods fit a
  node and a cluster that bills by requests bills less, but under node memory pressure the kubelet
  evicts a `Burstable` pod using more than its request before any `Guaranteed` one, or the kernel
  OOM-kills it, which stalls the tree until the pod is relaunched and its roles resume. The
  `resource-limits` row of `legion state --json` and `legion config check` both name the
  `Burstable` pods (`resources: Burstable (a request below the limit): the issue pod; every other
  pod is Guaranteed`). On GKE Autopilot's general-purpose, `Balanced` and `Scale-Out` pods, a
  request below the limit is honoured only in a cluster that supports bursting
  (1.30.2-gke.1394000 or later on cgroup v2, with the `efficiency-daemon` DaemonSet running), and
  otherwise each limit is set to the request; even then such a pod, alone on its node, bursts only
  to about its own requests (8Gi for the example above, never its 32Gi limit).
  A `Performance`-class pod bursts into its node's allocatable, but GKE sizes that node from the
  summed requests of its pods and DaemonSets, rounded up to a machine type, and bills that VM, so
  every Autopilot class sets the burst ceiling from the requests. To give an issue real headroom on
  Autopilot, raise its request rather than its limit alone. GKE Autopilot also caps ephemeral
  storage at 10Gi for a pod's main containers and 10Gi for each init container, and clamps a
  container's limit to its request, so a GKE deployment sets
  `issue: {ephemeral_storage: 10Gi, ephemeral_storage_request: 10Gi}`.
  The image probe pod, which every
  boot runs before anything is served, carries a fixed reservation of its own:
  500m and 1Gi over 5Gi of disk and a 1Gi request, since `legion probe-image` starts one Oh My Pi
  at a time and runs no lane, and a larger probe could keep the daemon from booting on a full
  pool. Its 500m was set while the probe also ran a TLS check of the image's clients, which it no
  longer makes. The value is kept: no boot probe without the `pi.agents` probe, the session-storage
  probe and the Claude lane, which the boot probe no longer makes either, has been measured yet. A
  pool with no room even for that does not stop the daemon: its probe pod
  stays Pending Unschedulable, it logs `boot probe is waiting on capacity` with the scheduler's
  reason and tries again every 5 minutes, serving nothing until the probe passes, and the
  `pool-capacity` row of `legion state`'s capability report then records how many attempts waited
  and why, open until `capabilities.decided.pool-capacity` names a reason. An issue pod reserves
  2 CPU and 8 GiB at the defaults, with a disk limit of 80Gi over a 6Gi request. A container
  past its disk limit has its own pod evicted, the offending issue's alone, rather than the node
  reaching `DiskPressure` where another tree's pod can go; the 1Gi request reserves almost no disk,
  so a node's root volume can be oversubscribed by the pods' limits — an operator who knows the
  root volume raises `ephemeral_storage_request` toward the issue pod's expected use so the scheduler
  reserves disk and places no pod a full node could not hold. Legion sets no affinity on a pod (GKE
  Autopilot adds its own to an issue or controller pod): an issue pod carries a disk of its own and
  shares none, so the
  scheduler places it wherever a node has room and Karpenter adds nodes under its NodePool's
  limits. Concurrent issue pods are bounded by the nodes the NodePool's
  `limits.cpu` and `limits.memory` let Karpenter make, since Karpenter counts each node's whole
  capacity against those limits (three pods per 8-vCPU floor node, so about 96 on the 32 floor
  nodes of `limits.cpu: 256`, or three on each of `limits.memory` / 64 GiB floor nodes when that is
  smaller) once the probe pod and,
  under `controller: daemon`, the controller's pod are counted; `admission_cap` counts the issues
  the daemon has started rather than the pods. An issue can keep its pod with no slot through
  `accepting`, `retro` and `merging` if the effective review approval of its head does not bind
  a slot, in `verifying` from its merge on to its own close, or on the two paths that do not yet
  keep a slot through a wait: outside the task path, a declared wait once no other step of the
  issue has work, or a wait on another issue; and a parent in `awaiting_children`
  ([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
  An issue pod the pool cannot place stays `Pending` until
  the daemon reads it dead and, once its launch failures run out, fails the claim.
- **A namespace and a storage class.** Each issue pod's disk (`issue_volume`, 50Gi by default,
  raised from 20Gi with the shared scratch) comes from `storage_class`, which is required. That
  disk is the pod's own: Kubernetes creates its claim with the pod, names it `<pod>-issue`, and
  deletes it when the pod goes, so an issue's clone, workspace and caches live as long as its pod
  and no longer. What outlives a pod is what was pushed to the issue's branch and each Oh My Pi or
  Claude Code agent's conversation, which the session database holds. A Codex role's session home
  is on the issue's disk, so it outlives the pod only where that disk does.
  The daemon keeps admitted issues' pods between turns.
  Ordinary issue teardown deletes the pod without reading its workspace.
  So does the separate cleanup pass for a pod that still stands after its issue's close, once no role of it works.
  The daemon saves and restores no workspace.
  The daemon-launched controller's pod has a volume of its own, which its Sandbox owns and which does outlive its pods.
  A non-virtual microVM issue pod under `runtime.kubernetes.sandbox.microvm.keep_volume: true` is the
  exception: its volume is a claim that the issue's Sandbox owns, so it outlives the pod, and it
  goes when the issue leaves the workflow or when the daemon resets it after a failed init
  container.
  An issue admitted under `codex_issues` keeps its volume the same way, whatever `keep_volume` says,
  but no launch deletes it, and a person's reset deletes it as it deletes any kept volume.
  At `runtime.kubernetes.sandbox.microvm.keep_volume_limit`, a new Sandbox gets the pod-owned disk instead, and a launch under `codex_issues` creates no Sandbox: it waits, without a charge to its claim, and starts once the count leaves room.
  The update round's message and the message of a pod that went say that such a Sandbox's disk is not kept.
  The pass of `repository_renames` at a pod's end does not wait for that disk, but the pass at boot still keeps an issue's stored names while the runtime holds its Sandbox, a limited one included (`bootKeep` and `podEndKeep` in `internal/daemon/rename_pass.go`).
  The pod's shape record says `keep_volume: false` for a Sandbox with the refusal record (`legion.dev/kept-volume-refused`), as for a virtual pod, so the project's `keep_volume: true` makes no drift, no drain and no replacement of it.
  Removing the key returns to `keep_volume: true` for every non-virtual microVM issue: each such Sandbox without a kept claim then drifts and is replaced at its issue's next launch that can replace it, as a change of `keep_volume` is.
  A virtual pod and a gVisor pod still get no kept claim, as under `keep_volume: true` without the limit (`IssueDisks.templatesFor` in `internal/runtime/sandbox/install.go`).
  A daemon of a release before `keep_volume_limit` refuses that key at load: `unknown key runtime.kubernetes.sandbox.microvm.keep_volume_limit`.
  Without the key, that daemon reads each Sandbox the limit made without a kept claim as one that `keep_volume: true` replaces, so each such issue's next launch that can replace its Sandbox does, and its new pod gets a kept claim and an empty volume.
  It does not read the annotations `legion.dev/kept-volume-refused` and `legion.dev/kept-volume-refusal-told`.
- **Pod Security.** Pods run under the `restricted` profile: user 1000, no privilege escalation, all
  capabilities dropped, the `RuntimeDefault` seccomp profile, and no automounted API token.
- **A ServiceAccount for the agents' pods**, named in `runtime.kubernetes.pod.service_account`
  (the namespace's `default` otherwise). It needs no permissions of its own; the model route can
  use its projected token as a credential.
- **An identity for the daemon**, in the kubeconfig and context `legion.yaml` names, with exactly
  these permissions in the namespace:
  - `sandboxes`: create, get, list, watch, patch, delete; `sandboxes/status`: get;
  - `secrets`: create, delete, update, get (never list);
  - `pods`: get, list, watch; `pods/log`: get;
  - `pods/eviction`: create, so a due image update evicts a worker pod by its UID;
  - `services`: list, watch, so a launch checks its repository cache's Service is the cache's
    own before an issue pod is told its address;
  - `events`: list, and create for the `KeptVolumeLimitReached` Event that
    `runtime.kubernetes.sandbox.microvm.keep_volume_limit` writes on a Sandbox it made without a
    kept claim (without create the daemon logs the missing Event and goes on);
  - and a cluster-scoped get on the CRD `sandboxes.agents.x-k8s.io` and a get on the Deployment
    `agent-sandbox-controller` in `agent-sandbox-system`.

  The daemon never creates or deletes a pod and has no volume permissions: Agent Sandbox does
  both. An eviction goes through the pod's disruption budgets and admission; an admission policy
  in the namespace must refuse an eviction of a pod of another project.

  RBAC cannot name a label, so `pods/eviction` create lets the daemon evict every pod in its namespace.
  The request names the pod's UID, so the API server refuses it for a successor of the same name, and a disruption budget can delay it.
  This admission policy lets the daemon's user evict only a pod in its own namespace that carries its own project's label, and only with that pod's UID as the precondition.
  It reads the target pod as its parameter.
  Put the project name, the namespace and the user name that the API server gives the daemon's identity in place of `<PROJECT>`, `<NAMESPACE>` and `<DAEMON USER>`, and apply one copy for each project.
  It was tested on Kubernetes 1.37.

  ```yaml
  apiVersion: admissionregistration.k8s.io/v1
  kind: ValidatingAdmissionPolicy
  metadata: {name: legion-daemon-<PROJECT>-eviction}
  spec:
    failurePolicy: Fail
    paramKind: {apiVersion: v1, kind: Pod}
    matchConstraints: {resourceRules: [{apiGroups: [""], apiVersions: ["v1"], resources: ["pods/eviction"], operations: ["CREATE"]}]}
    matchConditions: [{name: daemon-identity, expression: "request.userInfo.username == '<DAEMON USER>'"}]
    variables:
    - {name: target, expression: "params.metadata.name == request.name"}
    - {name: hasUID, expression: "has(object.deleteOptions) && has(object.deleteOptions.preconditions) && has(object.deleteOptions.preconditions.uid)"}
    validations:
    - {reason: Forbidden, expression: "request.namespace == '<NAMESPACE>'", message: "the <PROJECT> daemon may evict pods only in namespace <NAMESPACE>"}
    - {reason: Forbidden, expression: "variables.hasUID", message: "eviction must set deleteOptions.preconditions.uid to the pod's UID"}
    - {reason: Forbidden, expression: "!variables.target || (has(params.metadata.labels) && 'legion.dev/project' in params.metadata.labels && params.metadata.labels['legion.dev/project'] == '<PROJECT>')", message: "the <PROJECT> daemon may evict only pods labelled legion.dev/project=<PROJECT>"}
    - {reason: Forbidden, expression: "!variables.target || !variables.hasUID || object.deleteOptions.preconditions.uid == params.metadata.uid", message: "deleteOptions.preconditions.uid does not match the pod's UID"}
  ---
  apiVersion: admissionregistration.k8s.io/v1
  kind: ValidatingAdmissionPolicyBinding
  metadata: {name: legion-daemon-<PROJECT>-eviction}
  spec: {policyName: legion-daemon-<PROJECT>-eviction, validationActions: [Deny], paramRef: {selector: {}, parameterNotFoundAction: Deny}}
  ```

  The policy has two limits:

  - The parameter cache: a pod made in the last 10 to 25 ms can be missing from the API server's cache of parameters, so the policy lets its eviction through, and only the API server's own UID precondition then stops an eviction that names another pod's UID.
  - The empty namespace: in a namespace where the API server caches no pod, the policy finds no parameter and refuses every eviction with a 422 that says "no params found".
- **A grant for the caller record**, only where `legion.yaml` sets the top-level `caller_records`
  block: `configmaps` get and update, with `resourceNames: [<project>-callers]`, in the namespace
  `model-gateway-callers`, in the cluster where the model gateway reads it.
  It has no create, no delete, no list and no watch.
  The deployment makes the object (agent-infra cluster-grants), with `callers: []` and no `writtenAt`.
  Without the object or the grant, the daemon still boots and runs its pods.
  It writes nothing, logs one warning, and tries again each minute.

## The worker image

Every agent runs from `ghcr.io/cybermonklabs/legion-worker`, which carries Oh My Pi, Legion's two plugins
(`@sjawhar/pi-envoy` and `@sjawhar/pi-legion`), the `legion` CLI, a general toolchain (git, jj, gh,
mise, Go (with gcc for cgo and the race detector), Node, uv, the AWS CLI, the Google Cloud SDK's
gcloud, bq and gke-gcloud-auth-plugin, azure-cli's az, kubectl, yq, unzip, patch, xz, bzip2, pigz, zstd, tmux, busybox, and
the host libraries Playwright's WebKit needs), a `chromium` launcher with an exact Chrome for
Testing download pin and `agent-browser` (the browser driver compound-engineering's `ce-dogfood`
skill runs for the tester and the architect), and the client tools a role's own work needs (`psql`, `redis-cli`, `sqlite3`,
`nc`, `dig`): `apt` cannot write a system
prefix in an unprivileged container, unpacking
one by hand works for some tools and not others, and what rules out a client a role unpacks onto
its own `PATH` is the withheld `operator-setup` capability, not the unpacking itself.
The public image contains no Chrome browser.
The first real `chromium` launch downloads the pinned archive from Google, verifies its SHA-256,
removes Widevine and installs it atomically in the pod's reusable cache; later calls reuse it.
`chromium --version` and the image's browser capability probe download nothing.
`legion.yaml` accepts the image only by digest (`ghcr.io/cybermonklabs/legion-worker@sha256:…`).
The body of each `legion-v<version>` GitHub release gives the digest of its worker image.
The run that publishes a test image gives the digest in its summary, and a production run's summary links to the attestation it makes.
For any worker-image tag, `docker buildx imagetools inspect ghcr.io/cybermonklabs/legion-worker:<tag>` prints its digest.
A Release Packages run for a push to `main` that publishes the worker image tags it `sha-<the commit's first 12 hex digits>`, and a release also tags it `<legion version>`.
A test build is a Release Packages run that someone starts by hand from `main`.
Use `source_commit` to select the full commit, including a commit on a branch.
When that run passes, a second workflow tags its worker image `test-<the full commit SHA>`.
The package also currently holds `sha256-<image digest hex>` OCI referrer indexes from earlier proof runs; they hold attestations, not worker images, so inspecting one does not print a worker-image digest.
A tag does not say which build published it.
The production workflow needs a GitHub artifact attestation of the digest before it adds a `sha-` or `<legion version>` tag.
Publishing a `test-` tag makes no attestation.
To accept a digest only when a run on `main` built it from commit `<C>`, the commit its `sha-` tag names:

```bash
gh attestation verify oci://ghcr.io/cybermonklabs/legion-worker@sha256:… --repo cybermonklabs/legion \
  --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main \
  --source-ref refs/heads/main --source-digest <C, all 40 hex digits> \
  --deny-self-hosted-runners
```

If your repositories need more than the image carries, build your own image `FROM` it by digest,
put the extra commands in `/usr/local/bin` or `/usr/bin`, and pin `runtime.kubernetes.image` to your
image's digest.

## legion.yaml

The daemon reads one file, `legion.yaml`. Relative paths in it resolve against the file's own
directory. The repository's `deploy/kubernetes/daemon/legion.yaml.example`, rendered in the
[configuration reference](/legion/legion/reference/config/), is a complete file for a Kubernetes
deployment: copy it and replace every value that names your deployment (documentation addresses,
made-up App ids, an all-zero image digest, the example's `advertise_host`). `bind: 0.0.0.0` is
already real: a daemon whose own pod restarts onto a new IP binds every interface. As written, the
file passes the [configuration check](#check-and-start-the-daemon) once the three token files and
the kubeconfig it names exist and `LEGION_POSTGRES_DSN` (or `postgres_dsn`) names a Postgres.

What each part is for:

- **`project`** is the Dispatch project key, and it must also be a key of `projects`, which names
  each Dispatch project the daemon runs ([its repositories](#the-projects-repositories) come from Dispatch).
- **`projects.<KEY>.production_check`** accepts `tester` or `off` for compatibility and ignores the value.
  Define post-merge checks in the issue's approved Verification. The architect can run and record them or add a task with role `design` to do both.
  Dispatch [checks the results at delivery](/legion/legion/concepts/#the-close).
- **`projects.<KEY>.deploys`** is accepted and ignored.
  The loader warns once per project that sets it, `legion start` logs the warning, and `legion config check` prints it after `Config OK` and exits 0.
  Remove the unused key.
- **`projects.<KEY>.review_on_github`** (optional) controls the review the project's reviewer submits
  on GitHub. With `approve`, the default, the reviewer submits `APPROVE` or `REQUEST_CHANGES`, and the
  merger asks for a fresh approval after merging the base where the repository requires it. Where
  GitHub still counts the earlier approval and it covers the pull request's changes, nobody asks for
  a new one, and a clean merge needs no separate review. The reviewer checks a conflict resolved by
  hand: it posts `COMMENT` when the resolution is correct and `REQUEST_CHANGES` when it has a
  defect. With
  `comment`, the reviewer submits a `COMMENT` review and the merger asks the reviewer for no approval.
  In both modes the reviewer's Dispatch task report supplies the `pass` or `fail` verdict for the
  reviewed revision. GitHub's review continues to serve the repository's merge rules.
- **`projects.<KEY>.role_profile`** is refused as an unknown key of the project: remove it before you upgrade.
  Every project runs the current role prompts, skill rows, task agents and controller input policy.

  Every built-in role reads its repository's `.legion/roles/<role>.md` when that file exists.
  Workers read their issue's repository at its recorded default branch, never the issue's branch.
  The controller reads its project's default repository in Dispatch at that repository's default branch.
  It also gets that commit's `.omp/skills/` and `.claude/skills/`, including reference files.
  `legion controller start` gets the controller's file and skills from the daemon.
  The file's front matter selects `mode: overlay` or `mode: replace`.
  Overlay, the default, follows Legion's role text.
  Replace keeps the pod and common parts for issue roles. Architects also keep the operations part with the root goal-check instructions. The controller keeps the common part and its headless or terminal launch part.
  [Guides for your repository](/legion/legion/repository-guides/#a-file-for-each-of-legions-roles) describes these files.

  A controller still running legacy is relaunched in its session after its turn ends.
  Its historical profile comes from the Sandbox's `legion.dev/addresses-controller` annotation
  or its tmux launch row in `claim_launches`.
  An older record with no profile counts as legacy.
  Ready confirms only its own generation's record, never a later launch.
  Phase workers are not stopped for this upgrade.
  Their next launch runs rebuilt.
  Oh My Pi resumes its session with the current prompt.
  A Claude Code worker whose transcript ran legacy starts a fresh session, because `--resume` would retain its old prompt.
  Its architect gets a `session-lost` notice and its first task names the session left behind.
  Restart an operator-launched controller to give it the current resources.

  Every new launch records `rebuilt` in `claim_launches.role_profile`, `launchProfile` on the claim
  and `profile` on its step record, which `dispatch steps` prints.
  Existing legacy and unknown records keep their historical values.
- **`projects.<KEY>.memory`** (optional) decides what each tree that project opens runs with.
  The block **is** the experiment named `memory` (`projects.<KEY>.experiments` below): the daemon
  reads it as an experiment of unit `tree` whose arms are `memory`, carrying the block's
  `config_files` and `instructions`, and `none`, carrying neither, at equal weight, with
  `on_variant: memory`.
  A project writes the block **or** `experiments.memory`, never both: the two are one experiment
  spelled twice, and a project that writes both is refused.
  The block itself is accepted and refused in no new way, so a file that passed before passes
  now, unchanged.
  `mode` is `off`, the default and what a project with no block gets, `on`, which gives every new
  tree a memory group, or `random`, a fair coin for each new tree:

  ```yaml
  projects:
    WIDGETS:
      memory:
        mode: random
        config_files: [/etc/legion-memory/memory.yml]
        instructions: /etc/legion-daemon/memory-instructions.md
  ```

  `config_files` are Oh My Pi settings overlays that every role of a memory-group tree names last
  in its `PI_CONFIG_FILES`, after the operator's own and the role's own, and at least one is
  required while the mode is not `off`.
  `instructions` is optional and names one markdown file on the daemon's own disk, which the daemon
  reads at boot, and again at each launch, and appends to such a role's system prompt after the
  deployment's own instructions.
  Both keys take absolute paths, and under `runtime: kubernetes` each overlay must be a file one of
  the operator's pod mounts carries.
  The draw is made once, when the tree's lifecycle row is first created, and is kept on the tree's
  root issue record with the mode it was drawn under and the time of the draw.
  A re-admission, a new generation and the next epoch after a cleanup keep it, and a child its root
  hands over as a tree of its own takes the answer of the tree it leaves at the hand-over: that
  tree's draw where it had one, and no draw at all where that tree had been opened with none.
  A tree first opened before this release has no group and runs without memory, nothing draws for
  it later, and a change of mode reaches only the trees opened after it.
  A child out of a tree the daemon never opened has run under nothing and the hand-over gives it
  nothing, so its own first open draws it like any other new tree.
  The launch follows the record, not the mode: a tree the daemon drew into the memory group keeps
  its overlays and its instructions while the block still names them, whatever the mode is now, so
  `mode: off` gives every new tree no arm and takes memory from no tree already running with it,
  and taking the files away is removing them from the block.
  That is why the overlay rules — the Kubernetes mount check, the readability check at boot, and
  the refusal of a block that names overlays while `worker_backends` puts an issue role on Claude
  Code — hold whatever the mode is.
  The controller is in no memory group, a tree drawn `none` runs exactly as it ran before the block
  existed, and a block with no `instructions` appends nothing.
  `legion state` prints one line per declared experiment, the `memory` line among them, counting
  the issues that hold each arm — every issue carries each answer that applies to it, and a child
  handed over as a tree of its own takes its old tree's draw verbatim, so a count of trees would
  count one draw more than once — and
  `legion state --json` shows each issue its tree's group, the mode it was drawn under and when.
- **`projects.<KEY>.experiments`** (optional) declares the experiments the project draws its trees
  and its issues into, by the name each draw records:

  ```yaml
  projects:
    WIDGETS:
      experiments:
        plan-length:
          mode: random
          unit: issue
          variants:
            - {name: long, weight: 1, config_files: [/etc/legion-experiments/plan-length.yml]}
            - {name: control, weight: 1}
  ```

  An experiment's name is 1 to 32 characters of `a-z`, `0-9` and `-`, and the project names it
  once.
  `mode` is `off`, `on`, `random` or `hash`, and `off` is the default.
  `off` gives every new unit no arm, and the daemon records that unit at the empty arm, with the
  mode `off` and the instant.
  The record keeps that arm as `""`, and `legion state --json` shows `""` too.
  The plain `legion state` line prints it as `none`.
  `on` gives every new unit the arm `on_variant` names, and `random` draws among the arms by their
  weights.
  `hash` requires `unit: issue` and assigns each issue to an arm by its exact issue key.
  Use the [GrowthBook v2 hash](https://docs.growthbook.io/lib/build-your-own) with the experiment name as the seed.
  For a bucket `b` from 0 to 9,999, choose the first arm with `b × total weight < 10,000 × cumulative weight`.
  A range that contains no integer bucket gets no issues, even with a positive weight.
  Set `starts_at` to a future UTC activation timestamp with whole seconds.
  Confirm that Legion and every other client have loaded the same experiment before the cutoff.
  Do not backdate the cutoff: the daemon does not redraw already recorded issues.
  An issue with an earlier Dispatch creation time keeps the ordinary text and is outside the trial.
  Load both matching declarations before the handoff, with primary `ends_at` equal to holdback `starts_at`.
  If any client is not ready, set a later handoff before the original cutoff arrives.
  The 10% holdback uses old and shipped weights of 1 and 9, and ends two weeks after it starts.
  Set a separate `mode: on`, `unit: issue` declaration with `starts_at` equal to the holdback's exclusive `ends_at`.
  Its sole variant supplies the shipped text to new issues without enrolling them in either randomized phase.
  In Oh My Pi, give the holdback the same finite `endsAt` and set its `current` arm to the shipped rewrite.
  To record trial intent, set `live_trial: true` on each randomized issue-level hash declaration.
  Leave it unset for shipment and unrelated experiments.
  An authenticated launch records its intended text when it prepares the agent, not a claim that the provider received it.
  The Oh My Pi boot prompt contains only ordinary instructions, so a new unbound session does not inherit the trial text.
  The gate adds the chosen passage only while preparing an authenticated session or a verified Task child.
  A Task child on either thread takes the trial from its authenticated worker through the runtime's agent roster.
  A child without verified ancestry keeps its ordinary prompt and is reported separately, without an issue or arm.
  Assess delivery with a verified request capture, the preregistered arm names, and the configured text for exactly those arms.
  A missing capture or a request that does not carry its full leading system policy leaves delivery unknown.
  Reserve a new name for a new trial, and keep its arm order and weights unchanged for the life of the trial.
  Before applying the configuration, deploy a daemon that accepts both hash mode and a dated `mode: on` with one variant.
  Remove the hash declarations and the dated shipment declaration before rolling back to an older daemon.
  `unit` is `tree`, the default, which draws once for a whole tree and gives every issue of it the
  same arm, or `issue`, which draws for each issue on its own.
  `roles` lists the issue roles whose launches load the experiment's arms (`architect`, `planner`,
  `implementer`, `tester`, `reviewer`, `merger`, each once), and every issue role, each role an
  issue's plan defines included, where the block names none. A launch of a role the list leaves out loads none
  of this experiment's overlays or instructions, while its unit keeps the arm it drew; the
  deployment's and the role's own settings, and the arms of any other experiment that reaches the
  role, still apply. So an experiment that changes how the work is done can leave the roles that
  judge the work, such as the reviewer, the tester and the architect who signs a merge off, out of
  its arms, and read their verdicts as its outcome; with every role in the arm, a merge rate or a
  count of review rounds is partly the treated roles' own verdict.
  List at least two variants unless the declaration is `off` or is a dated `mode: on` rollout.
  Each arm takes a `name` (the same characters, named once in its experiment), a `weight` (a whole
  number above zero, `1` where the arm names none), `config_files`, the Oh My Pi settings overlays
  a role of a unit drawn into it names where the experiment reaches that role,
  `instructions`, one markdown file on the daemon's own disk that the daemon reads at boot, and
  again at each launch, and appends to that role's system prompt, and `plan`, how the issues drawn
  into it are done (below).
  Both file keys are absolute paths, and neither is required: the arm that names no file at all is
  the control the others are measured against.
  A role of a drawn unit that the experiment reaches names each arm's `config_files` in its
  `PI_CONFIG_FILES` after the operator's own and the role's own, in the order the project's file
  declares the experiments, and ends its system prompt with each arm's `instructions` in that same
  order.
  The draw is made once, when the unit is opened, and is recorded with the arm, its `plan` where it
  names one, the mode in force and the instant; the launch then follows that record and not the
  mode, so moving a mode to `off`
  gives every new unit no arm and takes nothing from a unit already running.
  Under `runtime: kubernetes` each overlay must be a file one of the operator's pod mounts
  carries. A mount added for it opens no update round and replaces no issue pod: a role's
  overlays are drift that drains.
  Until each issue pod is next made, a role started in a kept pod is told only the arm's files that pod holds, and a unit whose pod lacks some of them runs outside the arm, which the launch's one warning names in `notCarried`; the issue's next pod mounts the files.
  Before you turn one on, write its [pre-registration](#pre-registering-an-experiment).
- **An arm's `plan`** says how the issues drawn into it are done: `owner`, `default` or
  `owner-alone`.
  An issue of `owner` takes the plan its owner gives with `register_plan`.
  An issue of `default` normally runs the project's `default_steps`.
  Arrange `default_steps` so a later task checks each implementation in the generated plan.
  `legion config check` reports a missing check.
  At startup Legion logs the same warning and continues work on plans it has already selected.
  It tells an issue's architect why it cannot select an unchecked default plan.
  An issue of `owner-alone` is done by its owner alone, as both its implementer and its acceptance.
  One opened from a pull request gets only its owner's acceptance, which merges that pull request.
  Once Legion has selected the arm's plan for a `default` or `owner-alone` issue, its owner can
  change only the text of its work task: `implementer`, or `default` in a plan moved into Dispatch
  from an earlier daemon's record.
  `register_plan` answers a version of that plan that changes more with `409 PLAN_REFUSED`; where
  Dispatch refuses it, the answer gives Dispatch's reason.
  The first step passes over an earlier plan of steps without implementation work.
  If that would drop unmerged work, it keeps the plan instead.
  Legion passes over the owner's plan of tasks of a `default` issue only while the issue has no
  task attempt and no recorded step, and keeps it otherwise.
  In each case the `plan-not-taken` notice explains the choice.
  The draw records the arm's `plan` beside the arm, and the issue keeps it for its whole life,
  whatever the file says later.
  An experiment that names `plan` in one arm names it in every arm and is `unit: issue`, and at
  most one experiment of a project sets it.
- **`projects.<KEY>.commit_issue_trailer_repos`** (optional) names the repositories whose commits
  carry their issue key:

  ```yaml
  projects:
    WIDGETS:
      commit_issue_trailer_repos: [acme/widgets]
  ```

  A pane working one of them is told that key, and its jj appends a `Dispatch: <KEY>` line to
  every commit the pane makes in its own workspace, after the `Omp-Session:` and `Legion-Role:`
  lines every pane's commits carry, so a squash landing that branch carries the issue key in its
  message — which is what a base branch that requires the key in the commit it lands reads.
  A `git commit` gets the session and role lines from the pane's `git`, and no issue line.
  A pane stamps the commit when its launch's repository is one of the names.
  The daemon compares the list with nothing at boot, so a misspelled name stamps no commit and no
  line says so: compare the list with the repositories `legion state` lists.
  A pane of a repository the key does not name is told no key, and its commits carry the session
  and role lines alone, as does a commit that pane's shell makes in any other jj repository.
  The variable the pane is told is the runtime's own, so `runtime.kubernetes.pod.env` and
  `runtime.tmux.pane_env` are refused for setting it.
  The loader refuses a name that is no `owner/name` and a repository the list names twice,
  compared without case and through `repository_renames`, and a daemon that predates the key
  refuses it at boot, as it does any key it does not know.
- **`repository_renames`** (optional) tells the daemon that two names are one repository, for a
  repository that moved: after a transfer GitHub's events name the new repository while every tree
  Legion has already recorded names the old one.

  ```yaml
  repository_renames:
    - from: <old-owner>/<name>
      to: <new-owner>/<name>
  ```

  Both names are compared without case, wherever the daemon compares a repository name. The
  daemon also writes each pair's `to` over its `from` in its stored records, once: at boot, for
  every issue that has no live pod then (under tmux, no workspace under the old name), and when an
  issue's pod ends, for that issue.
  When the issue has a kept checkout volume that a release an earlier daemon made of a pod no claim owns left for the issue's next pod, the Sandbox and its volume stay.
  That pod mounts the volume, and the workspace on it is under the old name.
  So such an issue keeps its old name until no kept volume is left.
  The pass at the issue's close, or a later boot, writes it then.
  Until it does, the pass's `left` count can stay above 0.
  The daemon writes a pair only once GitHub shows the transfer, both role Apps installed on the
  `to` and neither on the `from`, and writes the `to` as GitHub spells it;
  until then it leaves the pair's records as they are and logs one `rename pass: left …` line, so a
  pair may still be configured before the transfer. Each run logs one `rename pass: …` line per
  table, with the rows it wrote, the rows whose write failed and the rows still `left` on each
  `from`. A record keeps the name it was recorded under until the pass writes it, so keep a pair
  in the file until no row is left on its `from`.

  The daemon calls GitHub under the name GitHub holds the repository under now: a recorded name
  resolves to the other name of its pair exactly when the recorded name is the pair's `from`, both
  role Apps are installed on the pair's `to`, and they are not both installed on the pair's
  `from`. The daemon reads both names of each pair from GitHub once its API serves, and until
  GitHub answers for a name, it counts the pair's `to` as served and its `from` as not. Every
  other recorded name, the pair's `to` included, is used as it stands. The rule asks GitHub about
  each of the pair's two repositories, one repository at a time, and never which owners the
  project's repositories have, so work in another repository of either owner leaves the pair
  resolving exactly as it did. A role's gh bundle still holds
  one directory per owner, named for the owner the record keeps, which a transfer does not move;
  the token in the directory a role writes through is minted for the owner whose installation
  holds that repository now.

  The loader refuses a pair whose two names are one repository, a
  repository renamed twice, a chain of two pairs (`a/b` to `c/d` with `c/d` to `e/f`), and one
  owner's repositories moved to two owners (`a/b` to `c/d` with `a/e` to `f/g`), since the daemon
  keys the owner a pair moved a repository away from to the owner it moved to, one key per owner,
  so the second pair would overwrite the first with nothing said; several
  repositories of one owner may move to one owner, and a rename inside the owner (`a/b` to `a/c`)
  counts as a move to that owner, so `a/b` to `a/c` beside `a/e` to `f/g` is refused.
  `legion config check` prints one line
  per configured pair, so you can read back what the daemon will treat as one repository before
  the transfer.
- **`prepush_repositories`** is retired: no push from a pod runs the trusted-list step. A
  `legion.yaml` that still sets it loads with one warning, whatever its value, and the daemon reads
  nothing from it; remove the key.
- **`daemon_url`**, **`envoy_url`**, **`dispatch_url`**, every **`nats_urls`** and
  **`native_nats_urls`** entry and the worker-stream host (**`advertise_host`** when set,
  **`bind`** otherwise) are handed to pods, so
  none of them may be a loopback or unspecified address. `advertise_host` (optional, Kubernetes
  only) is an IP address or an ASCII DNS name, such as the Service that fronts a daemon whose own pod
  restarts onto a new IP. Beside it, `bind` is only where the daemon listens: it may be `0.0.0.0`,
  but not loopback, where no pod reaches it.
- **`github_apps`**: each App takes exactly one of `private_key` (the PEM itself),
  `private_key_command` (a command whose output is the PEM), `private_key_secret` or
  `token_command`. With `token_command` the daemon holds no key and runs the command for each
  lease it needs. `installations` (owner to installation id) is optional, and an App with
  `token_command` takes none, since the command's release names each installation.
  To read that App's identity and full installation list through Cipher, set `app_operations_url` to Cipher's base HTTPS URL and `app_operations_token_file` to the absolute path of the daemon's projected ServiceAccount token.
  Cipher must list the account as `legion-daemond` and bind that caller to the configured App ID.
  A refusal stops the boot; a temporary failure retries within the boot's existing App-call bounds.
  Without these settings the boot verifies the identity from a released installation token, and rate readings skip the App.
  The daemon refuses one App for both roles at boot, since the
  workflow tells the reviewer's reviews by the review App's login, unless
  `one_app_for_both_roles: true`, a project's switch to one App. Under it every role works as the
  implement App: `review` may be left out, and a `review` that differs from `implement` in its
  `app_id`, credential, installations or App operations settings is refused. With a key, each role's token holds its own
  role's permissions; an App on `token_command` gives every role what its command's profile
  releases, and the daemon does not narrow it to the role's set. The boot reads that App's login
  and installations once for both roles, and a review from another account decides a round only
  where GitHub gives that account the type `User`. GitHub refuses an App's approval of a pull
  request the App opened, so switch a project only once no repository and base branch it merges
  into requires an approval that the review App can give. The boot logs one line,
  `legion daemon: github apps`, naming the project, `one_app_for_both_roles`, each role's App id,
  the reviewer's login and `implement_credential`: `token_command` for token mode or `private_key_command` for key mode.
  The line contains no command or key.
- **`gates.design`**: the design gate steps, a list naming `criteria` (the root issue's Verification document) and `spec` (its primary document), in the order a person approves them.
  No phase of the tree starts, no released child starts and no merger merges until a person has approved the document of every step listed.
  Dispatch reads those approvals itself, so nothing registers a step.
  The default is `[spec]`, which the word `root-issues` also means; the empty list `[]` skips the approval, which the word `off` also means.
  A list naming one step twice, and any other word, is refused at load.
  A list naming `decisions` is refused too: that step is gone, decisions are nodes of the spec, and the spec step holds them.
  There is no other way past the gate.
  `legion state --json` answers the resolved list at `settings.gates.design`, and the daemon publishes it onto the project's row in Dispatch, which `GET /api/v2/projects` (and the deprecated `GET /api/v1/projects`) answers as `gated_steps`.
- **`instructions`** (optional) names a Markdown file of your standing rules (required checks,
  deploy and smoke commands, scope) that is appended to every agent's system prompt. It must hold no
  secret. The daemon reads it at boot, and again before every launch, so an edit reaches the next
  launch with no restart; a role already running keeps what it launched with. An edit that leaves
  the file missing, unreadable or blank stops no launch: launches carry the text last read, and
  the daemon logs a warning naming the file.
- **`plan_guidance`** (optional) names a Markdown file of your guidance for the plans that owners
  write: which steps a task takes, which agent takes each, what a review and a test must be. It is
  appended to the system prompt of each owner (each architect) alone, after its addressing and
  before `instructions`; no other agent reads it. Legion requires none of it and refuses no plan
  that does not follow it. The daemon reads the file at boot and refuses to start, as
  `legion config check` refuses, when it is missing, unreadable or holds only blank lines
  (`plan guidance file <path> is empty`), and, naming `plan_guidance`, when the path is not a
  regular file (a directory, a FIFO or a device) or the file holds more than 64 KiB. Where the path
  is written with a character other than lower-case letters, digits, `.`, `_`, `-` and `/`, or
  holds a run of 8 hex digits, a run of 10 letters and digits that holds a digit, or a run of 16
  letters and digits, read in any case, no refusal prints it: each refusal names `plan_guidance`
  alone (`plan_guidance names a file that is empty`).
  It writes its copy to `<state_dir>/plan-guidance.md` under the line
  `# Plan guidance of this deployment (<project>)`. It reads the file again before every launch,
  as it reads `instructions`, so a changed file reaches each owner at its next launch with no
  restart; a running owner keeps the prompt it started with, and no pod is replaced. An edit that
  makes the file unusable (missing, unreadable, blank, no regular file, or over 64 KiB) stops no
  launch: owners launch with the text last read, and the daemon logs a warning naming the file.
  `legion state --json` answers the path at `settings.plan_guidance`. It must hold no secret.
- **`hooks`** (optional) is the list of prompts the daemon puts in front of the workers of an
  issue whose work keeps going back. Each entry carries `name`, its own and named once in the
  file; `on`, the event, and `work_back`, a move to an earlier phase, is the one event the daemon
  has; `every`, a positive whole number of those moves; `roles`, the roles the words are written
  to, one or more of `implementer`, `tester`, `reviewer`, `planner` and `merger` (`architect` is
  refused: the daemon's own wake to an architect is a notice); and the words, as `prompt` in the
  key or as `prompt_file`, a path, never both and never neither. On `work_back` a hook may also
  name `moves`, the moves it counts, each written `<from>-<to>` of two workflow phases, which differ
  but where a step runs again at its own place (`testing-implementing`, `reviewing-implementing`,
  `merging-implementing`, `step-implementing`, `step-step`, or any other of the 44 moves a task's
  line can make, such as `testing-reviewing` on a task whose reviewer step comes before its tester
  step, or `implementing-implementing`), or
  the word `any`, which is also what a hook that leaves the key out takes.
  A failed tester or reviewer can run again at the same step when no implementation step precedes it.
  Use `testing-testing` to count those tester retries and `reviewing-reviewing` to count those reviewer retries.
  [A failed attestation can send work back to an input task instead](/legion/legion/concepts/#review-signalling).
  A pair that no line makes as a move back is refused, since the hook would never
  fire: a move from `planning`, `implementing`, `testing`, `reviewing`, `accepting` or `step` into
  `retro` or `merging`, or from `retro` into `merging`, since the merge ends every line, with the
  retro just before it on a run from before the retro moved beside the merge (`merging-retro` is a
  move back and is taken), and a move from `implementing` to `testing`,
  `reviewing` or `accepting`, whose steps come after the implementer's.
  A hook fires
  when the move is one it counts and the counts of the moves it
  counts, added up, are then a whole multiple of its `every`
  ([what it writes](/legion/legion/concepts/#review-signalling)). Each refusal at load names the
  hook by its place in the list and the key at fault, as `hooks[0].every`. The daemon reads every
  `prompt_file` at boot, so an edited file reaches the workers at the next start of the daemon and
  the daemon does not come up while one of them is missing, unreadable or blank. A file that names
  no `hooks:` key runs one shipped hook: `work-back`, over any move, every 5 of them, to the
  implementer, the tester and the reviewer. `hooks: []` runs none.
- **`provider_keys`** (optional) maps a variable Oh My Pi reads to a key of the providers Secret
  ([below](#secrets-and-files)); each pod gets those keys alone, in Oh My Pi's environment.
- **`model_key_command`** (optional) names the shell command that prints a gateway credential for Claude Code roles.
  Give it a command such as `cat /path/to/key`.
  Claude Code runs the helper when it needs to refresh the credential.
  Leave `ANTHROPIC_AUTH_TOKEN` unset in the role's environment when using `model_key_command`: Legion does not remove one that the deployment supplies.
  Under Kubernetes, use a daemon and worker image from the same release for `model_key_command`.
  Existing issue pods keep their original worker binary and bundled Claude plugin until the pod is replaced.
  `legion config check` names the project's Claude Code roles, and `legion state --json` shows claims and their locators.
  Check the retained pods of issues that can start or resume one of those roles, including issues that have no active Claude claim yet:

  ```sh
  kubectl -n "$namespace" get pods -l "legion.dev/project=$project,legion.dev/issue" \
    -o 'custom-columns=POD:.metadata.name,ISSUE:.metadata.labels.legion\.dev/issue,IMAGE:.spec.containers[?(@.name=="roles")].image,IMAGE_ID:.status.containerStatuses[?(@.name=="roles")].imageID'
  kubectl -n "$namespace" exec "$pod" -c roles -- /opt/legion/bin/legion version --contracts
  kubectl -n "$namespace" exec "$pod" -c roles -- jq -er '.legion.daemonApiVersion' /opt/legion/claude-envoy/package.json
  kubectl -n "$namespace" exec "$pod" -c roles -- cat /opt/legion/claude-envoy/dist/build-commit
  ```

  Compare each `roles` container's actual image digest to the matching worker release for its platform.
  In `legion version --contracts`, look for entry `20261229185957` with slug `claude-model-key-command`.
  The Claude plugin's contract and build commit must match that release.
  Enable the helper after the affected pods pass these checks.
  For a role in `acp_roles`, the agent's launcher supplies the helper: it checks the command as the role, and never holds the credential itself.
  In a pod that check runs before `runtime.kubernetes.setup` and in a home without the role's own files, so for such a role the command must work without a file that the setup makes or that the role wrote into its home.
  On the route of `model_key_command` and on the route of `ANTHROPIC_API_KEY`, Claude Code reads `ANTHROPIC_CUSTOM_HEADERS` from its environment and from no settings file, so the repository's settings and the role's own settings cannot change or remove the `x-litellm-tags` line that Legion adds to it.
  On a role's own route (its `apiKeyHelper` or `ANTHROPIC_AUTH_TOKEN`) Legion adds no line: the role's settings choose where those calls go, and the launch's issue does not go there.
  Legion does not hold that route, so the role's or the repository's settings can still set an `x-litellm-tags` header there.
  On the `ANTHROPIC_API_KEY` route, Claude Code leaves `ANTHROPIC_CUSTOM_HEADERS` out of the environment of its tool shells, as it leaves out its model credentials.
  On the `model_key_command` route its tool shells inherit the variable with the line, so an Anthropic SDK client that a role starts in one of them sends the launch's tag.
  On a role's own route they inherit the role's other lines and no `x-litellm-tags` line.
- **`runtime.kubernetes.pod.env`** (and **`runtime.tmux.pane_env`** under the tmux runtime) holds
  your own variables for every agent, and `OTEL_RESOURCE_ATTRIBUTES` is composed rather than
  refused.
  Under tmux it is not where a pane's environment begins: a pane inherits the daemon's own
  environment less the names Legion owns, and `pane_env` is what you add to or write over that.
  `PATH` and the four `XDG_*` directories are yours to set there.
  The runtime moves no XDG directory, and the `PATH` a pane's own command exports is the daemon's
  launcher directory `<state_dir>/bin` first, then the `pane_env` `PATH` where you set one and the
  daemon's own otherwise; the daemon's own `PATH`, and the `pane_env` `PATH` where you set one,
  must already start with `<state_dir>/bin`, and boot and `legion config check` refuse either when
  it does not.
  Under Kubernetes it is the second such name beside `PI_CONFIG_FILES`, whose overlays
  each role's own are added after; under tmux `PI_CONFIG_FILES` is the runtime's own and refused
  in `pane_env` — the overlays there are `runtime.tmux.pi_config_files` — so the attributes are
  the one composed name. Set the OpenTelemetry resource attributes your deployment's spend is
  billed under (`acme.project=widgets`), and each launch carries them with its own
  `legion.issue` and `legion.role` after them, so each launch's attributes name the issue it
  serves. A launch of an issue's role carries `legion.repository` after its role: the repository
  of the launch's task, or the issue's for a launch without a task, as `owner/name` in lower case
  (`legion.repository=acme/widgets` once decoded).
  It is lowered because an issue's record holds GitHub's spelling, a task's placement holds
  Dispatch's lower case, and one repository is one value.
  A launch that works a configured rename's old name (`repository_renames`) names the new one only
  once the rename pass's own reading confirms that GitHub serves the repository under it.
  A launch in an arm of one of the project's experiments carries `legion.arms` after
  those: one `<experiment>:<variant>` for each arm it runs with all the overlays of
  (`legion.arms=memory:memory` once decoded), and none for an arm the pod it keeps holds only
  some or none of the overlays of, so each model call says which arm's files it ran with. The agent
  takes the last value a key is given, which is why Legion's pairs come last. A spend row names an
  issue, a role, a repository or an arm only where your spend collector keeps that key. A deployment's collector
  may keep a fixed list of attributes; include all four in that list to group spend by them.
  The project controller serves no issue and carries the role alone. The image probe's container
  runs no role and keeps your value exactly as you wrote it; the tmux boot gate's probe runs no
  role either and keeps it with its trailing commas and whitespace dropped and nothing added.
  Legion reads that value for its content as well as its name, and refuses a member the agent's
  OpenTelemetry detector would throw on: one that does not split on `=` into one key and one
  value, one with an empty key, one whose key or value does not percent-decode or runs past 255
  characters once decoded, and one naming `legion.issue`, `legion.role`, `legion.repository` or
  `legion.arms`, which Legion writes itself. The refusal names that one member and what is wrong with it, never the
  rest of your value, and `legion config check` gives boot's verdict before a restart.
  One such member would cost a launch every attribute of the variable, your own
  `acme.project` among them, because the detector's caller catches the throw with an empty
  hand. Like every other variable here, the attributes reach a role with the start command of its
  next launch and travel in no pod specification, so no pod is replaced and a role already
  running keeps what it started with.
- **`runtime.tmux.pane_user`** (optional, tmux only) names the Unix user every pane runs as,
  instead of the daemon's own.
  Without it a pane can read every key the daemon reads — the database URL, the database
  password file, the daemon's NATS credential, the operator token and, under
  `dispatch_token_broker`, the machine identity's token file, which trades for the daemon's own
  Dispatch session — and the daemon logs one warning at every boot saying so.
  With it, the daemon runs each pane, and each act on a pane's own state, through a sudo rule you
  write for the daemon's user; the daemon must be a member of the pane user's own group, the
  state a pane reads is given that group, and boot refuses to start while that user can read one
  of the daemon's keys.
  Leave I/O logging off for the rule, with no `log_input`, `log_output` or I/O plugin applying to it: the end of a helper that does not stop needs sudo to run the helper in sudo's own session.
  A pane carries the pane user's `HOME`, `USER` and `LOGNAME`, and none of the daemon account's own
  names: `TMPDIR`, `MAIL`, `DBUS_SESSION_BUS_ADDRESS`, `SSH_AUTH_SOCK`, `GOCACHE`, `GOMODCACHE`,
  `BUN_INSTALL_CACHE_DIR` and every `XDG_*` are dropped, since each names a resource of the
  daemon's user that the pane user cannot use.
  `pane_env` may set `MAIL`, `DBUS_SESSION_BUS_ADDRESS`, `SSH_AUTH_SOCK`, `GOCACHE`, `GOMODCACHE`,
  `BUN_INSTALL_CACHE_DIR` and any `XDG_*` name for the pane user, but not `TMPDIR`: the dynamic
  linker drops `TMPDIR` from the environment of the pane's own `sudo`, a set-user-ID program,
  before sudo runs, so no value written there reaches a pane, and the boot and
  `legion config check` refuse it as a name sudo dropped.
  A pane with no `TMPDIR` makes its temporary files under `/tmp`, and one with none of the three
  cache names keeps Go's and bun's caches under the pane user's own home, where each puts them by
  default; an operator who shares a cache among panes names it in `pane_env`.
- **`runtime.kubernetes.session_store`** is required, and must name a store that keeps every
  pod's Oh My Pi conversation in a database, with that store's key. There are two:
  `postgres`, whose `session_dsn_secret` names the key of the providers Secret
  ([below](#secrets-and-files)) holding that database's `postgres://…` URL, which every pod, the
  controller's and the image probe's included, mounts read-only; and `cloudsql-iam`, whose
  `session_database` names a Cloud SQL database each pod signs in to over IAM, with no URL held
  anywhere. Its `instance`, `name` and `user` are required. Its optional member
  `impersonate_service_account` names a Google service account that each pod's proxy impersonates
  with the pod's own credentials and signs in as. `user` must then be that account's IAM login:
  its email without `.gserviceaccount.com`. A pod under Workload Identity Federation for GKE
  needs this member, because its identity has no email address and so no Cloud SQL login.
  Its optional member `writer_audience`,
  which needs `impersonate_service_account`, is a workload identity provider's full resource
  name. With it, each pod's proxy impersonates the account with a token that only the pod's
  launcher reads, in place of the pod's own credentials, and the proxy's socket admits only the
  launcher and the role's Oh My Pi process.
  Before you set `impersonate_service_account` or
  `writer_audience`, stop and ask the Legion owner which grants, APIs and pod checks this
  deployment needs.
  Each kind refuses the other's key. An omitted `session_store` and `pvc`, the file store of
  earlier releases, are refused with the same line and its reason: an issue pod's disk is deleted
  with the pod, so a conversation kept as a file on it dies with the pod, and the next launch
  finds no session to resume, so the claim starts a fresh agent without that conversation. A kept
  volume does not change this. A reset or cleanup when the issue leaves the workflow can delete the volume. Name the
  store and its key, and have the database reachable from the pods, before the daemon boots.
- **`state_token_file`** (optional) names the file of the read-only bearer Dispatch presents when it
  reads this daemon's state whole. `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record`
  answer only a credential of the daemon: the operator's bearer, a registered session's secret with
  its claim in `Legion-Claim`, or this bearer, which opens no other route. Make it a long random
  string of its own, never the operator's, and give Dispatch the same value for this project
  (`DISPATCH_LEGION_STATE_TOKEN_DIR`), bound to this daemon's URL
  (`DISPATCH_LEGION_STATE_TOKEN_URLS`), the only URL Dispatch presents it to. Without it no service
  reads the state.
  A file that cannot be read refuses the start.
  A daemon from before the
  `state-read-credential` contract refuses this key: where Dispatch does not yet present this bearer, another state reader presents
  no credential the state API accepts, or you cannot mount the file first and add the key in the
  same change as the daemon release, stop and ask the Legion owner.
- **`nats_nkey_seed_file`** and **`nats_daemon_nkey_seed_file`** (optional) are the NATS nkey user
  seeds for the agents and for the daemon's own connection, each in a file only its owner can read.
- **`role_service`** (optional) is which side serves the roles of the daemon's stack: `true` for the
  Envoy role service, `false` (the default) for the Envoy listener. That side takes each message of
  the daemon to a role and answers who holds a role. The daemon never tries the other side after a
  failed call. `true` needs `dispatch_url`, `nats_daemon_service_token_file` or
  `NATS_DAEMON_SERVICE_TOKEN_FILE`, `scoped_nats_intake: true`, a `daemon/-/-` entry of the broker,
  and the daemon's row in the role service's `ENVOY_ROLE_TRUSTED_SCOPES`. Set it only on a daemon
  image whose label `org.cybermonklabs.envoy.role-rules` says 2 or more: the label says that the
  image's daemon was tested against the role service itself. Its release also has to hold the migration
  whose name ends in `readmitted_approval_step_key`: without it, the daemon can lose an approval.
  The daemon asks one question at its start: a missing row ends the start with an error that names
  that setting, and no answer keeps the daemon waiting and not ready.
  Before you set it or take it out again, stop and ask the Legion owner: the auth service, the role
  service, the listeners and the daemon change in an order.
- **`consumer_names`** (optional) accepts only `fixed`, the default.
  The daemon uses `legion-go-<project>-dispatch`, `-wake` and `-kept`, and the two readers of the project's own wakes, `-wake-project` and `-private-wake`.
  With `scoped_nats_intake`, it also opens `-project`, `-project-access`, `-private-dispatch` and `-private-project`.
  The hand-off consumer uses `legion-go-<token>-answers`, where `<token>` is the project's letters and digits in lower case.
  An absent key or one with no value (null) uses the default.
  The loader refuses `fresh`: the daemon's database pool refuses the statements outside a transaction that fresh names need.
  Write `consumer_names: fixed`, or remove the key.
  An empty string or any other value is refused.
  `legion state` reports `fixed` as `settings.consumer_names`.
- **`nats_daemon_service_token_file`** (optional) names the file of the daemon's own projected
  ServiceAccount token, which its NATS connection presents in place of a seed, as user `service`,
  to a hub whose connections the [Secrets Broker](/legion/broker/)'s NATS auth service admits.
  Mount the token for the broker's `BROKER_NATS_K8S_AUDIENCE`, with an `expirationSeconds` of 3600, and list
  the daemon's account under a `daemon/-/*` entry of the broker's `BROKER_NATS_SERVICES`, or under
  `daemon/-/-` with `scoped_nats_intake: true`.
  The kubelet replaces a token when around 80 percent of its life is over, so a token that lives
  less than 50 minutes may be replaced with less than 10 minutes left, and the daemon may have to wait for the later one.
  The shorter a token lives, the longer that wait can be, and a hub that draws the length of each login
  can then end one before the later token comes.
  A scoped daemon reads public Dispatch events, the shared wake, its project's own public wake and
  the notices Envoy stores for it.
  It reads private intake only for its account's exchange projects.
  The scoped grant lets the daemon delete neither reader of its own project's wakes,
  `legion-go-<project>-wake-project` for the public subject and `-private-wake` for the private one.
  The daemon reads the file again at each connect. The key outranks the variable
  `NATS_DAEMON_SERVICE_TOKEN_FILE`. Either one beside a setting of the daemon's own seed
  (`nats_daemon_nkey_seed_file`, `NATS_DAEMON_NKEY_SEED_FILE`, `NATS_DAEMON_NKEY_SEED`) refuses
  the start, naming both; the agents' seed stays allowed beside it. The daemon waits out a refusal
  of the token.
  Before you change the daemon's entry in `BROKER_NATS_SERVICES`, stop and ask the Legion owner in what order to roll it out.
  The broker's auth service requires `BROKER_NATS_LEGION_PROJECTS` and `BROKER_NATS_LISTENER_MACHINE_IDS`,
  nonempty space- or comma-separated lists of the hub's project keys and configured listener machine ids.
  Use `json=` followed by a JSON string array for machine ids with interior spaces or characters a service entry cannot carry.
  Render both before deploying a broker that requires them; a missing, malformed, repeated or inconsistent list refuses its start.
- **`runtime.kubernetes.agent_secrets`** (optional) enrolls every pod with the
  [Secrets Broker](/legion/broker/): `url` is the broker, and `token_file` is where the daemon's own
  projected ServiceAccount token for the broker's audience is mounted. The daemon logs in with that
  token at every start and keeps logging in; no person approves it, provided the broker's
  `BROKER_SERVICE_LOGINS` names the daemon's ServiceAccount.
- **`runtime.kubernetes.setup`** (optional) is a command, as an argv, that every role, in its own
  namespaces, runs before each start of its Oh My Pi. It runs in the role's working directory with
  the role's environment, and its `git` answers `https://github.com` from the role's gh bundle:
  the role's own App token on each owner that App is installed on, at the role's permissions,
  and the controller's read-only token. Oh My Pi starts only once it exits 0; a failure is a failed launch, and
  its output is in the role's log. It may install an Oh My Pi plugin marketplace from GitHub. Such
  an install renames a directory in the role's home overlay, which stopped the pod's gVisor
  sandbox until legion-v19.18.1 mounted that overlay with `userxattr` (gVisor could not write its
  opaque mark on the renamed directory). For example:

  ```yaml
  runtime:
    kubernetes:
      setup:
        - /bin/sh
        - -c
        - |
          [ -z "${LEGION_CONTROLLER:-}" ] || exit 0
          cd "$HOME" || { echo "setup: cd $HOME failed" >&2; exit 0; }
          repo=acme/agent-skills marketplace=acme-skills plugin=agent-skills
          omp plugin marketplace remove "$marketplace" >/dev/null 2>&1
          if ! timeout 120 omp plugin marketplace add "$repo"; then
            echo "setup: omp plugin marketplace add $repo failed" >&2
          elif ! timeout 60 omp plugin install "$plugin@$marketplace" --force; then
            echo "setup: omp plugin install $plugin@$marketplace failed" >&2
          elif ! omp plugin enable "$plugin@$marketplace"; then
            echo "setup: omp plugin enable $plugin@$marketplace failed" >&2
          fi
          omp plugin marketplace remove "$marketplace" >/dev/null 2>&1
          exit 0
  ```

  This example skips the controller and exits 0 when a step fails, so a failed install stops no
  role.
- **`controller`** (optional) is who runs the project's controller: `operator` (the default), you,
  with `legion controller start`, or `daemon`, a pod the daemon launches and keeps running
  ([Start the controller](#start-the-controller)).
- Workflow limits, all optional: `linger_hours` (72),
  `goal_check_interval_minutes` (60: how many minutes apart the daemon wakes a root's architect for a goal check while the root's goal is open; positive decimals allowed),
  `stalled_tree_notice_hours` (a positive number of hours without movement before the daemon tells the root's architect, default 6. An invalid value uses the default and logs a warning),
  `pod_update_max_open_rounds` (how many issues may hold an open pod-update round at once) and
  `pod_update_rounds_per_minute` (how many rounds one sweep opens), each a positive integer whose
  absent key is no limit at all, `controller_wake_interval_seconds` (3600), and the supervision
  budgets `launch_failure_limit` (3), `prompt_failure_limit` (3) and `prompt_retire_limit` (2).
  For the roles in `acp_roles`, `tool_call_limit_seconds` (3600), `wait_call_limit_seconds` (14400: a
  call that waits for a subagent or a job) and `model_call_limit_seconds` (7200) say how long one call
  of an agent may take before the launcher cancels the turn.
  A tool call that gives a longer time limit of its own may take that long and five minutes more.
  `launch_failure_limit` also
  bounds the failed launches of one claim within an hour: a claim that reaches it is launched no
  more, and takes no turn of the wake pacing, until the oldest of them is an hour old, whatever the
  workflow retries, unless the agent comes up ready, a person or the controller retries the claim,
  or a person re-admits its issue, a move of it or its root back to `todo`
  ([Supervision](/legion/legion/concepts/#supervision)).

- **`production_check_hours`** is accepted and ignored. The loader warns once when the key is set.
  `legion start` logs the warning, and `legion config check` prints it after `Config OK` and exits 0.
  Remove the unused key.
- **`pod_update_grace_minutes`** (optional, 30 by default) is how many minutes a project release
  waits for the roles of each pod before it cuts the turns that still run; decimals are allowed.
  It does not end the release's wait for a started agent whose task is unfinished, which has no
  time limit.
  Pod update rounds do not read it: a round waits, with no time limit, until nothing holds its pod.
- **`fact_scope`** (`tree`) is how the daemon serializes its writes within the project. Under
  `tree`, a write the daemon scopes to its issue trees holds the project barrier shared and its
  trees' keys, so it runs beside the writes of other trees; a write that spans trees holds the
  barrier exclusive. Under `serial`, every write holds the barrier exclusive and the daemon applies
  one write of the project at a time. Until the daemon scopes its writes to their trees, every
  write holds the barrier exclusive under either value, so `tree` behaves as `serial`. Once it
  does, `serial` is the way back from `tree` without a rollback of the image: set it and restart
  the daemon.
- **`worker_wakes_per_minute`** (0) and **`worker_wake_burst`** (1) pace the wakes the daemon
  causes: the role processes it starts, and the tasks and notices it queues to wake a session that
  already runs. Pacing is off unless you set a positive rate. The rate is per daemon and is a
  ceiling, not the rate a wave keeps: each wake waits its turn, then waits a random part of an
  interval. A long wave sustains about two thirds of the configured rate.
  Each paced wake waits in one of two queues. The first holds the wake of a role
  that has an Envoy message waiting, which Envoy keeps for one hour, the relaunch of a role whose
  own process died, and the merger's start after an architect signs off an issue; the second holds
  every other paced wake, including a start in `merging` after a CI settlement. The sign-off is
  recorded on the acceptance's step, and the task's first
  move into `merging` in that run takes it, so only that move's start of the merger is marked. The
  daemon stores the mark on the merger's claim, and it stands until the merger's session is ready
  or takes a turn, a later start of the merger runs, or the marked launch fails, its issue leaves
  the start or the claim is over.
  A daemon restart or a project pause can keep the merger in the first queue.
  The launch keeps that priority only while the issue stands in `merging` on the work that called for it.
  A sign-off an earlier release made counts only where the store's records
  prove it outstanding; where they prove neither that nor its use, the merger's start gets no
  sign-off priority, though a waiting message or a charged death still puts it first, and the log
  names it at Warn (`workflow: the merger's start has no proved sign-off priority: ...`); each boot
  logs how many such sign-offs stand, zero included. At each turn the pacing
  lets out the head of the first queue, except that while both hold wakes the turn after three
  first-queue wakes in a row goes to the second, which so keeps one turn in four. No two wakes go
  out in one turn, so the queues change the order of a wave and never its rate. An issue's numeric
  priority gives no wake a preference.

  When the controller or operator stops a waiting launch, the claim keeps the queue,
  the original join's boot ID, sequence and time, and its turn counter. A retry or fresh session
  returns its next launch before later joins of that queue. A kept first-queue place survives
  clearing a charged death. A current first-queue reason, including sign-off, promotes a kept
  second-queue place.
  A let-out that wins the race with the stop spends the place.

  The claim stores the place until its next let-out, an unpaced launch run or a ready agent, so it
  survives a daemon restart: after one it returns ahead of places that later boots joined in its
  queue, and other launches are restored in the order of their owed work. The operator's direct
  retry of a launch that still waits runs immediately, without a paced turn.

  A first-queue wake runs within `k + 2 + floor(k/3)` turns of its latest entry into that queue.
  Count from its join, a later message or sign-off mark, or the return of its kept place. The bound holds
  while it stays there until its let-out. `k` counts first-queue let-outs ahead of it in that
  interval, including returned kept places. An older kept place can delay a newer one. `joinedAt`
  names the original join. `turnsWaited` counts from that join within one daemon boot, or from the
  kept place's return after a restart.

  The pacing reads no rank. Where shared effective delivery rank orders a queue, the saved
  sequence orders only launches of equal rank in that queue. A launch of higher effective delivery
  rank goes first there.

  A launch that begins to wait writes `supervise: this launch waits for its turn in the wake pacing`,
  with its queue, the turns ahead of it, its due moment and both queues' lengths. The daemon's line
  `supervise: wake ran` names the `queue` each paced wake came from (`message` or `other`), the
  turns it waited (`turnsWaited`) and its let-out moment (`letOutAt`). A paced supervisor release
  also names its original join time (`joinedAt`).
  A restored launch also names `keptPlace`.
  A wake the first queue let out names its current `reason` (`sign-off`, `message` or `death`) when
  one stands; a restored first-queue position whose old reason cleared names none.

  For a recorded wait at the latest join, the line names `dueAtJoin`, the due moment that join was given.
  `laterThanDue` measures how much later than that the work started, read as the work starts rather than at the pacing's let-out.
  `passedBy` counts wakes that went ahead after that join.
  `leftAhead` counts wakes ahead that gave their place up.
  For a returned kept place, these four fields describe the wait at its return, not its original join.

  A kept place's return can release immediately yet report `waited=true` and `waitedFor` from the original join, without those four fields.
  `joinedAt` still names the original join; after a daemon restart, `turnsWaited` counts from the return.

  A waiting launch an operator runs before its turn names a negative `laterThanDue`.
  A `catch-up` that waited names the same wait fields, its work starting when the outbox publishes it.
  It names `letOutAt` but no `joinedAt`, since its notice records no join.
  The line is a warning with `lateForMessage` for a message wake let out more than 45 minutes after the message that marked it.

  A rate below 0, a burst below 1 and a value that is not a whole number are
  each refused by name. What the pacing is holding right now is in the state's `wakesWaiting`
  ([Observe](#observe)).
- **`worker_backends`** (optional) runs a role on Claude Code or Codex instead of Oh My Pi:
  `worker_backends: {implementer: claude}`. Each key is an issue role or `controller`, each value `omp` (the
  default), `claude` or `codex`. Claude Code runs the phase workers (`planner`, `implementer`, `tester`,
  `reviewer` and `merger`) under either runtime, and the architect and the `controller` where
  `acp_roles` names them. Codex runs the implementer, and under Kubernetes each other role that `acp_roles` names ([An implementer on Codex](#an-implementer-on-codex)).
  The loader refuses a role on a backend that cannot run it, naming why. It refuses any
  other value. A controller that a person starts runs on Oh My Pi. A tmux daemon running a
  Claude Code role resolves `claude` from `LEGION_CLAUDE_PATH` (else `PATH`), the `bun` its MCP
  server runs on from `LEGION_BUN_PATH` (else `PATH`), and a built `packages/claude-envoy` from
  `LEGION_CLAUDE_PLUGIN_DIR`, and refuses to boot without any of them. A Kubernetes daemon
  resolves none of the three: the worker image carries the plugin and the `bun` it runs on at
  fixed paths, and Claude Code's pin but no Claude Code, whose licence grants no redistribution.
  Such a role's pod installs the pinned Claude Code at every launch, verifies it against the pin,
  and runs `legion claude-bridge -- claude -p …` with it in place of Oh My Pi; a fetch that fails
  or does not verify fails that launch, and the pod needs to reach the npm registry.
  Give the role its model route through `ANTHROPIC_BASE_URL` and `ANTHROPIC_MODEL` in `runtime.kubernetes.pod.env`.
  Use `model_key_command` for a rotating credential or `provider_keys` for `ANTHROPIC_API_KEY`.
  Legion does not check the version of the `claude` that `LEGION_CLAUDE_PATH` or `PATH` names: it must be 2.1.257 or later, because an earlier one refuses `--system-prompt-snapshot` and exits with `error: unknown option`.
  A role in `acp_roles` has only the pane of its launcher on the daemon's tmux server.
  When its agent runs plain `tmux`, a server of the agent's own starts below the launcher, and it ends with the agent.
  To see those sessions, list the sockets on that machine with `ls "${TMPDIR:-/tmp}"/legion-launcher-*/tmux-*/default`, and attach with `tmux -S <socket> attach`.
  `tmux -S <socket> list-panes -a -F '#{pane_current_path}'` prints the working directory of each pane, which most often is the issue's workspace.
  With `pane_user`, run these commands as that user.
  A role that you put into `acp_roles` goes on in its conversation, and so does a role that you take out again, in tmux and in a pod.
  A Claude Code role that goes back to the old way resumes its conversation from the transcript that the launcher's run left in the role's Claude Code directory, in the folder of its workspace.
  It starts a new conversation, and the daemon reports once that the old one is lost, only when neither the disk nor the session database holds that transcript.
  A transcript with nothing of the conversation, for example an empty one, counts as missing, because Claude Code ends when it is told to resume it.
  When the session database or a folder cannot be read, the daemon keeps the conversation and tries the start again.
- **`role_config_files`** (optional) gives one role Oh My Pi settings overlays no other role gets,
  for example a model fallback chain for the roles whose output a machine checks:

  ```yaml
  role_config_files:
    implementer: [/etc/legion-operator-roles/fallback.yml]
    tester: [/etc/legion-operator-roles/fallback.yml]
    merger: [/etc/legion-operator-roles/fallback.yml]
  ```

  A deployment that wants a model fallback chain only for the roles whose output a machine checks keeps `retry.modelFallback` off in the operator's `overlay.yml` and puts the chain in an overlay of its own, in a ConfigMap of its own (`apply.sh` writes only `legion-operator-route`'s two keys):

  ```yaml
  # fallback.yml: kubectl -n legion create configmap legion-operator-roles --from-file=fallback.yml
  retry:
    modelFallback: true
    fallbackChains:
      default: [anthropic/claude-opus-5:xhigh]
  ```

  Each key is a role (`architect`, `planner`, `implementer`, `tester`, `reviewer`, `merger`, or
  `controller` under `controller: daemon`), each value a list of absolute paths. The role's
  `PI_CONFIG_FILES` names them after the overlays every role names (`PI_CONFIG_FILES` in
  `runtime.kubernetes.pod.env`, or `runtime.tmux.pi_config_files`), so each outranks those; a role
  you leave out is told exactly what it is told without the key. The loader refuses an unknown
  role, an empty list, a relative path, a path named twice or one every role already names, and a
  role `worker_backends` puts on `claude`. Under Kubernetes each file must be in a mount of
  `runtime.kubernetes.pod.volume_mounts` (`legion config check` refuses one that is not),
  and the image probe reads each named role's overlays in the pod's mounts at boot, so a file the
  ConfigMap lacks, or one Oh My Pi cannot parse, stops the boot naming the role and the file, never
  that role's start. Under tmux boot and `legion config check` refuse a file the host does not have,
  and boot refuses one Oh My Pi cannot parse. The capability report's `model-fallback` row reads
  only the overlays every role names, so a deployment that turns fallback on for some roles alone
  records `capabilities.decided.model-fallback`. Only loading is per role: every role of a pod, and every pane
  under tmux, can read every role's overlay file, so never put a secret in one.
  Adding the mount to a running deployment replaces no issue pod: that drift drains, so no update round opens, and until an issue pod is next made its roles are told the entries the pod was made with that it holds, and run without the new file; the issue's next pod mounts it.
  The controller's pod, which
  no round covers, is still replaced for a moved mount of a file its own `role_config_files`
  names: at the restart a running controller is reported stale at the boot's re-adoption and
  relaunched at once, uncharged, so its running turn is lost and it resumes its session in a new
  pod, and a controller pod with no role running is replaced at the first launch into it. So add a
  file for the controller when it is not mid-turn; no issue role loses a turn to it.

  The daemon stages a settings file of its own for each launch on Oh My Pi, the controller's included, and lists it before the operator, role, experiment and memory overlays, so each of those wins over it.
  It turns on `tools.intentTracing`, with which Dispatch's live view titles a tool call in the agent's own words.
  It turns off `task.crossInstance`, with which one agent could read another's output and start a turn in it, and `tools.textToolCalls`.
  It stages the file for a launch in a kept pod too, so the list is never empty: Oh My Pi fills an empty one from an `.env` file, the checkout's first.
  A launch on another program receives no such file.

  Oh My Pi backgrounds a managed Bash command or Python cell once it has run for 60 seconds, or 1 second before its own time limit if that comes first, in every role and with no setting for it.
  It returns a job ID, then delivers the output under that ID when the job completes.
  A Bash call's own timeout still applies.
  Tools that run outside Oh My Pi's job manager can stay in the foreground.

  For the Oh My Pi controller, `LEGION_STALL_CALL_BOUND_MS` sets the native tool-call deadline.
  The default is 3600000 milliseconds (1 hour) and `0` disables the deadline.
  When the deadline cancels a call, the controller continues in the same session.

  `LEGION_STALL_REMINDER_MS` (300000 milliseconds) sets the delay after a settle earns a reminder.
  `LEGION_STALL_RESUME_MS` (120000 milliseconds) sets the delay after a resume before the plugin asks the daemon whether the claim owes work.
  `LEGION_STALL_ARCHITECT_AFTER` (default 3, minimum 2) sets how many delivered reminders in a row must change nothing before the architect is told.
  A reminder goes out only while the daemon's record holds work open for the role and no declared wait stands.
  If the daemon's answer cannot be read, the reminder does not go out.
  Millisecond values must be whole, nonnegative numbers.
  An invalid value leaves the default in place and logs a warning naming the setting.

  Slow peer messages run as background jobs.
  The job manager delivers them in order and tells the sender if a delivery fails.

- **`worker_stall_backstop_hours`** is accepted and ignored: the daemon logs one line naming it.
- **`controller_turn_bound_minutes`** is accepted and ignored: the daemon logs one line naming it.
- **`worker_silence_minutes`** is accepted and ignored: the daemon logs one line naming it.
- **`worker_background_hours`** is accepted and ignored: the daemon logs one line naming it.

The loader refuses any key it does not know, naming it, and refuses `omp_invocation` and
`omp_launch_prefix` under Kubernetes, since every pod runs the image's Oh My Pi.

**Every key in one place: `legion config reference --json`.** The command prints the loader's own
key table as JSON — one object per top-level key with its `name`, `default`, `required` and
`description`, and, under `nested`, the keys of the mappings that belong to it — and reads
nothing: no `legion.yaml`, no daemon, no cluster, so it answers anywhere the binary runs. JSON is
the one shape it prints, which is why `--json` is required rather than one choice among formats:

```sh
legion config reference --json | jq '.[] | select(.name == "projects") | .nested[] | select(.path | startswith("projects.<KEY>.experiments"))'
```

The [configuration reference](/legion/legion/reference/config/) on this site is built from that
output when the site is built, together with the example files the repository ships, so the page
and the loader can never disagree about a key.

## An implementer on Codex

Set `worker_backends.implementer: codex` to select Codex for every implementer in a project.
For a limited Kubernetes activation, keep the default Oh My Pi implementer and list fresh issue keys in the daemon's configuration.

```yaml
codex_issues: [EXAMPLE-42]
```

On a listed issue, the built-in implementer uses Codex. Other roles use their configured backends.
Configure the issue before its first Legion admission and give it a microVM placement.
Legion retains that issue's disk from the first role launch, including in a repository that otherwise uses virtual workspaces.
An issue explicitly named under `virtual.issues` cannot also be listed in `codex_issues`.
Other issues use their existing volume configuration.
Keep the key in `codex_issues` for the life of an admitted selected issue.
Removing it blocks future launches and pod replacements until you restore the key.
If Legion admitted the issue without the key, adding it later blocks launches and pod replacements until you remove it.
A release before `codex_issues` refuses the key, and pinning one can delete a selected issue's volume.
Issue and repository authors cannot select this setting. Existing Oh My Pi role overlays still apply to Oh My Pi roles.

Set `LEGION_CODEX_BASE_URL` to the Responses gateway's base URL, including `/v1` when the gateway uses it, and set `LEGION_CODEX_MODEL` to a model it serves.
To tag the gateway's calls, set `LEGION_CODEX_TAGS_COMMAND` to a shell command. Each Codex launch runs it once, in the launch's own environment (`LEGION_ISSUE`, `LEGION_ROLE`, `LEGION_TREE` and `OTEL_RESOURCE_ATTRIBUTES` among it), and Codex sends what it prints as the `x-litellm-tags` header of every Responses request, a fresh launch's and a resume's alike.
A command that fails or prints a control character stops the launch; one that prints nothing, such as `true`, sends no header.
Without the command, or with it set to an empty value, each Codex launch sends `legion-project:<PROJECT>,legion-issue:<KEY>` of its `LEGION_ISSUE`, as Claude Code does on the routes that Legion holds, and no header where `LEGION_ISSUE` is not one issue key, such as a controller's. The runtime alone sets `LEGION_CODEX_TAGS`, which holds the header's value.
The role's configured model takes precedence. `openai/gpt-6.2:xhigh` selects `gpt-6.2` with `xhigh` reasoning effort.
The Codex launcher refuses a different provider prefix or unknown effort.
The Kubernetes worker requires a dedicated projected gateway volume mounted at `/var/run/operator`, with its rotating credential at `token`.
Enable `dispatch_token_broker: true` and configure the role pod's broker exchange identity. The Codex role launch checks that the running pod holds both projections.
Its native provider reloads the token on refresh and after a gateway authentication refusal.

On tmux, the daemon resolves the native CLI through `LEGION_CODEX_PATH` or `PATH`.
Set the tmux pane's `LEGION_CODEX_TOKEN_FILE` to the absolute path of its gateway credential file.
Enable `dispatch_token_broker: true` so the worker can trade credentials under the thread it registers.
A broker-only tmux daemon configured with Codex and Oh My Pi writes no shared Dispatch token file. Panes that share a Unix account can still read any old copies that account can access.
The daemon resolves the Codex Envoy package through `LEGION_CODEX_PLUGIN_DIR` and the Legion role server under `LEGION_CLAUDE_PLUGIN_DIR`.
A replacement pane resumes the exact native thread recorded by the daemon.
Kubernetes loads the CLI and both plugin entries from the worker image and requires a non-virtual microVM issue pod with a kept volume.
An automatic restart never replaces a recorded native thread with a new one. When the prior process has stopped, Legion can resume an exact, saved thread from an interrupted registration or retry an empty launch home.
An explicit fresh-session operation opens a new thread after the previous native process stops.
Nobody can approve a tool call in a worker, so Codex refuses each call that needs an approval, and Legion approves the tools of the worker's role in advance.
The worker's own thread may call `legion`, `dispatch`, `envoy_send`, `envoy_publish`, `envoy_subscribe`, `envoy_unsubscribe`, `envoy_list`, `envoy_inbox`, `envoy_sessions`, `envoy_role_get` and `envoy_whoami`.
The plugin refuses the Envoy tools to a child thread that the worker delegates to.
Legion approves neither `envoy_role_set`, since the plugin claims the worker's role, nor `slack_post`, so Codex refuses both.
Legion reports the number of model calls for Codex steps as unknown because the native protocol does not identify each gateway call and its model.

## Pre-registering an experiment

Write this down before you move an experiment's `mode` off `off`, and keep it where the project
keeps its decisions. An experiment nobody wrote down before it ran is one whose result can be
chosen after it ran, and this fleet draws few enough units that the choice would decide the
answer. A pre-registration states seven things.

1. **The primary outcome.** One measure, named before the first draw, that the experiment is
   judged on: the share of issues merged with no fix by a person, say, or the median hours from
   an issue's start to its merge. Say how it is computed and which records it is read from. List
   secondary measures if you want them, and let none of them decide the experiment. Say which
   roles the arms reach (`roles`), and check that no reached role decides the outcome: where the
   task has those steps, a merge waits on the reviewer's approval and the architect's sign-off, and
   the tester's fail sends
   work back, so where the arm reaches those roles a merge rate or a count of review rounds is
   partly the treatment's own verdict, and a laxer reviewer reads as a better arm. Leave such
   roles out of `roles`, or choose an outcome no reached role decides.

2. **The unit it randomises, and whether mixing arms inside a tree is a danger for that
   outcome.** `unit: tree` draws once for a whole tree, so every issue of that tree runs in one
   arm. `unit: issue` draws for each issue, so two issues of one tree can run in different arms.
   Mixing inside a tree is safe when an arm cannot reach its siblings — an overlay that changes
   how one issue's implementer writes its own code, and nothing the tree shares. It is a danger
   when the arm can reach them: anything that changes what a role writes into the tree's spec,
   its branch, or its architect's context reaches the tree's other issues, so the control arm
   measures the treatment too and the difference you read is smaller than the true one. Where an
   arm can leak, draw for the tree.

3. **The smallest effect worth acting on.** The difference that would make you keep the arm, not
   the difference you hope for. Everything in part 4 follows from this number.

4. **The units each arm needs, at that project's measured volume.** The fleet runs about 2,200
   trees a month over four projects, and no tree belongs to two of them, so a project's volume is
   its own share of that. For one binary outcome at the tree level, a ten-point effect needs
   about 400 units in each arm, and a five-point effect about 1,600. Write the number your
   smallest worthwhile effect needs, and the weeks of that project's volume it takes to fill
   every arm to it. An experiment that cannot reach its number before the date in part 5 is one
   to widen — more projects, or a larger weight — or not to run.

5. **The date it stops.** A calendar date, fixed before the first draw. On that date read the
   outcome and set `mode: off`, which gives every new unit no arm and leaves every unit already
   drawn running as it was. Reading the numbers early and stopping because they look good is how a
   null result becomes a positive one, so if you will look early, say in the pre-registration what
   an early look may and may not decide.

6. **That the analysis groups by tree.** The issues of one tree are not independent draws: they
   share a repository, a spec, an architect and each other's work, so two issues of one tree
   carry much the same information as one issue does. An analysis of an issue-level experiment
   therefore groups by tree — a mean per tree, or a model with one random effect per tree — and
   never counts issues as if each had been drawn on its own, which would read a confidence it has
   not earned. A tree-level experiment is already one row per tree.

7. **The two ways an exposure can be wrong.** An assignment row says which arm a unit was drawn
   into. It does not promise the unit ran in that arm, and two things break the promise:

   - **A kept pod that does not hold the arm's overlay.** A launch into a pod the daemon keeps
     tells its role only the overlay files that pod can be shown to hold, so a pod built before
     the arm's mount existed starts its role without that arm's files, and the unit runs in
     neither arm: not the control, which names no file, and not the arm it was drawn into, whose
     file it cannot read. A pod that holds only some of the arm's files gives the role those, and
     the unit runs outside the arm too. Each launch that leaves out any overlay writes one warning
     (`the pod this launch keeps cannot be shown to hold these settings overlays, …`), and its
     `notCarried` field names each arm the role does not run in, as `<experiment>/<arm>`. Read
     `notCarried` in those lines and count the unit out of the exposure for that period.
   - **An arm the project's file no longer names.** The record keeps the arm, but a launch names
     only the files the file still holds, so from the moment the arm leaves the file its units load
     none of its files. Its `plan` is the one part that stays, since Legion reads each issue's
     group from the draw it recorded. So an issue of an arm whose `plan` is `default` still normally
     runs the project's default steps, one of `owner-alone` is still done by its owner alone, and
     once Legion has selected the arm's plan, the owner of either can change only the text of its
     work task: `implementer`, or `default` in a plan moved into Dispatch from an earlier daemon's
     record. Take an arm out of the file only when the experiment is over, and record the date if
     you do it sooner, because every unit of that arm is unexposed to its files from then on.

A template to copy:

```text
Experiment: <name>            Project: <KEY>        Unit: tree | issue
Primary outcome: <measure, how it is computed, which records it is read from>
Roles the arms reach: <every issue role> | <the roles `roles` lists>; no reached role decides the outcome, because …
Mixing inside a tree: <safe, because …> | <a danger, because …; so the unit is the tree>
Smallest effect worth acting on: <points>
Units needed per arm: <n> (about 400 for ten points, 1,600 for five, at the tree level)
Weeks of this project's volume to fill every arm: <n>
Stops on: <date>     Early looks: <none> | <what one may decide>
Analysis: grouped by tree (<per-tree mean | random effect per tree>)
Exposure checks: kept-pod launches' notCarried arms from the launch log; the date any arm left the file
```

## Secrets and files

- **The operator token** authenticates `legion controller start`, `legion claims`,
  `legion project` and `legion intake` from an operator's shell.
  Make one long random string in a file only you can read:

  ```sh
  openssl rand -hex 32 > operator-token && chmod 0600 operator-token
  ```

- **The Dispatch and Envoy tokens** go in the files `dispatch_token_file` and `envoy_token_file`
  name. The daemon hands each pod its own copy; no pod reads your files. A daemon that configures
  `dispatch_url` needs `dispatch_token_broker: true`, under `runtime: tmux` as under
  `runtime: kubernetes`: Dispatch takes a step's handoff record only from the issue project's own
  daemon, proven by the token it trades. Without the setting the daemon refuses to boot, and
  `legion config check` and `legion probe-image` refuse the file, with:

  ```text
  dispatch_url is set but dispatch_token_broker is not true: Dispatch takes a step's handoff record only from the issue project's own daemon, proven by the token it trades at the secrets broker, so a daemon on the shared dispatch_token_file bearer can finish no step; set dispatch_token_broker: true, beside dispatch_token_file under runtime tmux (the bearer each Claude Code pane and each agent of a role in acp_roles presents, where every other Oh My Pi pane trades a session of its own) and beside runtime.kubernetes.agent_secrets.exchange_audience under runtime kubernetes
  ```

  Under `runtime: kubernetes` the setting replaces `dispatch_token_file`: the daemon trades its own
  pod identity at the secrets broker for a Dispatch token of its own, each role trades its pod's
  identity for one of its own session, and a launch into a pod that carries that identity carries
  no Dispatch token. A tmux daemon needs the setting too, never `dispatch_token_file` alone, and
  it needs the file beside the setting unless `worker_backends` names Codex and no Claude Code.
  The daemon's own calls present its traded token. Each Oh My Pi
  pane trades for a token of its own session, with a key the daemon makes for it and registers at
  the secrets broker before the pane opens, so list the box's machine identity in the broker's
  `BROKER_PANE_REGISTRARS` first: a pane whose registration the broker refuses does not start. A
  Claude Code pane presents the file's bearer.
  Under `runtime: kubernetes` with `runtime.kubernetes.agent_secrets.exchange_audience` set, you
  may leave out `envoy_token_file` the same way: the daemon presents the listener a broker token of
  its own, each role trades its pod's identity for one of its own session, and no launch carries an
  Envoy token.
  Before you leave `envoy_token_file` out of a running deployment, stop and ask the
  Legion owner.
- **The providers Secret**, `legion-<project>-providers` in the namespace (`<project>` lowercased
  with everything but letters and digits removed, `legion-widgets-providers` here), holds, under
  `session_store: postgres`, the key `session_dsn_secret` names, with the session database's
  `postgres://…` URL; the keys `provider_keys` names; and `NATS_NKEY_SEED` (the agents' seed) when
  you use one. You create it; the daemon never does, and a key the kubelet cannot mount refuses
  the boot. Under `postgres` every pod mounts the session URL, so every agent can read it: give
  that login no rights beyond its own database.

## The model route

You configure how agents reach their model provider.
A plan block or repository role file may select one of the models listed in `legion.yaml`.
The repository's
`deploy/kubernetes/operator-route/` is a working example, rendered in the
[configuration reference](/legion/legion/reference/config/):

- `models.yml`, an Oh My Pi provider file whose API key is a command reading a mounted credential;
- `overlay.yml`, an Oh My Pi settings overlay that sets the model of each of Oh My Pi's model roles
  (`modelRoles`), holds every session to the route's models, and disables every provider the route
  does not use;
- `pod.yml`, the `runtime.kubernetes.pod` block that mounts both, and the credential, into every pod.

To stand it up:

1. Copy `models.yml` and `overlay.yml` into a directory of your own, and put your model endpoints'
   base URLs in place of `${MODEL_BASE_URL}` (Anthropic) and `${OPENAI_MODEL_BASE_URL}`
   (OpenAI-compatible) in `models.yml`. The example runs the roles that write on Claude and the
   cross-check roles, `review` and `oracle`, on GPT. For Anthropic alone, follow its README's
   "One provider" instead.
2. Write both into the ConfigMap `legion-operator-route` in the `legion` namespace:

   ```sh
   deploy/kubernetes/operator-route/apply.sh --context <kube context> <directory>
   ```

   `--context` is required, and the script names the cluster it wrote to. It refuses a
   `models.yml` that still holds either placeholder. It writes with a server-side apply that forces
   conflicts, so it takes the two keys over from a tool that wrote the ConfigMap before, and names
   that tool's field manager on stderr. A tool that still declares the ConfigMap acts at its own
   next apply: a forced one writes its copy back, and one without force fails on any key whose value
   differs and leaves yours. Either way, stop that tool declaring the ConfigMap first.
3. Put `pod.yml`'s contents under `runtime.kubernetes.pod` in `legion.yaml`, with your endpoint's
   token audience in place of `${MODEL_TOKEN_AUDIENCE}` and the ServiceAccount your pods run as in
   place of `${POD_SERVICE_ACCOUNT}`. `legion config check` refuses either placeholder
   unfilled.

Name every role Legion's agents use in `modelRoles` (`default`, `review`, `oracle`, `deep`, `smol`,
`slow`, and the rest the example names).
The task agents Legion's prompts dispatch take the models of `review`, `oracle`, `deep`,
`smol` and `slow`.
The daemon refuses to boot when one of those roles has no model, or its model's key does not work.
`smol` and `slow` left unset take the `default` role's model, which the daemon accepts.
Nothing refuses a missing `default`. An Oh My Pi session whose role names no model then starts,
silently, on one of Oh My Pi's built-in models.
Set every variable your route depends on in `pod.env`, which outranks a repository's own `.env`.

To change the model of one of Oh My Pi's model roles later, edit its line under `modelRoles` in your
`overlay.yml` and run `apply.sh` again.
Pods started after that use it; a running pod keeps its files until it is relaunched.
Those lines are Oh My Pi's model roles, not Legion's: every session of Legion's own roles runs on
`modelRoles.default`, and `review` is the model of the `@review` subagents, so no line of
`overlay.yml` moves one Legion role alone. To give one Legion role a model of its own (the reviewer
on another model family than the implementer, say), name under that role in `role_config_files` an
overlay that sets its own `modelRoles.default`: that role's `PI_CONFIG_FILES` names it after the
operator's overlays, so its `default` outranks theirs for that role alone.
Under Kubernetes the file must be in an operator mount, and an issue pod made before that mount has drifted: a role's overlays are drift that drains, so the pod opens no update round for it and no launch replaces it, its roles keep running in it on the overlays it holds, and the role stays on its old model until the pod is next made, when the issue's next pod mounts the file; the controller's pod alone is replaced for it, at the restart where the controller runs and otherwise at its next launch (the `role_config_files` item above).
A role that names no model runs on the `default` line.
A role whose plan block or repository file names a `model` uses that model instead of the `default` line.

## Check and start the daemon

Install `legion` and `legiond` from the same release beside each other.
`legion start` and `legion config check` replace the CLI process with `legiond`; they do not
leave a wrapper process running. If `legiond` is missing, the command names its expected path.

Validate the file first. `legion config check` checks the configuration, environment and files
without starting anything, running a key command or writing a file. It does not check the
boot-only alert or quota settings (`LEGION_ALERT_TOPIC`, `LEGION_ALERT_SNS_TOPIC_ARN`, and `LEGION_GITHUB_QUOTA_METRICS_LISTEN_ADDR`).
Daemon startup checks those settings and binds the quota port when enabled.

```sh
legion config check --config legion.yaml
# Config OK: project=WIDGETS design-gate-steps=spec
```

Then start it:

```sh
legion start --config legion.yaml
```

The daemon runs in the foreground and logs JSON lines to standard error. At every boot it checks
that Agent Sandbox is installed and runs the worker image's plugin load probe and capability check
in a probe Sandbox (`legion-probe-<project>-<digest prefix>`). The image's Legion plugin must speak
this daemon's contract and load with its Envoy plugin. Each subagent that Legion's role prompts
dispatch and that names a model must resolve to it, with a key that works. A model only a role's
settings or an issue's plan names is not resolved at boot. Nothing restarts the daemon on its own,
so run it under a process supervisor you trust. `legion stop --config legion.yaml` stops it, and
`legion legions` lists the daemons registered on the machine.
The daemon holds a lock on its state directory until it exits. Stop and restart check its identity
through a local control socket; if it does not answer, the commands signal no process. To stop a
daemon from the previous release, use its supervisor once.

The `legion` and `legiond` binaries the daemon runs and the worker image must come from the same
commit. The image carries both, at `/opt/legion/bin/legion` and `/opt/legion/bin/legiond`, and
Legion's two Oh My Pi plugins at `/opt/legion/pi-envoy` and `/opt/legion/pi-legion`, so you can
take all four from the image you pinned:

```sh
image=ghcr.io/cybermonklabs/legion-worker@sha256:<digest>
id=$(docker create --platform linux/amd64 "$image")
docker cp "$id:/opt/legion/bin/legion" ./legion
docker cp "$id:/opt/legion/bin/legiond" ./legiond
docker cp "$id:/opt/legion/pi-envoy" ./pi-envoy
docker cp "$id:/opt/legion/pi-legion" ./pi-legion
docker rm "$id"
```

The binaries are static and built for linux/amd64. Elsewhere, build `legion` and `legiond` from the
same commit with Go.

## Start the controller

The controller runs in one of two ways, as `controller` in `legion.yaml` says.
By default (`controller: operator`) it runs on your own machine, in your terminal.
Under `controller: daemon` the daemon launches it and keeps it running: as a pod in the cluster,
or as a pane under `runtime: tmux`.

### In the cluster

Set `controller: daemon` in `legion.yaml` (it needs `dispatch_url`) and restart the daemon. Under
`runtime: tmux` the daemon launches the controller as a pane in a window of its own, `controller`,
and supervises it the same way; the rest of this section is the Kubernetes runtime's.
It launches the controller at boot as an Agent Sandbox pod, `legion-<project>-controller`, with the
same model access as the workers and a volume of its own, which its Sandbox owns, relaunches it when it
dies, and resumes the same session, unless two launches of that session in a row end before it
finishes another turn, or the session is older than `controller_session_max_age_hours` (72 by
default) when the daemon relaunches it: then the daemon starts a fresh session instead. The daemon
reads the age from the session's ID. Where the ID tells no time, as with Claude Code, it counts from
the session's first registration. The
daemon's retry of a controller that failed to start or was stopped also starts a fresh session when a name of the
recorded session is held for another claim, or for none. The daemon stops no live controller for
its age. You start nothing, and
`legion controller start` against this daemon is refused: one controller runs per project. Nobody
types into the pod: reach the controller through Dispatch (a message to its session on the Agents
page, a reply to an ask it opened, a mention) and read its session with
`kubectl logs <pod> -c controller`, its one container's log. A Send from the Agents page is
answered in the conversation that page shows.
`legion claims list` shows its claim.
Size its pod under `runtime.kubernetes.resources.controller`: with no requests it is the first pod
the kubelet evicts under memory pressure.
The controller's volume outlives its pods, but each of its pods has temporary directories of its own, `/legion/.role-tmp/<pod UID>/controller/tmp` and `/legion/.role-tmp/<pod UID>/controller/var-tmp`, and the next pod's launcher removes those of the pods before it.
So the controller's `/tmp` and `/var/tmp` last as long as the pod.
The controller's pod trims no cache: the controller's launcher builds a trimmer too, but the controller's answer from the daemon carries no trimmer settings, so that trimmer reads, deletes and reports nothing (`serveVolumeTrim`, `packages/daemon/internal/launcher/launcher.go`).
In gVisor, before the daemon's first answer the controller's memory guard runs at the controller pod's own defaults, an act share of 85 and a wait of 1 second (`memoryguard.ControllerStart`), and that answer hands it `runtime.kubernetes.memory_guard.controller_pod`'s settings (`launcherHelloAck`).
To hand the controller back to a person, set `controller: operator`, drop
`runtime.kubernetes.resources.controller` and `runtime.kubernetes.pod.controller_service_account` (the daemon refuses each of those keys unless `controller: daemon`)
and restart the daemon: at boot it stops its own controller's claim and releases the pod, deleting
the volume its Sandbox owned, and leaves the claim queued with the session it recorded; you then start
the controller on your machine as below.
Switching to `controller: daemon` again relaunches that claim after the keeper's first
one-minute wait, on fresh budgets, in a pod with a new, empty volume: it resumes the session it
recorded, which the session database keeps, unless that session is older than
`controller_session_max_age_hours` or a name of it is held for another claim or for none, when it
starts a fresh one (above).

A daemon built before LEGION-592 cannot run against a database a `controller: daemon` daemon used:
it lists the controller's claim as an issue keyed `""`, which every agent's plugin refuses. So to
stop using the in-cluster controller, switch to `controller: operator` on this release rather than
rolling back the image. If you must roll back, do it in this order:

1. Remove `controller`, `runtime.kubernetes.resources.controller` and `runtime.kubernetes.pod.controller_service_account` from `legion.yaml`: the
   earlier release refuses each as an unknown key, and without them this release runs
   `controller: operator`. Restart this release once with that file. Do not skip this boot: only
   this release ends the stopped controller's registration. With shell tracing off,
   set `DAEMON_URL` to the daemon's reachable URL, `OPERATOR_TOKEN_FILE` to its operator-token
   file, and `PROJECT_TOKEN` to the project token, then read the controller claim by token:

   ```sh
   printf 'Authorization: Bearer %s' "$(cat "$OPERATOR_TOKEN_FILE")" |
     curl -fsS -H @- "$DAEMON_URL/legion/v1/operator/claims?token=legion-$PROJECT_TOKEN-controller"
   ```

   The boot is done when the answer's `claims` array shows the controller as `queued`.
   If the boot is refused, stop and follow the refusal's entry in
   [Troubleshooting](/legion/legion/troubleshooting/).
2. Stop that daemon before modifying the row: the earlier release must not run beside it for the
   same project, and a running daemon may reload and write the claim.
3. `<project>` is your `project` lowercased with every character outside `a-z0-9` dropped
   (`project: LEGION` gives `legion-legion-controller`). Run
   `select token, state from claims where token = 'legion-<project>-controller';`, which must
   return exactly one row, `queued`; then
   `delete from claims where token = 'legion-<project>-controller';`, which must answer
   `DELETE 1`. Never delete by role: other projects' daemons may share the database. If either
   answer is anything else, do not start the earlier release.
4. Start the earlier release.

Before the release that runs the controller in namespaces of its own (dispatch://INFRA-8609), the daemon started the controller's launcher without `--roles-dir`, unless `runtime.kubernetes.session_database.writer_audience` was set.
So a rollback across that release goes image first, then daemon, or both together.
A daemon from before it starts the launcher of a newer image without that flag: in a microVM whose deployment sets `runtime.kubernetes.sandbox.microvm.metadata` that launcher exits with `launcher: the metadata endpoint serves a pod's agents: it needs --roles-dir`, and otherwise it runs the controller with no memory guard or guest memory watch, and no line says so.

The release that runs the controller's pod in the project's sandbox, daemon API contract 217, whose entry names `dispatch://INFRA-4567`, refuses one mount path that the release before it took: a `runtime.kubernetes.pod.volume_mounts[].mount_path` at or under `/var/run/legion/workload-identity`.
In that release the path is the daemon's own: a microVM controller pod mounts the metadata endpoint's token there.
The path is free again since the release that runs the controller in namespaces of its own (dispatch://INFRA-8609), whose pod mounts that token in the roles directory.
A deployment that mounts a volume there since then moves it to another path before it rolls back to a release that reserves the path.

### On your machine

The controller runs in your terminal as an interactive Oh My Pi session. It reads a small file of
its own, never `legion.yaml`; the repository's `deploy/kubernetes/daemon/controller.yaml.example` is
the complete shape (rendered in the [configuration reference](/legion/legion/reference/config/)):

1. Put `legion` and `legiond` from the daemon's release in one directory (`legion controller start`
   runs in the `legiond` beside `legion`), then install Oh My Pi, then Legion's two plugins from the
   same image as the daemon (`omp plugin install ./pi-envoy && omp plugin install ./pi-legion`,
   copied out as above). Set `omp_invocation`, or `LEGION_OMP_PATH` to the absolute path of `omp`.
2. Copy the example, set `project` to the daemon's project and `daemon_url` to the daemon's API as
   your machine reaches it (through a port-forward or a tunnel if need be), and put the operator
   token, the Envoy token, the agents' NATS seed (optional) and a Dispatch token for the controller
   in files only you can read.
3. Start it:

   ```sh
   legion controller start --config controller.yaml
   # or, with the daemon behind a port-forward:
   legion controller start --config controller.yaml --daemon-url http://127.0.0.1:13370
   ```

The command checks the file and the plugins, reads the project's repositories from the daemon (the
controller is told them), fetches a fresh controller credential from the daemon
with your operator token, then fetches the review App's token for the controller's `gh` and keeps
it refreshed while the session runs (against a daemon with no GitHub App, it says so and the
controller's `gh` acts as nobody), and starts Oh My Pi in the foreground; its first turn runs the
controller's start procedure with nothing typed. Running it again replaces the previous controller.
Closing the terminal leaves the project without one, and the daemon logs
`controller not registered; run legion controller start` until someone starts it.

## Upgrade

1. **Pick the new image** and note its digest ([The worker image](#the-worker-image)), and take the
   `legion` and `legiond` binaries and both plugins from it. Keep `legiond` in the same directory as
   `legion`: `legion start`, `legion config check` and `legion controller start` run the `legiond`
   beside `legion`.
2. **Update `legion.yaml`**: set `runtime.kubernetes.image` to the new digest and run
   `legion config check --config legion.yaml`.

   **After the first upgrade to a release that takes each issue's repository from Dispatch,** a
   `legion.yaml` that still sets `projects.<KEY>.repo` is refused at load with
   `Unknown key "projects.<KEY>.repo": the daemon takes each issue's repository from Dispatch, …`.
   Upgrade Dispatch first, set the old `repo` as the project's default repository in Dispatch,
   then delete the key and upgrade the daemon: its first boot records each issue it already runs
   on the repository Dispatch resolves for it. An issue that resolves to none is logged and left
   without its repository, the daemon tries it again on its own, and each launch of it is refused
   until Dispatch resolves a repository for it.

   **After the first upgrade to a release without `review_workflows`,** a `legion.yaml` that still
   sets `projects.<KEY>.review_workflows` is refused at load with
   `Unknown key "projects.<KEY>.review_workflows"`, by `legion config check` and by the
   daemon's boot alike, so the daemon does not come up on it: delete the key before or with the
   image pin (an empty list is refused too).
   A review bot's red is now CI like any other, and it moves no phase.
   The daemon names it to the phase's worker, the owning architect and, before `merging`, the task's implementation-step agent.
   In the default steps that agent is the implementer.
   In `awaiting_children`, or in a tree that lingers, it tells nobody.
   Each decides whether to re-run it, wait for it or fix the code.
   The implementation-step agent answers each bot thread and pushes, and the bot runs again.
   It resolves each thread it answered and each thread its review agent names.
   A review-step agent also answers each bot thread, and a finding it cannot accept becomes its own.
   Where the bot's threads must be closed before a merge, make that the repository's own rule (a
   ruleset's "Require conversation resolution before merging").

   **After the first upgrade to the release where an issue's disk dies with its pod,** the
   `runtime.kubernetes` block must name a `session_store` that keeps sessions in a database, with
   that store's key — `session_store: postgres` with `session_dsn_secret` and the providers Secret
   holding that key, or `session_store: cloudsql-iam` with `session_database` — before the daemon
   boots: the loader refuses the file otherwise ([legion.yaml](#legionyaml)). Before rolling that
   change, read the header of `packages/daemon/internal/store/migrations/0033_tree_lifecycle.up.sql`
   in the repository, whose step 0 says which branch of its drain applies.
   If the deployment runs `legion-v10.1.0` through `legion-v10.2.x` and its issue Sandboxes own their volumes, stop and ask the Legion owner before you apply the new image.
   A later reaping of an older Sandbox-owned volume reads the retiring Sandbox's pod template.
   The providers volume's `OMP_SESSION_SQL_DSN` item under `postgres`, or the launcher's three
   Cloud SQL session flags under `cloudsql-iam`, proves that the Sandbox used the session database
   and permits the reap. Without either marker, it refuses when the matching claim records a
   session. To keep that session's contents, import it first. When `issue_close` already cleared
   the resume path, the importer finds the retained session id under the volume's sessions
   directory. Then run `legion claims retry --claim <token> --fresh-session` on the stopped claim:
   only that clears the reap guard, since it forgets the recorded session before it starts the
   claim in a new one, while the imported row remains in the database. An issue whose
   Sandbox still owns the volume of the earlier shape keeps it until its next launch, which deletes
   that Sandbox and the volume with it and starts the issue on a pod-owned disk, so stop each issue
   with its work pushed and start it again rather than letting a relaunch choose the moment.

3. **Restart the daemon** with the new binary. If the running daemon predates the control socket,
   stop it through its supervisor once, then start it again. Otherwise, stop it through the
   supervisor or `legion stop --config legion.yaml` and start it again. `legion restart <PROJECT>`
   does both in the shell it runs in, from the configuration the stopped daemon recorded. The new
   daemon probes the new image before it serves.

   **After the first upgrade to a release that counts the moves back by kind,** every issue starts
   at no counts: the migration fills none in from the past. An issue's counts add up to no more
   than its `pass`, which counts every move back. The counts may be lower for issues already in
   flight when counting started. A hook counts from the first move back after the upgrade.
4. **Running agents carry on.** The restarted daemon re-adopts every running pod and its session. A
   pod keeps the image it started with until it is replaced.
   A new image opens no update round and replaces no issue pod: an issue pod on another image keeps working, and a launch into it keeps it.
   The issue's next pod, made after a move to `backlog` and a `todo`, after a launch finds the pod gone or ended, or by an update round (for a waiting role, a corrected repository or `replace_pod`), runs the new image, and each agent comes back on it in its own session.
   A release whose daemon can no longer serve an older pod raises the floor.
   A pod below it is kept until a role waits for a new pod or the issue has left its repository.
   Then an update round replaces it once nothing holds it, with no time limit; a project pause holds the replacement until the resume.
   An unavailable repository cache holds the replacement too if the new pod needs it.
   Or move the issue to `backlog`, and to `todo` once the release runs and its old pod is gone.
   Either way, have the roles of those issues push before you take the release.
   At a release that moves the
   daemon API contract, the daemon moves its own controller (`controller: daemon`) for you where it
   knows a plugin pair to install: it relaunches the controller at once onto the release's plugins,
   and that relaunch replaces the controller's pod when the pod runs another image. `legion config
   check` prints the gap that leaves it relaunching none. To install the release's plugins in a
   long-running agent, stop its claim between its turns and retry it:

   ```sh
   legion claims list  --config legion.yaml --operator-token-file operator-token
   legion claims stop  --config legion.yaml --operator-token-file operator-token --claim <token>
   legion claims retry --config legion.yaml --operator-token-file operator-token --claim <token>
   ```

   A stop ends the agent at once, a turn it is in included, and leaves its claim queued with its
   session kept; the retry starts it again in that session, with fresh budgets, and a phase worker
   through its issue's current phase. A stop keeps nothing off: a later message for the agent's
   role, a held notice or its issue's next phase start starts it again, a tree root's architect
   included. To keep an issue's agents off, move the issue to `backlog`. Every `legion claims`
   subcommand takes a `--wait`, one minute by default, that bounds the whole call: a call that
   reaches it is refused with a line naming the bound, and the daemon goes on with what it began
   under its own deadlines. The retried agent continues the same conversation. It comes back in
   the issue's pod where that pod is still there, with the workspace as the issue's roles left it.
   Let the agent push before you stop it.

   The daemon keeps every role of an open issue live and idle between phases and while the root
   waits on a person.
   A phase start gives its task to that live claim.
   A child that left the workflow and is set back to `todo` gets its own architect and the agent
   of its first step back, on their kept sessions, at its next first phase start, and each other
   role at the start of its phase.
   A claim whose session supervise's `forgetSession` has dropped comes back in a new session
   instead.
   The daemon ends and keeps the session when an issue leaves the workflow, a claim moves to another tree, or a root agent exits.
   When the desired state wants the agent again, the daemon starts it and resumes its saved conversation where one is kept.
   A boot session-name conflict fails the claim.
   A retry of a workflow claim uses the issue's current tree, not the tree of its previous launch.
   A claim stays in its assigned tree if the operator still holds the lifetime it was assigned to.
   If another role still runs in the previous Sandbox, Legion waits without spending a launch attempt.
   It checks again at `probe_interval_seconds`, which defaults to 30 seconds.
5. **Restart the controller** with the new binary and plugins.

## Observe

- **Is it running?** `legion status <PROJECT>` reads the machine's registry and the daemon's
  health endpoint:

  ```text
  legion WIDGETS: running — pid 41210, port 13370, healthy, started 2026-10-03T09:12:40Z
  ```

- **What is it doing?** `legion state --config legion.yaml` prints a summary:

  ```text
  legion WIDGETS on http://192.0.2.10:13370 — schema 12, boot 7 started 2026-10-03T09:12:40Z (first boot 2026-09-20T15:02:11Z)
  admission: 3 issues hold a slot, cap 4, 2 waiting; 2 live trees; 9 issues
  slots: 3 of 4 in use (0 P0): 1 working (oldest 2026-10-03T10:12Z), 0 stopped, 1 person (oldest 2026-10-02T16:20Z), 0 issue, 1 idle (oldest 2026-10-03T09:30Z). Started work without a slot: 1 wait only for a slot (oldest 2026-10-03T09:58Z), 1 in all (oldest 2026-10-03T09:58Z). 2 holders rank below WIDGETS-14, which waits for a slot.
  P0: 0 of the 3 issues holding a slot are P0 and hold it outside the cap of 4; P0 bound none in force, none in legion.yaml; none set while the daemon runs
  rank: priority first, read 2026-10-03T10:00:00Z
  waiting line: 2
    WIDGETS-14 1 of 2, returned: Its work came back at 2026-10-03T09:58:11Z. It waits at P1, its own priority. It is 1st of 1 issue at P1 whose work came back, and it takes the free slots before the issues at P1 that have not started.
    WIDGETS-15 2 of 2, starting: It has not started. It waits at P1, its own priority. It is 1st of 1 issue at P1 that has not started, in Dispatch's delivery rank, and 1 issue at P1 whose work came back stands ahead of all of them.
  blocked on Dispatch links: none
  admission.held: none
  memory: 6 issues — 3 memory (random), 2 none (off), 1 none (random)
  plan-length: 4 issues — 2 control (random), 2 long (random)
  roots waiting on a person: 1, 0 answered and standing in the admission line — WIDGETS-9 waits on ask 7f3c2a10, unanswered
  open production checks: none
  open update rounds: none
  agents in a tool call: 1 — WIDGETS-12 tester "bash toolu_01F3 since 2026-10-03T10:41:07Z"
  pending Dispatch status writes: none
  held lifecycle rows: none
  webhook App missing: none
  consumer legion-go-WIDGETS-dispatch: 0 waiting
  consumer legion-go-WIDGETS-wake: 0 waiting
  consumer legion-go-WIDGETS-kept: 0 waiting
  consumer legion-go-WIDGETS-private-wake: 0 waiting
  consumer legion-go-WIDGETS-wake-project: 0 waiting
  intake give-ups legion-go-WIDGETS-dispatch: 1 open, newest seq 48213
  intake give-up 412 legion-go-WIDGETS-dispatch notifications.dispatch.issue.WIDGETS.WIDGETS-14.issue.updated seq 48213 gave up 2026-10-03T08:55:02Z after 1 deliveries (undecodable): Envoy envelope payload is not JSON
  ```

  The `admission` line counts every issue that holds a slot, a root or a child, beside the cap.
  An issue takes a slot when the daemon starts it and gives it back as the admission rule says
  ([Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
  A tree of four issues holding a slot holds four of them, and `live trees` counts the trees that
  run whether or not any issue of theirs holds a slot.
  The regular cap counts only holders that are not P0: a P0 issue needs no free regular slot and
  starts outside the regular cap while below any P0 bound (the `P0:` line shows P0 holders and
  the P0 bound).

  The `slots` line under it says what each slot in use is spent on.
  After the slots in use and the cap, the line says in brackets how many of those holders are P0, `(3 P0)`, and `(0 P0)` when none is.
  A P0 issue holds its slot outside the cap, so the slots in use can be more than the cap: `160 of 157 in use (3 P0)` is 160 holders, 3 of them P0.
  A holder is P0 where Dispatch resolves its priority to P0, its own or the one it takes from the nearest issue above it that has one, and, with a Dispatch release that resolves none, where its own priority is P0.
  That is the count of `admission.p0Holders` and of the `P0:` line, so the three numbers agree.
  Each holder of a slot is counted in one state, the first of these five that is true of it.
  `working`: a claim of the holder is in a turn, a start of one of its roles is on its way, or a claim of it holds a task that no turn has taken yet.
  A claim is in a turn while its last turn is open and its process runs: a compaction of its session is no turn, and neither is the open turn of a process the runtime has reported gone.
  A start is on its way while the outbox holds it, whether a lane runs it, it waits to try again or a pause holds it, and while the start of a claim of one of its roles has not reached ready.
  A launch the daemon owes a claim is on its way too once the claim's process has ended: the relaunch after the process died, after the daemon replaced its pod or after something outside the pod ended it, and a replacement the daemon queued before the process ended.
  A launch queued to replace a process that still runs does not count while that process runs: the claim reads by that process's turn, or as idle.
  A launch that the tree's lifecycle refuses, or that ends with nothing started, is no longer on its way.
  A task successfully taken back from an ended process remains on its way from its original queue time, even if no restart queues.
  A task whose take-back failed stays confirmed and dates no work.
  `stopped`: its phase is held.
  `person`: it is a tree root that waits on a person, on an ask or on its design gate.
  `issue`: it waits on another issue, an unfinished Dispatch blocker or an open child, and keeps its slot through the wait.
  `idle`: none of the four is true, and its last turn has ended or it has had no turn yet.
  A P0 holder is counted in one of them like any other, so the five states add up to the slots in use.

  The time after `oldest` is the earliest moment a holder of that count entered its state, in UTC to the minute.
  A `working` holder entered it at the start of its oldest open turn, else at the oldest moment at which a start or a task of its roles still on its way was queued or began: when the outbox queued a start, when a claim's start that has not reached ready began, when the daemon queued a launch it owes a claim, or when a task that no turn has taken was queued.
  A launch keeps the moment it was queued while pacing holds it and through each start step until ready.
  A daemon restart keeps that time only for a start already under way or a relaunch of a process end the claim records.
  A replacement parked over a process with no recorded end loses its wake at restart, and its queue time goes with it.
  A later death or launch is dated by its own relaunch raise, not by that forgotten replacement.
  A tree refusal or an explicit cancellation also ends the queued start, so it cannot date unrelated later work.
  A store that did not answer a relaunch's lifecycle check ends no start.
  A `stopped` holder entered it at the start of its hold or of its stop, and a `person` or an `issue` holder at the start of its wait.
  An `idle` holder entered it at the end of its last turn, or at the moment it took its slot where that is later.
  If a process end terminated an open turn, that recorded end dates the turn's end for this reading.
  A process that was already idle ends no turn when it dies, so its death does not move its idle time.
  A count prints no `oldest` when the daemon knows no such moment, which is the case for a state that began before the release that added this line.

  The second sentence counts the started work that waits without a slot.
  `wait only for a slot` counts the issues whose work came back, that hold no slot, and that `blocked on Dispatch links` does not name.
  `in all` counts every issue whose work came back and that holds no slot, an issue that still waits on a link among them.
  It also counts each started parent in `awaiting_children` that holds no slot, from the moment its wait on its children began.
  `wait only for a slot` counts no such parent, since its next start waits on its open children.

  The last sentence names the first issue of the waiting line that waits for a slot and for nothing else, as Dispatch's current delivery rank decision names it.
  A holder counts when that decision says that this issue ranks above the holder.
  A holder with no order against that issue does not count.
  It reads `The count of holders below the first waiting issue waits for Dispatch's delivery rank decision.` while no current decision orders the line, and `--json` then carries no `belowFirstWaiting`.
  Otherwise it reads `No issue waits for a slot.` when no issue of the line waits for a slot alone.
  When an issue starts or stops waiting for a slot alone, the decision is no longer current, and the daemon reads it again.
  `--json` carries the same reading as `admission.slots`, with the number of P0 holders as `p0`, and each holder's state and the moment it entered it on its slot (`state`, `since`).
  Each controller tick logs the reading as `slots` on an `admission: slots reading` line, or logs `admission: slots reading failed` when the read fails.
  The tick queues no `tick` notice for the controller.
  The `legion` tool's `read_state` summary prints the line.

  An admission pass that gives out or takes back a slot writes one structured `admission: a pass moved slots` log line after its transaction commits.
  The line records `slots`, the slots in use after the pass, `cap`, the configured cap, and three lists:

  - `given`: each slot given out, with its `issue` and entry `kind`.

  - `taken`: each slot taken back, with its `issue` and release `reason`.

  - `passed`: each candidate the last promotion round left waiting, with its `issue`, entry `kind`, `place` counted from 1, and `reason`.

  The `given` and `taken` lists follow the order of the moves, and `passed` follows the waiting line's order.
  A pass that moves no slot writes no such line, and neither does a transaction that rolls back.

  The daemon also holds the definitions of five signals that admission can read below P0, in `packages/daemon/internal/signals`.
  Admission by signals is off: the daemon gives its admission pass no reading of the signals, so the pass admits below P0 under the cap, and no line of `legion state` prints a signal.
  Each signal is computed at a moment from what the daemon records, and a signal that has no record at that moment, or no limit, holds no start.
  Lower is better for each, and a signal holds a start where its value is at or above its limit.

  - `idle`: the share of the slot holders whose state is `idle` and whose idle time began at least d before the moment, where d is one hour by default (`signals.DefaultIdleAfter`).
    The holders it counts are among the `idle` count of the `slots` line, and `legion state --json` gives each one as a slot whose `state` is `idle`, with its idle time as `since`.
    With no holder, the share is 0.

  - `queue`: the larger of two waits in the merge queue, in hours: the median wait of the project's pull requests that left the queue in the 6 hours before the moment, and the wait so far of the pull request that has been in the queue longest.
    A wait runs from the entry of a pull request into the queue to the merge or the removal that ends it, so a removal and a new entry are two waits.

  - `provider`: the share of the project's limit that its uncached input tokens used in the last whole minute before the moment, over the limit in force in that minute.
    The provider's refusals hold no start.

  - `kills`: the number of the memory guard's kills of the project's issue pods in the hour before the moment.

  - `approvals`: the number of open asks, approval requests among them, that wait on the project's default assignee at the moment.
    An ask waits on the person it is asked of, else on its issue's assignee, else on the project's default assignee.

  A limit is legal where it is above 0 and at most 1 for `idle`, at most 168 hours for `queue` and at most 10 for `provider`, and where it is a whole number from 1 to 1,000,000 for `kills` and `approvals` (`signals.CheckLimit`).
  When admission by signals is on, an admission pass that is not the controller tick's starts an issue below P0 while each signal that has a limit is under it and the holders below P0 are fewer than the cap, which is then a ceiling only (`signals.Decide`); the tick's pass starts no issue below P0.
  A P0 issue starts outside the cap as it does now, and no pass takes a slot from a holder because a signal is over its limit.

  The `rank:` line reports the setting and when the daemon last read the decision from Dispatch.
  While a fresh read is due, the line adds `; unread:` and the reason, such as a rank input that changed since the read or the restart of the daemon.
  The `waiting line` block lists `admission.waiting`.
  Dispatch decides its bands: one band, `rank: board rank alone`, in one board order across projects, where no priority and no project orders an issue.
  A Dispatch release before that order decides priority bands instead, as the sample above shows with `rank: priority first` and reasons that name a band.
  Within each band, returned work stands before new starts, oldest first.
  Dispatch orders new starts within the band.
  The daemon passes over an issue that still waits on another issue.
  The daemon starts the issues of the line in the order of the last decision it read, current or not, and reads Dispatch again where a fresh read is due.
  An issue that the last decision does not rank waits behind the issues it ranks until the next decision, and its reason says so: an issue new to the line, or one that moved from one part to the other.
  The daemon starts no issue from a line that no decision ranks, such as before its first read of Dispatch.
  The one exception is a Dispatch with no delivery-rank route, a release before the reader release.
  There the `rank:` line gives `Dispatch has no delivery-rank route: it runs a release before the reader release`, and the daemon starts the line in the order it used before the reader release, priority first.
  Each such read logs `delivery rank fallback` with the project, and each issue's reason says that Dispatch serves no delivery-rank route, so the line takes the order before the reader release.
  Each line gives the issue's key, place in the list, part and reason.
  The block names ten issues at most and then `and <N> more`, because a busy deployment
  queues hundreds of them; `--json` carries the sentence of every waiting issue. It reads
  `waiting line: none` while nothing waits, and
  `waiting line: the daemon sent no reasons at this caller's contract` where the daemon served
  this caller no sentence at all, which is what a daemon older than the sentence serves.

  Before deploying a release that changes how Dispatch ranks the waiting line, as the Dispatch release that ranks every project by one board order does, run `legion rank-readers --since <deploy-time>`.
  Give the deploy time of the reader release in RFC 3339 format.
  Use a Dispatch bearer that can list all configured projects.
  The command reads `dispatch_url` and `dispatch_token_file` from `--config` unless you supply `--dispatch-url` and `--dispatch-token-file`.
  Continue only if the command prints `CLEAR`.

  **The experiment lines.** There is one per experiment the project declares, counting the issues
  drawn each arm of that experiment under each mode it was drawn in:
  `memory: 6 issues — 3 memory (random), 2 none (off), 1 none (random)` above. Each count reads
  `N <variant> (<mode>)`, the arm's own name and the mode in force when that unit was drawn;
  `none` stands for the empty variant a draw under a mode gives, which is what an experiment at
  mode `off` draws. A unit a hand-over settled at no arm, because the tree it left held no row
  for the experiment, records no draw and is counted in no line, as its `memoryGroup` is absent
  for the `memory` experiment; `--json` still shows its row. The counts
  of one line are in the order of the name they print and then of the mode; the lines are in the
  order the daemon declares the experiments, which is the `memory` block's experiment first and
  then the order `projects.<KEY>.experiments` names the rest in. A project that declares
  `experiments.memory` writes no `memory` block, so its `memory` line stands at that experiment's
  own place in the `experiments` order. An experiment no issue holds yet is `none` after
  its name. Every project declares the `memory` experiment, a project that writes neither the
  `memory` block nor `experiments.memory` declaring it at mode `off`, under which every new tree
  is drawn at no arm, so such a
  deployment reads a `memory` line too — `memory: none` until a tree is drawn, and counts of
  `none (off)` after, which is the line such a deployment read before any experiment was
  declared.
  The lines count issues rather than the trees a tree experiment is drawn for, because each issue
  in the state carries every answer that applies to it: its tree's for a tree experiment and its
  own for an issue experiment, so one count serves both kinds. A count of trees would fit a tree
  experiment alone, and even there it would not count draws: a child handed over as a tree of its
  own takes its old tree's draw verbatim, so two trees hold one draw.
  A daemon older than contract 141, which is the daemon the documented rollback leaves, serves
  no `assignments`, so the `memory` line counts an issue that carries none from its
  `memoryGroup` and `memoryDrawMode`, wherever `memoryGroup` is set, and reads as the
  earlier release's own `legion state` prints it.

  **The same answers in `legion state --json`.** Each issue carries `assignments`, one
  `{experiment, variant, mode, drawnAt, plan?}` per answer that applies to it, in that same declared
  order and then any experiment the file no longer names, in the order of their names; the
  declaration each answer of a declared experiment was drawn from is in the settings, under
  `settings.projects.<KEY>.memory` for the block's experiment and
  `settings.projects.<KEY>.experiments` for the rest. An issue carries its tree's answer for a
  tree experiment and its own for an issue experiment, `drawnAt` is absent where no draw was
  made, `plan` is the group the arm set at the draw (`owner`, `default` or `owner-alone`), which
  the issue keeps whatever the file says later, and is absent where the arm set none, and the key
  itself is absent from an issue no experiment holds an answer for. The three
  fields the `memory` experiment fills — `memoryGroup` (`memory` or `none`), `memoryDrawMode`
  (the mode in force at the draw) and `memoryDrawnAt` — are still on every issue and answer
  exactly as they did, absent together where nothing was drawn for that tree. Read
  `assignments` for a measurement: no other field of an issue in the state names its answer for
  a declared experiment that is not `memory`.
  Dispatch holds that answer too where the draw put the issue in the experiment's group, by an arm
  that sets `plan`: each step record of the issue names the experiment and the variant, so
  `dispatch steps --issue <KEY>` prints `Experiment <experiment>: variant <variant>.` above its
  runs, the issue's **Steps** tab shows that line, and `dispatch plans --project <KEY>` ends the
  issue's line with `variant <experiment>/<variant>`.

  The `roots waiting on a person` line counts the roots in phase `awaiting_person`, each holding
  the slot it took when the daemon started it, how many of them a person
  answered and the published line still names — each standing within its band of Dispatch's delivery rank,
  among the issues whose work came back, oldest first, until the pass that resumes it — and each by key
  with what it waits on (`none` when no root waits). A daemon older than contract 58 serves no
  `waitingLine`, so that count reads 0 against one, which is the true answer for a caller that
  cannot see the line, and a root of another Dispatch project, whose line this daemon does not
  publish, is counted by nobody. An
  unanswered one is in `admission.active` and in no line; an answered one is in both lists until
  the pass that reads the answer resumes it, so this line is where the wait itself is named.
  While an answered root stands in the line, nothing is sent to its architect about the wait:
  the `waitingLine` of the root's own issue, with the daemon's sentence in it, is the whole of
  what is recorded, and the daemon resumes
  the architect itself on the pass that reads the answer, taking no further slot for it.

  The `open production checks` line counts any remaining production checks in the daemon's records.
  The daemon marks those checks `not_run` at boot, so the line reads `none` once they are closed.
  If any remain, the line gives the oldest one's pull request, merge commit, role, look number and timing.

  The `agents in a tool call` line names every claim in a turn whose agent is in a tool call the
  daemon has seen the start of and no end of: how many, and each by issue and role with the tool,
  the call id the stream's start and end frames pair by, and when the daemon received that start
  (`none` when no agent is in one). A claim out of a turn, queued or running between turns, keeps
  the call it was last in on its record, and the line leaves it out, since no turn of that claim is in flight. It is the
  shape a stalled turn leaves behind, so a call that has been open for hours is the one to look
  at. The call's arguments are in no
  column of this surface or any other: the daemon keeps their length and a fingerprint alone,
  because a shell command routinely holds a credential. The project controller's claim is on no
  issue and so on no part of this line; `legion claims list` prints each claim's open call in the
  same shape, in its last column, the controller's included.
  A shell command Oh My Pi backgrounded (a plain one still running after about a minute, or at
  once when a message is steered into the turn) is an ended call here while its process runs on:
  `none` says no agent is parked in a call, not that nothing runs on its machine.

  The `webhook App missing` lines name each served repository Dispatch's GitHub App is not known
  to be installed on, one line each with why (`webhook App missing on <repo>: <reason>`), or say
  `none` ([The project's repositories](#the-projects-repositories)).

  The `wakes waiting` line appears only while the daemon's pacing is holding a wake
  (`worker_wakes_per_minute`, above): how many wait, and
  each by claim token with the kind of wake it is — `launch`, a role process about to start;
  `plugin-refresh`, the relaunch of a session whose plugin speaks an earlier daemon contract, which
  the daemon replaces at that one wake and asks nothing of first; `catch-up`, the notice a start
  writes to an architect that is already running — and the
  pacing's estimate, at the read, of the moment it lets that wake out, by its place in the queues
  (`wakes waiting: 2 —
  legion-widgets-widgets-12-implementer launch due 2026-10-03T09:13:08Z; …`). A waiting wake
  holds a place and no moment of its own. A change to the queues or to the pace can move that
  moment earlier or later, so two reads can name two moments: for example, a wake ahead of it in
  its own queue that leaves moves it earlier, and a wake that joins and is let out ahead of it
  moves it later. A returned kept place can also move the estimate. A controller's or operator's
  stop/retry or fresh-session keeps a restarted launch ahead of later joins of its queue.
  Nothing else waits outside a restart, a re-admission or a stale-plugin wave, which is why an
  ordinary read has no such line.
  It is what says whether a wave is still going out, and the latest `due` of its paced wakes is
  the pacing's estimate of when the last of that wave goes.
  A launch the daemon holds out of the pacing because its claim's launches failed
  `launch_failure_limit` times within the hour is not on the line: it holds no place and takes no
  turn. Its claim's `wake` in `legion state --json` names it as `launch-held`, with `dueAt` the
  moment the oldest of those failures is an hour old, when the daemon launches the claim again; a
  retry by a person or the controller (`legion claims retry`), or a person's re-admission of the
  issue, launches the claim sooner.

  The plain line does not say how much of a stale-plugin wave is still to come, and the JSON body
  does: `legion state --json | jq .claimsToRefresh` is how many sessions the lane still has to
  relaunch onto this daemon's plugin: those on an earlier plugin that owe a task their process has
  not taken. A new release alone restarts no agent.
  The lane holds at most one minute of the pacing at a time, so its `plugin-refresh` wakes are the
  share of that count the pacing holds now, not a second number beside it: a claim keeps its place
  in the count until the wake it is reserved for has run.
  It is 0 whenever no session on an earlier plugin owes such a task.

  The `consumer` lines are the lag of the daemon's durable consumers on the
  `ENVOY_NOTIFICATIONS` stream: `legion-go-<project>-dispatch` (Dispatch's issue events),
  `legion-go-<project>-wake` (the Envoy listener's wake reports for every project),
  `legion-go-<project>-kept`
  (the notices Envoy stores for the project's daemon on `notifications.envoy.kept.daemon.<project>.>`),
  and `legion-go-<project>-private-wake` and `legion-go-<project>-wake-project` (the wake reports on
  the project's own private and public wake subjects).
  [Envoy](/legion/dispatch/envoy/#notices-of-a-role-message-envoy-did-not-deliver) says what the
  notices carry and what the daemon does with each.
  With `scoped_nats_intake` there is a line for each of the four more consumers the daemon opens
  (`-project`, `-project-access`, `-private-dispatch` and `-private-project`).
  Each line counts waiting messages, including messages delivered and awaiting acknowledgement,
  messages awaiting delivery and events the daemon will acknowledge without acting on.
  It also gives the age of the oldest waiting message (`oldest unknown` when that message is not known).
  The daemon handles a message when it acknowledges it or terminates it after giving it up.
  `STALLED: none handled for <d>` ends the line when messages wait and the daemon has handled
  none of that consumer's for 60 seconds, since the last it handled (named) or, before the first,
  since the daemon started. `unavailable: <reason>` names what NATS did not answer in time (two
  seconds for the consumer, one of them for its oldest message), or refused, or says that the
  daemon is still to receive the oldest message: alone on the line
  when the consumer's info could not be read, since nothing else is known then. A daemon with no
  workflow prints `durable consumers: none`.
  [Intake events wait](/legion/legion/troubleshooting/#intake-events-wait) says what each means
  and what to check.

  The `intake give-ups` lines count, for each durable consumer, the messages the daemon gave up on
  that no replay or discard has closed, with the newest stream sequence among them: that sequence
  is the `--through-seq` with which `legion intake replay` and `legion intake discard` take all of
  them ([below](#replay-or-discard-a-message-the-intake-gave-up)). Under them each of the ten
  newest give-ups has a line: its record's id, which `--give-up` takes, its consumer, subject and
  stream sequence, when the daemon gave it up, after how many deliveries and why, and the first
  line of its last error. With none open the one line reads `intake give-ups: none`.
  [A message the intake gave up](/legion/legion/troubleshooting/#a-message-the-intake-gave-up)
  says what each reason means and what to do.

  `--json` prints everything the daemon records: `admission` (`cap`, `p0Holders` how many slot holders are P0 and outside `cap`, `p0Bound` the P0 bound in force with configured and live values, `active` the issues holding a slot, `waiting` the issues in the line, `trees` the roots of the live trees, and `blocked`), each
  issue under `issues` with its `phase`, `status`, `tree` (the root of its tree), on a root
  `treeRuns` (true when the root's tree runs: its lifecycle is open, the root does not linger, and
  the root does not wait in the line for its tree to open), `repo` and `defaultBranch`, `holdReason`,
  `priority` (the issue's own Dispatch priority, 0 for P0 to 3 for P3, or null for none; absent on an
  issue the workflow does not record, and absent, with the `priority` of each member of the line
  below, for a caller below contract 250), `resolvedPriority` (the priority Dispatch resolves for
  the issue, 0 to 3 or null; absent when Dispatch sent none), `priorityFrom` (the issue key
  `resolvedPriority` comes from; absent when own or none),
  `architect` and `workers` (each claim's `state`, and on the implementer `backwardMoves`, one
  count for each kind of move back the issue has made, keyed `<from>-<to>`, left out where it has
  made none),
  `designGate` (`currentVersion`, `approvedVersion`) with `gatedSteps` beside it
  (one entry per gated step: `step`, `artifactId`, `currentVersion`, `approvedVersion`, `status`
  — `unregistered`, `waiting`, `approved`, `changes_requested`, and, recorded before this release
  only, `open_on_basis` or `pending_on_basis` — `changesReason`, and on the last two words `basis`:
  the ancestor `issue`, its `artifactId`, the `version`, and `approver` and `approvedAt` for an
  approval or `askId` for a request; `open_on_basis` is a step open on a person's approval of an
  ancestor's document, and its `approvedVersion` is the root's version that the step was recorded
  at, which no person approved;
  `pending_on_basis` is a step closed until a person approves the ancestor's version that the open
  request names; a pod whose plugin is older than these fields gets no `treeRuns`, and no
  `gatedSteps` on an issue with a step on a basis), for a root in `awaiting_person`
  `waitingOn` (`kind` `ask` with its `ask`, or `gate` with `gateVersion` and `artifactId`; `since`; and
  `answeredAt` with `answeredBy` once it was answered), for an issue `admission.waiting` names
  `waitingLine` (`place`, 1 being first in the line, and `length`, the line's length at this
  read; a daemon below contract 58 serves none), beside which the line's own members say where
  that place came from and what it means for the slot the issue waits for:
  `part`, `returned` for an issue whose work came back or `starting` for one that has not
  started; `kind`, `returning`, `answered`, `queued_root`, `first_phase` or `waiting_on_issue` (a started
  issue that gave its slot back outside the task path for a declared wait, which `waitingOn` names, or for a wait on another issue;
  or an issue that holds no slot, is owed a start and has a standing wait,
  [Admission and the `legion` label](/legion/legion/concepts/#admission-and-the-legion-label)).
  `priority` gives the band of a decision of a Dispatch release before the one board order: 0 for P0 through 3 for P3, or null for none.
  A decision of one band, `board_rank_alone`, as Dispatch decides now, gives no `priority`.
  `partPlace` and `partLength` count within the same band and part.
  `holdsSlot` is true when the issue already holds an admission slot.
  Returned work carries `since`, when it came back.
  A new start carries `ownRank`, its own board rank, and `rootKey`, its tree root.
  `reason` is the sentence the block above prints. Beside them, on every issue that is not working now,
  `why` carries a `state` and a `reason`.
  `waiting` covers an issue in the admission line or one in `verifying` that waits for Dispatch to verify its close.
  `blocked` names a Dispatch blocker or open child.
  `unlisted` covers an issue that the record holds in the workflow and no admission list places.
  An answered root in the admission line reads `waiting`, and an issue at work whose
  worker runs, one `held` and a root whose ask a person has not answered yet, which `waitingOn`
  answers for, read nothing. Neither does an issue the record does not hold in the workflow.
  For a production check that remains open in the daemon, `check` carries `repo`, `pullRequest`,
  `mergeCommit`, `openedAt`, the recorded `role`, `looks`, `lookOpen`, and `lastWake` with its
  `kind`, `detail` and `at`. `nextWakeAt` shows the saved wake time, and `last` is always `false`.
  The JSON also includes the
  `controllerLocator`, `pendingStatusWrites`,
  `heldOutboxRows` ([An issue's stop or start waits behind its own launch](/legion/legion/troubleshooting/#an-issues-stop-or-start-waits-behind-its-own-launch)),
  `wakesWaiting` (each wake the pacing holds until its turn, in claim order: `claim`, `issue`,
  `role`, `kind` and `dueAt`, the pacing's estimate, at the read, of the moment it lets the wake
  out, which a later read can name earlier or later; an array, never null, and empty at every
  moment outside a wave; a launch held out of the pacing for its claim's failed launches is not
  in it, and its claim's `wake` names it as `launch-held`, with `dueAt` the moment that hold
  ends),
  `repositories` (`live`, one entry for each repository the project's live records name, sorted:
  its `repo`, as the records keep it; `servedAs`, the other name of its `repository_renames` pair
  where the daemon calls GitHub under that one; `apps` — `{"implement": bool, "review": bool}`,
  each role App's installation on it, once GitHub answered both reads; `readError`, why GitHub's
  last read did not name it; and `cache`, its repository cache under the Kubernetes runtime, each
  left out while it holds nothing — `withoutWebhookApp`, `{repo, reason}` for each of those
  repositories Dispatch's GitHub App is not known to be installed on, in `live`'s order and in
  contract 152's shape, the block's one report of the webhook App, which `legion state` reads its
  `webhook App missing` lines from, this release's and one of contract 152's alike — and `caches`,
  the caches of repositories no live record names, each kept until its `retainedUntil`; a plugin
  of an earlier contract is served the block in the shape it reads),
  `consumers` (one entry for each durable consumer that has a `consumer` line, in the order of those
  lines: its `name`; `waiting`; `oldestAt` and `oldestAgeSeconds`, the
  stream time of the oldest waiting message and its age in whole seconds, never an estimate: both
  are null when nothing waits or that message is not known; `lastHandledAt`, null before the first;
  `stalled`; and `unavailable`, present only when a NATS read failed or the oldest waiting message
  is not known, and saying which),
  `intakeGiveUps` (`consumers`, each consumer with an open give-up as `name`, `open` and
  `newestSeq`, and `newest`, the 50 open give-ups given up last, latest first, each with `id`,
  `consumer`, `subject`, `streamSeq`, `storedAt`, `eventId`, null for a message that did not
  decode, `deliveries`, `gaveUpAt`, `reason` and the first 300 characters of `lastError`; both
  lists empty, never null, while none is open),
  `settings` (the daemon's resolved `legion.yaml` — `worker_boot_timeout_seconds`,
  `hooks` with each hook's `name`, `on`, `moves`, `every`, `roles` and `prompt_file` but never its
  words, and the rest as the daemon runs them — with every credential, credential source and credential
  file path left out, and a URL with userinfo shown as its scheme and `[a URL with credentials]`), and `agentSecretsLogin` when the
  broker is configured:

  ```sh
  legion state --config legion.yaml --json | jq '.issues["WIDGETS-12"] | {phase, status, holdReason, pullRequest, designGate, gatedSteps}'
  ```

  A claim view of an agent that is coming up carries three keys while the daemon watches its
  process for registration (contract entry `20261225163406_claim-registration-view`):

  - `registrationDeadline`: when the daemon stops and relaunches the agent if it has not
    registered and said it is ready by then. The first shim hello moves the deadline from the
    launch's provisioning bound to the base registration bound.
  - `launchFailures`: how many of the claim's launches failed since its agent was last ready or the
    claim was last retried.
  - `launchFailureLimit`: `launch_failure_limit`, the count at which the claim fails. That many
    failed launches within an hour also hold its next launch (`launch-held`).

  The three keys are absent when no deadline is armed: a launch that waits in the pacing or for
  its pod's start has none, and neither has an agent that said it is ready. A plugin of an earlier
  contract is served none of them.

- **The daemon's log** (standard error) names every launch, death, refusal and relaunch; the lines
  [Troubleshooting](/legion/legion/troubleshooting/) quotes are the ones to search for, and each
  alert is a `legion alert` line ([Alerts](#alerts)).
- **Dispatch** shows each issue's status, the architect's questions and messages, and the
  controller's daily report on the project's `Legion daily report` issue.
- **The controller's terminal** is where the controller says what it did each turn. You can type to
  it at any time; a message from you is always handled first.
- **The cluster** shows each issue as a Sandbox and a pod labelled with its tree and issue, with one
  container, `roles`, whose log prefixes every line with its role. When an issue's Sandbox moves to
  another tree and its pod stays, the pod keeps the old `legion.dev/tree`: list that pod by
  `legion.dev/issue`.

  ```sh
  kubectl -n legion get sandboxes,pods -l legion.dev/tree=WIDGETS-12
  kubectl -n legion logs <pod> -c roles | grep '^implementer: '   # that role's launcher, its shim and Oh My Pi
  kubectl -n legion logs <pod> -c workspace-init    # the workspace provisioning
  ```

### Alerts

The daemon sends alerts to the people who run the deployment, not to the project's controller.
Each `claim-write-refused`, `session-store-fault`, `stall-stopped` or
`core-obligation-alert` notice has the key `outbox/<row id>/<created_at>`: the id and the
created_at of its outbox row, in integer microseconds since the epoch. A store made afresh,
restored or cloned counts its row ids on from a number the old store used, and the created_at
gives each of its alerts a line of its own on the same day.

A `terminal-fact-failed` alert is a claim's ready or failure that the daemon could not apply, and a
`launch-fact-failed` alert is a claim's launch fact that it could not apply, live or in the boot's
replay of the facts no daemon applied, for a cause of the fact's own. The daemon goes on without
the fact, so one bad fact does not stop the project at every start, and holds back every later
fact of that claim for the rest of the boot (`legion daemon held back a claim's fact behind an
earlier one it left unapplied`), so none overtakes it. The next boot applies the fact again only
while the store still holds it: a launch row with no applied fact, in generation order, or the
claim's stored ready or failure at that launch. A ready the claim has moved past by then is not
applied again. A launch row whose fact fails at every boot holds its claim at every boot, until a
release that fixes the defect, or a change of the state the fact reads, lets that row apply. The
daemon logs each such failure at ERROR (`legion daemon left a claim's terminal
fact unapplied`, or `... launch fact ...`, with `claim`, `launch` and `error`). Each boot raises
alerts for the first ten facts of each kind, using the same event key across boots
(`supervise:<claim>:<launch>:<state>` or `launch-started:<claim>:<launch>`) so the receiver can
deduplicate them. One alert keyed `<kind>/more` reports any remaining facts. The ERROR lines
name each one. File a fact that fails at each boot with the alert's text and the daemon's log.

A `conversation-unsaved` alert says that the conversation of the project's controller is not saved
outside its pod, where `acp_roles` names the controller. The architect of an issue hears this for an
agent of the issue, and the controller has no architect. Its key names the agent and the first save
that failed. An agent causes at most one such alert an hour.

A failure that is the store's and not the fact's is not one of these. One the store may clear (a
failover, a deadlock or serialization failure, a server starting or stopping, a write pgx knows
never reached the server) is tried again live until it lands, and each failed attempt is logged
(`legion daemon's attempt to apply a claim's fact failed`, with `claim`, `event`, `attempt` and
`error`; at WARN for the first three attempts and at ERROR after them). A lost connection (a
refused dial or a rotated password, a `*pgconn.ConnectError`; a reset or a close after the
statement was sent), a commit whose outcome the store could not say, a schema the binary is ahead
of (`42703`, `42P01`), or a retry the daemon's stop ended, stops the daemon (`legion daemon could
not apply a claim's fact: the store refused it, and the daemon stops`), and in a boot's replay
ends the boot, as every failed fact did before. A fact past its budget, or the daemon's stop,
also ends a replay.

Each alert is one WARN line of the daemon's log, `legion alert`, with the fields `project`,
`kind`, `issue` (the project key for an alert about no issue), `role` where the alert names one,
`key`, and `text`, the whole alert.

Set one alert destination in the daemon's environment.
For Google Pub/Sub, set `LEGION_ALERT_TOPIC` to `projects/<project>/topics/<topic>`.
For Amazon Simple Notification Service (SNS), set `LEGION_ALERT_SNS_TOPIC_ARN` to a standard topic's Amazon Resource Name.
The daemon publishes each alert to its topic as a program notification.
Configure the receiver to accept the `legion` origin before updating the daemon.
The message is a JSON object of nine strings (`programNotification` in
`packages/daemon/internal/alertline/alertline.go`):
`origin`, `legion`; `level`, `notification`; `subject`, `Legion daemon of <KEY>: ` and the
summary; `url`, this section; `program`, `Legion daemon of <KEY>`; `key`,
`legion/<KEY>/<alert key>`; `state`, `firing`; `summary`, `<kind> on <issue>`, then `, role <role>`
where the alert names a role; and `instructions`, the whole text.

Grant `roles/pubsub.publisher` on the Google topic to the identity the daemon uses through Application Default Credentials.
On Google Kubernetes Engine (GKE), grant it to the Workload Identity principal of the daemon pod's Kubernetes ServiceAccount.
Use the cluster's Google Cloud project number and ID and the daemon pod's namespace and ServiceAccount name in `principal://iam.googleapis.com/projects/<project-number>/locations/global/workloadIdentityPools/<project-id>.svc.id.goog/subject/ns/<namespace>/sa/<service-account>`.
On Amazon, the daemon uses the AWS SDK's default credential chain and needs `sns:Publish` on the named topic.
The daemon checks alert topic settings only at startup and refuses an invalid topic or two configured topics.
After a failed publish, the outbox keeps a notice's row for its next attempt.
For an unapplied claim fact, the daemon retries its alert every five seconds at first, doubling the wait up to five minutes until the topic accepts it or the daemon stops.
Leave both variables unset for log-only alerts.
Each alert line is followed by `legion alert has no recipient: no alert topic is set` at ERROR level.
Neither a notice's outbox row nor a fact's alert is tried again then.
Set the variable for your destination before upgrading.

### Read a wait on a delivery issue

From a worker's shell, run `legion tree-waits` with the root issue, the issue that carries the next usable result, and the Dispatch comment that records that result.
The comment must belong to the root or the delivery issue.
The command reads up to 12 issue records per membership check, including the starting issue, to bound the number of requests.
If it reaches that limit before finding the root, it reports `unknown` and explains why.

```sh
legion tree-waits WIDGETS-12 WIDGETS-13 \
  dispatch://WIDGETS-13/comment/ace2045a-ae93-4318-ae9a-e76a567631a1
```

The command prints JSON with source links and read times.
It uses the worker's existing Dispatch and GitHub clients and writes nothing to either service.
It reports open direct prerequisites recorded on the selected delivery issue.
Pass `--pr https://github.com/OWNER/REPO/pull/NUMBER` to check an unfinished delivery issue's pull request.
The command reads GitHub only if it verifies the delivery and comment, reads all direct prerequisites, and finds none open.
It checks for a merge conflict and for a pending check that a ruleset on the base branch requires from a named GitHub App.
It does not read classic branch protection.
Select the pull request that delivers the result, not a newer pull request for the same issue.
Use a pull request on the issue's Legion branch in its resolved repository, or one listed in the issue's external links.
If the branch names another issue, the command reports `unknown`.
Without `--pr`, the command does not read GitHub.
Use `--compare <issue>` to check recorded direct links to another issue in the same tree.
`unknown` means the sources did not establish a wait, not that the issue is clear.
The command does not infer indirect waits or verify production delivery.

## Take a tree out

Move the root's status in Dispatch.
Read the issue first, decide on that reading, and pass its `last_seq` as `--expected-sequence`:

```sh
dispatch api --path '/api/v2/issues/WIDGETS-12?exclude=artifacts' | jq '{status, last_seq}'
dispatch issue-update --issue WIDGETS-12 --status backlog --expected-sequence <last_seq>
```

Dispatch authorizes the move and refuses a conditional write if the issue changed after the reading.
On `409 ISSUE_CHANGED`, read the issue again, decide again, and run the command with the new `last_seq`.

A root in `icebox` stops its tree: its agents stop and the slots its issues held go to the next issues in line.
`todo` admits a labelled root in `icebox` again as a new generation that starts from its architect, whether or not its work merged.
The exceptions are a root that Dispatch closed as verified, where a person's `todo` starts one next change of it, and a root whose verification the controller paused, where a person's `todo` resumes that verification ([The close](/legion/legion/concepts/#the-close)).

## Confirm the release of a pod no reader can read

Legion no longer asks for or records a person's confirmation that a pod no reader can read may go, and nothing replaces it.
The two `legion issue` commands that read a pod's release records and recorded that confirmation are removed, and `legion issue` has no command left under it.
Their four daemon routes answer `404`, and `legion state --json` no longer has the `podReleaseRecords` key (daemon API contract entry `20261228072956_round-and-close-read-nothing`).

The daemon keeps no pod because no reader can read its workspace.
It reads no workspace before an update round replaces a pod, or before it closes the pod of an issue that left the workflow.
When an issue other than its tree's root leaves the workflow while its tree still runs, the daemon's idle pass, which runs once a minute, closes the issue's pod unless a hold stands, such as a paused project or a role in a turn.
That close ends the issue's sessions and deletes the issue's Sandbox, and the pod and its disk go with it.
`legion project release` reads no workspace either, and deletes each pod of the project with its disk.
So work that only the pod's disk holds goes with the pod.
If a pod that no reader can read may hold work that you need, stop and ask the Legion owner before its issue leaves the workflow or its project is released.
[A pod no reader can read](/legion/legion/troubleshooting/#a-pod-no-reader-can-read) says how to find out what keeps a pod.

## A pod `legion project release` left

Move nothing while a pod that `legion project release` left stands, and stop and ask the Legion owner how to recover it.
In a daemon left running, the read of the task roster that the finish asks for can start a claim of such a pod again in the pod it left, where the release reopened the task its phase held: it runs there on its disk.

A release that stopped short, or that a boot ended before it finished, can leave Sandboxes of the project too: list them (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`) before the project moves.

Stop the daemon at once when `legion project release` exits 0.
The daemon starts the project's work again in this cluster as soon as the release finishes: the task of each claim the release stopped, each start that came due during the release, and the controller.
Then list the project's Sandboxes in this cluster (`kubectl -n <namespace> get sandboxes -l legion.dev/project=<project>`).
A Sandbox that stands was started after the release finished: start the daemon again on this cluster's configuration, since a daemon process runs one release, and release the project again.
Once that list finds no Sandbox of the project, no role of the project runs until the daemon starts on the other cluster's configuration.

## Delete the actor of an issue whose work is saved

When the tree's cleanup waits on the Agent Substrate actor that an issue's roles run in, and the issue's work is saved elsewhere, delete the actor and its volume:

```sh
legion actor delete --config legion.yaml --operator-token-file operator-token --issue WIDGETS-12 --rescued
```

`--rescued` is your word that nothing on the actor's volume is still needed.
Without it, or without `--issue` or `--operator-token-file`, the command exits 2 and sends nothing.
It also takes `--port`, and `--json`, which prints the daemon's answer as the daemon served it.
On success it prints `actor of WIDGETS-12 deleted, with its volume`.

The daemon deletes nothing and answers `409 ACTOR_HELD` while the actor holds a saved report with no final answer or a saved request that cannot be read, or when the daemon cannot read the list of the actor's saved reports, for example because the actor is not running.
The answer names each report and request, or the reason.
The daemon answers `404 NO_ACTOR` for an issue of another project than its own, and for an issue with no actor and no volume, as for a key typed wrong.
If a delete stopped after the actor went and before its volume did, run the command again: it deletes the volume.
A daemon whose runtime runs no actors answers `501 ACTOR_DELETE_UNSUPPORTED`.
The command prints a refusal with its status and sentence, control characters escaped, and exits 1.

## Replay or discard a message the intake gave up

The daemon gives up on a message whose handling keeps failing. Of an event of an issue that no
Legion tree records it keeps only the log line. It keeps any other message whole, and when the
message is an event of an issue in a Legion tree, it tells that issue's architect.
[A message the intake gave up](/legion/legion/troubleshooting/#a-message-the-intake-gave-up)
says when, how to find the cause, and when to replay and when to discard. From an operator's
shell, two commands act on those records, as the controller does through its `legion` tool's
`replay_give_up` and `discard_give_up`:

```sh
legion intake replay  --config legion.yaml --operator-token-file operator-token --give-up 412
legion intake replay  --config legion.yaml --operator-token-file operator-token --consumer legion-go-WIDGETS-dispatch --through-seq 48213
legion intake discard --config legion.yaml --operator-token-file operator-token --give-up 412 --reason 'the payload is not JSON, so no release can apply it'
```

Each takes `--operator-token-file` (required), `--config`, `--port`, and one selection:
`--give-up <id>`, one record by the id `legion state` lists, or `--consumer <name>` with
`--through-seq <seq>`, every open record of that consumer at or below that stream sequence. The
newest sequence on the consumer's `intake give-ups` line takes all of them. A command that names
neither selection, both, or only one of `--consumer` and `--through-seq` exits 2 and sends
nothing.

- **`legion intake replay`** prints one line for each record it took,
  `<id> <consumer> seq <n>: <outcome>`, with the error after a `failed` one, then
  `remaining <n>`. It exits 1 when a record failed.
- **`legion intake discard`** also takes `--reason <text>` (required). It prints
  `discarded <id>` for each record it closed, or `discarded none`.

What each outcome does to its record, how many records one call takes, what `remaining` counts
and how a replay undoes a wrong discard are in
[A message the intake gave up](/legion/legion/troubleshooting/#a-message-the-intake-gave-up).

A refusal of the daemon, such as `409 GIVE_UP_CLOSED` for a discard of a closed record, is printed
with its status and sentence, and the command exits 1.

## Reaching the daemon's database by hand

When you read or write the daemon's database by hand, give `psql` or `pg_dump` a database URL with no password in it, `<postgres_url>`, and supply the password in a file, never as an argument, because every process on the machine can read another's arguments.
`<postgres_url>` is the daemon's `postgres_dsn` with its password taken out: `postgres://<user>@<host>:<port>/<database>?sslmode=...`.
`<pgpass file>` is a file of mode `0600` that holds one line, `<host>:<port>:<database>:<user>:<password>`, which libpq reads when `PGPASSFILE` names it (https://www.postgresql.org/docs/current/libpq-pgpass.html).
Write each field as it is, not as a URL writes it: a password that `postgres_dsn` percent-encodes (`%40` for `@`) goes into the file decoded, and a `:` or a `\` inside a field is written `\:` or `\\`, or libpq reads the line wrong and the command fails to authenticate.
So each command reads `PGPASSFILE=<pgpass file> psql '<postgres_url>' …`, and libpq takes the password from the file.
Delete the file when the step is done.
Added to the recipe, which is otherwise copied unchanged: if the daemon's `postgres_dsn` is not a single-host `postgres://` URL, or carries any parameter other than `sslmode`, or `PGPASSWORD`, `PGSERVICE` or `PGHOSTADDR` is set where you run the command, stop and ask the Legion owner before you use this recipe.
