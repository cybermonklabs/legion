---
title: Envoy
parent: legion
paths: [packages/envoy]
---
Envoy handles webhook ingress, NATS routing and delivery, the Dispatch server, and the MCP bridge.
Dispatch uses PostgreSQL 18 with pgvector.
`gcp:Dispatch` defaults to `POSTGRES_18`.
`internal/testpg`, `scripts/dev-postgres.sh` and `deploy/compose/dispatch.acceptance.compose.yml` pin the same pgvector image by digest.
`internal/dispatch/embedqueue` keeps each issue's search vector current from its title and spec.

The `packages/envoy/infra` Go module builds the Pulumi plugin and the `envoy-infra` command.
It imports `natsgrant` and `internal/bus` from Envoy.
`gcp:NatsHub` runs one NATS server on a Google Cloud VM that joins the tailnet.
`gcp:ClusteredNatsHub` runs three NATS servers and a session listener on GKE.
Its optional Tailscale Services forward connections to NATS and to the listener.
Both hubs render static users from the sets in `natsgrant`, wrapped by `infra/core`.
A clustered hub's listener and a `gcp:Dispatch` with `natsAudience` present projected ServiceAccount tokens instead of seeds.

The auth service (`internal/cipher/natscallout`) grants permissions at each connection.
No hub renders these answers for static users.

| Connection | Answer |
| --- | --- |
| Session | Its own delivery channel, with no JetStream API or private subjects |
| Dispatch | Private publications and role subscriptions, plus bucket creation, updates, reads, watches, writes and deletes |
| Listener and webhook listener | Private publications, consumer reads, private role subscriptions in both queue groups, and read and watch access to the bucket |
| Daemon with `*` scope | The seed's consumer and stream permissions, its own reply prefix and private role exceptions for every project, but no consumer delete |
| Daemon with `-` scope | The consumer table, the delete of `legion-go-<P>-dispatch-server` and private role exceptions for each exchange project, its own reply prefix, and no stream calls |
| Measurement job, JetStream reader and operator | Their usual grants with JetStream API calls on `KV_envoy_private_projects` denied in every operator phase |
| Hold probe | Only its probe subject |
| Edge listener | Refused (`edge_listener`), with no change to its broker HTTP routes |

The private form of each Dispatch or GitHub publication deny matches the public form.
For example, the webhook listener can publish GitHub events in either form but cannot publish Dispatch events in either form.
The regular listener can publish neither.
Only Dispatch and the listeners have grants on `envoy_private_projects`.
The bucket records who can see each closing or private project and which projects limited members can see.

A held daemon's `daemon/-/-` entry in `BROKER_NATS_SERVICES` takes its projects and person from the exchange list the broker uses for token trades (`exchange.Set.MappedForAccount`).
The auth service checks the cached Dispatch answers at connect, without calling Dispatch in that decision.
It refreshes them at startup and every 20 seconds.
A failed read keeps the previous answer until that answer is one hour old (`projectaccess.KeptAnswerTTL`), the bound past which the token exchange serves no kept answer while Dispatch cannot be asked.
An older answer counts as no answer, so through an outage a held connection is refused no later than its account's token.
An answer's age runs from the moment the Dispatch client gives with it: a project answer's `AskedAt`, and the member kind's `projectaccess.Client.MemberKindAsOf`, which is when the client asked, or, for a full kind it serves from its kept answer while Dispatch cannot be asked, that kept answer's `as_of`.
An answer that gives no time is aged from the start of its refresh less the Dispatch client's 30-second cache (`projectaccess.CacheTTL`).
A refusal of the broker's token blocks admission until a fresh project answer confirms access.
After token verification and service lookup, it refuses the held daemon at the first of these checks:

1. The exchange or Dispatch readers are not configured (`held_to_projects`).

2. The account has no exchange entry (`no_exchange_entry`).

3. The entry lists no projects (`no_exchange_projects`).

4. The entry names no person (`no_exchange_person`).

5. Dispatch refused the broker's own token (`project_access_refused`).

6. Dispatch has not supplied a known member kind, or its last answer is one hour old or more (`member_kind_unknown`).

7. The person is a limited member (`limited_member`), because the public filters can deliver other public projects' events.

8. Dispatch has not answered about a project, or its last answer about it is one hour old or more (`project_access_unknown`).

9. A project does not exist (`project_not_found`).

10. The person cannot see a project (`project_not_visible`).

11. `natsgrant.WithinProjects` cannot narrow the grant (`grant_not_holdable`).

