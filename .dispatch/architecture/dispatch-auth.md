---
title: Dispatch sign-in
parent: dispatch-identity
depends_on: [dispatch-api, dispatch-architecture, dispatch-text]
paths: [packages/envoy/internal/dispatch/auth]
---
Browser session cookies, the sign-in callback's parsing and the people store's interface (`auth`), the GitHub App installation client that posts reviews and comments as Legion's bot identities and mints the installation token the web app's GitHub reads use (`githubapp`), and the read-through GitHub proxy the web app calls, which forwards a pull request, an issue, a commit's check runs or its workflow runs as the App installation and keeps each answer briefly for every reader (`githubapi`).
The proxy reads a repository only for a person who sees it: its gate (the router's `repositoryGate`) asks `dispatch_repo_visible` under the person's viewer, and the proxy answers any other repository as one the App is not installed on, asking GitHub nothing; while a project is private, or for a limited member, a read is held to its repository (`githubapp.HoldToRepository`), follows no redirect off it, and shares kept answers only with other held reads.
Google sign-in uses `identity.DomainRule`, built by `identity.NewDomainRule` over the system store's `app.Invitations`, and names each person by their lowercase email.
`identity.WorkspaceRule.Person` admits a Google account whose ID token's `hd` is `DISPATCH_SIGNIN_DOMAIN` and whose email Google verified, never by the email's domain.
`identity.DomainRule.Person` also admits a Google-verified email outside the Workspace while `access.Invited` finds an invitation: a project's access list names the email directly, a listed group holds it, or an admin's registration stands.
`access.Invited` treats no project ownership or other membership as an invitation.
`identity.DomainRule.Person` admits an address on `DISPATCH_SIGNIN_DOMAIN`, on a domain of `DISPATCH_SIGNIN_WORKSPACE_DOMAINS`, or on a subdomain of either only by the Workspace rule (`oidc.OnWorkspaceDomain`), invited or not.
`app.Invitations.SignIn` composes `access.PrepareInvitedMember`, which makes an invited person limited unless an admin registered them as full, with `store.PgPeopleStore.SignInSubjectIn`, which records the Google account's `sub` and the admitting rule, in one `access.WriteWithBucket` transaction.
`identity.Membership` confirms browser sign-ins at least hourly, by the rule the latest sign-in records in `people.invited_sign_in` (`identity.DomainRule.Confirm`).
`identity.Membership.refresh` ends a sign-in whose refreshed token names another Google account (`identity.SignInRule.ConfirmSubject`); `app.Invitations.Confirm` then confirms an invited sign-in only while an invitation stands, and ends every browser session once none does.
`app.Invitations.Confirm` reads the invitation and writes the confirmation or ends the sign-in in one transaction, so the hour starts no later than the invitation read.
A failed invitation read returns `identity.ErrInvitationsUnreadable` and ends nothing; `identity.Membership.refresh` does not serve that request as the person.
`app.Invitations` owns the authentication adapter in the application assembly layer; `access` owns the invitation read, member row, access-loss effects and bucket writes, without importing `auth` or `identity`.
`identity.IAPIdentity` uses `identity.WorkspaceRule` alone, and `identity.GroupRule` admits only the Cognito pool's group, with no invitation read.
`oidc.CodeFlow.AuthURL` asks Google for offline access with `prompt=consent` and sends no `hd` hint; the broker's `oidc.CodeFlow.OnlineAuthURL` keeps its hint.
`githubapp` imports `auth` for the App's credentials, and `githubapi` imports `githubapp`, the API's JSON writer and code list (`api`, `api/apicode`) and the access log (`accesslog`), so the three travel together as one identity concern.
`githubapp` also calls the architecture notes package (`internal/dispatch/architecture/notes`, `dispatch-architecture`): its `Dir` lists only the entries of a notes directory that `notes.IsNote` keeps, and its `DirFiles` holds each note to the 1 MiB bound with `notes.CheckSize`.

Dispatch's ordinary installation token requests only the permissions in `readPermissions` that its installation grants, narrowed to read.
With `DISPATCH_CLOSE_PULL_REQUESTS=on`, only the delivery reconcile's close step mints a separate installation token to comment on and close a stale pull request.
It reads the installation's grant first and verifies that the minted token covers one repository and grants only `pull_requests: write` and GitHub's implicit `metadata: read`.
The close token stays out of the ordinary read-token cache.

The member API checks both OAuth scopes (`person` and `approve`) and the acting person's presence in `DISPATCH_ADMINS` (`api/members.go`).
An unset admin list admits nobody to those routes and does not affect the `member-kind` database command.
`access.SetMemberKind`, called by `PUT /api/v2/members/{email}` and `envoy-dispatch member-kind`, records the admin's registration even when the person has signed in or already has that kind, and keeps it until removal.
`DELETE /api/v2/members/{email}` (`api.deleteMember`) calls `access.RemoveRegistration`: an unsigned row is deleted, and a signed-in person keeps their row and authorship.
`identity.DomainRule.RequiresInvitation` reports whether the address is outside the Workspace; `routes.registrationKind` maps that fact to limited under Google sign-in with a domain, and leaves full on the Workspace and under every other rule or none.
`api.deleteMember` answers `404 MEMBER_NOT_REGISTERED` for `access.ErrNotRegistered`, or `409 MEMBER_OWNS` if `access.RemoveRegistration` would leave an owner who is no full member, without changing the registration.
`GET /api/v1/whoami` reports admin status and member kind in the browser response only.

The broker-facing project and person access answers accept only verified service-account bearers whose subject appears in `DISPATCH_ACCESS_ACCOUNTS` (`api/access_answer.go`).
A broker-issued token naming that account is not the account's own bearer and does not qualify.
The setting grants access only to the two answers.
With no subjects configured, neither route serves any caller.

`internal/dispatch/access` holds who may see a project and its writes: the viewer a request resolves (`Resolve`), the membership answer (`Answer`), the owner, visibility, access list, group, Slack channel and member kind writes, and the closing state a switch to private begins with (`StartClosing`, ended by `SetVisibility`).
It is also the one writer of the KV bucket `envoy_private_projects` (`private_bucket.go`), which every Envoy listener reads to hold a closing or private project's messages to the people who see it.
It reaches the bucket only through Envoy's public package `privatebucket` (`packages/envoy/privatebucket`), which holds the values' one encoding and the operations Dispatch makes: `cmd/dispatch` wraps its bus client (`privatebucket.NewClient`), whose connection (`Client.Current`) opens a handle on the bucket (`Connection.Ensure`, `Connection.Open`) that reads, puts, deletes and scans keys, and hands out no NATS connection, JetStream context or bus handle.
The SQL, the lock, the transaction order and every privacy decision stay in `access`; one read of the connection decides whether a kept handle serves, whether a kept refusal stands, and where an open goes.
A project is closing or private where `ClosedToDeveloperBoxesSQL` holds (`visibility = 'private'` or `closing_since` set), the one rule the membership answer, the outbox and the bucket read.
The bucket holds one key for each such project, whose value names its Slack channels and its people, and the key `limited-members`, which names each limited member with every project, public or private, the person sees.
A project's value also carries `private_since`, the time of its key's first put, which Dispatch keeps in `projects.private_since` and writes unchanged at each later put of the key, a put into a recreated bucket among them.
A project's people are its owner, the people its access list names and the members of the groups its list names, each kept only where `store.PersonSeesProjectSQL` admits them.

Each access write that changes what the bucket holds writes it before its transaction commits, and fails when that write fails.
`StartClosing` writes the project's key before the statement that sets `closing_since`, so the switch's 60-second floor counts from after the key's write, and refuses a Slack channel another closing or private project lists (`ErrSlackChannelShared`).
That check, which `SetSlackChannels` makes too for a closing or private project's list, reads every project as the owner (`store.AsOwner`), so a private project the request's viewer does not see counts as well, and the refusal names the other project only to a viewer who sees it.
`SetVisibility` writes the key on a switch to private, and on a switch to public of a project that was closing or private records the key, which is deleted only after the commit, since a delete before it would widen access before the database did.
`SetOwner` and `GiveOwnerless`, `AddPrincipal` and `RemovePrincipal`, `PutGroup` and `DeleteGroup`, and `SetSlackChannels` write the key of each closing or private project they change, and the first three pairs write `limited-members` too where a person they move, or a member of a group they move, is a limited member.
`SetMemberKind` writes `limited-members` whenever a kind changes or it registers a new limited member.
`PrepareInvitedMember` and `RemoveRegistration` also write `limited-members` through `WriteWithBucket` whenever they change who is limited.
A write that changes none of these reads and writes nothing of the bucket and needs no bus, so a deployment with no closing or private project and no limited member writes no bucket.
Every write takes `pg_advisory_xact_lock(hashtext('dispatch-envoy-private-bucket'), 0)` after every other lock its access write takes and before `store.RecordReachedProjects`' locks, and computes each value from the tables as its own transaction reads them under that lock, as the owner (`store.AsOwner`), never patched from the bucket, so two writes of one key each read the other's commit and the last one holds both.
A write that reaches the bucket also replaces a `limited-members` value that is no record, as `privatebucket.Decode` reads it.
Dispatch creates the bucket before its first key write (`privatebucket.Connection.Ensure`, `privatebucket.KeyValueConfig`: one value per key, no age, file storage, the stream's replica count), and a listener never creates it.
A write that only deletes a key, a project leaving the closing or private state, creates a missing bucket, empty, only once this process has seen the bucket since it started (`Bucket.seen`, set by each open that finds or creates the bucket, read by `Bucket.createsEmpty`), and otherwise has nothing to delete.
A handle the process kept on a bucket the hub has since deleted fails each call with no responder or no stream; the first call that fails so drops the handle and runs again on one opened anew (`Bucket.onBucket`), which finds the bucket missing or creates it.

`WriteWithBucket(ctx, begin, bucket, fn)` ends every such transaction: it runs `fn` with the `BucketWrite` that records the keys it wrote, commits or rolls back, and settles the bucket for the transaction's end (`BucketWrite.settling`, `Bucket.settle`).
Committed, the settle deletes the key of each project the transaction took out of the closing or private state; not committed, it writes each key the transaction may have written as the committed tables hold it, and never deletes a key only because the transaction wrote it.
Each settle runs on the system pool under the bucket's lock and a context its caller's cancel does not end, and makes one try, each call on the bucket bounded by `privatebucket.WriteTimeout` (5 s); a try that fails hands its keys to the bucket's one retrier (`Bucket.retrySettles`), which waits 250 ms and then settles every key pending at once, doubling its wait after each try that fails up to 10 s, until none is pending or the process stops, so the writes a hub that refuses them fails hold one goroutine and at most one system-pool connection between them; the next start's reconcile repairs what a stopped process left.
Its callers are the API's access routes and the switch to private (`dispatch-api`), the invited sign-in (`app.Invitations.SignIn`), the `project-owner` and `member-kind` commands, and the boot's grant of an ownerless project, on a savepoint of the boot's transaction (`dispatch-server`).
A write that needs the bucket while the hub refuses it, the client connects by an nkey seed, the hub does not answer within 5 s, or Dispatch has no bus connected fails with `ErrBucketUnavailable` (`503 PRIVATE_BUCKET_UNAVAILABLE`), and a value larger than the connection's max payload with `privatebucket.ErrValueTooLarge` (`422 PRIVATE_BUCKET_VALUE_TOO_LARGE`), whose text names both sizes.
`ReconcilePrivateBucket` makes the bucket equal to the tables in one transaction under the same lock: it puts each missing or different key, deletes each key no table holds and replaces a `limited-members` value that is no record, and writes nothing to a bucket that already equals the tables.
It creates a missing bucket with every key the tables hold.
With no closing or private project and no limited member it deletes every key an existing bucket holds, and creates a missing bucket, empty, only once this process has seen the bucket; a process that has never seen it creates nothing.
`ReconcilePrivateBucketEvery` runs it at Dispatch's start, once its bus is connected, and then every 15 seconds (`privatebucket.ReconcileEvery`) until Dispatch stops, so a bucket the hub lost comes back within 15 seconds.
A run that fails is logged at ERROR, naming each project and limited member it did not write, once for each run of failures, and the first run that succeeds after one is logged at INFO.
An open of the bucket that creates nothing and that the hub refused is answered again, without a request, on the same connection.
Such an open is a reconcile of tables that hold no closing or private project and no limited member, or a write that only deletes a key, of a process that has not seen the bucket; a hub whose grant names no subject of the bucket is asked such an open once for each connection, not at every `ReconcileEvery`.
An open that would create the bucket asks the hub again at each run.
A Dispatch that connects by an nkey seed (`BusClient.ConnectsBySeed`, which `*privatebucket.Client` implements from its bus client's) makes no request for the bucket at all, since a hub that stores a client's seed holds no private project: a hub that holds one admits its clients only through its auth service.
`Bucket.handle` answers `ErrBucketUnavailable` wrapping `privatebucket.ErrSeedClient`, which matches `bus.ErrPublishDenied`, without a request for the bucket (a command still dials its connection first): the start's and 15-second reconciles read the bucket as refused, writing nothing and making no NATS request, and every write that must put or delete a key (the start of a closing state, an access change of a closing or private project, a switch back to public, and a member-kind change) fails as a refused bucket fails (`503 PRIVATE_BUCKET_UNAVAILABLE`).
A Dispatch that connects with a service token, or with no credential, keeps asking for the bucket as above.
`NoBucket` is the bucket of a Dispatch that runs with `DISPATCH_NATS_DISABLED=1`, which serves no bus a listener reads: every write through it writes nothing, takes no lock and needs no bus.

`githubreads` is the record of each GitHub read Dispatch makes under a lease, which `GET /healthz` names as `github`: the attempt one leased pass carries on its context, the failures noted on it, and each process's copy of the recorded attempts.
`githubapp` imports it, because its `send`, the one function that sends anything to GitHub, marks each request on the attempt the request's context carries and notes the answers no caller takes as data.
A pass's one `githubreads.Begin` names its read, which is both the read its attempt is recorded under and the caller kind its calls to GitHub are counted under (`githubrate.WithCaller`).
`githubreads` imports only the standard library, `text` (`dispatch-text`), which makes a cause storable, and `githubrate`, which holds the standard library only, so that `githubapp` can import it.

A `githubapp` client built with `WithRateCounter` counts its calls to GitHub on a `githubrate.Counter` (`packages/envoy/githubrate`, outside `internal/` so the daemon reads the same package): its requests go through the counter's transport, and each installation token it mints is registered with its installation, so the calls made with that token count under that installation and the caller kind their context carries.
Dispatch's two clients that call with installation tokens count on one Counter, which the rate reading in `cmd/dispatch` reports: the API's, which the architecture importer and the delivery intakes and reconcile share, and the CI reconcile's.
The webhook redelivery sweep's client calls with the App's JWT alone, which GitHub charges to no installation, and counts on none.

Every `githubapp` client's requests also go through the request observer's transport, outside the counter's.
A context that carries an observer (`WithRequestObserver`) is told of each HTTP attempt sent under it, redirects and retries included, by method, path template, installation and status, `0` for an attempt with no answer.
The merge window's reconcile counts its requests this way (`dispatch-delivery`).
A context with no observer sends as before.

A personal token's list of projects applies to what the token reads and writes.
`personalTokenActor` (`api/agent_tokens.go`) reads `agent_tokens.projects` with the token's row into `Credential.Projects`, and a read-only token's row reads as an empty list.
So the token's viewer (`access.Resolve`) holds its list as it holds a broker token's: a list names which private projects the token reaches, a limited member's token as a full member's, and the token reaches no project its person does not see.
`personalTokenActor`'s lookup of the token and its record of the token's use run on the system store, before the request's viewer is resolved.
A personal token can edit a token, including itself, only if it sees every project in the current list and every supplied project.
Before the edit, `updateAgentTokenScopesFrom` locks the row and refuses `400 TOKEN_PROJECTS_INPUT` if the current list includes an unseen project.
That refusal names no project from the current list.
The request check gives an unseen supplied key the same refusal as a nonexistent key and can name only a key from the request.
A browser skips the current-list check but can supply only keys its person sees.

## Access model

`model.MemberKind` is the kind stored in `people`, `full` or `restricted`, whether or not the person has signed in.
The admin member API and the browser's `whoami` spell `restricted` as `limited`.
The service-account access answers use the stored spelling and report `none` when a login has no member row.
The admin `Member` also carries `signed_in`, so a pre-registered row does not read as a sign-in.
`model.AccessAnswer.ClosedToDeveloperBoxes` (`closed_to_developer_boxes`) is true while the project is in its closing state or private, and from at most the broker's `projectaccess.CacheTTL` (30 seconds) after the closing state is visible, the secrets broker mints and renews no developer-box token that lists it.
`model.ProjectAccess.ClosingSince` (`closing_since`) is when that closing state began, and is absent while the project is in none.

`model.Credential.Projects` carries the project keys a personal or broker token lists.
`model.AgentToken` and `model.ProjectAgentToken` report the visible part of a personal token's list, including for read-only tokens.
The token owner's browser receives `projects_hidden` in the personal token read when a key was omitted.

`model.Viewer` is what a caller sees, as `access.Resolve` answers it: the projects it sees, its person and session, whether it is open (no limited member's), and whether any project is private.
The API puts it on each request's context with `store.WithViewer`, and the request pool sends it as each transaction's settings, which row security reads (`dispatch-store`).
`Viewer.Credential` is the request's own caller as a `model.CallerCredential`, the four fields of `Actor` that `SameCredential` compares (`CallerCredentialOf`).
Only the API's viewer middleware sets it, and only the going rule reads it, so a question about every project is read back by the credential that asked it alone.
`Credential.Projects` carries a personal token's list as well as a broker token's.