For each allowed project, the grant names each consumer and the one filter its create can use.
Only the table's durables get info, pull and acknowledgement permissions.
Its four Dispatch probes get create permissions only.
The only delete permission is `$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<P>-dispatch-server` for each allowed project.
The grant uses no wildcard in place of a consumer name and makes no stream, direct-get or key-value call.
It subscribes to public role exceptions and the private role exceptions of the listed projects.
Token-connected daemons receive replies under `_INBOX.<account-token>.>`, where `natsgrant.InboxPrefix` encodes the account as one subject token.
This prefix excludes the listener's bucket watch replies.

The hold does not prevent a client with a grant for every project from changing a held consumer between opens.
A push consumer can deliver messages that the grant can read to a subject the client chooses.
Use NATS 2.15.3 or later for private projects to prevent older servers from processing replies as JetStream API requests.
Remove static clients before using private projects, since rendered grants such as `Daemon` and `Host` still subscribe to `_INBOX.>`.
The permissions do not prevent a server-generated reply from reaching a key of `envoy_private_projects`.
The listener therefore accepts a bucket value only if it is an exact record for that key.

The address Pulumi downloads the `envoy-infra` plugin from is stamped in at build time, from the repository the release ran in: `release-envoy-infra.yaml` derives it with `.github/scripts/repo-paths.sh plugin_download_url` and builds the plugin with `-ldflags -X 'github.com/sjawhar/envoy/infra/provider.downloadURL=<that URL>'`, so the schema the plugin serves points at the releases of whatever repository published it, and the job's smoke test compares `pluginDownloadURL` against the same derived value rather than a literal. That is why `provider.go` holds `downloadURL` as a `var` and no longer a `const` — `-X` writes a variable and never a constant — with today's `https://github.com/cybermonklabs/legion/releases/download/envoy-infra-v${VERSION}` as its default, which a build carrying no such flag, a developer's and the package's own tests', serves unchanged; the `${VERSION}` in it is Pulumi's placeholder, filled in at install, and nothing on the way through may expand it.

The secrets broker sits here too (`cmd/cipherd`, `internal/cipher`), and with it this repository's one Go client of its RFC 8693 token exchange: `internal/cipherclient`, re-exported as `packages/envoy/cipherclient` so a module outside this one can import it past Go's internal-package rule, which is how `packages/daemon`'s `legion controller start` proves, before it starts the controller, that this machine can trade for the Dispatch credential the controller's session then holds. `packages/envoy/testnatscallout`, a test fixture, sits outside `internal` for the same rule: it puts the real NATS auth service (`internal/cipher/natscallout`, with its own decisions and grants) in front of an in-process nats-server (`internal/testnats`) for a module outside this one, which is how `packages/daemon`'s tests connect with the daemon's service token as the deployed hub admits it, and only the tests that need the auth service import it, since its import closure is the broker's. Every DPoP proof `internal/cipherclient` signs, and every proof the broker's airlock proxy signs for a write it carries, comes from `internal/dpopproof`, the one DPoP signer the client and the proxy share. A machine trades the Google identity token `internal/googleidentity` reads from its metadata server for a DPoP-bound access token and the launcher credential the same trade mints, under which it enrols its session; that credential is keyed by the machine and the thumbprint of the key its proof presented, so a copy of the identity token asks for a credential of its own rather than moving the machine's, and the session it enrolled renews only while that credential is live — revoked, past its hour, or its account dropped from `BROKER_VM_SERVICES`, and the session lapses within one lease. A person signs in on that machine with `agent-secrets login`, whose device grant gives their own identity token, traded with the machine's as the actor token and recorded as a `person_signins` row keyed by the person, the box key and the machine; their sessions are not held to the machine's login but to the sign-in's own launcher credential, by the same rule: each renews only while that credential is live, about an hour after the last trade of the person's identity, which `agent-secrets` and `agent-secrets-helper` repeat while the machine needs the sign-in, and while the machine's account is still listed in `BROKER_VM_SERVICES`. So a person who can no longer be traded loses the machine within that hour and one lease, and a revoke of the sign-in ends the sessions at once. The TypeScript client (`packages/cipher-client`) trades that same sign-in for every Oh My Pi and Claude Code session and every `dispatch` command on the machine, proving the same box key, so its Dispatch token names the person. The Go client and the TypeScript one are held to one wire by the corpus at `internal/cipherclient/testdata/wire.json`, which both suites replay. `scripts/dev-stack.sh` boots the stand-in issuer (`cmd/dev-oidc-issuer`), the broker, NATS, the listener and Dispatch together, so the whole path can be driven on one machine with no Google and no cluster; with `--binaries <dir>` it runs the stack's binaries built elsewhere (a Legion pod's, built in the builds farm) in place of its own `go build`.

The exchange also mints a read-only Dispatch token from a read entry (`BROKER_EXCHANGE_READ_ACCOUNTS`, `<service account>=<service>=<session>`). That token holds the OAuth scope `read` alone and the project scope `none`, and names the entry's service and fixed session and no person and no project. `oauth.Provider.decide` writes one project-scope word for each value it knows (`writeProjectScope`) and refuses any other value, and a read entry's pod registration is `409 SESSION_FIXED`.

Any trade but a job entry's may also ask for `read` (`scope=read`): the exchange client is registered for it, and its scope strategy holds it by every subject, so a machine login granted `machine` alone may ask too. `decide` refuses a job entry's trade that asks for it with `invalid_request`, since a job's token is minted whole, with no OAuth scope. The token keeps the identity the same trade would have had, under the narrowed project-scope word `read-named`, `read-person` or `read-none` (`oauthwire.BaseProjectScope` answers the base word every check reads), holds `read`, and `person` beside it for a token that acts for its person. It may carry a cut (`as_of`, kept as the claim and the introspection member `as_of`). A read trade makes, moves and extends no launcher credential: a person's read trade names the credential the sign-in already holds, so the sign-in's revoke ends the token. The broker keeps a narrowed token in `oauth_narrowed_access_tokens` (migration 0042), which no older broker reads, so such a broker answers it inactive, and decides at each introspection whether the row, the credential it names and a machine login's subject token are all still live. Its expiry is clamped to its subject's and that credential's. No key is both a live read token's and a live launcher credential's: a read trade whose proof key holds a launcher credential binds its token to a holder key it proves in a second DPoP proof (`DPoP-Holder`), which a person's read trade always sends, and the two writers of a launcher credential's key (`enroll`) refuse a key a live read token is bound to, each side under an advisory lock on the key's thumbprint (`oauthstore.KeyHoldsReadToken`). A token that holds `read` is never the subject of a trade.

The shared verifier `internal/ciphertoken` accepts a read-only token, a read entry's or a narrowed one, only where its service sets `Options.ServesReadOnly`, and then marks the caller `Caller.ReadOnly`, with its base project scope and its cut (`Caller.Cut`). Dispatch sets that switch, and the Envoy listener and the NATS auth service do not, so they answer every read-only token as not a session. Every verifier refuses the scope `read` or a cut beside the project scope `named` or `person`, the project scope `public` beside a person, without a service or beside any OAuth scope or a cut, the project scope `named` beside no person and any OAuth scope, and the project scope `none` or a narrowed word in any other shape.

A job entry names an identity, its projects and, where it fixes one, a session, and no person: `BROKER_EXCHANGE_JOB_ACCOUNTS` (`<service account>=<projects>[=<session>]`), `BROKER_EXCHANGE_JOB_WORKFLOWS` (`<repository>=<workflow path>=<ref>=<projects>[=<session>]`) and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` (`<service account email>=<projects>[=<session>]`), each read by its own parser in `internal/cipher/config` and handed to `exchange.NewSet` as an account, workflow or Google entry whose `Job` (`exchange.JobProjects`) is set. `<projects>` is one project key, or `public` followed by `,<key>` for each of at most 16 private projects (`exchange.ParseJobProjects`). `Set.Pod`, `Set.Workflow` and `Set.Google` mint for such an entry a token that names the identity as its service (the account subject, `<repository>/<workflow path>@<ref>`, or the Google account's address) and no person, with the project scope `named` and its one project or the new word `public` and its private projects, whatever the trade names; a key outside the list is `ErrProjectsFixed`, and no question goes to Dispatch (`projectAccess`). A VM job token keeps `Claims.Fleet`, so its launcher credential names the account's VM service as before. `Load` refuses an identity a job setting and the setting of its kind that names a person both list, and an account `BROKER_EXCHANGE_JOB_ACCOUNTS` and `BROKER_EXCHANGE_READ_ACCOUNTS` both list. `exchange.Set.MappedProjects` answers a job entry's list and no person, so a job pod's or a VM job machine's secret release (`requests.credentialProjects`, `collectProjectFacts`) sees no private project of that list and asks Dispatch nothing about a person. `ciphertoken` reads a service's token in two more shapes, `named` with exactly one project and `public` with 0 to 16, on every verifier; an edge listener (`EdgeAdmits`) admits a job's `named` token for its one project and refuses a `public` one. Dispatch writes a job's token under its session and its service (`writeNeedsASignedInPerson` lets a service's token write under `named` or `public` alone), and still refuses a machine's `person` token `403 SIGN_IN_REQUIRED`.

Both broker clients take `AGENT_SECRETS_MACHINE_IDENTITY=github-actions`, a GitHub Actions run's identity (`internal/cipherclient`'s `GitHubActionsIdentity`, `packages/cipher-client`'s `github-actions-identity.ts`): it reads `ACTIONS_ID_TOKEN_REQUEST_URL`, `ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `AGENT_SECRETS_MACHINE_AUDIENCE`, which must equal the broker's `BROKER_EXCHANGE_GITHUB_AUDIENCE`, and asks GitHub for a new OIDC token at every trade, since the broker takes each GitHub token once. `internal/cipherclient/testdata/machine-identities.json` lists each identity kind's variables in the order the clients read them, and a Go test and a TypeScript test hold each client to it. `agent-secrets` (`cmd/cipher`, `machineSource`) refuses `github-actions` as it refuses `kubernetes`, since the broker mints no launcher credential for either; the helper, the Legion controller and `natsprobe` take it through `cipherclient.MachineIdentity`. `cmd/dev-oidc-issuer --actions-token` stands in for GitHub's token request in `scripts/dev-broker.sh`, which lists a job pod and a job workflow.

An exchange account entry may name neither a person nor a project (`BROKER_EXCHANGE_ACCOUNTS`, `<service account>==`), and its token acts as the account itself: the project scope `named`, no person and no project, and the account as its service (`exchange.Set.Pod`). Every verifier admits such a token only when its service is a Kubernetes account, the one service the broker mints there, and it holds no OAuth scope, as the broker mints it (`ciphertoken.sessionCaller`), and Dispatch records its writes under that account. An account entry that names a project names its person, so no account entry's token that names a project is personless; a `BROKER_EXCHANGE_WORKFLOWS` entry names a person, a job entry names its projects and no person, and a read entry and a Google entry keep their own rules.

A developer box gets no broker token that lists a project in its closing state or private. The exchange's one decision of what a minted token says, `oauth.Provider.decide`, marks every token traded from a machine login or a person's sign-in on a machine with the stored claim `developer_box` (`oauthwire.ClaimDeveloperBox`), from `exchange.Claims.DeveloperBox`, which `exchange.Set.Machine` and `exchange.Set.Person` set. This includes Dispatch sign-in trades and a limited member's `named` machine-login token. The mark depends on the trade, not the project scope, and is absent from an operator entry's `named` token. `oauth.Provider.projectAccess` checks the project list of every token that acts as its person, an operator entry's token aside, with `projectaccess.DeveloperBoxAsOf`. If a project the person can see has `closed_to_developer_boxes` in its membership answer, the broker refuses the trade with `invalid_target` naming that project. Dispatch sets that word while the project is closing or private. Renewal is another trade, so the same refusal applies. `exchangeGrant` stores a developer-box token only on answers younger than `projectaccess.CacheTTL` at its commit. When the oldest answer reaches that age first, it rolls the transaction back, asks Dispatch again with `projectaccess.Fresh` (no Dispatch read runs while the transaction is open), and runs the transaction once more on the new answer: a project now closed is refused `invalid_target`, and a failed read or a second late commit is refused as a failed first read is. No token stored more than 30 seconds after a closing state began rests on an answer from before it, and while no project is closed a trade is answered as on the release before this one, also against an earlier Dispatch, which sends no `closed_to_developer_boxes` (read as false). `GET /v1/admin/machine-tokens?project=<KEY>` counts live marked tokens that list the project and returns their latest expiry (`store.Store.LiveDeveloperBoxTokens`). It counts rows in `oauth_access_tokens` and live rows under `oauthstore.NarrowedLive` in `oauth_narrowed_access_tokens`. Only the caller name `dispatch` holds the power it needs (`countsDeveloperBoxTokens`).

`envoy-infra`'s `gcp:Dispatch` takes `apiV1End`, the instant Dispatch's `/api/v1`, deprecated from the release that first serves `/api/v2`, ends, which it renders as `DISPATCH_API_V1_END` on the `envoy-dispatch` container alone and refuses unless it is an RFC 3339 time, so a deployment arms the end with an `envoy-infra` release and no Dispatch release; Dispatch reads it from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`. The broker's judge, its project-access check and its project-repositories read name the broker in their Dispatch requests' `User-Agent`, `envoy-broker-judge/<commit>`, `envoy-broker-project-access/<commit>` and `envoy-broker-project-repositories/<commit>`: the commit `cmd/cipherd`'s `main.buildCommit` holds, which the image build stamps from `LEGION_COMMIT` as `cmd/dispatch`'s is, else the `vcs.revision` Go records, else `(devel)`.

`loadtest` is the Dispatch load-test harness (`loadgen`), which no child component claims: it builds a stack from this checkout, puts the measured load of the 2026-10-26 outage on it and writes tables of what happened, and it changes no server code. It writes as a client of this release must, so each of its uploads names the token of the version it replaces, as `dispatch doc-read` prints it: the spec upload of the event mix reads the document and sends the token that read answered (`events.go`'s `specText`), the reference-target seed reads a target's token before each version after its first (`refs.go`'s `refDocumentToken`), and the replay planner gives each logged upload a read stage of its own, which takes the document's turn as the write does so that the token it reads is the one the upload meets (`replay_plan.go`, `replay_run.go`'s `takesTurn`).
