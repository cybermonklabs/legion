---
title: Concepts
description: Sessions and enrollment, machine logins, owner and tier, grants and their lifetime, approvals, and the audit record.
sidebar:
  order: 2
---

This page explains the ideas the rest of the broker's documentation leans on. Each section names
the code that implements it, so you can check the page against the source. A `BROKER_*` name is one
of the broker's settings; the [configuration reference](/legion/broker/reference/config/), generated
from the loader, gives each one's default and accepted values.

## Sessions and enrollment

An **agent session** is one running agent and everything it starts. On a machine, it is the
process `agent-secrets register --exec` starts (a coding agent, or a shell) and every process below
it; in a container or a Kubernetes pod, it is whatever holds the session's key directory. The
broker never deals with a person's or a machine's long-lived key on the agent's behalf. Instead,
every session has a P-256 signing key of its own that lives only as long as the session does, and
an **enrollment** that binds that key to the broker.

Every call a session makes carries a `Proof` header: a JSON Web Signature over the call's method
and URL, signed with the session's key, used once, and valid only within
`BROKER_PROOF_SKEW_SECONDS` of the broker's clock. There is no bearer token for a session to leak.

The broker's six internal readers accept per-call proofs, credential-request objects and reread DPoP proofs only as compact JWS.
One shared parse checks ES256, the caller's protected `typ`, an embedded public P-256 key and a nonempty string `jti`; every reader that can admit a caller then verifies the signature with that key.
Each caller keeps its audience, time, identity, key-binding and replay checks.
Request pre-reads spend no replay entry.
The edge's pre-read of a machine login's `login_hint` uses the compact parse alone: it verifies no signature, so the hint authenticates nobody, and it can only refuse a request.
The device handler then verifies the request object in full.
The independent replay stores use the logged Postgres tables `proof_jtis` and `oauth_dpop_proofs`.

The client reads only compact ID tokens as unverified email labels.
It adds none of the internal-proof requirements to an outside issuer's ID token.

A **launcher** is the program that enrolls sessions: `agent-secrets-helper`, a per-user daemon on
a machine, for that machine's sessions, the Legion daemon for the pods it runs, or a Kubernetes
pod for itself. An enrollment has one of two kinds:

| Kind | What it is | Who holds its key | Who enrolls it |
| --- | --- | --- | --- |
| `session` | An agent session on a machine a person logged in: running directly on the machine, or in a container on it (a **box**). | For a session on the machine, the machine's helper, in memory; for a box, the container, in `key.pem` under `AGENT_SECRETS_KEY_DIR`. | The machine's helper: when the session registers with `agent-secrets register`, or, for a box, when whoever starts the container runs `agent-secrets enroll --helper` ([run an agent in a container](/legion/broker/guides/run-an-agent-in-a-container/)). |
| `pod` | A Kubernetes pod: a Legion worker pod, or one an operator launches by hand. | The pod, in its key directory. | The Legion daemon, which proves the pod with a projected service-account token that the broker verifies against the issuer of `BROKER_K8S_OIDC_ISSUER` that the token names, one issuer for each cluster; or the pod itself, with `agent-secrets enroll --pod`, when its ServiceAccount is one `BROKER_SERVICE_LOGINS` names or it is [a person's pod](#a-persons-pod) of a role namespace. An enrollment's runtime id must be the pod UID of the token presented with it, which the broker verifies against that issuer and refuses otherwise, so a pod enrolling itself enrols the pod whose token it holds. While the broker cannot read the token's issuer, it answers `503 ISSUER_UNAVAILABLE` with `Retry-After`, which decides nothing about the pod, and the daemon tries the enrollment again once that wait has passed. |

A machine holding a Google identity token enrols a `session` too: it trades that token at the
broker's token exchange, which answers a Dispatch access token and the machine login that trade
minted, and the machine enrols with that login. That login names the machine's fleet and no
person, so the session acts for the fleet's service: it reads the secrets that service owns and
the shared agent-tier ones, and no person's. The person a fleet's
`BROKER_VM_EXCHANGE_ACCOUNTS` entry names reaches the Dispatch token and no secret, and is the
person whose Inbox lists a request the machine makes for a shared human-tier secret
([Approvals](#approvals)); that person reaches their own secrets on the machine only by signing in
on it. A fleet whose account `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` lists is a job: its Dispatch token
names the account as its service, no person, and the job's projects, and its machine login still
names the fleet's service.

A person signs in on a machine with `agent-secrets login`, which runs Google's device flow and then
trades the person's own identity token at the exchange with the machine's as the actor token. That
trade mints a machine login of its own, carrying the person rather than the fleet, so a session
enrolled under it is that person's: it reads the secrets that person owns and the shared agent-tier
ones, and no other person's and none of the fleet's. Each sign-in is bound to a box key the command
makes there, so one person signed in on two machines holds a login on each, and two people signed
in on one machine hold one each. Revoking a sign-in on Dispatch ends its machine login with it:
every session it enrolled ends, and the box signs in again to work on.

A Kubernetes pod trades its own projected ServiceAccount token at the same exchange for a Dispatch
access token alone: that trade mints no machine login and enrols nothing. The entry that lists the
pod's account decides what the token is. An entry of `BROKER_EXCHANGE_ACCOUNTS` gives it a person
and the one Dispatch project its token names, or no project for an entry that names none
(`<service account>==<person>`), or neither a person nor a project for an entry that names
neither (`<service account>==`): such a token acts as the account itself, names the account as its
service, and Dispatch records its writes under that account. An entry of that setting that names a
project names its person. An entry of that setting whose fixed session is
`legion-daemon:<its own project>` is a Legion daemon's own, and its token holds the OAuth scope
`legion-status` too. Dispatch reads that scope as the proof of the daemon's own token for its step
records, its plans, its role-holder publications and its project's one outage issue. No other
token the exchange mints holds
`legion-status`, whatever session it carries. A job entry, of
`BROKER_EXCHANGE_JOB_ACCOUNTS`, gives the pod's token its projects and no person: the token names
the account as its service and holds no OAuth scope, so a route that needs one refuses it before
Dispatch's project check runs. For an entry that names one project, that check judges the token as
it judges a person's named token for that project; for an entry that names `public`, the token
reaches every public project and the private projects the entry lists. It writes there wherever a
token that names no project may. A read entry, of `BROKER_EXCHANGE_READ_ACCOUNTS`, gives
the pod's token a service and a fixed session instead, and no person and no project: the token holds
the OAuth scope `read` alone.
The [HTTP API reference](/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs) says by what rule a route of Dispatch serves a read-only token and how the others refuse it.
The Envoy listener refuses it with `401`, and the NATS auth service refuses a connection that presents it as `not_a_session`
([Operate](/legion/broker/operate/#what-to-run)). That token reads every read of Dispatch that
needs no OAuth scope, for every project: each issue, closed and iceboxed ones included, with its
documents, comments and asks. That includes a project's architecture at
`GET /api/v2/projects/{key}/architecture` or its deprecated `/api/v1` path.
No setting holds a read entry to some projects.

Dispatch, the Envoy listener and NATS session admission read a token through introspection.
Every live answer gives `valid_for`, a whole number of seconds from 0 to 6.
Readers accept historical values from 0 to 8, but reuse an answer for at most six seconds.
This permits either rollout order, mixed broker copies and broker rollback.
The holder starts that usable duration when it sends the introspection, on its own monotonic clock.
The opener, every single-flight waiter and every cached use share one deadline.
A proof check or replay-storage wait does not restart it.
An otherwise admissible answer with missing, invalid or exhausted validity admits nobody.
Missing or invalid validity reports the broker unavailable. Zero is expired, without grace.
A passed not-held deadline remains a separate unavailable outcome, and a live held token remains held.
The absolute `exp` and `not_held_until` fields describe the answer but set no local admission timer.
NATS still uses those fields to bound its user's protocol expiry.
`session_held_by_another` says that another person holds the token's session name now: a token keeps its person when the broker gives the name on.
The person is the one that the holder acts for: for an account, the person that its exchange entry names, and for a pane, the person of its registration.
The field is absent where the holder acts for no person, and where it is the token's own principal or the machine on which the token's person signed in.
Dispatch reads it before it gives a session to another person.
The NATS auth service also ends every user it admits, a session's or a service's, at most 900 seconds after the hub's own time of its request.
It ends each user of the role service and of the read service at most 600 seconds after that time (`natsgrant.MailLoginLife`).
The auth service works out the time that is left by its own clock and adds it to the hub's time, since the hub ends the user by the hub's clock.
A service login draws its length anew, evenly between 70 and 100 percent of the smaller of its maximum and the rest of its token, so copies that sign in together need not end together.
With less than two minutes left it gets all that is left, without a draw, and the auth service logs a warning that the token needs renewal.
A request in which the hub names no time keeps a reserve of two minutes, so a token with no more than that left is refused there.
`operator` and `topology`, sessions and ClickHouse get no draw.
Every wait for an old login to end still counts from its maximum.
An earlier token expiry, `not_held_until` or operator limit still ends the user sooner, and no token-lifetime setting widens the 900 seconds.

The OAuth provider defaults to the library's wall-time access-token lifecycle.
Tests can opt into `oauth.Config.AccessTokenNow` and use the same source for `IntrospectionNow`, `ExchangeConfig.Clock.Now`, a constructed hold gate's `Now` and its project client's `UseClock`.
The opt-in covers access tokens from device, refresh and exchange grants, their stored expiry and advertised lifetime, and their validation.
It retains the existing lifetime, admission and subject bounds, signature validation and expiry errors.
Device-code and refresh-token lifetimes, DPoP proof time, database maintenance and I/O cancellation remain on their own clocks.
A fixture that also controls a listener's lifecycle time advances only after its signed calls and socket checks have completed; a timed-out or abandoned check ends further advancement.
No broker deployment setting selects this clock.

The same listed resource servers can read many access tokens through `POST /v1/oauth/introspect/batch`.
The body contains a `tokens` array of at most 50,000 strings, within a 32 MiB JSON body.
One call spends the introspection address bucket once.
One statement reads token state from the primary database, for ordinary and narrowed access tokens.
The existing hold gate then decides once per distinct person, using the machine operator where scalar introspection does.
The ordered `results` array contains one `answer` or `error` per input position, duplicates included.
A token that `BROKER_EXCHANGE_INTROSPECTORS` binds to other callers is `{"active":false}` at its position, as on the scalar route.
An answer is the full scalar introspection body, including `valid_for`.
An error contains the scalar refusal's `status`, `code` and safe `message`.
An uncheckable hold stays `503 HOLD_UNCHECKABLE`, not inactive.
If the shared database statement fails, the whole call returns `503 DATABASE_UNAVAILABLE` with no partial results.
The broker never echoes the tokens or tries refresh-token storage.
This endpoint adds no NATS credential source and changes no consumer renewal path.

The Envoy listener asks for effective project access with `envoy_projects=current` in the scalar form or the batch URL query.
Cipher supplies that form only to the configured `listener` account that asks for it.
Its `issued_projects` preserve the token's verified identity, while `projects` grants access and is an explicit `[]` after the last project is removed.
An answer Dispatch gives now decides access.
Where Dispatch gives no answer, a stored or remembered refusal removes a project only when it is surely later than the token (`packages/envoy/ARCHITECTURE.md`, "Delegated credentials"); an earlier refusal leaves the project uncertain, with no usable check time.
A project Dispatch cannot answer otherwise keeps its last verdict and original time.
`projects_checked_at` is the oldest original Dispatch check among all issued projects, including effective refusals, in Unix milliseconds.
Only a token with no issued project or no person uses the current time without a project check.
Cached answers and session or role renewal never restart that age.
Shared listeners give private mail back without acknowledgement when its check is missing or no longer counts (`packages/envoy/ARCHITECTURE.md`, "Invariants"), so a member's waiting messages arrive after a fresh registration.
An agent whose projects Dispatch has all refused gets no private mail and continues to receive public mail, and it stays hidden with the projects its token names.
Deploy Cipher and every listener with this contract before enabling private-project switching; a new listener waits on private mail from an older Cipher that supplies no check time.
Older listeners and other resource servers keep their issued-project answer because they do not opt in.

The shared verifier retains 44,000 answers, removing expired entries through an expiry index.
Its distinct-live-token peak counts tokens even when the retained cache is full.
Dispatch and the listener export that peak and capacity without token labels.
Capacity must stay at least twice the measured peak.

A revocation that the broker commits stops the shared verifier, a batch renewer and the airlock's next request within 10 seconds of its commit, with no sweep or kick.
The verifier, which Dispatch and the Envoy listener run, and a batch renewer each count an answer's validity from their own send of its introspection.
So an answer still on its way when the revocation commits holds no longer than 6 seconds from a send before the commit, even when an older broker reports 8, and the 1-second clock skew the design assumes fits in the rest.
An airlock request reads its grant on the primary database, so the first request after a grant's revocation is refused.
A NATS user that the auth service admitted is not one of these holders: with no kick, its open connection ends at the user's expiry, at most 900 seconds after the hub asked for its admission.
`TestARevocationStopsEveryHolderWithinTenSeconds` (`packages/envoy/cmd/cipherd`) measures each holder's last admission on the compiled broker, with answers held on their way across the commit.
`packages/envoy/internal/ciphertoken/revocation.qnt` states the bound as a Quint model, checked by bounded simulation and not by exhaustive verification.
Its traces are replayed against the actual verifier, and a mutant that counts from the answer's arrival breaks the bound.

### A daemon acting for a registered session

A Legion daemon can trade its own ordinary broker access token as the RFC 8693 `actor_token` at
the in-cluster `POST /v1/oauth/token`.
The subject is a session name, not a bearer credential, under
`subject_token_type=urn:envoy:params:oauth:token-type:registered-session`.
The daemon proves the key its own token is bound to with the existing DPoP proof.
The edge refuses every grant that carries an actor token, an actor token type or the
registered-session subject token type.

The broker retains the verified pod account in the permanent `pod_session_registrars` binding, beside the URL of the issuer whose token verified it, as `BROKER_K8S_OIDC_ISSUER` gives that issuer.
It writes that evidence only when a verified registration is applied; an ignored lower generation
or a refused registration changes none of it.
At each trade, the current exchange entries must still identify the actor's own account as the
daemon of exactly one project and give the verified subject account that same project.
The subject account's current entry must also name the stored issuer, read as that issuer's current name, as the subject pod's own trade requires of its token: the same account name in another cluster is another ServiceAccount.
So renaming an issuer keeps the stored evidence's meaning, and a stored issuer the entry no longer names, or the broker no longer trusts, is refused `DELEGATION_SUBJECT_ISSUER_NOT_NAMED`.
The ordinary session-name claim still belongs to the subject account, never the daemon account.
The subject's current entry supplies its person or service identity; the daemon's person does not
become the subject's owner.
The broker checks the subject's person hold, project visibility and fixed session name as it
checks them for the subject pod's own trade.
The hold and visibility checks finish before issuance opens a transaction.
The transaction locks the permanent registration and refuses issuance if its verified account no longer identifies the subject principal those checks admitted, or its verified issuer changed.

The issued token has `sub` and `session` equal to the subject and
`act: {"sub":"legion-daemon:<PROJECT>"}`.
Its project scope is `delegated`, its project list contains that one project, and its OAuth scope
is empty.
It lives for at most the lesser of `BROKER_ACCESS_TOKEN_SECONDS` and 15 minutes, has no refresh
token or launcher credential, and cannot be refreshed, exchanged again or used to delegate.
Dispatch serves its session reads and text-only answer replies, comments, messages and comment-thread
resolution in that project, plus replies to messages delivered to the subject's own projectless
conversation.
The Envoy listener serves only a direct send from the subject to a nonempty session target.
Services that have not opted into this token profile refuse it whole.

Release, expiry and sweep of the transient pod registration stop the pod's own exchanges but leave
the permanent evidence and the daemon's delegation authority intact.
An older registration with no retained account or issuer is refused `DELEGATION_SUBJECT_EVIDENCE_MISSING` until the daemon successfully registers the session again with a verified pod token, and so is a registration whose issuer the broker could not name.
No live-pod lookup, guessed account or issuer, or session-name claim fills that missing evidence.

### Read-only trades

A platform-identity trade may also ask for the OAuth scope `read` (`scope=read`), but for the trade
of a job, a result or a deploy entry, for the approve placeholder and with `approve=true` or
`launcher_credential=true`.
A trade of a Dispatch sign-in's token may not, since that token keeps the scopes its person approved.
Registered-session delegation accepts no `scope` field.
Read-only trades include a pod's token under any other entry, an account entry that names no person
among them, whose read token names its account as the service, a workflow run's token, a
machine's Google identity, a person's sign-in and a machine login. A job entry's trade that asks
for `read` is refused `invalid_request`: a job's token is minted whole, with no OAuth scope. The token keeps the session, the person or the service, and
the projects that the same trade would have named, and it writes nothing. Its project scope is
the narrowed word of the one it would have had: `read-named`, `read-person` or `read-none`. It
holds `read`, and `person` beside it when its project scope is `read-person` and it acts for a person, never `approve` and never
`legion-status`, so a Legion daemon's read token writes none of the daemon's records either. The trade may
also name a cut (`as_of`), the past time the token reads at: an RFC 3339 time no later than the
trade.
The [HTTP API reference](/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs) says how Dispatch answers a token with a cut.
A trade that asks for no scope gets the token it always got (`packages/envoy/internal/cipher/oauth/exchange.go`, `decide`).

A read trade makes, moves and extends no launcher credential, and its answer names none. A
person's read trade still proves the sign-in with the box key. Its token names the launcher
credential the sign-in already holds, so a revoke of the sign-in ends the token. A sign-in that
holds no credential yet is refused `invalid_grant`, which names `agent-secrets login`. A read
trade does not renew the sign-in's credential either. Once that credential lapses, read trades
are refused `invalid_grant` until one ordinary trade of the sign-in renews it, as `agent-secrets`
makes, and the read tokens that named it end with it. A narrowed token lives no longer than its
subject token or the credential it names, and a revoke of either ends it. A token that
holds `read`, a read entry's included, is never the subject of a trade.

No key is both a read token's key and a launcher credential's key. A launcher credential's key
signs launcher proofs, which enrol sessions and revoke a person's machines and grants, and a read
token is meant for a holder that only reads. So the broker refuses to bind a read token to a key
that a live launcher credential is bound to, with `invalid_request` that names the cure. It also
refuses to mint or move a launcher credential onto a key that a live read token is bound to, as it
refuses a key that another live credential holds. A launcher proof signed with a read token's key
is refused `401 LAUNCHER_INVALID`. A read trade whose DPoP proof is signed with a launcher
credential's key, such as a person's box key, the key in a machine login's `machine.json` or a
device login's key, sends a second proof of the same request in the `DPoP-Holder` header. That
proof is signed with a key made for the token's holder, and the broker binds the token to that
key. A person's read trade must always send one. This departs from RFC 9449, which binds a token
to the key of the request's DPoP proof (`packages/envoy/internal/cipher/oauthstore/store.go`,
`CreateAccessTokenSession` and `KeyHoldsReadToken`).

A GitHub Actions run trades its own token at the exchange the same way, with
`AGENT_SECRETS_MACHINE_IDENTITY=github-actions`, and that trade mints no machine login either. An
entry of `BROKER_EXCHANGE_WORKFLOWS` gives the run a person and a project, and a job entry of
`BROKER_EXCHANGE_JOB_WORKFLOWS` gives it its projects and no person, as for a pod. A job's token,
of either kind, holds no OAuth scope, and Dispatch records its writes under its session and its
service and under no person.

An enrollment is leased for `BROKER_LEASE_SECONDS` and renewed while its session runs: the helper
renews the sessions it registered, `agent-secrets renew` renews a box, Legion's pod shim renews
a pod, and the commands of a person signed in on a machine keep that sign-in's enrollment renewed
while the machine needs it ([A sign-in's renewal](#a-sign-ins-renewal)). A pod's renewal carries
the pod's current projected token, and the broker refuses it
(`POD_IDENTITY_MISMATCH`) unless the token names the pod UID and service account the enrollment was
made for. While the broker cannot read the token's issuer, it answers the renewal
`503 ISSUER_UNAVAILABLE` with `Retry-After`, and the renewer tries again once that wait has passed.
The token is not yet required. The broker ratchets each pod UID instead: once any
enrollment naming a pod UID, live or ended, has renewed with that pod's token, the broker refuses a
renewal without one (`POD_TOKEN_REQUIRED`) from every enrollment naming that pod, whichever machine
login made it.
So the copied-token gap closes for every pod UID a current-image pod has renewed under: no
enrollment naming that pod renews without its token, and a token copied out of the pod stops
renewing anything once it expires. It stays open for the UID of a pod on an older worker image,
whose `agent-secrets renew` never sends a token: such a pod renews as it did before, the broker
logging each such renewal, until the release that requires the token. One window is left even for a
current-image pod: a copied token used to renew before the pod's own first renewal with its token.
That is seconds while the Legion daemon holds an approved machine login, but after a daemon restart
its pods enroll only once a person approves the daemon's new login, and a pod that ends before it
enrolls never renews with its token, so its UID stays open as an old-image pod's does. A grant lasts
until its session ends, so a copy that keeps renewing keeps the grant one approval gave it.

A machine's own session is held to its machine login as well: the broker reads that login on every
renewal, and refuses one whose login has ended — revoked, past the hour's expiry its Google
identity token gave it, or its account no longer listed for its service in `BROKER_VM_SERVICES`.
So a box dropped from its fleet's settings, and one that stops being able to prove its identity,
lose their sessions within one `BROKER_LEASE_SECONDS`: the renewal is refused
`ENROLLMENT_NOT_LIVE`, the broker logs `broker: machine session renewal refused: its machine login
has ended`, and the sweep ends the enrollment at its lease. A copy of such a session's key and
enrollment id taken off the box renews nothing once that box's login has ended. A person's sign-in
session on such a box is held the same way, to its sign-in's credential
([A sign-in's renewal](#a-sign-ins-renewal)). A pod's is not: its renewal proves the pod's own
projected token.

An enrollment has **ended** once its launcher revokes it (the helper does
as soon as a registered session's process exits), whoever may revoke its machine login revokes that
login
([end a machine's login](/legion/broker/guides/revoke-a-session/#end-a-machines-login)), or its
lease lapses. The login that made a `pod` enrollment of another account's pod ends it while its
credential authenticates, whatever `BROKER_SERVICES` and `BROKER_SERVICE_ENROLLERS` say. A
credential authenticates only while `BROKER_SERVICE_LOGINS` names its account. Each pod's login
holds a credential of its own: each later login from the same pod, after a restart of the
daemon's process or after its login reached its expiry, is that login, and the login of a
replaced daemon pod, another token login of the same ServiceAccount and service, ends the
enrollment only while `BROKER_SERVICES` binds the pod's account to that service or to one
`BROKER_SERVICE_ENROLLERS` lists for it ([Operate](/legion/broker/operate/#what-to-run)). Every
other service login is refused `NOT_ENROLLING_CREDENTIAL` — a login of another account or
service, a service's login that a person approved, which carries no subject, and another login of
the same account and service once its service no longer launches the pod's account — and a
person's login is refused `OPERATOR_MISMATCH`. Unless such a login ends it, that pod's enrollment
ends with its lease or with
the machine login that made it. From the moment the lease lapses, its next renewal is refused
`ENROLLMENT_NOT_LIVE`; other session calls remain `PROOF_INVALID`.
The broker's sweep, which runs every `BROKER_SWEEP_SECONDS`, then ends the enrollment on its first
run after the lapse.
What an end does to what the enrollment still holds depends on who ended it.
An end that a person or the broker's operator makes, revoking the machine login or the person's sign-in
on a box, revokes every grant the enrollment held and cancels every request it still had pending, so those
leave the approver's Inbox and an approval can never land on a session that is gone.
An end of the box leaves both where they are: when the enrollment names a session, records the
principal that session belongs to, and still holds a live grant or a pending request, the
launcher's own revoke and a lapsed lease mark the row revoked and **dormant**, revoking nothing
(`packages/envoy/internal/cipher/enroll/enroll.go`, `endEnrollment`).
The row has to record the principal because only the pair, the session name and the principal, is
ever adopted: a row that records no principal can be taken by no later enrollment, so it ends as
every end did before the carry, its grants revoked and its pending requests cancelled
(`enroll.go`, `adopt`).
Every enrollment made before the broker recorded principals has none, among them every enrollment
live on the day the carry ships, so each of those ends as it always did and the enrollment that
replaces it carries.
A dormant enrollment proves nothing from the moment it goes dormant, as any ended enrollment proves
nothing, and its next renewal is refused `ENROLLMENT_NOT_LIVE`; what it holds waits for the next
enrollment of that session name under the same principal, or under a service account paired with
it whose pod a login of the same account enrols ([Requests and grants](#requests-and-grants)), to
take.
An approval given while the box is gone still mints a grant: the broker hangs it off the row the
carry is keeping for that session, and the session's next enrollment takes it with the rest
(`packages/envoy/internal/cipher/requests/machine_state.go`, `ApplyDecision`).
A box is replaced far more often than the session that runs on it, so an end of the box is no end of
the session.
[Requests and grants](#requests-and-grants) says what that next enrollment takes, and what ends a
grant no enrollment comes back for.

Every `session` enrollment records an **operator**: the person whose machine it runs on. The
operator is the person who approved the machine login that enrolled it, never a value the launcher
chooses. A `pod` enrollment records the service account the pod's projected token proved. It
records no operator when a service's login enrolled it, since the Legion daemon logs in as a
service with its own Kubernetes token rather than as a person. [A person's pod](#a-persons-pod)
records its person as its operator as well.

### A sign-in's renewal

A person's sign-in on a machine registers one enrollment, which every session of that person on
the machine signs as, and which names no session. Nothing launches it, so nothing else renews it:
each `agent-secrets` command that signs as the sign-in keeps it renewed. The command records its
use and any request it leaves waiting for a person in `<hash>.renewal/<scope>` beside the sign-in
record. The scope identifies the login and broker. If no renewer serves that scope, the command
starts `agent-secrets renew --sign-in`. The renewer runs in a session of its own and holds the
scope directory's `lock` for its whole life, so simultaneous commands in the same scope start
one renewer between them. It renews the enrollment the sign-in record names when a third of the
lease has passed, as `agent-secrets renew` renews a box, while the machine needs it:

- a command used the sign-in less than one lease ago;
- a request one of those commands left waiting for a person is still pending, which the renewer
  asks the broker once the first no longer holds; or
- a grant of the enrollment that has an end is still live, which the renewer reads in
  `GET /v1/enrollments/self`. A grant with no end, one that lasts until its session ends, keeps the
  enrollment no longer than use does.

So a grant a person approved lasts to its own end, and a request waits for its person until they
decide it, it is cancelled or it expires, however long the session waits between commands. The
renewer stops, and the lease then lapses within one more lease, once none of the three holds;
once the record names no enrollment or is gone from the machine; once the broker refuses the
enrollment for good, as after the person revokes the sign-in or its credential lapses (below),
exiting 76; and once for 30 minutes, or two leases where the lease is longer, no renewal got
through or no answer of the broker said whether anything needs the enrollment, exiting 1, so a
renewer whose broker went away does not retry forever. A refused enrollment is recorded in the
scope's `lock` file. A later renewer for the same login and broker skips that enrollment. A new
`agent-secrets login` replaces the record, and the renewer for the old login stops when it sees
the replacement. The next command for the new login starts its renewer.

The broker renews a sign-in's session only while the launcher credential its sign-in holds on
that machine is live: not revoked, not past its expiry, and the machine's account still listed for
its service in `BROKER_VM_SERVICES`, as a machine's own session is held to its machine login. The
credential expires with the person's last traded Google identity token, about an hour after the
trade. So the renewer also trades the person's identity again, as the registration does, after
its first renewal and each time a third of the credential's remaining life has passed; each trade
moves the expiry of the same credential, so the same enrollment renews on. A trade that fails is
tried again once the smaller of a third of the lease and a third of the credential's remaining
life has passed, and not more often than every ten seconds. A trade whose answer names no expiry
of the credential, or one already past, is not tried again, since the broker names one beside
every credential it answers and would answer the same again; the renewer says so in its log.
Where the person can no longer be traded, as when their Google account is suspended or deleted,
the credential lapses within its hour, the broker refuses the next renewal (`ENROLLMENT_NOT_LIVE`,
"the sign-in that enrolled this session has ended", logging `broker: sign-in session renewal
refused: its sign-in credential has ended`), and the enrollment ends one lease later, or later by
the length of any broker outage in that time, which the broker gives back to every lease: the
machine loses the person's access with nobody revoking anything. A machine told of no sign-in
client cannot trade at all, and its sign-in enrollment ends an hour after the trade that
registered it. Revoking the sign-in still ends its sessions at once.

`agent-secrets-helper` keeps the same credential live for the sessions it holds under a sign-in
and for the boxes it enrolled under one, while one of them may still stand under it. It asks for
the sign-in every five minutes and trades again once the access token it holds is five minutes
from its end, or the credential fifteen minutes from its, whichever comes first, so a trade that
fails is tried twice more before the credential lapses; it logs each such failure at WARN. A
helper that holds no such enrollment trades nothing, so the sign-in's **Last used** on Dispatch
says whether the box is in use, but for the two cases below. A box renews with its own key and
tells the helper nothing, so the helper keeps a record of each box it enrolled, with the sign-in
it enrolled it under, beside its session records. A record counts while its sign-in is the one on
the box, and goes once that sign-in leaves, since nothing there can trade it again. A box that
ends without being unenrolled keeps its record, and with it the trades and the **Last used** of
its sign-in: unenrol it through the helper (`agent-secrets unenroll --helper --enrollment <id>`,
the id in the record), which removes the record also where the broker answers that the
enrollment is gone. Where the helper finds no record it can read, as at its first start after a
release that kept none, it cannot tell which boxes stand under the sign-in on the box: it keeps
that sign-in traded until the sign-in leaves the box, by a sign-out or a new `agent-secrets
login`, and logs a WARN naming the person; until then that sign-in's **Last used** moves with the
helper's trades, not with a box's use. A helper on a new machine, whose identity key it made at
its start, holds nothing, and one that cannot tell which sign-in is on the box saves no record
until it can. Where the person can no longer be traded, the broker refuses those sessions' next
renewal
and the helper enrols each again under the machine's own credential: the person's access through
them ends, and the sessions go on as the machine's. A box renews with its own `agent-secrets
renew`, which exits 76 when refused instead, and is enrolled again only by running `agent-secrets
enroll --helper` again.

A renewer that is killed, with its machine or its process tree, renews nothing until a command
starts one: the next command of the sign-in, or within a second a use command still waiting for
a person, which looks each second. A grant is lost, and a request cancelled, if neither runs
before the lease lapses. A grant with no end lasts while the sign-in is in use. The renewer
itself registers no enrollment: a command that finds the enrollment ended registers the next
one, as before, and keeps that one renewed. Each renewer writes to `<hash>.renewal/<scope>/renewer.log`
why it stopped, each renewal or trade that failed, and a record of itself it could not write.
A renewer stopped by SIGTERM or SIGINT writes no line. While it runs, it also records its process
ID in that scope's `renewers` directory and removes the file as it exits. A renewer killed outright
leaves its file, whose process ID the kernel can later give to another process. Read
`/proc/<pid>/cmdline` before you
act on a pid from that directory.

### When no broker is serving

A lease that runs out while no broker is serving is not ended. A session renews through a
broker, so while every broker process is down, or none can reach the database, no session can
renew. Every serving broker records a beat every `BROKER_SWEEP_SECONDS`, and a gap of more than
three sweeps between beats counts as time no broker was serving. A lease that was still running
at the last beat stays live through that gap, so the sweep does not end it. The first beat after
the gap gives the gap back to every such lease that was not revoked, at most
`BROKER_LEASE_SECONDS` from then, and the broker logs
`broker: gave back the time no broker was serving …`
(`packages/envoy/internal/cipher/enroll/serving.go`, `ServingClock`). The session's renewer then
renews as before. A revoked enrollment stays ended, and so does one whose lease ran out while a
broker was serving. A renewal with another pod's or service account's token is still refused
`POD_IDENTITY_MISMATCH`. A gap of three sweeps is given back to nobody, so a lease has to
outlive one and then the retries its renewer takes to renew once a broker serves again. The
broker refuses to start on a `BROKER_LEASE_SECONDS` too short for its `BROKER_SWEEP_SECONDS`,
and names the shortest lease that is long enough: 91 seconds at a sweep of 1 or 5 seconds, 105
at a sweep of 10, 225 at 30 and 360 at 60.
It walks both renewers' own retry schedules
(`packages/envoy/internal/cipher/leasetime`), counting each renewal the outage refuses as
failing at whatever instant costs the renewer most: anywhere from at once, when the connection
is refused, to the 30-second client timeout, when nothing behind a front door ever answers,
with a proxy that gives up or a terminating pod that resets ending one between the two.
Each renewer waits from the instant its failure comes back, so that instant is what decides
where its next renewal falls.
Which renewer sets the floor changes with the sweep: `agent-secrets renew`'s floor grows steadily
with the sweep, while `agent-secrets-helper`, which waits at least 30 seconds after any failed
renewal, stays at 91 seconds up to a 10-second sweep, where an outage can refuse only its first
renewal, and rises faster after that. So `agent-secrets renew` is the stricter of the two only
at sweeps of 7 to 10 seconds, and the helper at every other.
The default lease
of 900 seconds passes at every sweep the broker takes.
A deployment whose `BROKER_LEASE_SECONDS` is below its sweep's floor has to raise it before it
rolls a broker carrying this refusal, since each new pod exits at boot instead of serving.
This covers only an outage of the broker
itself:

- A broker that runs but that sessions cannot reach (ingress, DNS, a NetworkPolicy, a stale
  `AGENT_SECRETS_URL`) still counts as serving, so a lease that runs out then ends as before.
- A grant's lifetime and a pending request's expiry still run on wall-clock time.
- The first deploy of a broker with this behavior restores nothing that ran out before it.
- A pod whose renewer already exited 76 has no renewer until the pod is relaunched.

### Where a command takes its identity

`agent-secrets NAME -- command`, and every other form that acts as a session (`request`,
`status`, `cancel`, `revoke`, `self`, `whoami`, `sign`, `renew`), takes its broker identity from
the first of four sources that has one for the calling process, as the AWS SDK takes a credential
from the first provider in its chain that holds one. None of them needs a registered agent
session, so the same command works in a shell, a systemd unit, a cron job, an agent session, a box
and a pod.

| Source | What it is | Nothing for the caller (skipped) | Present but broken (stops the command) |
| --- | --- | --- | --- |
| `key-dir` | The `key.pem` and `enrollment` a launcher put in the key directory (`AGENT_SECRETS_KEY_DIR`, else `$XDG_RUNTIME_DIR/agent-secrets`): a box or a pod. | No `key.pem` there, and no `enrollment.pending` younger than 160 seconds, and, in a directory `AGENT_SECRETS_KEY_DIR` names, no other entry of a launcher's name, whatever it is, a link to nothing among them: no stale `enrollment.pending`, no `enrollment.error`, no `enrollment`, no `enrollment.wait` and no `key.pem` that cannot be read. A named directory that does not exist is skipped too. | A `key.pem` that does not parse, no `enrollment` beside it (with the launcher's `enrollment.error` when it left one), a launcher still enrolling (a fresh `enrollment.pending` and no `key.pem` after `AGENT_SECRETS_ENROLL_WAIT`), or a launcher's enrollment that did not finish (no `key.pem`, and a stale `enrollment.pending`, an `enrollment.error` or an `enrollment` in a directory `AGENT_SECRETS_KEY_DIR` names), or a directory `AGENT_SECRETS_KEY_DIR` names that cannot be looked in, such as a path that is a regular file. |
| `sign-in` | A person's `agent-secrets login` on this machine (`AGENT_SECRETS_SIGNIN_DIR`, else `$XDG_STATE_HOME/agent-secrets/signins`). | Nobody has signed in on this machine. Or this machine cannot renew the sign-in (no sign-in client, or another client than the person signed in with) and it holds no live enrollment: none in its record, or one the broker answers not live to a read signed with the sign-in's key, made only for such a sign-in. The command then says so on stderr, in one line ending `; using the <source> source` where a later source serves, or `; tried the <source> source next` before that source's own refusal. `renew` never passes a sign-in over: without `--sign-in` or `--pod-token-file` it sends no renewal for a person's sign-in and exits 1, since only `renew --sign-in` renews a sign-in; where the sign-in's record names no enrollment, it registers one first. | Several people signed in and `AGENT_SECRETS_PERSON` names none of them, a record that does not parse, or a broker that refuses the sign-in or the read of its enrollment. |
| `helper` | `agent-secrets-helper`, for a caller inside a session `agent-secrets register` registered. The command asks the helper first, so a process that only inherited the socket goes on. | No socket file where no helper is expected (`AGENT_SECRETS_HELPER_SOCK` unset and no helper unit installed), or the helper answers `NOT_A_SESSION`. | A stopped helper: no socket file where `AGENT_SECRETS_HELPER_SOCK` names one or the helper's unit is installed (a clean stop removes the socket). A socket that does not answer, `NO_CREDENTIAL` (the machine is not logged in), or any other refusal. |
| `machine` | The machine's own cloud identity, found with no setting (below), whose session the **machine cache** keeps: `$XDG_STATE_HOME/agent-secrets/machine` (`~/.local/state/agent-secrets/machine`), a 0700 directory holding `key.pem` and `enrollment`, each 0600. A cached session signs with no network call. | No cached session, and no identity found: no `external_account` credential, no metadata server, or a broker that names no exchange audience. | A cached session that does not parse, a credentials file that does not parse, an `AGENT_SECRETS_MACHINE_IDENTITY` missing one of its variables or set to `kubernetes`, `oidc` or `github-actions`, a plain-http broker off loopback, a Google audience other than the one the machine first read, or any refusal of the broker's exchange. |

A source that is present but broken, and any other refusal of the broker's, stop the command with
that error: the command never acts under the next identity in its place. With no source, one refusal
names each source and why it had nothing:
`no broker identity for this process: key-dir: …; sign-in: …; helper: …; machine: …`.

The machine source finds the machine's identity from the Google exchange audience the broker
answers in `GET /v1/settings` (`google_exchange_audience`), and takes the first of these that
gives a token for it: an `external_account` credential file that `GOOGLE_APPLICATION_CREDENTIALS`
names, acting as the service account its `service_account_impersonation_url` names; and the
Compute Engine metadata server, which a machine with none answers "no metadata server" within 1.5
seconds (a GKE pod's metadata server answers for the pod's own Google service account). A pod's
projected Kubernetes token is not one of them: the broker's exchange mints no launcher credential
for a Kubernetes identity, so no session could be registered under it, and a pod enrolls through
its launcher or `agent-secrets enroll --pod` instead. A GitHub Actions run's token is not one of
them either, for the same reason. On EC2 with no such credential file the machine source has
nothing, since the broker takes no AWS identity itself: such a machine reaches the broker through a
launcher's key directory, a sign-in or the helper.

The credential file may take its subject token from a file, a URL, AWS, an executable (with
`GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1`, as Google's libraries require) or an X.509
certificate, whose configuration the file names (`certificate_config_location`) or takes from
`GOOGLE_API_CERTIFICATE_CONFIG`, else gcloud's default (`use_default_certificate_config`). A
certificate configuration must name a workload certificate and its private key: an enterprise
certificate proxy's is refused, since Google's library would start the signer program it names.
Which kind it is decides the token that mints the account's identity token with IAM Credentials'
`generateIdToken`, and so the grants the account needs:

- A file, a URL, AWS or an executable: the file's exchange at Google's security token service
  mints a federated access token, which the file's impersonation URL (IAM Credentials'
  `generateAccessToken`) spends on the account's access token, and that one mints the identity
  token. The federation's principal needs `iam.serviceAccounts.getAccessToken` on the account,
  which `roles/iam.workloadIdentityUser` carries, and the account needs
  `iam.serviceAccounts.getOpenIdToken` on itself, which `roles/iam.serviceAccountOpenIdTokenCreator`
  carries. An executable is told the account in `GOOGLE_EXTERNAL_ACCOUNT_IMPERSONATED_EMAIL`.
- An X.509 certificate: the federated access token mints the identity token itself, and the
  impersonation URL only names the account, as Google's own Go library mints an identity token
  with an `external_account` credential (`cloud.google.com/go/auth/credentials/idtoken`). The
  federation's principal needs `iam.serviceAccounts.getOpenIdToken` on the account, which
  `roles/iam.workloadIdentityUser` carries, and the account needs no role on itself.

`AGENT_SECRETS_MACHINE_IDENTITY` still names the one identity to trade (`metadata` or `pool`,
with its own variables; `kubernetes`, `oidc` and `github-actions` are refused, exit 2, before
anything is traded), and then
nothing is detected. Because the cache sits below
the sign-in, a person who runs `agent-secrets login` acts as themselves from their next command
on, while the machine's session stays for every process no person signed in for. A machine
session a client before this one kept in the key directory, marked `machine-session`, is moved to
the machine cache by the first command that finds it.

`GET /v1/settings` is public, and its Google audience chooses whom the identity token the
machine mints is good for, so the machine source reads it only from an `https` broker, or an
`http` one on loopback. Once it has found an identity to mint a token for that audience, and
before it mints one, it keeps the audience in `google-exchange-audience` in the machine cache;
a machine with no identity of its own mints nothing and keeps nothing. A broker that later
names another audience than the one kept is refused before any token is minted for it; if the
broker's audience really did change, remove that file. A broker publishes its Google audience
only where `BROKER_VM_SERVICES` lists a machine that may trade a token for it.

Each registration of the machine's session makes a key of its own, the first one and each one
after the broker says the session is no longer live, so a copy of `key.pem` (in a backup of the
home directory, or on a disk kept across a reboot) signs for no later enrollment. Commands that
find the cache empty at the same time register one session between them: a lock in the cache
holds a registration from its read of the cache to its write.

A process started with no environment of its own, such as a systemd unit or a cron job, reads
its settings from `~/.config/agent-secrets/config`, as the AWS CLI reads `~/.aws/config`: `KEY=value`
lines, `#` comments and blank lines, with no quotes taken off, no `export` and no expansion. It
takes nine keys — `AGENT_SECRETS_URL`, `AGENT_SECRETS_SIGNIN_ISSUER`,
`AGENT_SECRETS_SIGNIN_CLIENT_ID`, `AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE`,
`AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_MACHINE_TOKEN_FILE`,
`AGENT_SECRETS_MACHINE_AUDIENCE`, `AGENT_SECRETS_POOL_AUDIENCE` and `AGENT_SECRETS_POOL_ACCOUNT` —
and any other key is a usage error (exit 2) naming the file and the line. So is a path that is
not a regular file, a file another user than this one or root owns, and a file its group or
others can write: the file names the broker the machine proves its identity to, so nothing in it
is read until it is the user's own and `chmod go-w` is run on it. A variable that is set and not
empty wins over the file.
Where the environment gives no `HOME`, as for a system unit that names no `User=`, the file, the
sign-ins and the machine cache are under the home the password database gives the process's user
(`/root` for root).

The Oh My Pi and Claude Code plugins' own client of the broker, which trades a session's
Dispatch and Envoy token, reads the sign-in client from the same file, under the same rules,
where the session's environment names none: `AGENT_SECRETS_SIGNIN_CLIENT_ID` and
`AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE` both from the file, and `AGENT_SECRETS_SIGNIN_ISSUER`
from the environment where it names one, else from the file. So a session renews its person's
sign-in with the client `agent-secrets` uses in it. An environment that names one of the two
client settings and not the other is refused as before, never completed from the file, and one
that names both reads no file. The plugins read the broker and the machine identity from the
environment alone, and the file only under the `HOME` the environment names. A session started
with no sign-in client, on a machine whose file names none either, trades its person at its
next try once the file names one, with no restart.

`agent-secrets identity` answers by its exit status alone, as it always has: 0 for a launcher's
key directory or a helper session, 1 otherwise, asking nothing of the network. `agent-secrets
identity --source` walks the chain, registering nothing, and prints the source a command would
use (`key-dir: AGENT_SECRETS_KEY_DIR`, or where it is unset `key-dir: $XDG_RUNTIME_DIR/agent-secrets (AGENT_SECRETS_KEY_DIR is unset)` or `key-dir: /run/user/$UID/agent-secrets (AGENT_SECRETS_KEY_DIR and XDG_RUNTIME_DIR are unset)`,
`sign-in: <person>`, `helper: <socket>`, `machine: the cached enrollment in the machine cache (…)`,
or `machine: ` and the identity it would trade), then `helper: <socket>` whenever the helper
answered and is not that source; with none it prints the refusal above and exits 1. The key
directory and the machine cache each hold a `key.pem`, so no line names either by its path. Each
`helper: <socket>` line ends with the release of the helper process that answered, as that process
reports it (`(agent-secrets-helper <release>)`), not the release installed on disk, which differs
after an upgrade until the helper restarts. A helper from before that report answers
`unknown op version`, and the line ends `(a helper from before this release; its binary is
/proc/<pid>/exe)`, naming the process on the socket.

`agent-secrets identity --source --binding` reports JSON with `broker`, `source` and a signer revision.
For `sign-in`, the revision is `sign_in.revision` and the report also identifies the login and enrollment.
For the other sources, use the top-level `revision`.
Pass those three fields joined by colons as `--identity-binding` to `agent-secrets NAME --identity-binding VALUE -- COMMAND`.
The command checks the broker, uses the named identity source, and requires the broker to acknowledge a fresh request under that identity.
An earlier grant or pending request cannot satisfy the bound request.
A bound request requires a broker release that supports `fresh_grant`.
Callers that have selected an identity with `--binding` must pass `--identity-binding` on the exec form.
Callers without a selected identity can continue to use the ordinary exec form.
The staged developer-box installer will ship an AWS credential program that uses the binding report and the bound exec form.
Its exec form polls its own request with the selected signer.
Standalone `request`, standalone `status`, and `github-session` serve other callers.
A cached machine enrollment and a helper that confirms its own enrollment can be bound.
A direct sign-in can re-enroll under the same login while the selected record is current.
The command rechecks a direct sign-in or a bound helper after values arrive and before starting the child.
A bound helper also confirms its enrollment in each signing reply, including the reply used to release the grant.

## Machine login

A launcher (a person's machine helper, or the Legion daemon) cannot enroll anything until the
broker has issued it a **launcher credential**: a credential bound to a key the launcher holds, never
a token, which the launcher uses by signing with that key. A person's machine gets one when that
person approves a **machine login**, an OAuth 2.0 device authorization grant (RFC 8628) on the
broker's own endpoints:

1. The machine generates a fresh key and asks the broker to log in (`agent-secrets machine login`
   asks the helper to, which calls `POST /v1/oauth/device_authorization`), naming the person who
   should approve it (the helper reads that person's Dispatch login from
   `AGENT_SECRETS_OPERATOR_FILE`).
2. The broker answers with an eight-character confirmation code, `XXXX-XXXX`, which the machine
   prints, and the machine polls `POST /v1/oauth/token` for the decision.
3. The person types the code into Dispatch, sees which machine is asking, and approves or denies it.
   Only the typed code selects a machine login: no link can approve one, and anyone else is refused
   `NOT_APPROVER`, since the machine's sessions act as that person.
4. On approval the broker mints the launcher credential bound to the machine's key, and the
   machine's next poll gets a refresh token for it, bound to the same key (DPoP, RFC 9449).

The device grant is served only while the broker is given a page for a person to type the code
into (`BROKER_MACHINE_LOGIN_URL`). A deployment whose machines hold a Google identity leaves that
unset: nothing prints a code, Dispatch serves no page to type one into, and each machine gets its
launcher credential from the trade above instead, with nobody to approve it.

The helper keeps the login (its key, the credential's id and expiry, and the current refresh
token) in `AGENT_SECRETS_MACHINE_FILE` (`~/.config/agent-secrets/machine.json` by default),
readable only by its user, so a restarted helper resumes it. It refreshes the login when it starts,
before it resumes it, and at most a day apart after: each refresh spends the refresh token for a new one and moves the
credential's expiry to `BROKER_LAUNCHER_CREDENTIAL_SECONDS` from then. A refresh token it has
replaced still works for five minutes, so a refresh the broker did not answer (its answer lost, a
timeout, the broker unreachable) or answered with a 5xx is retried every 15 s for as long as that
lasts. Spent after the five minutes, it is a reuse: the broker ends every refresh token of
the login and revokes the machine's credential as a revoke does, ending every session it enrolled,
and the helper holding it drops it at its next refresh. A newer login of the same machine instead
retires the one it replaced: that login can no longer refresh or enroll a session, and the
sessions it enrolled keep running.

A machine login works by itself once its person has approved it, so the token that it trades for
names no private Dispatch project, at the first trade and at each renewal. At each trade the broker
asks Dispatch about the projects that the trade names (`AGENT_SECRETS_PROJECTS`). The token names
those that are public at that moment and that the person sees. The broker leaves out every other one,
also one that Dispatch gives no answer about, and it does not refuse the trade. The answer says so:
`issued_projects` lists the projects that the trade named, and `projects` those that the token names.
A session under such a token works on every public project and on no private one. When a project turns
private, each token that names it ends, and the machine's next trade gives a token without it. A
restricted member's machine login names exactly one project, and it must be a public one: the broker
asks Dispatch at each trade and refuses a private one. To work on a private project, sign in on the
machine (`agent-secrets login`) or make a Dispatch sign-in (`dispatch login --device --scope person`),
and name the project. The broker refuses the trade of a restricted member's Dispatch sign-in, so a
restricted member has only the first of the two.

A service, such as the Legion daemon, logs in with its own projected Kubernetes ServiceAccount
token instead, and no person approves it: the broker verifies the token as it verifies a pod's,
refuses one that lives longer than an hour from its issue, and issues the credential when the
token's account is one `BROKER_SERVICE_LOGINS` names for that service and the token's issuer is
one that entry names
([Operate](/legion/broker/operate/#what-to-run)). Each pod of such an account holds a credential
of its own, which each login from that pod moves to the login's key and to the token's expiry, at
most an hour away, so the service logs in again before then and at every restart; a running
daemon proves the same key at each login, and a restart brings a new one. A login from a token
bound to no pod, such as one `kubectl create token` mints, moves the account's one credential
bound to no pod. A device-code login that names a service is refused
`SERVICE_LOGS_IN_WITH_TOKEN`.

A person's launcher credential lapses `BROKER_LAUNCHER_CREDENTIAL_SECONDS` after its approval or
its last refresh, so a machine whose helper keeps reaching the broker stays logged in. It may be
revoked from Dispatch's machine-login page by the person who approved it, from any of their machines
under its machine login (`agent-secrets machine revoke`), or by
[the broker's operator](/legion/broker/operate/#end-a-persons-access-while-dispatch-is-away), and by no
one else, before or after it expires, which also ends every session it enrolled and every refresh token it holds
([end a machine's login](/legion/broker/guides/revoke-a-session/#end-a-machines-login)). Its
sessions outlive its expiry: a session renews its lease with its own key, and the broker reads no
credential to renew one a person's machine login enrolled, so a box keeps working after the
machine's credential expires, and the page lists an expired login, marked as expired with sessions
still running, until its last session ends. (A machine's own session, enrolled under the login its
Google identity traded for, is the one exception: it renews only while that login is live, as
[Sessions and enrollment](#sessions-and-enrollment) says.) Whoever
approved a person's machine login is its operator. A lapsed or revoked login means logging the
machine in again. A machine login nobody decides expires after 15 minutes, a fixed time rather than
a setting (`machineLoginPendingTTL` in `packages/envoy/cmd/cipherd/main.go`). A person's machine
logs in through the device grant alone: the earlier `POST /v1/launcher-credentials` login answers
`405 Method Not Allowed` and its poll `GET /v1/launcher-credentials/{pending}` `404`. A service's
login has no operator. The machine-login page lists it for everyone signed in but a restricted
member (below), and any of them may revoke it, which ends every pod it enrolled at once: a service
login a person approved through a code before services logged in with their tokens, until it
expires, and a service's token login, which names no approver. A service whose token login was
revoked logs in again with its token at
its next call, under a new credential, which enrolls the pods it launches next; a pod the revoke
ended stays without secrets until it is replaced. To stop it logging in, remove its account from
`BROKER_SERVICE_LOGINS` and redeploy the broker. The token login of
[a person's pod](#a-persons-pod) is that person's own and no service's: the page lists it to that
person alone, and only that person may revoke it.

A credential enrolls sessions only for its own operator: an enrollment naming anyone else is refused
`OPERATOR_MISMATCH`. Where `BROKER_PROJECT_ACCESS_URL` is set, a machine login or a pod login
whose person Dispatch calls a restricted member, someone an access list admitted from outside the
deployment's sign-in domain, enrolls nothing (`403 RESTRICTED_MEMBER_ENROLLS_NOTHING`), so that
person's agents are released no secret; the login still trades for a token that names one public
project. A session such a person already had is denied every secret `restricted-member`, every
name the profiles file answers included, before the file says anything of it, and its grants end
at their next use ([Operating the broker](/legion/broker/operate/)). Nor is such a
person any secret's approver, even of a secret they own, of a secret a Google group they are in
owns, or of a shared one whose approver is `anyone`, nor an approver of any service's machine
login, even one an older broker opened naming them: the broker's approval page signs in only the
deployment's domain and shows them no secret request (`403`), their **Inbox** lists them no
secret request and no service's machine login, their **Live grants** lists only the grants of the
sessions that act for them, and their machine-login page only their own machines' and pods'
logins. Their revoke or dismissal of anything else, and their deny of a service's machine login an
older broker opened, is refused `403 NOT_APPROVER`, saying why, and their revoke of a service's
machine login `404 NOT_FOUND`. Their own machine logins and the grants of their own sessions stay
theirs. The broker keeps the member kind Dispatch last answered for each person, so a person
Dispatch last answered a full member is served as one on every route of this section while Dispatch
does not answer. Here, "cannot say" includes a person whose kept kind is restricted, missing or
unreadable ([Asking Dispatch](/legion/broker/operate/#what-it-depends-on)).
While Dispatch cannot say what kind of member a person is, those lists leave such rows
out, the machine-login page and its revoke hold the person to their own logins, so a lost
machine's login can still be ended there, while a service's login is out of reach there until
Dispatch answers and what remains is cluster access (delete the service's pods, or remove its
account from `BROKER_SERVICE_LOGINS` and redeploy the broker), such a dismissal or deny is refused
`503 MEMBER_KIND_UNCHECKABLE`, and the approval page shows no request (`503`). While Dispatch does
not answer at all (a timeout, a failed connection, a `408` or a `429` whatever its body names, a
gateway's `502`, `503` or `504`, Dispatch's own `DATABASE_UNAVAILABLE`, `DATABASE_BUSY` or
`OIDC_ISSUER_UNAVAILABLE`, or a `500` that names no code or names `INTERNAL`, which is how Dispatch answers a read its database
failed), only the person a grant names as its approver ends it through the broker as an approver,
since a revoke only takes access away. Every revoke through a group or as anyone is then refused
`503 MEMBER_KIND_UNCHECKABLE`, whatever session holds the grant. A grant on a person's session can
still be ended by that person, its operator, asking Dispatch nothing; a grant on a session that acts
for no person (a service's pod, a person's pod that acts for its person no more, or a machine's
own session) nobody but its named approver ends through the broker until Dispatch answers. What
remains for a pod's grant meanwhile is cluster access: delete the pod. Its grants then end when its
lease lapses unrenewed (`BROKER_LEASE_SECONDS`), except that a session that names a session id
leaves them dormant, used by nothing, for its next enrollment until `BROKER_SESSION_CARRY_SECONDS`
passes, and a Legion claim's pod hands them to the claim's next live pod at once; so where something
starts that session again (a Legion claim), stop that too. A grant also ends at its own expiry.
Every revoke while Dispatch answers anything else the broker
cannot read is refused `503 MEMBER_KIND_UNCHECKABLE` too: a refusal of the broker's own account, a
kind this broker does not know, a `500` naming another code, another code of Dispatch's, a
certificate that does not verify or a name that does not resolve. A revoke of a grant of one's own
session asks nothing. The member-kind read of each route Dispatch relays ends within 2 seconds,
inside the 5 that Dispatch waits for the broker, and so does the approval page's; a revoke's read
of a grant's project is not bounded so, and while all of Dispatch is down it refuses the revoke of
a grant whose project, or whose reason's issue key, Dispatch last answered hidden from the person,
or never answered for them; one Dispatch last answered public, visible to them, or no project at
all is answered so from what the broker kept, for at most an hour (`projectaccess.KeptAnswerTTL`).
The broker's rate
limiter caps how often anyone can start a machine login, per source address and per named person,
and how often anyone can try a token login: per source address before the token is verified, and
per account once it is. A token login whose token verified and that the broker then could not
complete (a 5xx, such as while its database is away) spends neither, and one answered
`503 ISSUER_UNAVAILABLE`, a token it could not check because the discovery document or the key set
of the token's issuer could not be read, spends no address request, the one bucket it reached.

### The keys that sign the broker's tokens

Every token and code the broker issues (an access token, a refresh token, a device code and the
user code a person types) is an opaque HMAC under a key of the broker's issuer key ring, never a
JSON Web Token, and its stored row names the key that signed it. One key of the ring is active and
signs everything the broker issues now. Every other key that is not retired only verifies: a key
staged to sign next, and each key a rotation replaced, which still verifies the credentials it
signed. So a rotation ends no live credential: a token or a pending code the replaced key signed
works until it expires, or, for a rotated refresh token, until its grace ends, and a revoke ends it
as before. Only then does the broker retire the key and delete it. The broker publishes no key set
and its metadata names no `jwks_uri`: a resource server reads each token back at the introspection
endpoint, as Dispatch does. [Operate](/legion/broker/operate/#rotating-the-token-signing-key) says
how to stage and activate a key, and what to roll out first.

## Owner and tier: who may have which secret

The broker reads who may have a secret from the secret itself
(`packages/envoy/internal/cipher/policy/`). Every agent secret is a secret in the broker's secret
store (`BROKER_SECRETS_STORE`: AWS Secrets Manager, or Google Cloud Secret Manager) under one
namespace, `BROKER_SECRETS_PREFIX` (such as `production/agent-secrets/`, or
`projects/<project number>/secrets/agent-secrets-`), encrypted with one agent-secrets key
(`BROKER_SECRETS_KMS_KEY_ARN` in AWS KMS, or `BROKER_SECRETS_KMS_KEY_NAME` in Cloud KMS), and
marked with tags or annotations:

- **Its name** is what the session asks for. An uppercase name starts with a letter and contains
  uppercase letters, digits and single underscores between groups. A dotted name has two or more
  labels joined by dots, up to 200 characters in all. Each label starts with a lowercase letter
  and contains only lowercase letters, digits and single hyphens between groups.
  To get the store ID, append the name to the store prefix. Replace dots with underscores in a
  dotted name (`github.legion` becomes `agent-secrets-github_legion` with prefix `agent-secrets-`).
  For an uppercase name, lowercase it and replace underscores with hyphens (`TYPESAFE_API_KEY`
  becomes `agent-secrets-typesafe-api-key`). Profiles and access words have no store IDs of their own.
  `BROKER_UPPERCASE_NAMES` defaults to `on`. With `off`, each policy load and reread refuses stored
  secrets and file profiles with uppercase names as `name-malformed`. Other values prevent startup.
- **`owner`** is `shared`, a person's email in lowercase, the email they sign in to Dispatch with,
  a Google group as `group:` and the group's lowercase email, whose members each decide as the one
  owner does ([A group's secret](#a-groups-secret)), or a service the broker is configured with
  (`BROKER_SERVICES` or `BROKER_VM_SERVICES`).
- **`tier`** is `agent` or `human`.
- **`type`** is absent for a stored secret. It is `github-app` for a GitHub App key,
  `github-app-kms` for a GitHub App whose key exists only as a Cloud KMS key version
  ([A GitHub App key in Cloud KMS](#a-github-app-key-in-cloud-kms)),
  `github-installations` for GitHub installation tokens a minter outside the broker stores
  ([Requests and grants](#requests-and-grants)),
  `google-login` for a Google authorized-user login, `azure-login` for the Entra tenant and client
  ids of an Azure identity, released with a one-hour token of the secret's own Kubernetes
  ServiceAccount (`system:serviceaccount:cipher-azure:<secret name>`, while `BROKER_AZURE_ISSUER`
  is set), or, for the one secret the deployment names in `BROKER_AZURE_LOGIN_SECRET`, with the
  broker's own projected Azure token at human tier alone, `tailscale-federation` for a Tailscale
  access token that the broker gets for its own projected Kubernetes token
  ([Requests and grants](#requests-and-grants)), `google-service-account` for one Google
  service account the broker mints a token as, `anthropic-federation` for an Anthropic token
  the broker gets by federation as one Google service account, or `userdata` for a person's own
  prefix of a Cloud Storage bucket ([A person's user data](#a-persons-user-data)). For each of the
  last three, the account is the one the deployment binds the secret to
  (`BROKER_SERVICE_ACCOUNT_SECRETS`).
  A `slack-login` secret mints a Slack access token from a rotating Slack login.
  A `google-session` secret mints a signed assertion that names the session, for Google Workload
  Identity Federation ([Requests and grants](#requests-and-grants)).
  A secret with a type must have a current value.
  For one release, when `type` is absent, the broker reads the old `kind` tag instead and logs
  one warning per secret per broker process. An explicitly empty `type` takes precedence too.
  Writers use `type` on both stores. Deploy this reader before changing production tags; then
  copy each old classifier to `type` and remove the old tag. Once a secret carries `type`, this
  release is a rollback floor: an earlier broker reads no `type` tag and serves the secret as
  stored ([Rolling back](/legion/broker/operate/#what-it-depends-on)). `agent-secrets` writes a
  type only through a broker whose settings answer `secret_type_tag: true`.
  `secret retag NAME --type none` removes both classifier names and the rollback guard.
- **`github-owners`** is required on a `github-app`, `github-app-kms` or `github-installations` secret, and read on
  no other type. It lists the GitHub accounts the broker hands installation tokens over for,
  separated by spaces
  (`acme-org ada`) and compared without regard to case, a form both stores hold.
  A comma, or an entry no GitHub login can be (one that does not start with an ASCII letter or digit, holds anything but ASCII letters, digits, hyphens and underscores, is over 39 characters, or is the word `none`), is refused `github-owners-malformed`.
  An entry may hold an underscore, which GitHub's sign-up form refuses, because a managed user's login ends in `_<shortcode>` (`mona-cat_octo`).
  A public App can be installed by any account, so an
  installation on an account the list does not
  name gets no token. A `github-app`, `github-app-kms` or `github-installations` secret without the tag, or with one
  that names no account, is refused `github-owners-missing`.
- **`requesters`** is optional. It names the only people, groups and services that may ask for the
  secret at all: people by the lowercase email they sign in with, Google groups as `group:` and the
  group's lowercase email, whose members' sessions it admits, and services by the name the
  deployment registers them under, separated by spaces
  (`ada@example.com group:approvers@example.com legion-daemon`). A session whose person the list
  does not name, and a pod whose service it does not name, is denied `requester-not-listed`. On a
  `google-session` secret, a service entry is matched against the service that the session's VM or pod
  proves for a Google session ([Google session grants](#google-session-grants)), so it admits the
  people signed in on that service's VMs, and no session that proves none. A
  comma, a list that names nobody, an email with a capital letter, a `group:` entry whose rest is
  no lowercase email, or a service the deployment does not register is refused
  `requesters-malformed`. The list narrows who may ask and bounds no grant by itself: a secret
  that is neither `admin`, `google-service-account`, `google-session` nor `anthropic-federation` keeps
  whatever `max-grant` it has, or none, so a person's own mail and Drive logins stay at their tier and are
  capped by nothing. A `google-service-account` or `anthropic-federation` secret's list names its
  owner once, as the owner tag writes it, and no other person or group, and the secret is refused
  `requesters-not-owner` otherwise, so a secret owned by `shared` or by a service carries neither
  type. A human-tier one may name registered services beside that owner, so a service's pod can
  ask and the owner approves each request; an agent-tier one may not, and neither may a secret the
  deployment binds to a `dev-<name>` account, at either tier, since that token is one person's own.
  A `userdata` secret names a list, and no service in it, since its token is the asking person's
  own and a service's pod acts for no person; it is refused `requesters-not-owner` otherwise.
  Set the list with `agent-secrets secret create|retag --requesters "<email> <service>"`.
- **`scopes`** is optional, read on a `google-service-account` secret and on a `google-login`
  secret whose owner is a person, and refused on any other secret (`scopes-type`). It lists OAuth
  scopes, each the part of a Google scope after `https://www.googleapis.com/auth/`, separated by
  spaces (`cloud-platform bigquery`). On a `google-service-account` secret it is the scopes the
  minted token carries, and a secret without it mints the `cloud-platform` scope alone, which
  is what every such secret minted before the tag existed. On a person's `google-login` secret it
  is the scopes that person's login was consented for: each time the broker mints a token from the
  login, it reads the token back at Google's tokeninfo endpoint, and releases it only when the
  token carries exactly those scopes (Google's `email` counts as `userinfo.email`, `profile` as
  `userinfo.profile`, and `openid`, which reaches no API, may come beside a declared userinfo scope)
  and acts as the secret's owner. Any other token is refused and given to
  nobody, so a read login (`cloud-platform.read-only`) never serves a token that also carries
  `cloud-platform`, and a login consented by another Google account never acts in the owner's
  name. A `google-login` secret without the tag is minted unchecked. The list is in the
  fingerprint of the secret by its own name and of each profile of it with no `google` block of
  its own, so a changed list, or the tag added or taken off, ends each live grant decided under the
  old one at its next release, and the session asks again: a grant never mints at scopes it was
  not decided under. The names are the short ones because an AWS tag value holds at most 256
  characters, which five whole scope URLs are longer than. A comma, a list naming no scope, a
  whole scope URL, a name with a capital letter, and a name given twice are each refused
  `scopes-malformed`. Set it with `agent-secrets secret create|retag --scopes "<scope> <scope>"`.
- **`one-live-token`** takes only `true` and applies to a `google-service-account` secret with a configured account binding.
  Human-tier requests need an owner's approval, and the model judge cannot approve a request for this secret.
  The broker holds the account from the moment it hands the token to its HTTP response until Google's expiry, even if the client loses the response.
  While the account is held, another release gets HTTP `409 ACCOUNT_TOKEN_LIVE` with the token's expiry, and the refused grant ends.
  If the response is lost, wait for the token to expire and make a new request.
  The limit holds across sessions, grants, secret names, and profiles, even if the account's last tag is removed while the token lives.
  A name whose `BROKER_SERVICE_ACCOUNT_MINT_SOURCES` entry names the account is refused `one-live-token-mint-source` while the tag stands. Its release also reads the account's hold before it mints, so after the tag is removed it gets the same `409` answers.
  The broker refuses an untagged secret while another secret bound to the account carries the tag.
  It also refuses a tagged secret or profile behind the proxy.
  A request for two names of one protected account is refused `DUPLICATE_GOOGLE_ACCOUNT` before approval.
  A mint already in progress can temporarily refuse a release with `ACCOUNT_TOKEN_PENDING`.
  Adding or removing the tag ends the grants of that secret and its profiles.
  See [Google account bindings](/legion/broker/operate/#google-service-account-bindings).
- **`admin`** is optional, and `true` is its only value; anything else is refused
  `admin-malformed`. It marks a secret whose grant is an administrator's, which the broker cannot
  read off the type, an admin console password and a personal API key both being stored strings.
  Such a secret is human tier, names its `requesters` and bounds its grants to an hour, so a
  person approves every release, only someone the secret names may ask, and the grant is short
  enough to review while it is live; one that is not is refused `admin-tier`,
  `admin-requesters` or `max-grant-required`. A person approves every release of one even where
  a deployment runs a model judge: the judge refuses an administrator's secret, so a `judge`
  tag on that secret cannot undo the `admin` tag
  ([The model judge](#the-model-judge)). Set it with
  `agent-secrets secret create|retag --admin true`.
- **`max-grant`** is optional, except on an `admin` secret and on a `google-service-account`,
  `google-session` or `anthropic-federation` one: each of those needs it, of an hour or less, and is refused
  `max-grant-required` without it. It
  is a Go duration of at least one second. A request for that secret must ask for a lifetime no
  longer than the tag; a request with no `--ttl` asks for the default, 15 minutes when any
  secret it names is human tier and 12 hours otherwise.
- **`default-grant`** is optional. Its one value is `session`: a request with no `--ttl` whose
  secrets all carry it gets a grant that lasts until its session ends instead of that default. Any other
  value is refused `default-grant-malformed`. Set it with `agent-secrets secret create|retag
  --default-grant session`.
- **`judge`** is optional. It makes the secret one [the model judge](#the-model-judge) decides:
  whole seconds from 1 to 900, written in digits alone, the longest grant of it the judge may
  approve and the lifetime a request for it that names none gets. Any other value — `1800`, `0`,
  `15m`, a sign — is refused `judge-out-of-range`, so the secret goes to nobody rather than to a
  judge with no bound. A profile is decided as its source is, by the source's tag. The tag is in
  the policy version, so adding, lowering or removing it makes the broker check each live grant
  the judge made of the secret again at its next release. A profile of the secret that is behind
  a kind carries the seconds in its fingerprint, where its `proxy` block once held them, so a
  change of the tag ends that profile's grants, as an edit of its entry does. Set it with
  `agent-secrets secret create|retag --judge 900`, and remove it with `--judge none`.
- **`guidance`** is optional: the owner's instruction to the model judge, saying when to grant a
  request for the secret. The judge shows it whole to its model, so a value longer than 2000
  characters is refused `guidance-too-long`. It decides nothing a live grant may do, so it is in
  no policy version and writing it ends no grant. Guidance is no secret: `GET /v1/settings`
  answers it to anyone. Set it with `agent-secrets secret create|retag --guidance '<text>'`, and
  remove it with `--guidance none`.
- **`dispatch-project`** is optional. It names the one Dispatch project the secret belongs to, by
  its key as Dispatch writes it (`PRIV`: an upper-case letter, then one to nine upper-case
  letters or digits). A secret of a private project goes only to a session or pod whose
  credential names that project ([A private project's secrets](#a-private-projects-secrets)); a
  secret of a public project is decided by owner and tier as if it carried no tag. A key in
  another case, white space, an empty tag and the word `none` are refused `project-malformed`,
  and a broker that cannot ask Dispatch whether a project is private (no
  `BROKER_PROJECT_ACCESS_URL`) refuses every tagged secret `project-unchecked`, since it could not
  tell a private project's secret from a public one's. A key that differs from `dispatch-project`
  or `project-channels` only in case or in its separators (`Dispatch-Project`, `dispatch_project`)
  is refused `project-tag-misspelled`: read as written, it would leave the secret with no project
  tag. The tag is not called `project`, which AWS accounts commonly use for cost allocation, and a
  `project` key is read as no tag at all. Whoever may write the store's prefix may set the tag, and
  can already read every value there; which secrets belong to a project is its owner's call. Set
  it with `agent-secrets secret create|retag --project PRIV`, and remove it with `--project none`.
- **`project-channels`** is optional, and its one value is `slack`. It marks a Slack bot token,
  such as the one a deployment names for its posts, whose use a private project's owner limits to the channels
  they name: a credential that names a private project spends such a secret only behind the
  airlock, on a post to one of those channels
  ([A private project's secrets](#a-private-projects-secrets)), and every other credential is
  decided by owner and tier as before. Any other value, an empty tag and the word `none` included,
  is refused `project-channels-malformed`, so the secret goes to nobody rather than out with no
  limit. Set it with `agent-secrets secret create|retag --project-channels slack`, and remove it
  with `--project-channels none`.
- **`mint-service-account`** is written by `agent-secrets secret` beside every type, with the value
  `type-secret`, and this broker never reads it. Only the brokers from legion-envoy-v13.19.0 to
  the release before v16.0.0 read it, and refuse a type secret rather than serve its stored key.
  Every broker from v16.0.0 to the release before the `type` tag ignores it and serves a secret
  that carries `type` alone as a stored secret, so it makes no rollback past the first release
  that reads `type` safe: that release is the rollback floor.
- **`rollback-guard:project-tags`** is no tag of its own but an entry `agent-secrets secret`
  writes into the `requesters` tag, after the list it holds, beside a `dispatch-project` or
  `project-channels` tag, and takes out with the last of the two. This broker takes the entry out
  before it reads the list, so it changes nothing here, and `secret show` prints the list without
  it and a `rollback_guard: yes` line. A broker from legion-envoy-v29.23.0, the first to read
  `requesters`, up to the release before the project tags reads it as a service no deployment
  registers and refuses the secret `requesters-malformed`, rather than serve it by owner and tier
  to every session. A broker older than legion-envoy-v29.23.0 reads no `requesters` tag and serves
  the secret
  ([Rolling back past the project tags](/legion/broker/operate/#rolling-back-past-the-project-tags)).

In Secret Manager these fields are annotations rather than labels because a label's value cannot
hold an email (`@` and `.` are outside its alphabet), and the broker compares the owner with a
Dispatch login byte for byte. An annotation holds the email as it is.

People and agents write the secrets and their tags: `agent-secrets secret` creates and changes them
under whatever cloud credential its environment gives it, in both stores, and the store's IAM
decides what that credential may change
([manage a secret](/legion/broker/guides/manage-a-secret/)). The one secret the broker writes is a
person's container, which the person stores through the broker
([A person's container](#a-persons-container)).

A `requesters` list is read before owner and tier. Where a secret carries one, a session whose
person it does not name, and a pod whose service it does not name, is denied
`requester-not-listed`, whatever the table below would have given it. An entry starting `group:`
is a group, and admits a session whose person the group lists, as the broker last read it
([A group's secret](#a-groups-secret)). Of the rest, an entry holding an `@` is a
person and is matched against the session's person alone; one holding none is a service and is
matched against the service the broker verified alone. A pod acts for no person unless it is
[a person's pod](#a-persons-pod), and then it has no service. A person's session has no service,
except for a `google-session` secret: there, a session on a VM has the service that
`BROKER_VM_SERVICES` gives the VM's account, so a service entry admits everyone signed in on a VM of
that service. Each is matched only by an entry of its own sort, and a person whose login reads like
a service name matches no service entry. A secret with no list is every session's to ask for.

A `dispatch-project` tag is read next, still before owner and tier. Where the tag names a private
project, a session or pod whose credential does not name that project is denied
`project-not-named`, whatever the table below would have given it; where it names a key Dispatch
holds no project for, everyone is denied, as `project-missing` in the broker's log and as
`project-not-named` to the session, so a refusal never says whether a project exists. A secret
of a public project, or of no project, is decided by the table alone
([A private project's secrets](#a-private-projects-secrets)).

Who gets it then follows from those two tags alone:

| The secret | Its owner's own session | Any other session or pod |
| --- | --- | --- |
| A person's, `tier=agent` | Granted at once. | Sent to the owner for approval. |
| A person's, `tier=human` | Sent to the owner for approval. | Sent to the owner for approval. |
| A group's, `tier=agent` | Granted at once to a member's own session. | Sent to the group for approval: any member decides. |
| A group's, `tier=human` | Sent to the group for approval: any member decides. | Sent to the group for approval: any member decides. |
| `owner=shared`, `tier=agent` | Granted at once. | Granted at once. |
| `owner=shared`, `tier=human` | Approved by anyone who signs in to the broker. | Approved by anyone who signs in to the broker. |
| A service's, `tier=agent` | Granted at once. | Denied; no one can approve it. |

A session is its owner's own when its operator is the owner and one of two things holds: the owner
approved the machine login it enrolled under, or it is [a person's pod](#a-persons-pod) that acts
for the owner. Any other pod is not the owner's own, whether it acts for no person or for the
person its account is mapped to, so its request for the owner's agent-tier secret goes to the owner
for approval. For a group's secret, a member's own session, in that same sense, is the owner's own,
while the broker's read of the group lists that member.

Every row that sends a secret for approval needs the request to carry a reason: a request with
none is denied instead of being put to a person
([Requests and grants](#requests-and-grants)).

An owner may also be a service the broker is configured with. `BROKER_SERVICES` binds each
service's name to the Kubernetes service accounts its pods run as, one entry per account, for
example `legion-daemon=system:serviceaccount:legion:legion-worker`. A service's own sessions are the
pods that a launcher logged in as that service enrolled, and whose projected token proved one of
that service's accounts: the Legion daemon's worker pods, for `legion-daemon`. A launcher logs in
as a service with its own token, for an account `BROKER_SERVICE_LOGINS` names; the pod's own token
proving the pods' account is what makes a pod the service's. A launcher of a service that
`BROKER_SERVICE_ENROLLERS` lists with another service, as `legion-daemon=legion-worker` lists
`legion-worker` for `legion-daemon`, enrols that other service's pods too, and those pods are that
service's own sessions and not the launcher's service's
([Operate](/legion/broker/operate/#what-to-run)).

`BROKER_VM_SERVICES` binds a service to the Google service accounts its machines run as. The broker
checks the token's subject against the account's numeric ID in `BROKER_VM_UNIQUE_IDS`.
`BROKER_VM_PROJECTS` and `BROKER_VM_INSTANCES` can also restrict an account to one Compute Engine
project and numeric instance ID. An admitted machine can open a session as the account's service
and read that service's secrets.

A service's secrets go to its own sessions and to no one else. That includes a person's own
session, and a pod run under another service account even when a launcher logged in as the service
enrolled it. A service's secret is agent tier, since no person approves it: the broker refuses one
tagged `tier=human`, and one whose owner names a service it is not configured with.

One thing besides the tags changes what a session gets at once: a session's own person, its
operator, who revokes a grant the session got without asking **withholds** its secrets from that
session, even when the grant had already ended by then
(`packages/envoy/internal/cipher/requests/revoke_approver.go`, `RevokeByApprover`). Each
withheld secret is human tier to that session for as long as the session lives: every other grant
the session got it on without asking ends with the revoked one, and the session's requests for it
are sent to the owner for approval, or to anyone who signs in to the broker for a shared secret, so the
session asks before it gets the secret again. Only the session's own person withholds: anyone else
who revokes one of its grants, the person who approved it, ends that grant alone. Other sessions,
the person's own included, still get the secrets at once.

The broker reads the namespace when it starts, and refuses to start when it cannot, then again every
five minutes, a fixed time rather than a setting (`policyRefresh` in
`packages/envoy/cmd/cipherd/main.go`). A change is served at once when something asks the broker to
reread it: `POST /v1/secrets/{name}/reread`, which `agent-secrets secret` sends after each write it
makes and any caller may send right after writing a secret, and a request naming a secret the
broker does not serve yet, which makes it reread that one name before refusing it (up to ten such
rereads at once per session in each broker process, refilled one every ten seconds:
`DefaultMissRereads` in `packages/envoy/internal/cipher/requests/machine_state.go`), so a secret
created a moment ago is served on its first request. On a 1Password store, which keeps to a daily
budget of requests, that request's reread answers the broker's last good read of the vault.
It makes no call even if reloads fail and that read is older than six minutes. A secret made
since without `agent-secrets secret`, as in the 1Password app, is served from the next successful
reload ([Operate](/legion/broker/operate/#what-to-run)).

The 1Password request budget is a hard ceiling shared by all broker replicas, including Describe
requests made under an earlier or another replica's larger allowance. Metadata holds earlier
to reserve requests for value reads. At the ceiling, a reload fails before calling 1Password
and keeps the policy's last good result; an uncached value read also returns a budget error.
A value the cache can still serve makes no request and
keeps its existing freshness rule: the budget never extends the six-minute lifetime of a kept
value. Calls resume once the moving request window has room.

The reread route tells a caller what the broker now serves only when an enrolled session signs
the call. A call with no proof is answered `202` with `"accepted":true` and one fixed `reason` at
once, the same for every name, and the reread runs after that answer, so neither its answer nor
how long it takes says which secrets exist. `agent-secrets secret` signs its reread with a broker
identity the process already holds, and reads the answer; with none, or where the broker cannot
check the proof, it sends the reread unsigned all the same, and says the broker's view was not
checked.

A reread asked for over `POST /v1/secrets/{name}/reread` is the whole broker's, not one process's.
A deployment may run several broker processes against one database, and the one such a reread
reaches tells the others to read that same name again,
so a retag that narrows who may have a secret is in force everywhere within seconds rather than at
each process's own next five-minute read. The miss-path reread above is the other way round: it
stays in the process that served the request, deliberately, since fanning it out would spend every
peer a store read for a name that peer may never be asked for. One exception is worth stating: a process whose
connection to the database has dropped hears nothing while it is reconnecting, and nothing is
replayed to it when it reconnects, so until its own five-minute read it goes on serving what it
last read. That read is the backstop for everything the telling can miss.

A reread reads the one secret from
the store (on AWS, `DescribeSecret`, which shows a write at once; on Google Secret Manager,
`GetSecret`, which Google documents as eventually consistent, so a reread made right after a write
can still find the old state, usually for seconds) and serves it, or stops serving it,
as it finds it; a read of the whole namespace within a window after (five minutes on AWS Secrets
Manager, as long as its listing may lag; six hours on Google Secret Manager, the window the broker's
Google driver chooses, since Google documents its metadata as eventually consistent, usually for
minutes and possibly for a few hours, and states no maximum) reads that secret again alone, so a listing that has not caught up never undoes it (`Current.Refresh` in
`packages/envoy/internal/cipher/policy/current.go`). A reread that finds a secret as the broker
already serves it, or no secret under a name the broker was not serving, changed nothing, and is
not read again — which is the one case that
promise does not cover: a secret created and then deleted before any read served it is anchored by
nothing, so the next read of the namespace can serve it from a listing that shows the creation and
not the deletion, for as long as the listing lags after the delete, and a request for it is granted while a
grant's read of its value is refused `SECRET_NOT_IN_STORE`. A change nothing rereads, such
as a tag edited in the AWS console, takes effect within about ten minutes on AWS: at the next read
of the namespace, or the one after, since Secrets Manager's listing can lag a change by up to five
minutes. On Google Secret Manager it usually takes effect at the next read of the namespace too,
but Google states no maximum for its listing's lag, only that it may take a few hours, so a change made any other way than
`agent-secrets secret` (`gcloud`, the console) should be
followed by a reread. A read that fails (Secrets Manager or KMS out of reach) is logged when the
failures start and again when a read succeeds, and the policy from the last good read stays in
force. The broker leaves out a secret it cannot serve, logs it by name once, when it starts to
refuse it, and counts it in a metric for as long as it refuses it
([Operating the broker](/legion/broker/operate/#health-and-logs)): a missing or malformed `owner`
or `tier` tag (an email with a capital letter is malformed, and so is a `group:` owner whose rest
is no lowercase email), an unknown `type`, a `github-app`
secret whose `github-owners` names no account or holds a comma, a `requesters` list the broker
cannot read (`requesters-malformed`), an `admin` tag set to anything but `true`
(`admin-malformed`), an `admin` secret that is not human tier (`admin-tier`) or that names no
`requesters` (`admin-requesters`), an `anthropic-federation` secret that is not human tier
(`type-human-tier`), a `google-session` secret that is not agent tier (`type-agent-tier`), an
`admin`, `google-service-account`, `google-session` or `anthropic-federation` secret with no
`max-grant` or one longer than an hour (`max-grant-required`), a `google-service-account` or
`anthropic-federation` secret whose `requesters` do not name its owner once, person or group, or
that lists a service where it may not, or a `userdata` secret that names no `requesters` or names a
service among them (`requesters-not-owner`), a `scopes` list the broker cannot
read (`scopes-malformed`), a `scopes` tag on any other type (`scopes-type`), a `dispatch-project`
tag that is no project key (`project-malformed`), any `dispatch-project` tag on a broker that
cannot ask Dispatch about projects (`project-unchecked`), a `project-channels` tag set to anything
but `slack` (`project-channels-malformed`), a tag key that differs from `dispatch-project` or
`project-channels` only in case or in its separators (`project-tag-misspelled`), a malformed
`max-grant`, a name that is not in the form above, a secret encrypted with any key but the
agent-secrets key, the AWS-managed key included, a secret with no current value (created without
one, so none of its versions carries the `AWSCURRENT` label), or a type secret whose stored value
its type's minter could not mint from (`value-malformed`), which the broker finds by reading the
value once for each new version or type of the secret
([the value read](/legion/broker/operate/#the-value-read)). A request for a secret left out is
refused `UNKNOWN_SECRET` before anyone is asked to approve it, and a live grant of it releases
nothing until the broker serves the secret again.

A dotted name starts with its kind and namespace, for example `github.alice`.
If the secret has a `proxy` tag, the first label must match the kind that tag names.
For a profile, the first label must match the source's tagged kind or, if it has none, the
profile's `proxy` string. Without a tag or string naming a kind, there is no kind check.
A mismatch is `name-kind-mismatch`.

The profiles file can declare deployment namespaces in the top-level `namespaces` list beside
`kinds` and `profiles`, for example `"namespaces": ["acme", "legion"]`.
In a declared namespace a secret keeps the owner set by its tags.
In an undeclared namespace a person's email must have that namespace as its local part (before
`@`): `alice@example.com` can own `github.alice`, but `bob@example.com` cannot
(`namespace-owner-mismatch`). Shared, service and `group:` owners need a declared namespace
(`namespace-undeclared`). A profile uses its source's owner for this check. Uppercase names have
no namespace.
When rolling back to a broker that predates dotted names, remove `namespaces` and any dotted
profile entries in the same deployment change. The earlier parser refuses that input.

The profiles file (`BROKER_PROFILES_FILE`) is applied to what the store holds at every load and
reread: each profile that fits its source is served by its name, as its source's owner, value and
type with the profile's own scope, and each that does not is refused alone, logged and counted as
`profile:<NAME>`: `profile-source-missing` (its source is no secret the broker serves, or is
another profile), `profile-name-taken` (a stored secret other than its source holds its name,
which is refused by that name too, unless that stored secret carries the tag `superseded-by`
whose value is exactly the profile's source: then the profile is served by the name and the stored
secret is not, whether the broker serves the stored secret, refuses it or waits for its value, which
is how a deployment moves a name from a key the broker held to the minted tokens that replace it
and then retires the key; any other value, and no tag, leaves the profile refused),
`profile-block-mismatch` (a `github` or `google` block that does not fit the source's type,
`github-owners` or `scopes`, `github.value` of `app` on a source that is no `github-app` secret, or
a block behind a kind with no `mint` way), `profile-looser` (looser than the
source in tier, `requesters` or `maxGrant`), `profile-source-not-proxied` (a stored-token,
`google-login`, `azure-login`, `anthropic-federation` or `slack-login` source with no `proxy` tag and no `proxy`
string, refused with its source, a profile with an `allow` on a `tailscale-federation` source,
which is behind no kind, or a profile whose `github.value` is `app` behind no kind,
refused alone), one of the airlock's refusals ([The airlock](#the-airlock)), or
a tag rule its own tags over its source's break,
such as `admin-tier` for an agent-tier profile of an `admin` source.
An uppercase `github-app` secret, or a dotted one whose first label is not `github`, needs a
profile. If none names it, the broker refuses its own name with `github-app-by-name`. A
`github-installations` secret with no profile is refused `github-installations-no-profile`. A
dotted App whose first label is `github` can also be served through
[access words](#github-app-access-words).
The profile `DISPATCH_RESULTS_TOKEN`, a name and a proxy block of kind `dpop` and
nothing else, is served by a CI run's result grant and has no stored secret as its source: the
policy serves it as nothing, as every dpop profile, with or without a stored secret of its name
(`profile-minted`, no refusal), and a stored secret of its name is never released, as a value or
as a placeholder: a session's release of an earlier grant is answered `403 GRANT_NOT_LIVE`, and
a new request for it `400 UNKNOWN_SECRET`. The release's own check of a dpop binding also refuses
a stored secret's release, `403 MINTED_ONLY`, behind that policy rule. The profiles file is
refused when that profile has no proxy block, or when a profile of kind `dpop` sets a `source`,
`tier`, `requesters`, `maxGrant`, `github`, `google` or `allow` of its own.
A profile's `requesters` may name a Google group as a `requesters` tag does, and a full load reads
every group a profile names as it reads the stored secrets' groups. Against a source's list, a
group entry is matched by that same group alone: a profile that names a person in the source's
group is `profile-looser`, since the group's members change and the person's entry would not. A
profile of a secret a group owns is the group's ([A group's secret](#a-groups-secret)). An
`anthropic-federation` source's profile is behind the source's `proxy` tag, as a `github-app` or a
`google-service-account` source's is, and its type's rules hold the profile's own tags: human
tier, a `maxGrant` of an hour at most, and `requesters` that name the owner once.
A withhold covers every profile of the withheld name's source, and the source's own name, in both directions, on every live or dormant enrollment of the session: once a session's operator has withheld a source or any profile of it, the session asks for each of them as for a human-tier secret, and every grant it got one of them on without asking ends with the revoked one.
So a revoke of a read profile's grant withholds its write sibling too.
A login alias, `{"name": "OWNER_SLACK_LOGIN", "source": "SLACK_LOGIN", "loginAlias": true}`, gives a
person's own `slack-login` or `google-login` secret a second name. The alias takes its source's
value, owner, tier, `requesters` and `max-grant`, so a session gets the same answer under both
names, and the source stays served by its own name. With `"replacesSource": true` the alias takes
its source's name instead: the source is no longer served by its own name, only by the names of its
aliases. A request of the old name is refused with HTTP 403 `SERVED_ONLY_AS_PROFILES`, whose
message names the profiles of the source that are served, to ask for, or says that the load
refuses each of them, and a grant of the old name releases nothing. When the load leaves the
source no profile, as once a GitHub App of its only alias's name is stored, the old name answers
HTTP 400 `UNKNOWN_SECRET`, as an unknown name does. The old name stays unserved while the load
refuses the alias, unless a profile of that name holds it: that profile serves the name, and the
alias is refused. The release still reads the source's stored value and mints under the source's
name, so a Slack login keeps its one refresh chain. This renames a login for every caller without
moving its stored secret: stage the alias without the flag, move the callers, then set it. Setting
the flag is an edit of the alias's entry, so it ends the alias's grants once, as any edit of a
profile does; the owner's next request is decided as before. The profiles file is refused when an
alias names no other `source`, or writes `tier`, `requesters`, `maxGrant`, `github`, `google`,
`proxy` or `allow`, an empty or `null` value included, and when a profile that is no alias writes
`replacesSource`. The alias is refused `profile-block-mismatch` when its source is of another type,
no person owns it, it carries a `proxy` or `proxy-narrowed` tag, another profile holds the source's
name, or a profile of another name that is no alias uses the source.

The policy's **version** is the SHA-256 of every served secret's name, owner, tier, source, max
grant, `requesters` list, `scopes` list, `admin` mark, project, project channels and `one-live-token` account, and of the
fingerprint of each profile it serves, recorded on every request. A type secret's source names its
type, so a type change moves the version too, and so does any change to a list, to a project tag or
to a profile's entry, which ends that profile's grants. A secret with no list, no project tag and no
profile writes the same bytes into the digest that it always did, and the project tags' rollback
guard (`rollback-guard:project-tags`), which the broker takes out of the `requesters` list before it
reads it, moves nothing. Whether a project is private is Dispatch's, not the version's, so a grant
of a tagged secret is checked again on every release. The version holds no group's members either,
which change with no change to any tag, so the broker checks every grant of a group's secret again
at each release and each reuse, whatever the version ([A group's secret](#a-groups-secret)).

### GitHub App access words

For a dotted `github-app` or `github-app-kms` secret whose first label is `github`, such as `github.legion`, the
broker creates five names by appending an access word, for example `github.legion.read`. You do
not add these names to the profiles file. Each inherits the App's owner, tier, requesters and
`github-owners` accounts.
GitHub issues an installation token for one account, with the permissions below cut to what the
installation holds. Use `--target acme` to select an account when the App names more than one.
Use `--target acme/widgets` to narrow to a repository of an allowed account. A target outside the
App's accounts is refused with `TARGET_REFUSED` before minting.

| Word | GitHub permissions requested |
| --- | --- |
| `read` | `contents`, `metadata`, `pull_requests`, `issues`, `actions`, `checks`, `statuses` and `attestations` at `read` |
| `admin-read` | Everything in `read`, plus `administration`, `environments`, `secrets`, `actions_variables`, `security_events`, `packages`, `organization_administration`, `organization_self_hosted_runners` and `members` at `read` |
| `review` | Everything in `read`, with `pull_requests` and `actions` at `write` |
| `push` | Everything in `review`, with `contents` at `write` |
| `write` | Everything in `push`, plus `workflows` at `write` |

Ask for an access word or a declared profile, not the dotted App's own name.
When a caller asks for the App by name, the broker returns `403 PROFILE_REFUSED` with
`github-app-by-name` and lists the access words, if the App has them.
It does not count that refusal as an unservable secret when it serves the App through its words.
The broker also refuses a file profile that tries to take the App's own name.

A dotted name whose first label is `github`, with three or more labels and one of the five words
as its last, is reserved, even if its App is absent. The broker refuses a stored secret or a
declared profile of that name as `name-is-access-word`, and still serves the generated word if its
App allows it. An uppercase App, a dotted App whose first label is not `github`, or an App tagged
`proxy-narrowed=true` gets no words. The tag requires exactly one declared profile with an
`allow` list.

If the App's `proxy` tag names a kind, the words use that kind and the command receives a
placeholder rather than a token. If the App has no `proxy` tag, the command receives the
installation token. This also applies when the profiles file uses legacy proxy blocks instead
of kinds: those blocks apply to their declared profiles, not to generated words.

### A GitHub App's own token

A declared profile of a `github-app` source can set `"value": "app"` in its `github` block.
It must be behind the airlock. The release gives the command only a placeholder, and the broker
signs the App's JSON Web Token at the grant's first call, without calling GitHub. The private key
never enters the proxy's grant cache. This token represents the whole App and accepts neither
`github.repositories` nor `--target`. An access word never gets this token.

The proxy inserts the App token only on `GET` and `HEAD` to `api.github.com` at `/app` or a path
under `/app/`. The kind's and profile's `allow` rules still apply.
The proxy refuses other uses with `403 APP_TOKEN_REFUSED` before forwarding. This includes
`POST /app/installations/{id}/access_tokens` and paths or headers that disguise a different path or method.

The signed token expires nine minutes after signing. Its issuance time is one minute earlier
than the signing time, for a ten-minute interval between issuance and expiry.
The proxy reads a grant again when a token is within five minutes of expiry. With an `app`
profile in the grant, continued use causes another read about every four minutes and the broker
mints the grant's other GitHub tokens again too. Request an `app` profile in a grant of its own.

### A GitHub App key in Cloud KMS

A `github-app-kms` secret is a GitHub App whose private key exists only as a Cloud KMS key
version, which the broker asks to sign and never reads.
Its value names the App and that key version, and no key:
`{"app_id": "<App id>", "kms_key_version": "projects/<project>/locations/<location>/keyRings/<key ring>/cryptoKeys/<key>/cryptoKeyVersions/<number>"}`.
The value holds those two fields alone, each once and in that case.
A value that holds `private_key`, in any case, is refused `value-malformed`, and so is any other field.

Neither field is secret, so the value does not choose what Cloud KMS signs: the deployment's
`BROKER_KMS_APP_SECRETS` binds each such secret, by its name, to one key version
([Operate](/legion/broker/operate/)).
A secret the setting binds to no key version, and one whose value names another version than the
bound one, are refused `value-malformed` at a pod's first read of them, and a release of one fails
with `502 MINT_FAILED` (`class=binding`) before anything is signed.
Without the binding, anyone who may write a secret could copy the App's value into a secret of
their own and have the broker sign as the App for it.

The broker signs each App JSON Web Token with Cloud KMS's `AsymmetricSign`, over the SHA-256 digest of the token's signing input, with the key version the value names.
Each call sends the digest's CRC32C, and the broker uses the signature only where Cloud KMS says it verified that checksum, names that key version, and sends a signature that matches its own CRC32C.
The broker reaches Cloud KMS with its own Workload Identity credential at its first signature, so its service account needs `roles/cloudkms.signer` on the key, and `roles/cloudkms.publicKeyViewer` to log the key version's fingerprint (below).
A signature that Cloud KMS refuses, fails or does not give within ten seconds fails the release with `502 MINT_FAILED`, naming Cloud KMS and the key version, and nothing is sent to GitHub.
A call through the airlock's proxy that needs that signature is answered `503 GRANT_UNREADABLE`, which does not name Cloud KMS: the broker's log does.
A call Cloud KMS answered is named by its gRPC code; a Cloud KMS client the broker could not make in time is named by that cause, such as the deadline.
No other way to sign exists.

The broker keeps one signed token for each App, and reuses it for up to eight minutes, a minute inside its nine-minute expiry.
A value that names another key version discards the token at once.
When GitHub answers `401` to a reused token, the broker signs one new token and sends the call again; a `401` to that token, or to a token just signed, fails the release.

A broker pod checks a binding, an App and a key version, when the binding becomes the App's current one in that pod: at the first read of a value that names it, at the pod's first load or at a later version of the secret, it has Cloud KMS sign once and asks GitHub's `GET /app` with that token.
While the binding stays current, the pod reuses that check, and the token while it is under eight minutes old; a value that names another key version starts a new binding, which is checked again, even when it names a key version checked before, and two releases that start a binding at once can each check it.
Where GitHub answers another App than `app_id`, the pod refuses the secret `value-malformed`, naming the App GitHub answered.
Where Cloud KMS or GitHub cannot be asked, the pod logs that the value could not be read and checks again at its next load; the release checks the binding itself before its first call meanwhile.
After three such checks in a row of one binding, the pod parks its check: it checks again at most once an hour and at each new policy version for a day, then on a staged pod's load, a new policy version or a reread of the secret, once at activation, and as soon as another check of the binding passes in the pod ([The value read](/legion/broker/operate/#the-value-read)).
The check that passes logs `broker: GitHub answers the App a github-app-kms secret names for the JSON Web Token its Cloud KMS key version signs`, with the secret, the App and the key version, and its token is the one the first release carries.
Beside the release, so that the release does not wait on it, the pod then reads the key version's public key and logs one `github app kms binding` line with the same keys and `public_key_fingerprint`: `SHA256:` and a base64 SHA-256 digest, as the App's settings page shows its keys, so the key version can be matched to one of them. The line carries no key material, and a pod writes it at its boot and at each binding change.
Where Cloud KMS does not give the public key within ten seconds, the pod logs `broker: the public key of a github-app-kms secret's Cloud KMS key version could not be read, so no fingerprint names it` at WARN instead, with the key version and the error, and serves the secret all the same: `GET /app` is what proves the key version is the App's.

A `github-app-kms` source serves installation tokens as a `github-app` source does.
It serves no profile whose `github.value` is `app` (`profile-block-mismatch`), since no App JSON Web Token leaves the broker.
A broker of a release before this type refuses such a secret as `type-unknown`.

### GitHub App operations

A few reads and one write of GitHub's API take the App's own JSON Web Token and no installation token: the App itself, its installations, and its webhook's deliveries.
A service that needs them asks the broker to make them, `POST /v1/github/app-operations`, and never holds the App's key or a token signed with it.
The broker signs the token itself, with the key a `github-app` value holds, a new one for each operation, or through Cloud KMS for a `github-app-kms` one, reusing the release's token and its eight-minute reuse, and sends GitHub one fixed request for each of seven operations:

| Operation | Request to GitHub | Arguments |
| --- | --- | --- |
| `getApp` | `GET /app` | none |
| `listInstallations` | `GET /app/installations` | `page` from 1, `per_page` 1 to 100 |
| `getInstallation` | `GET /app/installations/{installation_id}` | `installation_id` from 1 |
| `getRepositoryInstallation` | `GET /repos/{owner}/{repo}/installation` | `owner` a GitHub login, `repo` a repository's name |
| `listHookDeliveries` | `GET /app/hook/deliveries` | `per_page` 1 to 100, and the `cursor` the page before named |
| `getHookDelivery` | `GET /app/hook/deliveries/{delivery_id}` | `delivery_id` from 1 |
| `redeliverHookDelivery` | `POST /app/hook/deliveries/{delivery_id}/attempts`, with no body | `delivery_id` from 1 |

The body is `{"operation": …}` and that operation's own arguments.
It names no URL, App, header, permission or payload to sign: a field the body does not declare, an argument of another operation and one out of its range are each `400 APP_OPERATION_INVALID`, before anything is signed or sent.
No operation mints an installation token, changes the App or its webhook, or answers the App's JSON Web Token.

The caller is a service listed in `BROKER_API_ACCOUNTS`, calling with its own identity token, under a name that holds the App operations: `dispatch` may make all seven, since it sweeps the webhook's failed deliveries, and `legion-daemond`, the daemons' service, the first four alone.
A listed caller under another name is `403 ACCOUNT_LACKS_POWER`, an account `BROKER_API_ACCOUNTS` does not list is `403 ACCOUNT_NOT_LISTED`, and an operation outside the caller's own is `403 APP_OPERATION_NOT_PERMITTED`.
`BROKER_GITHUB_APP_OPERATIONS` binds each caller to the stored `github-app` or `github-app-kms` secret its operations are made as and the App id that secret must name, as `dispatch=WIDGETS_APP:123456`; the request never chooses either, and a value rewritten to name another App, or a `github-app-kms` value naming a key version `BROKER_KMS_APP_SECRETS` does not bind to that secret, makes no operation (`503 APP_BINDING_MISMATCH`), before the operation's token is signed or anything is sent.
`BROKER_GITHUB_APP_REPOSITORIES` holds an account to the repositories its operations may name, as `system:serviceaccount:legion-acme:legion-daemon=acme/widgets,acme/*`: `getRepositoryInstallation` for a repository outside the list is `403 APP_REPOSITORY_NOT_PERMITTED`, before anything is signed.
It is the account's and not the caller name's, because every project's daemon calls as `legion-daemond` and each may name only its own project's repositories; an account it names no list for keeps its operations unscoped.

The answer is GitHub's: its status, its body and the headers a caller pages and waits by (`Content-Type`, `Link`, `Retry-After`, every `X-RateLimit-*` and `X-GitHub-Request-Id`), marked `Cipher-Upstream: github`.
A `404` or a rate-limited `403` of GitHub's is such an answer, counted served, and the broker adds nothing to its body.
Every failure of the broker's own is its refusal, with its code and no `Cipher-Upstream`: a caller with no binding, a binding the policy cannot make, no token because Cloud KMS signed none (`503 KMS_UNAVAILABLE`: no other key signs in its place, and the operation was not sent), no token for another cause (`502 APP_JWT_UNSIGNED`: the key signed none, or GitHub's `GET /app` did not answer the check of a new binding, and the operation was not sent), a request GitHub gave no answer to (`502 UPSTREAM_UNAVAILABLE`, which GitHub may or may not have acted on), and an answer that did not arrive whole or passed 4 MiB (`502 GITHUB_ANSWER_INCOMPLETE`); each names how the call failed and never quotes what GitHub sent.
The broker follows no redirect and sends each request once; where GitHub answers `401` to a token Cloud KMS signed earlier, a read is sent once more with a new token, or answered GitHub's `401` where no new token can be signed, and a redelivery is not sent again, so the next operation signs a new one.
The Envoy module's `cipherappops` package is a Go client of the route, for a caller outside the broker.

### A private project's secrets

A Dispatch project can be private: only its own people, and the agents working for them on it, see
it. A secret whose `dispatch-project` tag names a private project goes only to a **credential that
names that project** and whose person may still see it:

- A **session** names its projects when it enrols. The helper sends the list
  `AGENT_SECRETS_PROJECTS` holds (project keys separated by spaces, `PRIV CORE`), or
  `agent-secrets register --projects`, and the broker takes it only when Dispatch says the session's
  person may see every project on it. A restricted member's machine login and pod enrol nothing,
  whatever they name (`403 RESTRICTED_MEMBER_ENROLLS_NOTHING`); only a session under their
  sign-in must name at least one. A session naming none enrols as before. The list is fixed for
  the session's life: start a new session to name another, and `agent-secrets self` prints it as a
  `projects:` line.
- A **pod** names no list of its own: its project is the one its operator's entry in
  `BROKER_EXCHANGE_ACCOUNTS` maps its service account to, for that entry's person, while that entry
  names the issuer whose token enrolled the pod. The same account name in another cluster is another
  ServiceAccount, so a pod enrolled with a token of an issuer its entry does not name names no
  project. A machine's own session likewise names the one `BROKER_VM_EXCHANGE_ACCOUNTS` maps its
  fleet's Google account to.
  A [person's pod](#a-persons-pod) acts for its person, so it names its list as that person's
  session does.
- A **job's pod** or a **job's machine**, whose account a job entry lists
  (`BROKER_EXCHANGE_JOB_ACCOUNTS`, `BROKER_VM_EXCHANGE_JOB_ACCOUNTS`), names that entry's list and
  no person, a job's pod only while its entry names the issuer whose token enrolled the pod, as for
  a pod of `BROKER_EXCHANGE_ACCOUNTS`. A credential of no person sees no private project, so it is
  denied every private project's secret `project-not-named`, a project of its own list included,
  with no question to Dispatch about a person. Where its list names a private project, it gets a
  `project-channels` secret only behind the airlock and on no channel (below); a list of public
  projects alone leaves that secret unlimited.

Every other credential is denied the secret `project-not-named`: a session naming another project
or none, a person on the project's access list whose session does not name it, and a pod whose
entry maps another project. The denial names no project, so `agent-secrets` says to start the
session with `AGENT_SECRETS_PROJECTS` naming it. A tag naming a key Dispatch holds no project for is
denied to everyone, with the same words.

A profile of a tagged secret carries its source's `dispatch-project` and `project-channels` tags
whatever its own name, so everything this section says of the secret holds for each of its
profiles: a profile never reaches a credential its source would be refused to.

Whether a project is private, and who may see it, is Dispatch's, so the broker asks Dispatch before
it decides a request, a release or an approval of a tagged secret, and never while it holds a
database lock. It keeps an answer for 30 seconds, and decides nothing on an answer older than that:
it asks one question at a time, so when the later questions take long enough for an earlier answer
to pass 30 seconds before the decision, it asks every question again, and a decision whose answers
pass 30 seconds a second time is refused as though Dispatch could not be reached. Within the 30
seconds, an answer that lets a person in no longer counts once Dispatch has told the broker that the
person lost a project or became a limited member, or that the project turned private: every copy of
the broker then asks Dispatch again. When that happens while the broker decides, it decides once more,
and when it happens a second time, it refuses as though Dispatch could not be reached. A live grant of
a tagged secret is checked again on every release: once the project turns private and the session
does not name it, or its person leaves the access list, the grant ends for good, and making the
project public again does not bring it back. A release can wait for its mint or for the database. One
that took more than five seconds is checked again before it answers, and the broker then asks
Dispatch again whether the person is held. If that check refuses it, no value leaves the broker, and
what was minted is given back. The airlock is held to the same rule: each
request of such a grant is refused, whatever values a pod still holds of it, and a call that is open
ends within ten seconds of the loss.
While Dispatch cannot be reached, or answers a project's visibility as neither `public` nor
`private`, a tagged secret is neither granted nor released (`503 PROJECT_ACCESS_UNAVAILABLE`) and
its grants stay live; a secret with no tag is served as before. A broker with no
`BROKER_PROJECT_ACCESS_URL` asks Dispatch nothing about projects.

A secret tagged `project-channels` is limited by the projects the credential names, whatever
project the secret itself belongs to. A credential that names a private project, whether or not
its person can still see it, gets the secret only behind the airlock, and is denied it
`project-channels-need-airlock` where it is not behind a kind of the airlock. The proxy then carries only
`POST /api/chat.postMessage` with `channel`, `thread_ts` and `text`, to a channel id that the owner
of every private project the credential names has listed in Dispatch, and refuses every other call
`CHANNEL_NOT_ALLOWED` without calling Slack. The credential has no channel at all when an owner
listed none, when its projects share none, when its person can no longer see one of them, or when
Dispatch's answer carries no list. A loss of access limits the secret's next request at once, and
ends an open call that it no longer allows within ten seconds: when the credential's person loses a
project or becomes a limited member, and when a project turns private. An owner's own change of the
list reaches the proxy within 30 seconds.

`LEGION_SLACK_BOT_TOKEN`, the Legion Slack app's bot token, posts only in Slack channels: Legion
never sends a person a direct message. Behind the airlock, every grant of it, by its own name or as
a profile of it under any name, is held to that whoever's grant it is and whatever projects its
credential names. Slack takes a call's method from an argument as well as from its path, and reads
argument names it does not know as ones it knows, so the proxy carries a short list of exact calls
and refuses every other `403 DIRECT_MESSAGE_REFUSED`, without calling Slack, with a message that
names what is carried:

- on `slack.com`, a `GET` or a `POST` of `/api/auth.test`, `/api/conversations.history`,
  `/api/conversations.info`, `/api/conversations.replies`, `/api/files.info` or `/api/users.info`,
  whose arguments, in the query and in a JSON or form body, are each one Slack documents for that
  method, `token` and `method` never among them;
- on `slack.com`, `POST /api/chat.postMessage` with no query and a JSON or form body read as a
  private project's post is read, carrying `channel`, `thread_ts`, `text`, `blocks`,
  `attachments`, `mrkdwn`, `unfurl_links`, `unfurl_media` and `reply_broadcast` alone, whose
  `channel` is an id starting with `C`;
- a `GET` on `files.slack.com`, a file's download.

Before a post that carries the grant's placeholder goes, the proxy checks its channel by Slack's
`conversations.info`, asked with the grant's real token, and refuses the post when Slack
calls the conversation a direct message or a group direct message (`is_im` or `is_mpim`), or when
its answer cannot be read: Slack says only those fields, and not an id's prefix, tell a group direct
message from a channel, and a group direct message may have a `C` id. An answer that named a channel
serves that token's posts to that channel for ten minutes. A grant a `project-channels` limit holds
is asked about too, so a group direct message an owner listed by its `C` id posts nothing, and that
limit still applies beside this rule.

A request of a private project is the project's own: one for a secret of the project, one from a
credential that names the project (the list above), or one whose reason names one of the
project's issues. A person who may not see the project does not find it in any list, cannot open
its page, and cannot decide it ([Approve a request](/legion/broker/guides/approve-a-request/)). To
tell, a broker with `BROKER_PROJECT_ACCESS_URL` asks Dispatch, for the person reading, about each
project a request touches, the project of each issue key its reason names included, even in a
deployment that tags nothing: the reason `INFRA-12: rotate the deploy key` costs one read of
`INFRA` for that person, kept for up to 30 seconds, and `SHA-256` in a reason reads as a key too. Such a
broker refuses a new request whose reason names the issue keys of more than 16 projects when it
is made (`400 REQUEST_INVALID`, naming the bound), so the reads one request costs are bounded; a
broker without `BROKER_PROJECT_ACCESS_URL` reads no reason's projects and takes any reason. A
request made before that rule, or by a broker without the setting, whose reason names more is
read whole: each project its keys name is asked, at most 80 in a reason of 400 characters, and a
private one among them hides it as any other does. A request's projects are asked 16 at a time,
and a list asks each project once for each person however many of its requests name it, even
when the request that asked first is hidden by another of its projects before the answer comes,
so a reason of 80 projects costs a list five rounds of questions: half a second while Dispatch
takes 100 ms an answer, inside the 5 seconds Dispatch waits for the list. The broker keeps at most
4,096 answers at once and keeps no new one past that, so many people reading many such requests
can leave their answers unkept, and each of their lists then asks again.
While Dispatch cannot answer, a request it must ask about is left out of the pending list.
A grant it must ask about is left out of the grant list of each member who would list it through its approver group, while the grant's named approver and its session's operator still list it and may end it whatever project it touches.
Each row left out has a line in the broker's log naming its record.
Such a request's page answers 503 and shows only its record id, and an approval of it decides nothing.
A list gives the requests it must ask Dispatch about at most 3 seconds from the
moment it reads them, inside the 5 seconds Dispatch waits for it, and reads up to 64 of the
requests waiting on its reader, and of its grants, at once, asking Dispatch at most 16 questions
at once: a request whose answers have not come by then is left out of that list and logged the
same way. A request waiting on a question another request asked takes none of those 16, so a
project Dispatch is slow to answer, or never answers, costs a list only the requests that name
it, unless they are the first 64 waiting on its reader that it reads. A request waiting on such a
project keeps its place until the 3 seconds have run out, so the requests after those 64 start
only then, and each is listed only where it asks Dispatch nothing or the broker already holds
every answer it needs. While the pending list reads the requests that name someone else as
responsible, for at most 2 seconds, those reads take one of the 64 places between them, so for
that long 63 of the requests waiting on its reader are read at once; a request behind 63 such
requests starts when those reads end, inside the 3 seconds. A read of a request that fails in
the broker itself leaves that request out in the same way, with an error line naming it, and the
list goes on. Every other request is listed and decided
as before. A decision reads the projects of both credentials a request has had:
the one that asked, which the lists and the page read, and the one it hangs off now, which a
session that moved to another box makes it; a person either would hide it from does not decide
it. The model judge grants no private project's request
([the model judge](#the-model-judge)): its check leaves such a request to a person, and its
approval asks Dispatch again, afresh and not from the 30 seconds of answers the broker keeps,
before it is written, so a project that turned private while the judge was reading, or a session
that took the request over and names a private project, leaves the request to a person. Its
refusal reads no project rule, so a refusal stands whatever project the request belongs to; it
asks Dispatch only the states of the projects its keys are tagged with and, for a refusal a check
of the run made, what kind of member the session's person is, and the checks that lead to it read
Dispatch as every check does. A signed-out sign-in names no
approver to the provider for any record, since the page reads no record before a person signs in,
and a record the person may not see answers as an id no record has before any sign-in starts,
**Sign in as someone else** (`?switch=1`) included.

### A person's pod

A deployment can let a Kubernetes pod work for one person on the terms of that person's dev box:
`BROKER_POD_OPERATORS` maps the pod's ServiceAccount to the person
([Operate](/legion/broker/operate/#what-to-run)). Each such account logs in under a login service
of its own, which `BROKER_SERVICE_LOGINS` names and no `BROKER_SERVICES` or `BROKER_VM_SERVICES`
entry names. The pod enrolls itself with `agent-secrets enroll --pod --service <its login service>`.
The login it makes with its own projected token carries the person as its operator, and so does
its enrollment (`machine.Service.TokenLogin`, `enroll.Service.PersonPodLogin`). A token of the account
that is bound to no pod, such as one `kubectl create token` mints, logs in for no person and
enrolls nothing.

A deployment can also serve people's pods with no setting that names any person or account
([Operate](/legion/broker/operate/#what-to-run)). Their pods run in role namespaces of one cluster,
such as `engineering` and `research`, each pod as its namespace's one ServiceAccount,
`agent-session`, and each carries its person on the label `agent-session/owner`: the part of the
person's email before its @, in `BROKER_PERSON_DOMAIN`. `BROKER_PERSON_ROSTER_GROUPS` names each
role namespace with the Google group whose members are that role's people. A pod of such a
namespace that runs as its `agent-session` account, which no setting names, logs in under the one
login service `person`, which no setting names either, and enrolls with `agent-secrets enroll
--pod` and no `--service`; any other account of the namespace is no person's pod's. At its login
the broker asks the cluster's API
server whether it still accepts the pod's token, so a deleted pod's token stops working, and reads
the pod the token is bound to: the person its owner label names, whom the namespace's roster group
must list, is the login's operator. Its enrollment and each renewal ask the cluster again, and each
signed call of the pod and each decision about its requests ask the roster again, so once the
roster drops the person the pod acts for nobody until the roster lists them again. Its session is
named for the pod's UID, `pod/<UID>`, never for its name, which whoever creates the pod chooses: no
other pod, of any person, holds that session, though every person's pod of the namespace runs as
one account. Its grants are bound to the UID, so a replacement pod is a new session and asks the
person again for each human-tier secret. The exception is a pod whose cluster proves the session it
runs: in a namespace `BROKER_PERSON_POD_ATTESTED_AFTER` names, a pod created after that namespace's
cutoff, whose one controller is a live Sandbox on which the session watch recorded an Oh My Pi
session id (`agent-session/recorded-omp-session`), enrolls under that session id, and its grants
follow its person, as the person's own session's grants do. So a session the person moved from a
dev box into a pod, and a replacement pod of the same Sandbox, take the live grants the session
holds, with no second approval. The pod states no session itself. The broker reads the record when
the pod enrolls, waits for the cluster where it cannot read the Sandbox (`503 CLUSTER_UNAVAILABLE`),
and never renames an enrollment, so a pod that enrolled before the watch recorded its Sandbox keeps
its `pod/<UID>` name until a new enrollment of it is made. A dev box session naming that session
takes nothing from a pod of it whose enrollment is still live. A token of another cluster, or one
bound to no pod, is no person's.

Such a pod is its person's own session in the table above. The person's agent-tier secrets are
granted to it at once, the person's human-tier secrets go to the person for approval, and another
person's secrets go to their owner. A `requesters` list that names the person admits the pod too.
Its request for a shared human-tier secret waits in the person's Inbox, as a request of the
person's box does. No service entry admits it, since its login service is no service the
deployment registers, and it gets no service's secret.

Such a pod names its Dispatch projects as its person's session does
([a private project's secrets](#a-private-projects-secrets)): `agent-secrets enroll --pod` sends
the list `AGENT_SECRETS_PROJECTS` holds, or `--projects` over it, and the broker takes it only when
Dispatch says the person may see every project on it. That list, and not the project of any
`BROKER_EXCHANGE_ACCOUNTS` entry of its account, is what the pod names for a private project's
secret, and each release asks Dispatch again whether the person still sees the project. So the pod
gets no secret that its person's own session naming the same list would not get. A restricted
member's pod enrolls nothing, naming projects or not, as that member's machine login enrolls
nothing: `403 RESTRICTED_MEMBER_ENROLLS_NOTHING`. A pod naming a project its person may not see,
or one Dispatch does not hold, is refused `403 PROJECT_NOT_VISIBLE`, with the same words for both.
While Dispatch cannot say what kind of member the person is, the pod enrolls nothing
(`503 MEMBER_KIND_UNCHECKABLE`), but for a person Dispatch last answered a full member, whose
kept kind the broker serves while Dispatch does not answer; on a broker with no
`BROKER_PROJECT_ACCESS_URL`, a pod naming a project is refused `503 PROJECTS_UNCHECKED` and
nothing is enrolled, and a pod naming none enrolls
as the person's session does. Only a person's pod names projects: any other pod naming one is
refused `400 PROJECTS_NEED_A_PERSON`.

Such a pod also trades its projected token at the token exchange for a Dispatch token that acts as
its person, the token the person's own machine login gets on a dev box: the project scope `person`,
the public projects among those its trade names ([Machine login](#machine-login)), and the session its
trade names, such as the agent's own session id. The exchange asks the cluster and the roster as the
login does, through the one decision of whom the pod acts for, so a deleted pod's token and a
person the roster drops trade for nothing. The broker holds that session name for the person, as it
holds the names of the person's machine logins, so the trade needs no pod-session registration.
Envoy reads the token as the person's own (`person:<email>`), as it reads the person's dev box
token, so a session moved from the person's box into a pod, or between the person's pods, keeps its
Dispatch name, the listener's message handover and its replies. A restricted member's pod gets no
such token, and while Dispatch cannot say what kind of member the person is, or the cluster cannot
be asked, the trade is refused `temporarily_unavailable`. The token records no credential creation
time. Dispatch takes it as the person's agent and not as the person: it refuses the token the
answer, the approval, the decline and the hand-on to another person of that person's ask, and the
close of another session's approval request, `403 PERSON_POD_TOKEN`, since each is the person's
own decision, and the person makes it from their own box.

The pod's login enrolls that pod alone, and the pod states no session name. It takes over
a session of the person only where the cluster proves that the pod runs that session
(`BROKER_PERSON_POD_ATTESTED_AFTER`). The routes that list and revoke the person's machine logins and
grants refuse the login `PERSON_POD_LOGIN`, so the pod lists and revokes none of them. The routes a
service calls as itself refuse the pod's account `PERSON_ACCOUNT`. Dispatch's machine-login page
lists the login to the person alone, and only that person and the broker's operator may revoke
it, also while a roster refuses them. The pod logs in again with its own token under a new credential, so a revoke ends
what the login enrolled and does not keep the pod out.

The broker reads `BROKER_POD_OPERATORS` at each decision about a pod it maps, not only when the pod
enrolled (`requests.Machine.requester`). When the deployment takes the account out of the setting,
or maps it to another person, the pod's enrollment acts for no person from its next call. A grant
the pod got at once because it was the person stops releasing and is not reused, a grant a person
approved still releases, and a grant of a secret whose `requesters` names the person ends for good.
It also names no list of its own from then on, only its account's `BROKER_EXCHANGE_ACCOUNTS`
project while that entry names the issuer the pod enrolled under, as any pod of no person does, so
a grant of a private project's secret that its list named ends for good at its next release.
The enrollment's own record keeps the person it was made for, so the grant log names them.
Their **Live grants** lists a grant of the pod only where its recorded approver is that person or a group the broker lists them in, and names no operator on it, since the pod no longer acts for them.
They end a grant of the pod only as its approver, as a member of its approver group, or, where its approver is `anyone`, as any full member who may see it may, and their revoke withholds nothing from the pod.
A grant the policy gave the pod without asking names no approver, and the pod acts for no person, so that grant is on no person's list, as a service's pod's grant is: revoking the pod's login ends it.
A grant of a private project they are not on, which the pod may now get through its exchange entry, is hidden from them as from anyone outside the project, unless it names them as its approver.
The person it was made for still decides
whether it gets anything at all: a broker with `BROKER_PROJECT_ACCESS_URL` asks Dispatch about that
person at each request, approval, release and airlock connection of the pod, so the pod of a person
Dispatch calls a restricted member is denied every secret `restricted-member` after the change as
before it, and the pod's requests and releases are refused `503 MEMBER_KIND_UNCHECKABLE` while
Dispatch cannot say what kind of member that person is and the broker last kept them as no full
member.
[Operate](/legion/broker/operate/#what-to-run) says what else a removal or a move does.

### A person's container

A deployment can let each person store their own credentials without any grant on the store:
`BROKER_PERSON_CONTAINERS` declares the kinds of container, and `BROKER_PERSON_DOMAIN` the domain
whose people own them ([Operate](/legion/broker/operate/#what-to-run)). A container is named
`<kind>.<the part of the person's email before its @>`, such as `githubtoken.ada` for
`ada@example.com`, and each kind says its type (a stored value, `github-app` or `google-login`),
the tiers a person may store it at, and, for a `google-login` kind, the scopes each login of it is
consented for, which the broker holds each minted token to (the `scopes` tag above).

The person runs `agent-secrets container set <kind>.<you>` from their own shell, outside every
agent session, under their machine's login (`PUT /v1/operator/containers/{name}`, a launcher proof
the machine's helper signs). The broker writes the container with its own store credential, the
person as its owner, the kind as its `proxy` tag, the kind's type and lists, and the tier the
person chose, or adds the value to the person's container where there is one, and serves it at
once. It refuses a person's pod login (`PERSON_POD_LOGIN`) and a service's login, a kind it does
not declare, a tier the kind does not offer, a value the kind's type cannot be minted from, and,
as `NOT_YOUR_CONTAINER`, another person's container, a person of another domain and a namespace
the profiles file declares. It takes no secret over: a secret of the name that another owns, or of
another type, is refused `CONTAINER_HELD`. No answer quotes the value.

A container goes behind its kind, so each container kind is also a kind of the profiles file, a
word of the letters a to z, and the broker refuses to start on a container kind the file does not
declare, or on a store it does not write (only Google Secret Manager and the memory store are).

### A person's user data

A deployment can give each person a prefix of their own in one Cloud Storage bucket, with no grant
to any person: a `userdata` secret. Its stored value names a Google service account, the bucket
and the domain whose people it serves,
`{"service_account": "<id>@<project>.iam.gserviceaccount.com", "bucket": "<bucket>", "domain": "<domain>"}`,
and `BROKER_SERVICE_ACCOUNT_SECRETS` binds the secret to that same account. The account holds the
objects of every person's prefix, `users/<email>/`; the deployment grants it nothing more.

The broker mints the account's access token, as for a `google-service-account` secret, and trades
it at Google's Security Token Service for a token with a Credential Access Boundary. The boundary
makes `roles/storage.objectUser` available on the bucket only where the
object's name starts with `users/<email>/`, or where a list names that prefix. `<email>` is the
address of the person the releasing session acts for, in lower case, and never a value the session
sends. So the token reads, writes, lists and deletes that person's objects and no other person's,
and a list with no prefix is refused. The token's lifetime is counted from before the exchange, not
from the answer, and its recorded expiry is no later than the account token's end or one hour, even
when an expiry field is absent. The exchange follows no redirect: its request carries the account's
token, which must reach no other endpoint.

The broker refuses the release, before any call to Google, of a session that acts for no person,
such as a service's pod or a machine's own session, and of a person whose address is not of the
value's domain or holds a character other than lowercase letters, digits, `.`, `_` and `-` before
its `@`. A `userdata` secret names its `requesters`, and no service among them, so who may hold a
prefix is a decision of the secret's writer. A list that names a group admits each member's own
sessions, and each gets their own prefix.

### A group's secret

A secret's owner may be a Google group, written `group:` and the group's lowercase email, and so
may an entry of its `requesters`. Each member of an owner group stands where the one owner of a
person's secret stands: a member's own session gets the group's agent-tier secret at once (a
restricted member's session gets none of the group's secrets, as it gets no other secret:
[Machine login](#machine-login)); every other request for it, and every request for its
human-tier secret, waits for the group's approval, which any member gives on the broker's page,
and any member dismisses once it expires; and a member the group's last good read listed,
however old that read is, lists and revokes the grants a member or the model judge approved
([Approvals](#approvals)). A member Dispatch calls a restricted member is none of that, and
decides, lists, revokes and dismisses nothing of the group's ([Machine login](#machine-login)).
A member may approve a request their own session made, as a sole owner may approve their own: a
group owner is not a second person, and no rule asks for one. A `requesters` entry naming a
group admits a session whose person is a member. A list, revoke or dismissal that names the
group itself as its approver, rather than a member, is refused
`400 APPROVER_IS_GROUP`.

A group-owned Google service-account secret can list registered services in `requesters` beside its own group.
A listed service can request an agent-tier secret and get an automatic grant.
A human-tier request waits for a member of the group to approve it.
When the account has `one-live-token=true`, requests from listed services also need a fresh read of the owner group.

The broker reads who is a member from Google Workspace, with the Directory API's `members.list`,
the members of nested groups included (`packages/envoy/internal/cipher/groups`). It reads a group
as soon as the five-minute read of the namespace names one it has not read yet, a group whose first
read failed included, and every group a served secret names once an hour after that; a broker that
starts waits up to 15 seconds for its first reads before it serves. A reread of one secret, such as
the one `agent-secrets secret` asks for after a write, names no group, so a `retag` that names a
group no served secret named before admits nobody until the next five-minute read has named it and
its first read of the group has finished. A read that fails keeps the members of the last one that
succeeded. A group whose last good read is more than 2 hours old, or that was never read, admits
nobody: no member's session gets its agent-tier secret at once, no member may decide its requests,
no Inbox lists them, and its `requesters` entry admits no session. The broker reads as a reader
account the deployment names (`BROKER_DIRECTORY_ACCOUNT`); with none, it reads no group, and every
group admits nobody ([Operate](/legion/broker/operate/#what-to-run)).

A sync outside the broker may also send it every group's members, the whole set at once, at
`PUT /v1/groups`, as the caller `BROKER_API_ACCOUNTS` names `group-sync`
([Operate](/legion/broker/operate/#what-to-run)). The broker keeps that set in its database
(`groups.Directory` in `packages/envoy/internal/cipher/groups`). Each broker process loads the set
at start, follows every write and exports the set's age, but no decision reads it yet: everything
this section says of who is a member is still the Workspace read above.

Who is a member is no part of the policy's version, so the broker checks every grant of a group's
secret again at each release and at each reuse, whatever the version, as it checks every grant of
a secret with a `requesters` list (`anyGroupOwned` in
`packages/envoy/internal/cipher/requests/machine_state.go`). A grant the session got at once stops
releasing (`GRANT_NOT_LIVE`) once the group no longer admits the session's person, a stale group
included, and is not revoked. A grant of a secret whose `requesters` names the group ends for good
once a read of the group, two hours old or newer, no longer lists the session's person, as it does
once the list drops a person. While the group is stale or was never read, the list cannot say who
is on it: a new request it decides is denied `requester-group-unread`, and an approval of a pending
request is refused and leaves it pending. A live grant is paused, not revoked: its release, a
request that would reuse it, and the airlock (at each connection for a secret with a requester
role, at its next read of the grant's values otherwise) answer `503 ROSTER_UNAVAILABLE`, naming the
secret and the group; the airlock ends none of the grant's open calls, and the grant releases again
once a read lists the person. A fresh read that drops the person for another secret of the same
grant still ends it, and the airlock then ends its open calls at its next read of the grant's
values. A grant a member approved rests on that
member, and releases only while the group admits the member who decided it, whoever owns the
secret now. Where the group is stale or was never read, its release is refused as a lapsed grant
(`GRANT_NOT_LIVE`); where the group was read in the last 2 hours and does not list that member, its
approval chain is broken (`GRANT_CHAIN_INVALID`; [The audit record](#the-audit-record)). Each of the
two writes the log line `group approval lapsed`, naming the grant, the decider and the group
([Health and logs](/legion/broker/operate/#health-and-logs)). A member the group's last good read
listed may still revoke the group's grants while it is stale, since a revoke only takes power away.

A group gives the power to decide to whoever may change its members in Google Workspace: a person
added to an owner group may approve its requests from the broker's next read of the group, within
the hour, with no change to the secret's tags.

## Requests and grants

A session asks for one or more secrets by name in a **request**, signed with its key and carrying a
reason of at most 400 characters; a request that reaches a person must carry one.

A reason must not hold a credential. Before the broker stores, shows or acts on a new request, it
runs the broker's credential detector over the reason
(`packages/envoy/internal/cipher/reasoncheck`). When the detector finds something that looks like a
token, a key, a password or a private key, the broker refuses the request with `400
REASON_HOLDS_CREDENTIAL` and this fixed message:
`the reason holds something that looks like a credential; remove it and send the request again`.
The broker stores nothing of the refused request: no request, record, grant or audit row, not the
request object's `jti`, and no notification. On `POST /v1/requests`, session authentication has
already recorded the `jti` of the call's `Proof` header, as it does on every session call, before
the broker reads the reason; that row holds nothing of the reason. The answer, its refusal line and
the logs hold no part of the reason, nor its length or the position of the match. Remove the
credential and send a new request; a reason the detector finds nothing in goes on as before.

The detector is the one a grant release masks the command it records with, and the check keeps it
as it is, so a harmless example can be refused too and may need rewording. The detector reads the
value of curl's `-b` or `--cookie` as a cookie, so a reason that holds
`curl -b cookies.txt https://app.example/api` is refused: leave the option out. It reads the value
after `Authorization:` as a credential, so an approval cited as `Authorization: dispatch://…` is
refused: cite the approval in prose, such as `approved in dispatch://…`.

The check covers every new request object: a session's request
(`POST /v1/requests`, with `fresh_grant`, `replaces` or `github_app`, and one a live grant answers),
a person's machine login and Dispatch sign-in (`POST /v1/oauth/device_authorization`, refused
`invalid_request` with the same code and message), and a service's token login
(`POST /v1/launcher-credentials/token`). A launcher signs an empty reason, which passes. Requests
stored before the check keep their rows as they are.

The broker evaluates every name
(`packages/envoy/internal/cipher/requests/machine_state.go`):

- A name the policy does not serve, even after the reread above, refuses the whole request with
  `UNKNOWN_SECRET`, and nothing is recorded. A secret `agent-secrets secret create` made and has not
  yet filled, in the ten minutes it waits for its value, refuses the request with `PENDING_VALUE`
  instead, which is not final: ask again once its owner has stored the value. A source asked for
  by its own name while a profile of another name serves it in its place (any profile but a login
  alias, or a login alias with `replacesSource`) refuses the request with `403`
  `SERVED_ONLY_AS_PROFILES`, naming the profiles of it the broker serves, to ask for instead, or,
  where the broker refuses each of them, saying so and naming them. A refused profile, a dotted
  App served through access words, or an App with no profile or words returns `403 PROFILE_REFUSED`
  with the reason and its detail (`github-app-by-name` for those Apps).
- A name the policy denies denies the whole request; nothing is ever half-granted. Only a service's
  secret, asked for by anyone but that service, is denied.
- A request that reaches a person needs a reason. Where a name's answer would be an approval —
  a human-tier secret, a secret the session's operator withheld from it, or a person's
  `tier=agent` secret another session asked for — and the request's reason is empty once its
  spaces are trimmed, that name is denied instead, and one such name denies the whole request.
  The session reads `<NAME>: a reason is necessary; ask again with --reason` after
  `was denied: `, and the command exits 77. A request every name of which is granted at once
  reaches nobody, so it needs no reason, and a machine login, which is always signed with an
  empty reason, never passes this way.
- On a broker that signs nobody in, `BROKER_SIGNIN=off`
  ([Operate](/legion/broker/operate/#a-broker-that-signs-nobody-in)), nobody could approve such a
  name, so it is denied at once, with a reason or without one, and one such name denies the whole
  request: the session reads `<NAME>: a person must approve it, and this broker signs nobody in
  (BROKER_SIGNIN=off)` after `was denied: `, and the command exits 77. What the policy grants at
  once is granted there as everywhere.
- Names that need approval must all need the same approver, else the request is refused
  `MIXED_APPROVERS`; request them separately.
- A **type secret** has `type=github-app`, `type=github-app-kms`, `type=github-installations`,
  `type=google-login`, `type=azure-login`, `type=google-service-account`, `type=google-session`,
  `type=anthropic-federation`, `type=tailscale-federation`, `type=slack-login` or `type=userdata`,
  and a current stored value.
  For `slack-login`, the stored value seeds a refresh chain with a client ID, Slack OAuth token endpoint and refresh token.
  The broker stores the rotating pair encrypted with `BROKER_SLACK_CHAIN_KMS_KEY` and releases only the access token.
  If Slack may have accepted a refresh but the broker cannot use the reply, the broker requires a new sign-in instead of sending that refresh token again.
  A definite rate-limit refusal, including HTTP `429`, leaves the chain available for a later mint.
  A GitHub App value holds an App
  identifier and private key, or, for `github-app-kms`, an App identifier and a Cloud KMS key
  version ([A GitHub App key in Cloud KMS](#a-github-app-key-in-cloud-kms)).
  An [access word](#github-app-access-words) or a declared profile supplies installation tokens.
  To use a `github-app` App's own JSON Web Token, ask for a [profile with `value: app`](#a-github-apps-own-token); a `github-app-kms` App's never leaves the broker.
  An installation-token release holds one token for each account in effect: the profile's
  `github.accounts` or the request's target. The profile's repositories or the target narrow
  those tokens. The release is a JSON object of installations, or that one account's bare token
  for a profile whose `github.value` is `token`. A profile that lists `github.repositories` names, in them, a
  repository of every account it lists: the profiles file, at the boot and in `profiles check`,
  refuses an account that no repository is of, since the broker would never mint for it.
  The broker asks GitHub for the profile's permissions cut to what
  each installation holds, as its list of installations gives them: a permission the installation
  holds none of is left out, and one it holds at a lower level is asked for at that level. A GitHub
  profile names `metadata: read`, which GitHub grants with every installation token: the broker
  refuses a token holding a permission its request did not name, so the profiles file, at the boot
  and in `profiles check`, refuses a `github` block whose `permissions` leave `metadata` out or name
  it at any level but `read`. The values answer names each entry the cut left out
  (`github_left_out`), the broker logs one line for each, and `agent-secrets` writes one line on
  stderr for each account that names them. A cut that leaves no permission but
  `metadata`, of a profile that names more, refuses the release with no request to GitHub
  (`422 PROFILE_MINT_REFUSED`): every installation GitHub lists holds `metadata`, so that token
  would do nothing the profile is for, and GitHub gives every permission the installation holds
  to a request that names none. So does a `value: token` profile whose account the App has more
  than one installation on (logins that differ only in case), since a token minted for each would
  leave all but one live with nobody holding it. GitHub's own `422`, such as for a repository the
  installation does not reach, refuses it the same way. The release of a profile behind the airlock
  asks GitHub for no token, so there that `422` refuses the grant's first call instead
  (`403 PROFILE_MINT_REFUSED`). The broker releases a token only once
  GitHub's answer shows it holds no more than the request asked, for every profile, and gives back
  one that holds more (`502 MINT_FAILED` at a release, `503 GRANT_UNREADABLE` at a call through the
  airlock's proxy). A target is an entry of the signed request's `locations`, so the record a
  person approves holds it and the approval page prints it beside the profile's source,
  permissions, accounts, repositories and proxy hosts, and a Google profile's scopes. For a
  `value: app` profile, whose token has no account, repository, permission or target, the page
  prints in their place what the profile grants: the App's own JSON Web Token, `GET` and `HEAD`
  under `/app` on the GitHub API host, for every installation of the App. The values
  answer carries the grant's target back in `locations`, as the request signed it and sorted, and
  leaves the key out for a grant with no target, so a client that signed a target can see that the
  broker applied it. A target
  outside the profile, a target on a name with no `github` block or with `value: app`, and no
  target on a `value: token` profile of more than one account are refused `400 TARGET_REFUSED`
  before anybody is asked. An approval given after a profiles
  roll took the target out of its profile is refused the same way and grants nothing, and a
  release of a grant whose target its live profile does not hold answers `400 TARGET_REFUSED`
  too (`403 TARGET_REFUSED` at the airlock's proxy) and mints nothing. A body that carries
  `github_app`, the narrowing an `agent-secrets` of a release before `--target` sends for a stored
  `github-app` secret, is answered until every client has moved, for the services and people
  `BROKER_GITHUB_APP_FIELD_REQUESTERS` names and for a person asking for their own App: the broker
  serves the request as the profile of that secret the profiles file grants the caller at once
  whose scope holds the narrowing (the one with the most `write` permissions, the stored name and
  then the file's order breaking a tie), with the narrowing's account and repositories as its
  target, and releases it under the stored secret's name in the `installations` form, outside the
  airlock, echoing `github_app`; a read-only body gets each of that broker's read set — `actions`,
  `checks`, `contents`, `metadata`, `pull_requests` and `statuses` — at read where the profile
  holds it, and none it does not. `BROKER_GITHUB_APP_FIELD_SECRETS` names the stored secrets this
  may hand over at all, and a body for any other is refused; a secret tagged
  `proxy-narrowed=true` is refused even where the list names it, at the request and at each
  release of a grant made from the field.
  Such a grant releases only through that field, with the same `read_only`, and no `--target`
  grant is released through it. With `BROKER_GITHUB_APP_FIELD=off`, for a requester the list does
  not name, and for a body it cannot serve, the field is refused `400 GITHUB_APP_FIELD_REMOVED` on
  `POST /v1/requests` and
  `POST /v1/grants/{id}/values`, never `INVALID_REQUEST`, so a client of an earlier release does
  not send its request again without it. Where a person must approve a request that names a GitHub
  profile, the broker first mints the token the release would mint, for the target's account or
  the profile's accounts, and revokes it at once, so a profile it cannot mint costs nobody an
  approval: an App with no installation on an account in effect, a cut that leaves no permission
  but `metadata` and a repository the installation does not reach are each refused
  `422 PROFILE_MINT_REFUSED` then, and nobody is asked (the release of a grant answers the first
  `502 MINT_FAILED`). An ask that a request already waiting for a person will join, or refuse
  `REQUEST_PENDING`, puts no request to a person, so it gets no check: no token is minted and none
  of the enrollment's checks is spent; if that request is decided before the ask takes its locks,
  the ask is checked before it goes to a person.
  Where it reaches no verdict, the request waits for its approver as before and the release makes
  the refusal, or, for a repository out of reach behind the airlock, the grant's first call. GitHub
  gives no verdict when it is out of reach, when it answers a 5xx or a rate limit, and when it
  refuses the App itself with a `401`, `403` or `404`. The broker reaches no
  verdict when it cannot read the stored value or mint from it, when the check passes its own
  bounds (ten seconds for the whole check, five for one mint) or its caller goes away, when the
  enrollment has used its checks (five at once, one more every twelve seconds), and when it
  cannot read the requester or has no minter for the profile's type.
  A profile whose source's `proxy` tag names a kind is behind the airlock
  ([The airlock](#the-airlock)): its release hands the command a placeholder, and the proxy mints
  the profile's token itself, for the grant's target and with the same cut, keeps it until five
  minutes before it expires, and puts it in place of the placeholder only in the requests its kind
  and its own `allow` allow.
  A `"value": "token"` profile of a `github-app` or `github-app-kms` secret behind the airlock mints
  one token for each scope, and each broker pod keeps it: the exact stored value the release reads
  (so the App and its key, or its Cloud KMS key version), for a `github-app-kms` value the secret
  that holds it too, since its value holds no secret and `BROKER_KMS_APP_SECRETS` binds the key
  version to that one secret, the account, the repositories and the permissions. Each read the proxy
  makes of a grant of such a scope still runs every check of that grant and writes its own
  `grant.used` row, and is then served the scope's token while at least five minutes of it are left;
  the read that finds less mints the next one. So the proxy's calls of every grant of one scope
  carry one token, while each
  grant revalidates only the answers stored for its own calls (the airlock's conditional cache is
  keyed by grant). A new value is a new scope, and a reread of the secret drops its tokens. The broker
  revokes no token other grants are served, only a mint a reread dropped while it ran that no
  other release took, and its proxy refuses any call with one to `/installation/token`,
  GitHub's revoke (`403 TOKEN_REVOKE_REFUSED`), since other grants spend it. When GitHub answers
  401 to a call the proxy carried with such a token, the broker asks GitHub once whether the token
  still works (`GET /installation/repositories?per_page=1`) and, when that is refused too, drops
  the token, so the next call of each grant of the scope is served one minted anew: what recovers
  the scope after its App is uninstalled and installed again, which ends every token of the old
  installation. A token GitHub minted moments ago is not checked for ten seconds, and one a check
  did not drop is not checked again for a minute. While a held token lives, a release is served it
  whatever a new mint would answer now (a suspended installation, a repository the installation no
  longer reaches, lower installation permissions, an App key deleted at GitHub): the token's calls
  get what GitHub answers that token, and the check acts on 401 alone.
  A `github-installations` value holds installation tokens that a minter outside the broker
  minted before any request and stores again every few minutes, so the broker holds no App key
  for them: `{"shapeVersion": 1, "installations": {"<account login>": {"installation_id": 42,
  "token": "…", "expires_at": "<RFC 3339 time>", "permissions": {"contents": "read",
  "metadata": "read"}, "repository_selection": "all"}}}`. For an installation on selected
  repositories, `"repository_selection": "selected"` comes with one of three: the token's own list
  `"repositories": ["<account>/<name>", …]` with the installation's own selection
  `"installation_repositories"` beside it, for a token the minter asked for with no repositories
  and listed with that token; the token's own list alone, for a token the minter cut to a
  profile's repositories; or the seed minter's marker, below. The broker reads `shapeVersion` 1
  alone: a value of another version, or of none, refuses the whole value and serves nothing of the
  secret, and the refusal names the secret, the version read and the versions the broker knows.
  It reads the rest strictly too: a field it does not know or one in another case, a key twice in
  any object, a key that is no GitHub login, one account twice, or a token, expiry, permission,
  level or repository list it cannot read refuses the whole value (`value-malformed`). It is
  served as a `github-app` secret is, only through profiles on the
  accounts its `github-owners` tag lists, and its release has the same form: the installations
  object, or the one account's bare token for `value: token`. The broker mints nothing for it, and
  a token cannot be cut once it is minted, so the broker holds each stored token to the profile
  before it hands it over. What it holds the token to is what the minter declared beside it: the
  permissions, the repository lists and the marker. The broker cannot tell that the token under an
  account is that account's, or that it holds what its entry says; the minter and the deployment's
  appliers, which alone may write the secret, and the deployment's checks of its output stand
  behind that. A token that
  holds a permission the profile does not name, or a level
  above the profile's, is refused `422 PROFILE_MINT_REFUSED`. A token that holds less than the
  profile is served, and the values answer names each permission it lacks (`github_left_out`), as
  the cut of a `github-app` profile does; a token that holds none of the profile's permissions but
  `metadata` is refused. A profile that names `github.repositories` of an account is served only a
  token whose own list is the same, compared without regard to case. A profile that names none
  claims every repository the installation reaches, so it is served a token of every repository,
  the seed minter's marked token, or a token whose own list equals the installation's own
  selection, the order ignored; it is refused a token with no `installation_repositories` and one
  whose two lists differ by a repository, and a profile that names repositories of a token of
  every repository is refused too. The deployment's
  seed minter cuts one token to every repository of the installation but the protected ones and
  marks it `"repository_scope": "all-except-protected"`, beside `"repository_selection":
  "selected"` and no list. Only that minter writes the marker, into a secret its deployment lets
  only its minter and its appliers write, so the broker trusts it for the list the token was cut to
  and serves the token to a profile that names no repositories; the proof of the cut is the
  deployment's own check. Any other
  value of `repository_scope` refuses the value, and a `selected` token with no list and no marker
  is refused. A target of such a
  profile names its account alone, or exactly the repositories the profile names of that account,
  which are the stored token's own list, so the target asks for no cut: that is how a client that
  always names a repository, such as `agent-secrets github-session`, uses a profile of one
  repository. A target that names fewer of those repositories, or any repository of a profile that
  names none, is refused `400 TARGET_REPOSITORIES_REFUSED`, and one that names a repository outside
  the profile is refused `400 TARGET_REFUSED`, both before anybody is asked. The broker hands a stored token over
  only while more than 20 minutes of its own life are left, so a caller never gets a token about
  to expire: the Legion daemon serves a cached installation token until 20 minutes before its
  expiry, and a minter that stores new tokens every ten minutes, of the hour GitHub gives a token,
  leaves each at least 50, so three of its runs in a row may fail before a release is refused. The
  margin does not bound the grant: GitHub fixes a token's life at one hour, so a token can outlive
  its grant by up to an hour, and the broker adds no revocation. A stored token with 20 minutes or
  less left is refused `502 MINT_FAILED` (`class=upstream`), and the airlock's proxy, whose next
  request reads the grant again five minutes before a token comes within the margin, answers a
  call it cannot carry `503` until the minter stores a newer token. The broker gives no such token
  back to GitHub: it is the stored one, which every other release of the secret hands over too. Where a
  person must approve a request for such a profile, the broker makes the same checks on the
  stored token before it asks anybody.
  The exec form puts a profile's release in the command's environment as the broker hands it
  over: the JSON object of installations, or that one account's bare token for a profile whose
  `github.value` is `token`, which is what a command sends to GitHub. An uppercase name's release
  goes in the variable of its name. A dotted name is no shell name, so its release goes in the
  variable the run names for it (`agent-secrets github.legion.push=GH_TOKEN -- command`), or,
  behind the proxy, its placeholder in each variable its kind declares. A dotted name handed over
  as a value with no variable named is refused; one behind a kind that declares no variable, with
  none named, gives the command nothing.
  `agent-secrets NAME --target ACCOUNT -- command`, or one `--target ACCOUNT/REPOSITORY` for each
  repository of one account, signs the target into the request and narrows a run of that one
  name; the client refuses a target of two accounts, or a run of two names with a target, with
  exit 2 before it sends anything. The release answers the grant's target as its `locations`, and
  the client runs nothing, exiting 2, when a release does not answer the target its request
  signed, as a broker from before `--target` releases the whole profile. A Google login
  value holds an `authorized_user` refresh-token credential. Its release returns a bare access
  token. A Google service-account value names one account,
  `{"service_account": "<id>@<project>.iam.gserviceaccount.com"}`, and its release returns a bare
  access token for that account: the broker impersonates it with its own Google credential
  through the IAM Service Account Credentials API. The account is the deployment's to choose,
  not the value's: `BROKER_SERVICE_ACCOUNT_SECRETS` binds each such secret to the one account the
  broker may mint for, and a secret it binds to no account, or whose stored value names another
  account than the bound one, releases nothing: the session is answered `MINT_FAILED` and the
  broker logs the failure as `class=binding`, before any call reaches
  Google. The token carries the scopes the secret's `scopes` tag names, or
  `https://www.googleapis.com/auth/cloud-platform` alone where it names none, and lasts an hour
  whatever lifetime the grant that released it has, since Google bounds the token itself: a
  shorter grant stops the next release rather than cutting the token short. That token acts as
  the account itself, which is why the secret is served to the one person who owns it, or to the
  members of the one group that does, whom its `requesters` tag names, and for grants of an hour at most.
  The requester list may also include registered services at either tier for a group-owned secret and at human tier for a person-owned secret.
  An Anthropic federation value names an Anthropic organization's IDs and one Google service account,
  `{"organization_id": "<uuid>", "federation_rule_id": "fdrl_…", "service_account_id": "svac_…", "service_account": "<id>@<project>.iam.gserviceaccount.com"}`,
  with `"workspace_id": "wrkspc_…"` where the federation rule is enabled for more than one
  workspace, and its release returns a bare Anthropic access token (`sk-ant-oat01-…`): the broker
  mints a new Google identity token of the bound account for the audience
  `https://api.anthropic.com`, with the account's email in it, through the same API, and trades it
  once at Anthropic's `POST /v1/oauth/token`
  ([Anthropic's reference](https://platform.claude.com/docs/en/manage-claude/wif-reference)). The
  same setting binds the secret to its account, with the same refusals, and the same `requesters`
  rule holds, but the type is human tier alone (`type-human-tier`), so no session gets a grant of
  it without asking, and a person approves every release of it: the model judge decides none,
  whatever seconds its `judge` tag gives the judge ([The model judge](#the-model-judge)).
  The federation rule's `token_lifetime_seconds` must be 3600 or less, since a grant of the secret
  lasts an hour at most; the broker refuses a longer token, naming that setting. The minted value
  expires at the token's own end, and the airlock's proxy mints it again for the first request that
  uses it within five minutes of that end, as it does for every minted value; the release's
  `expires_at` is the grant's end. A Google session value names the Cloud KMS key version that
  signs, what Google's provider expects
  (`issuer`, `audience` and `kid`), and the accounts each registered service may assert,
  `{"kms_key_version": "projects/…", "issuer": "https://…", "audience": "https://iam.googleapis.com/…", "kid": "…", "accounts": {"<service>": ["dev-box-<project>", "legion-<project>-worker"]}}`,
  and its release returns one signed JSON Web Token, which names the session and the account its
  verified VM or pod proved, and ends with the grant. The session trades it at Google itself.
  `BROKER_GOOGLE_SESSION_SECRETS` binds the secret to its key version. For one it does not bind, a
  request that would make a new grant is refused `MINT_FAILED`, and so is every release of a grant
  made before. A Tailscale
  federation value names the client id of one
  [Tailscale federated identity](https://tailscale.com/docs/features/workload-identity-federation),
  `{"client_id": "<client id>"}`, and holds nothing else: a value with another field, and a client
  id that is a Tailscale key (`tskey-…`), is refused. For each release the broker reads its own
  projected Kubernetes token from the file `BROKER_TAILSCALE_TOKEN_FILE` names, trades it at
  Tailscale's `POST /api/v2/oauth/token-exchange`, which it does not send again after a failure, and
  returns the bare access token. The deployment
  chooses the client id, not the value: `BROKER_TAILSCALE_FEDERATION_SECRET` binds the one secret of
  the type to it by the secret's name, and any other secret, or another client id in the bound one,
  mints nothing. The federated
  identity at Tailscale decides which tokens it admits and what the access token can do. The type
  goes behind no kind, so its secret and each profile of it carry no `proxy` and no `allow`.
  The values answer names, in `value_expires_at`, when each value that the broker minted and handed
  over stops working, where the broker knows it; the member is absent when no value has such a time.
  For a `github-installations` secret it names the time from which the broker hands the stored token
  over no more, 20 minutes before that token ends.
  `expires_at` beside it is still the grant's end, and either can come first. `agent-secrets` writes
  one line on stderr for each: `agent-secrets: the value of NAME expires at <time>`. The broker
  reads the stored value for each release, as it reads any secret, and mints from
  it at that release or, behind the airlock, reads it again at the grant's first call and mints
  then. It never returns the stored App key or refresh token. It also reads each type secret's value
  once for each new version or type, and checks it as the minter reads it, so a value the
  minter could not mint from leaves the secret out (`value-malformed`) before anyone asks for it.
  `agent-secrets secret` checks a value the same way before it writes one. A token lasts about an
  hour, so a client
  keeps the release until its `expires_at`, or until the value's `value_expires_at` where that is
  earlier, rather than asking again for each use. A deleted type
  secret stops releasing as any deleted secret does. A call to GitHub or Google that
  answers a 5xx or a rate limit, or gets no answer, is attempted up to three times within the release
  ([the mint retry](/legion/broker/operate/#the-mint-retry)); a Tailscale exchange is not sent again. A release GitHub, Google or
  Tailscale refuses, such as a Google login that needs a new sign-in, is refused `MINT_FAILED` with
  the upstream's
  HTTP status code, Google's `invalid_rapt` or `rapt_required` subtype (any other is named
  `unknown`), or the class of a failed call, never the upstream's own text, and the broker logs it
  for its operator.
  A grant ends for good when a release finds its secret's type changed
  (removed, or changed to another type) or its lifetime over the current `max-grant`: that
  release answers `GRANT_NOT_LIVE` and writes a `grant.revoked` audit row by
  `broker:release-recheck`, and the session asks again. A release of a stored secret checks the
  policy again once it has read the store, so a retag to a type reread during that read releases
  nothing and ends the grant the same way: retag a stored secret to a type, and wait for the broker
  to read the new tags, before storing its App key or login. That retag checks the value the
  secret holds, so a sign-in that may read it is refused while it is no value of that type
  ([manage a secret](/legion/broker/guides/manage-a-secret/#change-its-owner-tier-type-requesters-or-max-grant)).
  A change reverted before any release finds
  it leaves the grant as it was: it was approved for that secret, type and source, and its next
  mint, at a release or behind the airlock at a call, is a token of that same type from that same
  source, never the stored value. A release
  reads the source the policy serves the name from: the source the request froze, or, while a
  deployment moves its store to another prefix, the policy's source when the frozen one counts as
  it under `BROKER_SECRETS_SECOND_PREFIX`, and never that frozen one
  ([Moving the store to another prefix](/legion/broker/operate/#moving-the-store-to-another-prefix)).
  To end a grant, revoke it. A type secret the broker stops serving, such as one whose
  `github-owners` is removed or malformed, stops releasing until the secret is served again.
- A secret with `max-grant` needs a lifetime no longer than that duration. A request whose `--ttl`
  (or, with none, the default of 15 minutes for a human-tier secret and 12 hours otherwise, or
  session length under `default-grant=session`) is longer is refused `GRANT_REQUIRES_LIFETIME`
  before the broker writes a request. The create refusal also carries `max_lifetime_seconds`:
  the limit in whole seconds, or the smallest limit when several bounded secrets are requested.
  A refusal at the model judge's lifetime check carries the same field. The existing `code`
  and `error` fields and the command's refusal text do not change.
  A Go consumer can read the number with `cipherclient.LifetimeBound`. A broker that omits the
  field supplies no bound; a consumer must stay refused, not parse its prose or guess a duration.
  The command still requires the caller to choose `--ttl`; it does not retry automatically.
  A granted lifetime is not a promise of an end time: read `expires_at` from the grant release.
  A `max-grant` set or lowered later holds what came before it to the new bound: a release that
  finds a live grant lasting longer ends it for good (`GRANT_NOT_LIVE`), and a pending request
  that asked for longer is no one's to approve (`NOT_APPROVER`), so its session cancels it and
  asks again within the bound. Neither of these non-create refusals carries the new field.
- A service that needs an overlapping successor sends `replaces: "<grant id>"` beside its signed
  request in `POST /v1/requests`, with the same names, target and lifetime as that grant.
  A different lifetime is refused `400 REQUEST_INVALID`, whether shorter or longer, before
  either a judge-bound or max-grant lifetime refusal is returned.
  Cipher decides the new request under current policy; `replaces` grants no extra authority.
  Reuse takes only a matching live grant whose actual end is later than the replaced grant's,
  under all the ordinary approval-chain, policy, profile and proxy-kind checks. Concurrent
  replacements share one successor. A retry may get a later live successor, not necessarily
  the first one. Cipher records ordinary request and grant rows, with no predecessor link.
  Unknown, foreign, revoked and expired grant IDs all get the same `404 NOT_FOUND` answer.
  A grant of your own that lasts until its session ends (`default-grant=session`) needs no
  successor, and no grant can end later than it: replacing one is refused `400 GRANT_NEVER_ENDS`
  before anything is reused or written, and `cipherclient.GrantNeverEnds` reads that refusal.
  Keep using that grant. An ordinary request for its names still gets it back.
  A finite grant whose successor would end no later is refused `409 SUCCESSOR_NOT_LATER`.
  Its `replaced_expires_at` gives the replaced grant's end; `cipherclient.SuccessorNotLater`
  reads that refusal. No request, grant or audit row is written. Keep the replaced grant and
  retry before that end. Both refusals come before the request's policy decision.
  Acquiring a successor does not revoke the old grant: keep it for in-flight calls, then revoke
  it when those calls finish. An ordinary request without `replaces` keeps ordinary reuse.
  Deploy and pin a broker release that supports both fields before a service uses this protocol.
- When every name is automatic, the request is granted at once.
- A request that needs a decision is **pending**. The broker writes an approval card with the
  request's session and reason. A session comes from the enrollment when it records one, or from
  the request otherwise. Requests with neither session ID are treated as one session.
  The use form asks the broker first. A live grant of the same session takes priority over a
  pending request. Otherwise the broker joins a pending request of that session for the same
  names, target and lifetime. If a pending request of that session overlaps but differs, the
  broker returns `REQUEST_PENDING` with the request, its session ID and reason. The use form
  waits for the named request to end, then asks again. The sign-in renewer records request IDs
  only to keep the enrollment alive.
  Sessions that share one sign-in get separate cards. An enrollment can hold 16 pending requests
  per secret across sessions. At the limit a new request gets `PENDING_REQUEST_LIMIT` and does
  not wait on another session's card.
  A pending request whose record is signed for another broker address, another
  `BROKER_PUBLIC_URL`, such as a broker the session's box asked before it moved to this one: no
  person and no judge here can decide it, so when its session asks this broker again for one of
  its names, the broker ends it, cancelled by the broker with a detail that says the broker moved,
  whatever its age. That end holds for an ask that waits for a decision, the judge's or a
  person's, for an ask the broker decides at once and for one a live grant answers, and for an ask
  that waits for a decision the rule then applies to what is left. A request whose deadline has
  passed is expired rather than pending, whichever broker address it is signed for: the ask
  neither joins it nor is refused for it, and the broker's sweep ends it. An ask refused before
  the broker writes a request (an unknown name, a lifetime over the secret's maximum, two
  approvers) ends nothing, and a request signed for another broker address that no such ask
  reaches waits for its expiry.
  The broker's answer names the approver the record names and the request's page on the broker
  (`approve_url`), and `agent-secrets` prints both, so the agent knows who decides it and where;
  while the [model judge](#the-model-judge) decides a request, its answer carries
  `judge_deciding: true` in place of a page. The record
  fixes its approver when the request is made, and the request stays in that
  person's Inbox after the secret's tags change, though they may then be unable to approve it
  ([what an owner change does](#approvals)).

A granted request yields a **grant**: the session's right to read those values until the grant
ends. A grant lasts the lifetime its request asks for
(`agent-secrets NAME --ttl 2m -- command`, or `agent-secrets request NAME --ttl 2m`), counted from
the moment it is granted. A request that names no lifetime gets 15 minutes when any secret it names is human tier and 12
hours otherwise, or, when every secret it names carries the tag `default-grant=session`, a grant
that lasts until its session ends. The short human-tier default is the window in which the broker
releases and reuses that credential, so a session that needs it for longer names a `--ttl`, which
the approver reads on the card before deciding. A grant
also always ends with its session, and its session is a session name under one principal,
not the box the request came from.
Any other value of `default-grant` is refused
(`default-grant-malformed`). A secret with `max-grant` requires that shorter
lifetime and bounds it. The approver sees the lifetime the request asked for before deciding it.
While a grant lives, a new request of the same enrollment and session for the same names and
target can reuse it before any pending request applies, as long as the current policy allows it.
A request with `--ttl` gets only a grant whose request asked for that lifetime. One with no
`--ttl` gets a grant whose request asked for the default, or that lasts at least the default
from now. For an ordinary request without `replaces`, an automatic grant
qualifies only if its remaining lifetime exceeds the time allowed for the value read (25 seconds),
capped at half the requested lifetime. If no grant qualifies, Cipher decides the request again.
The old grant keeps its original expiry. A grant that required approval can still be reused until
it expires. The broker checks again under its locks, so an approval during the ask can serve it.
`agent-secrets self` lists the enrollment's pending requests and live grants, with the session and
reason for each. `agent-secrets cancel` and `agent-secrets revoke` send the session information.
The broker applies the existing ownership checks to a request with no body or no known session:
cancel checks the owner, and revoke checks the enrollment. Processes that share a sign-in are
not separate security principals.
The broker lists a grant only while both the grant and its enrollment are live.

A grant binds to a session name under one principal.
The box is still there: the grant hangs off one enrollment at a time, and a session reads it only by
proving that enrollment's key.
The session name, with the principal beside it, is what decides which enrollment that is.
The principal is what the enrolling box proved, never anything its launcher states: the person, for
a box of theirs and for their sign-in on a machine; the fleet's Google account, for a machine's own
session; for a pod, the service account its projected token proved, paired with the account the
token login that enrolled it proved; for a person's pod, that account, its pod's UID and its person,
or its person alone where its cluster proves the session it runs
(`packages/envoy/internal/cipher/enroll/enroll.go`, `carryPrincipal`).
A pod's grants follow that pair because the pods of several daemons can run as one account, and each
daemon logs in as an account of its own: a pod one daemon enrolled under another daemon's session
name takes none of that session's grants. A pod enrolled under a login that proved no account
carries nothing.
The broker records which principal holds a name, on the row the token exchange binds every token's
name in, so the name is one principal's whichever of the two claimed it first; a pod's name is held
under its service account alone. A listed pod's own token exchange claims the name under that same
account; a person's pod's claims it under its person. A person's pod named for its UID never meets
that claim, because its `pod/<UID>` name is one the exchange refuses a trade; a person's pod whose
cluster proves the session it runs holds that session's name under its person, the principal its
own trades claim the name under.
An enrollment that names no session belongs to no principal at all.

Enrolling the same session name again under the same principal takes what every earlier enrollment
of that pair still holds, except that only another pod takes from a pod whose enrollment is not
revoked.
Its grants move to the new enrollment, with the requests it is still waiting on a person for and the
names its operator withheld from it, and the move revokes and cancels none of them
(`enroll.go`, `adopt`).
An approval given after the move lands on the session as it stands then, because a decision grants to
the enrollment the request row names
(`packages/envoy/internal/cipher/requests/machine_state.go`, `ApplyDecision`).
That is how a grant follows a session to the next box it comes up on: a helper restarts, a machine is
rebuilt, a person signs in on a second machine, a Legion pod is replaced.
Each move is in the audit record, one `enrollment.adopted` row naming both enrollments and how much
moved, and one `grant.moved` row per grant, naming the grant, the enrollment holding it now and the
one it came from.

Three things take nothing.
A session name another principal holds is refused, unless that principal is a service account
paired with the enrolling pod's (below), a Dispatch sign-in of the enrolling person
(`consented:<login>:<credential>`, which the person's own principal takes), or a
`BROKER_SESSION_HANDOVERS` entry hands it to the enrolling person (below). The enrollment is
refused `SESSION_HELD`, naming the session and the holder's kind alone (another person, a person's
Dispatch sign-in, a machine's own Google identity, a Kubernetes service account's pods, the
instances of an OIDC issuer's workload account, a GitHub Actions workflow, or the configuration),
and writes nothing (`enroll.go`, `bindSessionName`). Its
`broker: answer refused` line names the holder for the operator.
A token exchange under that name is also refused, unless its entry fixes the name, an account
pair or declared handover admits it, it proves the key the holder enrolled under the name, the
trading person's own principal takes it from their own Dispatch sign-in, or it is a person's
sign-in admitted under its machine account's name (below).
Without such a take, the name stays its principal's for 90 days past the last lease or token under it
(`packages/envoy/internal/cipher/oauthstore/session_bindings.go`, `ErrSessionHeld` and `SessionRetention`).
The refusal of a token exchange names the holder by its kind alone (the configuration, another
person, a machine's own Google identity, a Kubernetes service account's pods, the instances of an
OIDC issuer's workload account, a GitHub Actions workflow), names the person only where the holder
is the trading person's own other identity,
and says what to do; it never names another person, an account or a credential id
(`packages/envoy/internal/cipher/oauth/exchange.go`, `heldNameHint`).
A pod's name is held under its service account alone, though, so a pod another daemon enrolled
under the name, running as the same account, is not refused it: its grants follow another pair,
so it is admitted under the name and takes none of what the session holds (`enroll.go`, `adopt`).
A box whose key a person revoked trades nothing, so it enrols nothing: a launcher proof signed with a
revoked credential does not authenticate, and an enrollment already under way finds the credential
revoked and is refused `LAUNCHER_INVALID`.
A session enrolling under a name of its own has no earlier enrollment of that pair, so it starts with
nothing but the grants it asks for.

A session that traded as its machine before its person ran `agent-secrets login` there keeps
writing under its name once it trades as the person.
A person's sign-in is admitted under a live name the machine account its actor token proves holds,
where that machine's own trade under the name would be granted now: its entry, the session its
entry fixes, the hold of the person its entry names and that person's sight of its project
(`packages/envoy/internal/cipher/oauth/exchange.go`, `actingMachine`).
The admission takes nothing: the machine account keeps holding the name, each admitted token
carries that hold forward as the machine's own token would, the machine's own trades under it go on
passing, and no token minted under it before is revoked or narrowed.
The machine's authorization is read at each trade and not again until the next, so what a trade
admitted this way mints under the name, its token or its approve grant and the tokens minted for
that grant, ends within five minutes of that read, and no later than the moment Dispatch serves the
person the machine's entry names until: a hold of that person, or their loss of the project,
reaches the session at its next trade.
That bound is not on the person's own launcher credential, which every ordinary sign-in trade
mints to the sign-in's expiry, admitted or not, and a read trade reads without minting: it is
theirs, and it enrols nothing under the machine's name, since an enrollment's claim of a name
carries no machine and is refused one another principal holds.
Where that person's hold or project cannot be decided, as when Dispatch cannot be asked and the
broker cannot read the standing it kept, the trade is refused `temporarily_unavailable`, and the
client trades again; only a failed read of the name's holder is `server_error`.
It is account-wide, not one person's or one machine's: every person whose sign-in proves a machine
of that account, at a trade where that machine's own trade would be granted, is admitted the same
way, and none of them can exclude another or the machine.
It reaches no name the configuration fixes or reserves, and an enrollment gets none.

Two Kubernetes service accounts can be paired so that either takes a session name the other holds:
`BROKER_SESSION_ACCOUNT_PAIRS`, which an operator sets before moving a deployment's pods from one
account to the other ([Operate](/legion/broker/operate/#what-to-run)).
A pod's principal is the account its projected token proves, by the account's name alone,
whichever of the broker's clusters signed the token, so a pod that moves to another cluster under
the same account keeps its session names with no pair, and without the pair a role's next pod, on
a new account, is refused its own session name, and what the name carries stays behind.
With the pair, the claim takes the name, whether an enrollment or a token exchange makes it
(`oauthstore/session_bindings.go`, `BindSession`).
A pair names no issuer, and the claim it widens is made only once the broker has taken the pod's
token where it came in: from an issuer `BROKER_K8S_OIDC_ISSUER` names at an enrollment
(`enroll.go`, `verifyPodToken`), and from one the account's own exchange entry names at the token
exchange (`packages/envoy/internal/cipher/identity/kubernetes/pods.go`, `Provider.pod`), so a token
either of them refuses takes no name through a pair.
An enrollment under the name then takes what the other account's enrollments of it still hold, by
the rule above for a successor under the same principal: the grants, the pending requests and the
withheld names (`enroll.go`, `adopt`).
A pod's grants follow its account and the account of the login that enrolled it, so the take
reaches only the other account's pods that a login of the same account enrolled: a pair moves a
session between the two accounts one daemon runs its pods as, and never from a pod another daemon
enrolled.
A pair works both ways, so pods moved back take the names back the same way.
A pair does not chain: a claim reads the claimant's own pairs, and every pair works both ways, so
with A paired with B and B with C, C takes a name B holds and never one A holds.
No pair takes a name an entry of the token exchange fixes.
A take holds the name for the taker's own claim, 90 days past its own lease or token, and not for
what was left of the holder's.
Two claims racing for one name end with one holder.
The broker logs each take at WARN once it has committed:
`broker: an enrollment took a session name from the account paired with its own`, naming the
session, the principal it took the name from (`from`), the one that took it (`to`) and the
enrollment, or `broker: the token exchange took a session name from the account paired with its
own`, naming the session, `from` and `to`.

`BROKER_SESSION_HANDOVERS` declares a narrower, one-way transfer of one retained name from an
exact holder to a pod account's principal, through one registrar, or to a person, through none
([Operate](/legion/broker/operate/#what-to-run)).
For a pod account, the exchange first proves the pod's existing registration and key, then matches
the destination, registrar and exact holder read under the name's row lock. For a person, any claim
by exactly that person, an enrollment or a token trade, matches the exact holder the same way.
It takes no fixed or reserved name and changes the name claim alone, not grants, requests, logins
or withheld names.
The declaration gives an enrollment consent only when it names the enrolling person, and does not
widen the grant adoption rules above.
A later pod of the same account trades normally after its own registration, and removing the
declaration after a swap does not return the name.
A refused handover's mismatched holder is logged for operators alone, not returned in `invalid_grant`.

A machine's own trade (a Google identity token as the subject) whose token names no person and no
project, the person project scope, writes under a name another principal holds when its DPoP proof
is signed with the key of the holder's own live session enrollment of that name, and the name stays
the holder's (`oauthstore/session_bindings.go`, `ExchangeClaim.Key`).
That is how a person's agent box presents its session's token: the person's launcher enrols the
session's key under the session's name, which binds the name to the person, and the box trades its
machine's Google identity under that name with a DPoP proof of that key.
The key alone is the credential: any listed machine whose entry names no person qualifies with it,
not only the box's own; a fleet account that every developer's box shares is one such machine.
Every process that cannot read the key is refused the name, as is a key enrolled under another
name and one whose enrollment has ended or lapsed.
On the box's host, every process of the user that launched the box can read the key.
No other trade is offered the rule: a token that acts for a person, the holder included, a job
entry's machine, which writes to its projects, and a token of another kind of credential are
refused the name as before.
The token names the machine's fleet as its service and no person, and it is not limited to the
Envoy hub: the hub and the Envoy listener take it as the session, and Dispatch reads as the session
and refuses every write it makes (`SIGN_IN_REQUIRED`).
The listener records such a session's principal as the fleet's service, which every box of that
fleet shares, and its handover and successor-reply fences compare that principal.
The holder's Dispatch hold is enforced at the trade, at the Envoy hub and at the broker's session
routes, not at Dispatch.
While Dispatch holds the name's holder, the trade is refused (the broker asks Dispatch about the
holder only once the trade's key matches, so a trade without the key gets the plain refusal of a
held name, whether or not Dispatch can be asked); every token the rule minted under that holder's
name answers held at introspection, which the NATS auth service and the Envoy listener refuse as
they refuse the person's own tokens; and the enrollment's own session routes refuse the held
person.
Where a machine holds the name, the trade and those tokens are held to the Dispatch hold of the
person that machine acts for: the person its exchange entry names or, for a name it took in a pane's
trade, the person of the pane's registration, whatever becomes of the entry.
Where that is nobody, the broker asks Dispatch nothing, and no hold reaches the trade or its tokens.
The person whose hold counts is also the one whose member kind the word `member` in the rights of
such a token states, where the trade asks for that word.
All this keeps the name only for as long as its binding stands, which is until 90 days after the last
token minted under the name has expired; then the next claim takes the name, also while the person is
held.
Dispatch reads no hold on any broker token yet, so a token minted before the hold can still read
Dispatch as the session until it expires, `BROKER_ACCESS_TOKEN_SECONDS` (540 s by default), as a
person's own token minted before a hold can; it writes nothing there.
The holder's enrollment renews as every session's does, through a hold and an outage of Dispatch
alike, so a hold that ends finds the box still enrolled; what the key admits is held at each use
instead, and each use refuses a held person, and one the hold cannot decide.
The rule changes no holder, and takes no name the configuration fixes; fixed names, account pairs
and declared handovers keep the rules above.
A name whose binding has run out while its holder's enrollment of it is still live is renewed for the
holder by such a trade, not taken by the trader, unless Dispatch holds the person, until the sweep
deletes the lapsed row (`oauthstore/store.go`); after that the name is unheld, and its next claim
takes it.
Ending the enrollment refuses the next such trade; a token already minted lives out its own
lifetime, `BROKER_ACCESS_TOKEN_SECONDS` (540 s by default).
Nothing ties such a token to a sign-in either: a revoke of the person's sign-in, which ends
everything that sign-in gave, ends none of these tokens, since the sign-in gave none of them.
The broker logs each such trade at INFO once it has committed:
`broker: the token exchange wrote under a session name with the key of its holder's own enrollment
of it`, naming the session, the holder, the trade's principal and the enrollment.

The order on a new box matters.
The launcher starts the box before it enrols the session's key, and marks that window with
`enrollment.pending` in the box's key directory: it copies `key.pem` in first, and writes
`enrollment` once the broker has made the enrollment, which binds the session's name to its person.
While that marker is fresh and either file is missing, the box's client waits, for
`AGENT_SECRETS_ENROLL_WAIT` at most (20 s by default), as the Go `agent-secrets` does, and fails the
call rather than trade too early, so its next call asks again.
A trade made before the enrollment, by a client of an older release or one that started before the
launcher wrote the marker, claims the unheld name for the machine's fleet, as any first claim of a
name does, and the launcher, refused that name, enrols the box under its own name and no session
name instead; so a launcher writes the marker before it starts the box.
A client that finds the launcher's enrollment did not finish trades nothing: a stale marker, the
launcher's `enrollment.error`, `key.pem` or `enrollment` without the other, an empty `enrollment`,
or a fresh marker it saw while it waited, with no `key.pem` beside a non-empty `enrollment` now.
It proves no key of its own in their place, and the TypeScript client refuses before any sign-in
on the machine is read.
The Go `agent-secrets` decides on what the key directory holds once its wait ends; only the
TypeScript client also counts a fresh marker it saw while it waited, which matters only to a
launcher that removes the marker without leaving `enrollment.error` first.

A grant that moves still ends, three ways.
It ends when its own lifetime runs out, whichever box holds it by then.
It ends when the carry window closes: an enrollment the box's end left dormant holds what it holds
for `BROKER_SESSION_CARRY_SECONDS`, 12 hours by default, and the sweep then revokes those grants and
cancels those pending requests for good, with an `enrollment.carry_expired` audit row
(`enroll.go`, `EndCarried`).
Those 12 hours are the longest lifetime a request naming none gets (one naming a human-tier secret
gets 15 minutes), so the default carry is never longer than the longest grant given by default; 0
turns the carry off, and the broker refuses a window longer than a day.
And it ends at once when a person revokes the grant itself, or when a person or the broker's operator
revokes the machine login behind it or the person's sign-in on a box.
The two login revokes reach the dormant enrollments that login made as well as its live ones, so a
grant a person has just taken back never waits on the session's next box
(`enroll.go`, `endCredential`).

A request is wider than its session: it belongs to the principal that made it, which the broker
records on every enrollment when it is made, from what the enrolling box proved and, for a pod, the
claim its launcher states (`enroll.go`, `ownerKey`).
That owner is the person, for a box of theirs and for their sign-in on a machine; the Legion claim
under the account the launcher's own login proved, for a pod the Legion daemon enrols, which states
the role's claim token (`legion-<project>-<issue>-<role>`) for every generation and every
replacement pod of the role; and the machine itself, by the subject its credential proved, for a
machine's own session.
Every project's daemon logs in under an account of its own, as the service its
`runtime.kubernetes.agent_secrets.launcher_service` names (`legion-daemon` where it names none), so
a daemon whose pod states another project's claim token is another owner and takes nothing of that
claim's.
A pod that states no claim is its own pod's, and each slot of it, one claim's process of an issue
pod, is its own slot's, so the claims of one pod read none of each other's requests.
Any enrollment of the same owner can read a request (`agent-secrets status`). Status shows its
session, reason, secret names and creation time. Cancelling with the current CLI also requires
the same session when the caller has a session ID. A caller with no session ID on its enrollment
or in its body keeps the owner check, as does a call with no body. A different owner or a different
session where the session check applies gets `NOT_YOURS`. A request that is no longer pending
cannot be cancelled.
For a request of a private Dispatch project, the broker checks project visibility before ownership.
A caller using another enrollment must name the project for a person still on its list. Other
callers get `404 NOT_FOUND`, as for an unknown request ID. If the request's enrollment records
no owner, only that enrollment may read or cancel the request.
[A person's pod](#a-persons-pod) records its person as its owner, as the person's box does.
The broker asks each time it compares owners whether the pod still acts for that person: whether
`BROKER_POD_OPERATORS` still maps its account to them or, for a pod of a role namespace, whether the
namespace's roster group lists them.
Once it does not, the pod reads and cancels its own requests alone, and the person's sessions read
and cancel none of them.

A person or machine's other session can read a pending request, but a grant still follows the
session that asked. A session that resumes on another box gets its own grant back even after
another session of that person enrolled first.
A claim is the one owner a grant follows.
A role's next pod resumes the claim's session, and the carry follows it there.
A claim that comes back in a new session is one the carry cannot follow.
So the next enrollment of a claim also takes the grants and the pending requests that a dormant
enrollment of that claim still holds.
It takes them after the carry has taken what its own session left.
A pod of the claim that is still running keeps what it holds (`enroll.go`, `adopt`).
The next pod can also come up before the pod before it is ended, when the daemon's revoke lands late
or never and the old enrollment lives until its lease lapses.
Then the end of the old enrollment, when it comes, hands what it holds to the running pod of the
claim instead of leaving it dormant (`enroll.go`, `handOver`).
So a person who approves a role's request after its pod is gone has the grant land on the role's
next pod, which reads the value, and that pod asking for the same names again joins the request
rather than putting a second card in the approver's Inbox.
A pending request that moves to the next pod names that pod's session for its wake, so the
request's expiry wakes the pod waiting on it, not the session of the pod that is gone.
Each move is in the audit record as the carry's is, its `enrollment.adopted` row naming the rule
`claim`, and an end that handed over names the pod it handed to (`handed_to`).

Within one principal the session name is asserted, not proved.
The name rides in the enrollment request's body, outside the launcher proof, which signs the call's
method and URL and nothing else
(`packages/envoy/internal/cipher/proof/proof.go`, `Verify`).
So any holder of a launcher credential of the same person, or of the same Google account, can enrol
under that session's name and take what the session holds.
The session it takes from need not have ended: a carry takes from every enrollment of the pair that
still holds something and has not been ended for good, a live one included, but for that of
a pod whose enrollment is not revoked, from which only another pod takes
(`enroll.go`, `adopt`).
The box it took from keeps its enrollment and loses the grant: the grant hangs off the new
enrollment now, and the old enrollment's read of it is refused `NOT_YOURS`, or, for a grant of a
private project the old enrollment's credential does not name, `GRANT_NOT_LIVE`, as for an id no
grant has (`packages/envoy/internal/cipher/requests/machine_read.go`, `Values`).
Taking a grant releases its values at once and asks nobody, where a request for the same human-tier
secret under a name of its own would wait for the person who owns the secret
(`packages/envoy/internal/cipher/policy/policy.go`, `Evaluate`).
So a holder of that person's or that account's credential who knows a session's name gets what that
session was approved for, with no approval of its own, unless a pod whose enrollment is
not revoked holds it.
Within one principal what stands between a caller and a secret is the sign-in on a box, or the
account, and never the session name.
Three things bound it.
Another principal is refused the name, but for a service account paired with the holder's (below),
and a pod of another daemon, which shares the account the name is held under, is admitted under it
and takes none of what the session holds.
Every adoption is in the audit record, naming both enrollments.
And a person's revoke ends the grant at once.

The broker cannot tell an operator moving pods from one account to another from an attack, so a
pair of service accounts is the operator's word that the move is intended.
While it stands, a pod of either account can claim any session name the other holds, not only its
own role's, so a pod of one project's account can claim a name a shared account holds for another
project's role.
It takes none of what that session holds, because a pair moves what a session holds only between
the two accounts' pods one daemon launched (`enroll.go`, `adopt`).
Two things bound this for Legion's pods: the daemon gives each role only its own name, and a name
leaves the shared account once its role's pod has moved.
Remove a pair once no live pod runs as the old account.

A claim is asserted the same way: it rides in the enrollment's body, and it is the launcher's word,
so a holder of the Legion daemon's login can state any claim of the daemon's service and take what a
pod of that claim leaves, whether it enrols after that pod went dormant or runs when that pod ends.
A pod enrolling itself states none, `400 INVALID_CLAIM`, because a claim it picked for itself
would make it a sibling pod's owner, and neither does a pod under a service login a person
approved, which no token proved to be the launcher's
(`enroll.go`, `podUnderTokenLogin`).

The broker never stores a value. Each time a session reads a grant, the broker checks that the
session is still enrolled, the grant is live, its approval still verifies, and the current policy
still allows every name; then it reads the value from the secret store (AWS Secrets Manager in
production) and returns it to that session alone. `agent-secrets NAME -- command` puts each value
in the command's environment under its name and replaces itself with the command. `agent-secrets`
itself never prints a value, but the command is the agent's choice, and a command can print or send
what its environment holds (`printenv NAME` prints it). A session holding a grant can therefore read
the value: approve a secret only for a session you would trust with the value itself. A secret
behind the airlock is the exception: the broker releases a placeholder for it and never the value
([The airlock](#the-airlock)).

A grant ends when its lifetime runs out, when its session revokes it (`agent-secrets revoke`, or
`agent-secrets grant revoke` run inside the session), when
its approver or the person its session acts for revokes it in Dispatch or from one of their machines
(`agent-secrets grant revoke`), and when the enrollment holding it ends for good: a person's revoke
of the machine login or the sign-in behind it, or the carry window closing on an enrollment the
box's end left dormant.
A grant the session got without asking
is revoked like any other, and when its
operator revokes it the session asks for approval before it gets the same secrets again (the operator
[withholds](#owner-and-tier-who-may-have-which-secret) them, even when the grant had already
ended); a session revoking its own grant, and anyone but the operator revoking one, withholds
nothing. To end every session's automatic access to a secret, change its tags
([revoke a session or a grant](/legion/broker/guides/revoke-a-session/#end-every-sessions-access-to-a-secret)).

### Google session grants

A `google-session` secret releases a JSON Web Token (JWT) for Google Workload Identity Federation.
It uses agent tier and requires a `max-grant` of one hour or less.
For a shared session secret, set `owner` to `shared` and list the registered VM and pod services in `requesters`.
A VM service in that list admits every person signed in on that service's VMs.
The `request.created` audit row and its grant-log line name that service as `google_session_service`, beside the person.
A secret that a service owns is granted to that service alone, never to a person on its VM.
The deployment enables signing for a stored secret with `BROKER_GOOGLE_SESSION_SECRETS`, a whitespace-separated list of `<SECRET>=<key version>` entries.
The stored `kms_key_version` must match that binding exactly.
Give the broker `roles/cloudkms.signer` on that version's key, and dedicate the key to the `issuer` that the stored value names.
A missing or mismatched binding is refused as `class=binding` before a signature.
The grant creation check validates the value and binding without signing.

The value has this form.

```json
{
  "kms_key_version": "projects/example/locations/global/keyRings/sessions/cryptoKeys/oidc/cryptoKeyVersions/1",
  "issuer": "https://broker.example.com",
  "audience": "https://iam.googleapis.com/projects/123/locations/global/workloadIdentityPools/sessions/providers/broker",
  "kid": "sessions-1",
  "accounts": {
    "example-fleet": ["dev-box-example-dev", "dev-box-example-research"],
    "example-worker": ["legion-example-worker"]
  }
}
```

The broker signs with Cloud Key Management Service using `RS256` and the configured `kid`.
The JWT has claims `iss`, `aud`, `sub`, `iat`, `exp` and `account`.
Set `issuer`, `audience` and `kid` to the values the Google provider expects.
Each `accounts` entry lists the account slugs allowed for one verified service.
The broker selects a single `account` from the verified runtime and checks that the service allows it.
A VM can assert `dev-box-<project>` for the project in its verified Compute Engine identity.
A Legion pod can assert the `legion-<project>-worker` name of its verified Kubernetes service account.
A pod whose service account is named like a VM's account, `dev-box-…`, can assert nothing.
An unlisted service or a different runtime's account is refused.

The subject is `<owner>:<session>`.
The owner is the lowercase local part of the enrolled person's canonical sign-in email within `BROKER_SIGNIN_DOMAIN`, or the verified service name for a session that acts for no person.
Do not register a service under a person's local part: both would then be the same owner in a subject.
The owner uses `[a-z0-9._-]`, the enrolled session name uses `[A-Za-z0-9-]`, and the whole subject is at most 127 bytes.
An enrollment without a session name is refused.
Attribution is to the enrolled session name.
A holder of a launcher credential for the same person or Google account can enroll under that session name.
For a service's pod, the broker verifies the pod's unique identifier and uses the session name its launcher supplied.
A person's pod proves no service, so the broker signs nothing for it, even on a grant that its session got on a VM.
If the secret's `requesters` lists only services, the pod's first use of that grant ends it.

The assertion expires at the earlier of the grant's end and one hour after issuance.
Google Security Token Service sets the federated token's expiry to the assertion's expiry.
For service account impersonation, set `service_account_impersonation.token_lifetime_seconds` to `900` in the external account file so that client requests 15-minute access tokens.
The broker cannot enforce the lifetime of an access token that another client requests from Google IAM Credentials with the federated token.
A failed mint ends the call without a credential.

## The airlock

A deployment can keep a secret's value from its sessions altogether. The broker reads a profiles
file when it starts (`BROKER_PROFILES_FILE`, a `profiles.json`) whose `kinds` list declares the
airlock's kinds (`packages/envoy/internal/cipher/proxyrules`, `Kind`). A kind says where a
credential of it may go and how it goes in, for every secret of the kind:

```json
{"kinds": [
  {"name": "anthropic", "hosts": ["api.anthropic.com"], "headers": ["Authorization"],
   "variables": ["ANTHROPIC_ADMIN_TOKEN"], "ways": ["mint"], "max_grant": "1h",
   "allow": [{"method": "GET", "pathPrefix": "/v1/organizations/"},
             {"method": "POST", "pathPrefix": "/v1/organizations/"},
             {"method": "DELETE", "pathPrefix": "/v1/organizations/"}]}
],
 "profiles": [ ... ]}
```

- `name`: one lowercase word, `a` to `z`, the service's word where it has one.
- `hosts` (at least one): the hosts a credential of the kind may reach, each on port 443.
- `headers`: the request headers that may carry it, `authorization` when the kind names none.
- `allow` (optional) lists rows with a method and exactly one nonempty path field.
  `pathPrefix` matches a decoded path that equals the prefix or continues it at a `/`.
  For example, `/v1/item` also matches `/v1/item/details`.
  `pathExact` matches only the specified decoded path.
  An exact-path row can set `queryExact` to a raw query string, without the leading `?`.
  If you omit `queryExact`, the normal query safety checks apply with no other query restriction.
  Set `"queryExact": ""` to require an empty raw query, or give a nonempty string such as
  `"queryExact": "view=full"` to require those exact bytes, including their order and encoding.
  With no `allow`, the kind grants any method and path on its hosts. An empty list allows nothing.
  A kind's row names no host. A row of `POST` may name `"operation": "query"`, as
  `{"method": "POST", "pathPrefix": "/graphql", "operation": "query"}` does: where a request's
  rows admit it by such rows alone, the proxy reads its body and forwards it only when it is a
  GraphQL document of one operation, a query, and refuses a mutation, a second operation, a
  subscription and a body it cannot read `403 REQUEST_NOT_ALLOWED`. So a read-only GitHub profile
  of `GET` and `HEAD` rows carries `gh`'s GraphQL reads (`gh repo view`, `gh pr list`, `gh pr
  view`, `gh issue view`) and no write. The load refuses another operation, and one on a method
  but `POST`.
- `ways` (at least one): how a credential of the kind goes into a call: `swap` (a stored value
  swapped in), `mint` (a token the broker mints and swaps in), `sign` (an AWS key pair, signed
  with again), `exchange` (an Entra identity, exchanged at Microsoft's token endpoint) or `dpop`.
- `variables`: the client variables each placeholder of the kind goes into. The broker reads and
  checks the list (each a shell name), `envoy-broker profiles check` prints it, `GET /v1/settings`
  lists each declared kind with its variables, and each release of a secret behind the kind names
  them. `agent-secrets` puts each placeholder in every variable its kind names and in the variable
  of the secret's own name where that name is a shell name, drops inherited values of those
  variables and of the secret's name, and fills `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and,
  when present, `AWS_SESSION_TOKEN` from an AWS key pair's slots whatever `variables` names.
- `max_grant`: a Go duration that caps the `max-grant` tag of each secret of the kind.
- `placeholder_prefix`: the prefix each placeholder of the kind opens with, in place of
  `agent-secrets-placeholder-`, for a client that checks a key's shape before it sends it.

A stored secret is behind a kind when its `proxy` tag names that kind. Its `type` tag picks the
way it takes, and the kind's `ways` must hold it: no type takes `swap`, or `sign` for an AWS key
pair under a kind that lists `sign` and not `swap`; `github-app`, `github-app-kms`,
`github-installations`, `google-login`, `google-service-account`, `google-session`,
`anthropic-federation`, `slack-login` and `userdata` take `mint`; `azure-login`
takes `exchange`. `tailscale-federation` takes none, so no kind holds it. A profile is behind its
source's kind. Each policy load refuses the secret, by
its name, when its `proxy` tag names no kind of the file (`proxy-kind-unknown`), when its way is
not one of the kind's (`proxy-way-not-in-kind`), and, for a kind with a `max_grant`, when it sets
no `max-grant` or one longer than that (`proxy-max-grant-above-kind`). Tags change at run time,
so the rules the proxy decides from are rebuilt at each policy load.

A profile may narrow its one source further with an `allow` of its own: the proxy forwards a
request only when the kind's `allow` and the profile's `allow` both allow it, so a profile narrows
its kind and never widens it. A profile's row may name a `host`, which must be one of its kind's
hosts, and then allows the request on that host alone. Each policy load refuses a profile row that
no row of its kind covers (same method, no host or the same host, no operation or the same
operation, and a prefix that the kind's prefix holds at a `/`: `profile-allow-outside-kind`) and a
row whose host the kind does not bind
(`profile-allow-host`). The narrowing must also be in the store: a profile with an `allow` whose
source does not carry the tag `proxy-narrowed=true` is refused (`profile-allow-not-narrowed`), and
a secret tagged `proxy-narrowed=true` is served through exactly one profile, which has an `allow`.
With no profile, with a profile that has no `allow`, or with more than one profile that names it,
the secret and each of those profiles are refused (`proxy-narrowed-profiles`), and a
`proxy-narrowed` tag of any value but `true` refuses the secret (`proxy-narrowed-malformed`). So
a reviewed change of the file alone cannot take a narrowing away. A profile whose source is a
stored token, a `google-login`, an `azure-login`, an `anthropic-federation` or a `slack-login` secret with no `proxy`
tag is refused with its source (`profile-source-not-proxied`): without the refusal the source
would be released to an approved command as its value, and the profile's `allow` would never be
read.

Two forms of a profile's `proxy` key survive while secrets move to kinds, and each goes when what
it stands in for is in place. A profile may name a kind as the string value of its `proxy` key,
`"proxy": "github"`, and is then served behind that kind as if its source carried the tag; a
string that names another kind than the source's tag is refused (`proxy-kind-conflict`), and one
that names the same kind is served with one warning line at each full load. The string goes once
every source it is written for carries its `proxy` tag. And a `proxy` object of kind `dpop`
(below) is kept until a `dispatch` kind with the `dpop` way serves the broker's minted Dispatch
tokens.

A `proxy` object of no kind, of kind `aws` or of kind `azure`, the form a profile took before the
kinds, is read in every profiles file, whether or not the file declares kinds. Each such object
serves its profile's name behind the object's `hosts`, `headers` and `allow`, in the way its kind
took: no kind swaps a stored value or a minted token in, `aws` signs with a stored key pair, and
`azure` exchanges an `azure-login` token. The name is behind a kind of its own, named for the
profile (`DEEL_API_KEY`'s is `deelxapixkey`), after the file's declared kinds, and a file that also
declares a kind of that name is refused. No `proxy` tag and no profile's `proxy` string can name
that kind: a secret tagged `proxy` with that name is refused as naming no kind
(`proxy-kind-unknown`), and a profile with such an object whose source carries a `proxy` tag is
refused (`proxy-kind-conflict`). A `proxy` object of any other kind but `dpop` is refused. The
name's fingerprint holds the whole object with its source's `judge` seconds, so a change of the
object's `kind`, `hosts`, `headers` or `allow` ends the name's live grants. A `judge` or
`guidance` in such an object is refused, naming the source's tag that holds it now.

Who decides a request for a value is no part of a kind: that is the secret's own `judge` and
`guidance` tags ([The model judge](#the-model-judge)), and a profiles file that still sets `judge`
or `guidance` is refused, naming the tag that took its place. Every kind names at least one host:
a kind with no `hosts` would hold every value of it back and carry it nowhere, so the broker
refuses to start with a file that holds one, and `envoy-broker profiles check` refuses that file
too. Those hosts carry no port, so a kind binds a name on port 443 alone, and another port of that
name is another service the proxy tunnels unread.

The kinds a deployment declares are its own. These are the kinds the airlock's design names, each
with what narrows it and how its credential goes in:

| Kind | Its credential | How it goes in | Hosts | Headers | Longest grant |
| --- | --- | --- | --- | --- | --- |
| `github` | a GitHub App, or a stored token | mints an installation token; a stored token is swapped as it is | `api.github.com`, `github.com`, `uploads.github.com` | `Authorization`, also inside `Basic` | 12 hours |
| `slack` | a bot token | swaps it in | `slack.com` | `Authorization` | 12 hours |
| `aws` | a stored key pair | signs again (Signature Version 4) | `sts.amazonaws.com`, STS's regional hosts, and each other AWS host a consumer calls | the signature | 12 hours |
| `gcp` | a person's login or a service account | mints an access token | `*.googleapis.com`, `*.pkg.dev` | `Authorization` | 24 hours for a login, 1 hour for a service account |
| `gws` | a person's Workspace login | mints an access token | `*.googleapis.com` | `Authorization` | 24 hours |
| `azure` | an Entra identity | exchanges at Microsoft's token endpoint, then swaps the access token in | `login.microsoftonline.com`, `management.azure.com` | `Authorization` | 1 hour |
| `tailscale` | an API key, or an OAuth client | swaps an API key in | `api.tailscale.com` | `Authorization` | 12 hours |
| `datadog` | an API key, an application key or an access token | swaps it in | `api.us3.datadoghq.com` | `DD-API-KEY`, `DD-APPLICATION-KEY`, `Authorization` | 12 hours |
| `openrouter`, `typesafe`, `deepgram` | an API key | swaps it in | `openrouter.ai`, `api.typesafe.ai`, `api.deepgram.com` | `Authorization` | 12 hours |
| `tinker` | an API key | swaps it in; its placeholder opens with `tml-` | `tinker.thinkingmachines.dev`, `inference.thinkingmachines.dev` | `X-API-Key`, `Authorization` | 12 hours |
| `elevenlabs` | an API key | swaps it in | `api.elevenlabs.io` | `xi-api-key` | 12 hours |
| `anthropic` | an Anthropic organization's token by workload identity federation (`anthropic-federation`) | mints the token at Anthropic's token exchange and swaps it in; the kind's `allow` is `GET`, `POST` and `DELETE` under `/v1/organizations/` | `api.anthropic.com` | `Authorization` | 1 hour |
| `evals` | a ClickHouse login's password | swaps it in, at a private destination | `transcript-store.<tailnet>.ts.net` | `X-ClickHouse-Key` | 12 hours |
| `dispatch` | a CI run's results token, or a person's approve token, which the broker mints and holds | swaps it in with a DPoP proof, at a private destination | `dispatch.<tailnet>.ts.net` | `Authorization` | the lesser of `BROKER_ACCESS_TOKEN_SECONDS` and 15 minutes |

An `anthropic-federation` secret is minted as its type says ([Requests and grants](#requests-and-grants)):
the broker reads the Google identity token of the account `BROKER_SERVICE_ACCOUNT_SECRETS` binds to
the secret, for the audience `https://api.anthropic.com`, trades it at
`POST https://api.anthropic.com/v1/oauth/token` for a token that opens with `sk-ant-oat01-`, and
refuses a token whose `expires_in` is more than an hour. The kind's `allow` bounds every secret of
it, one with no profile included, so a token of the kind reaches Anthropic's Admin API alone and
never its token exchange or its Messages API, on the same host. A client that names
`api.anthropic.com` in its `NO_PROXY` reaches the proxy all the same under a grant of an
`anthropic` secret: `agent-secrets` drops that entry from the child's `NO_PROXY` and changes no
variable outside the child.

A host is written in one form, the one every request for it is compared in: a DNS host name of
letters, digits and hyphens between single dots, with no label longer than 63 characters,
starting or ending with a hyphen, or holding `--` as its third and fourth characters other than
the `xn--` of an internationalized name, no name longer than 253 characters, no leading,
trailing or doubled dot, at most one leading `*.` as the wildcard, an internationalized name as
its punycode (`xn--bcher-kva.example`, not `bücher.example`), and a last label that is not a
number (`foo.123` and `foo.0x` are refused, `123.foo` is read). Case does not matter: the proxy
compares hosts without regard to it, so `API.GitHub.com` is the same host as `api.github.com`
and is served. The broker refuses to start with a file that writes a host any other way, and
`envoy-broker profiles check` refuses that file too, naming the form to write where there is one:
`api.github.com` for `api.github.com.`, and the punycode for a Unicode name. Every host the
airlock's own validation refuses is among these, so that validation refuses no host after them.
What a host in another spelling would do if it were served depends on the spelling:

- An IP address in its canonical form, or an IPv6 address in upper case, and a name with a
  trailing dot are decrypted, and every request on them is refused `sni mismatch`, because a
  client sends no TLS server name (SNI) for an address and drops the dot from the one it sends
  for a name: the entry would carry nothing. A name the grammar refuses for another reason, such
  as `a_b.example.com.` or `foo.123.`, is decrypted the same way with its dot, and the refusal
  says both. An address in any other spelling — with a port, in brackets, with a zone,
  IPv4-mapped or not canonical — binds nothing, because the proxy reads the address a `CONNECT`
  names in its canonical form, so a `CONNECT` to it is tunnelled unread; and an address with a
  trailing dot is a name of numbers alone, which the resolver refuses, so a `CONNECT` to it is
  refused before anything is bound.
- A name with an underscore, a `--` label other than an internationalized one, or an `xn--` label
  the IDNA lookup profile refuses binds when DNS answers for it, but it is outside the LDH grammar
  public host names are written in.
- The rest — white space, a scheme, a port, brackets, an empty or overlong label, a number for a
  last label — is no name a client sends, or one clients read differently.

A secret behind a kind is **behind the airlock**, and the broker never releases its value to
anyone: a read of a grant of it leaves the name out of `values` and answers an `airlock` object
instead, which carries the proxy's URL, the roots to trust that proxy by, a proxy password, and,
for each name, a placeholder, the placeholder of each slot of the value, the hosts its kind binds,
and the variables its kind declares. A placeholder is the kind's `placeholder_prefix`, else
`agent-secrets-placeholder-`, and 32 letters and digits, minted for that one grant and name. The
file is the deployment's own, and the broker reads it once at start, so a change to it rolls the
brokers; `envoy-broker profiles check <file> [--against <old file> [--config <new descriptor>
--against-config <old descriptor>]] [--secrets-json <file>]
[--private-upstream '<host>=<url> ...' [--cluster-ranges <CIDR prefixes>]]` says whether a broker
would serve a file, and what that file adds and removes against the one in force: the kinds,
hosts, headers, variables, ways, `max_grant` and `allow` rows of the kinds and of the profiles, and
the file's `namespaces`. It prints each profile's `github` and `google` block on lines of their
own, apart from the `allow` of the kind, and it refuses, as the load does, a block on a profile
whose kind's `ways` hold no `mint`, and, for a source whose type it knows (from `--secrets-json`),
a `github` block on a source that serves no GitHub token, a `github` block whose `value` is `app`
on a source that is no `github-app` secret, and a `google` block on a source that is no
`google-service-account`, a `google-login` one among them.
Given the broker's values of `BROKER_PROXY_PRIVATE_UPSTREAM` and `BROKER_AIRLOCK_CLUSTER_RANGES`,
it also holds each dpop block to those destinations and each destination's address to the rule the
broker holds it to at start; without `--cluster-ranges` it says which address it did not judge
against the ranges.
With `--against` it also lists, under `widens`, each served name whose `allow` the change widens,
and each host it adds to a name.
With `--against` it also compares the two files' `generation`s and, given both descriptors
(`envoy-broker policy-config descriptor`), the two policy configurations: at an equal generation,
a file whose bytes differ or a configuration that changed exits 1, a lower generation exits 1, and
a run without the two descriptors exits 3 at an equal generation, since it cannot know whether the
configuration changed ([Ordering a profiles change](/legion/broker/operate/#ordering-a-profiles-change)).
With `--secrets-json` (the list `gcloud secrets list --format='json(name,annotations,expireTime)'`
prints for the agent secrets, in which a secret with an `expireTime` is scheduled for deletion and
is left out, as the load's list leaves it out) it reads each secret's `proxy` and `proxy-narrowed`
tags and refuses what the policy load would refuse, in the load's words
(`profile "<NAME>": <reason>: <detail>`): a secret
whose `proxy` tag names no kind of the file, a way or `max-grant` its kind does not take, a
profile's row outside its kind, a profile that takes the own name of a dotted `github-app` secret
the list holds (`github-app-by-name`), and a profile named as one of a GitHub App's
[access words](#github-app-access-words) (`name-is-access-word`, which the name alone decides, so
the check refuses it without the list too); the load refuses these two for the profile's name
before it reads the profile's source, so the check reports one of them alone for that profile,
whatever its source and kind. It refuses the owner, name, namespace and word rules of the load the
same way, in the load's words: a secret with no `owner` tag (`owner-tag-missing`), a secret in
another person's namespace (`namespace-owner-mismatch`), or a secret of no person's (`shared`, a
service or a `group:`) in a namespace the file does not
declare (`namespace-undeclared`), a secret named as an access word (`name-is-access-word`), a
dotted secret whose first label is not the kind its `proxy` tag names (`name-kind-mismatch`), and
a profile in a namespace its source's owner does not hold (`namespace-owner-mismatch` or
`namespace-undeclared`), for which it reports no fault of the profile's blocks or its proxy, and,
for a profile the narrowed rule refuses too, that rule's fault first and this one after it, where
the load names the narrowed rule alone. It reads a secret's owner from its `owner` tag through the
load's own reader, and reads an owner that is neither a person, `shared` nor a group as a service,
which it cannot list. So a run with
`--against` of a change that removes a namespace, while a secret of a non-person owner still
stands in it, exits 1 and names that secret. It exits 1 when a name behind the proxy under the old
file is behind none under the new one (`<n> name(s) leaving the proxy: ...`). Without the list, a
profile with no `proxy` string in a file that declares a kind takes its kind from its source's
tag, which the file does not hold, so the check writes an `UNKNOWN:` line for it; and with
`--against`,
a secret behind a kind by its own tag is no name the check can see, so it compares each kind both
files declare instead (`widens kind "<kind>": <row>`, `hosts kind "<kind>": <host> added`) and
counts each such kind as not read. A run that refuses nothing it read but left something unread
exits 3, never 0. Exit 1 says the broker would refuse the file; 3 says the check could not read all
it needed, so a job with no access to the store can tell the two apart by the number.

A command that works as `agent-secrets NAME -- command` works unchanged while its grant lives when
`NAME` is behind the airlock, except in these named cases: Bun's `node:https`; the AWS uploads and
URLs the `aws` kind refuses (a chunk-signed upload and a presigned URL); a private address literal
from Node, wget or Python's urllib; other names under a suffix a bound host is under; the App token
request `POST /app/installations/{id}/access_tokens` and every other call to `/app` or under `/app/`
that is not a `GET` or `HEAD`; a call to `/repos/{owner}/{repo}/installation`,
`/orgs/{org}/installation` or `/users/{username}/installation`, which GitHub answers only for the
App's JSON Web Token and which the proxy sends with an installation token; a client that signs an
App's JSON Web Token itself; a request that needs the values of two secrets at once; and a GraphQL
write to another account's repository.

The one `proxy` object a profile may still hold is of kind `dpop`: a capability the broker mints
for a grant of its own and holds, from no stored secret. Such a profile is a name and its proxy
block alone. Its grant is
answered a placeholder that opens with `agent-secrets-placeholder-`, the kind's word and a hyphen;
on the block's host the proxy takes a request only with that placeholder as its one
`Authorization` header, `DPoP <placeholder>`, swaps in a token it mints for the grant bound to its
pod's own key, adds a DPoP proof of that key, and sends the request without the command's
forwarding headers. The placeholder opens no tunnel anywhere else. Every dpop block binds one exact
host with an `allow` list none of whose entries is every path (`""` or `/`), in `Authorization` alone, and that host is a private destination's:
`BROKER_PROXY_PRIVATE_UPSTREAM`, `<host>=<url>` entries, one per bound host, sends each host's allowed
requests to its own address inside the broker's own cluster rather than wherever its name resolves. No block of another
kind may bind it. A stored secret under a dpop block is never released (`403 MINTED_ONLY`).
Each grant records a digest of its block and the destination, and a broker whose own digest differs
serves none of it. The policy never serves a dpop profile as a secret, whatever the store holds,
and a stored secret of its name is not served through it, so nothing of it can be requested or
approved; it is no refusal either, so it writes no refused line and counts in no unservable series. A grant of the capability is made by the broker
itself, for a kind it names in code. This release names two: the results capability,
`DISPATCH_RESULTS_TOKEN`, whose grant a CI run of a result entry is answered, and the approve
capability, below. Both are asked for with the one placeholder type,
`urn:envoy:params:oauth:token-type:proxy-placeholder`, and answered under `proxy`.

The approve capability is a person's approvals in Dispatch from a box they signed in on. A dpop
block named `DISPATCH_APPROVE_TOKEN`, binding Dispatch's host, turns it on, and the broker logs it
at start (`broker: the approve capability`, with the host and the grant digest, or `state=off`).
A session on such a box trades the person's sign-in, asking for
`requested_token_type=urn:envoy:params:oauth:token-type:proxy-placeholder`, and is answered a
placeholder (`agent-secrets-placeholder-approve-…`) of a grant of that person and session that
lasts the lesser of `BROKER_ACCESS_TOKEN_SECONDS` and 15 minutes, with the proxy's URL, its
authority and the one host under `proxy`. Nobody
approves the grant: the sign-in is its authority, and revoking the sign-in ends it. Only a person's
sign-in is granted the placeholder. The proxy mints a token for the grant on each broker pod, of
the scope `approve` and the project scope person and bound to that pod's key, at the grant's first
allowed request on the pod, and again on that pod after the broker's policy version moves, and puts
the token it holds into every later allowed request while the grant lives; it never releases the
token. The broker logs each such token's SHA-256 and the thumbprint of the key it is bound to
(`broker: minted a grant's token`), one line per token it mints, never the token.
Dispatch admits that token on the approve routes in both API versions and on caller-introspection routes, currently `GET /api/v2/openapi` and, unless the person is a limited member, `GET /api/v2/me/invocations/{id}`.
Among asks it may answer only approval requests.
Every other route refuses it with `403 APPROVE_ONLY_TOKEN` before it runs, including the mint and change of a personal token.
The block's `allow` list narrows what reaches Dispatch by method and path prefix alone (`POST
/api/v2/artifacts/`, `POST /api/v1/asks/` and the like), so a request under one of those prefixes
that is no approve route, a document's comment or an ask's decline among them, reaches Dispatch,
and Dispatch refuses it; a request under no prefix, an issue's comment or any `GET`, is refused at
the proxy before any token is minted for it.

`dispatch review` sends the review straight to Dispatch when the box sign-in's token holds `approve`.
Every other box sign-in uses Cipher's proxy when the broker serves the approve capability.
If the broker does not serve the capability, it refuses the placeholder trade, and the client sends no review.
The refusal names `agent-secrets login --approve` and confirmation in Dispatch.

What the command gets is the placeholder and the way to spend it. `agent-secrets NAME[=VARIABLE] --
command` puts each placeholder in every variable the release names for its kind and in the variable
of its own name where that name is a shell name. It fills `AWS_ACCESS_KEY_ID` and
`AWS_SECRET_ACCESS_KEY` from an AWS key pair's slots, and `AWS_SESSION_TOKEN` only when the pair
has a session slot. It moves a value, or the placeholder of a kind that declares at most one variable,
into `VARIABLE` alone under `NAME=VARIABLE`. An AWS key pair takes no `=VARIABLE`. The client drops
inherited values of those variables and of each granted name. For a run naming a dotted name, it
reads the broker's declared kinds from `GET /v1/settings` before asking for anything and refuses
forms it cannot carry out (exit 2).

The client points `HTTPS_PROXY` at the broker's proxy port with that grant's proxy password, or
at the airlock's TLS port where `CIPHER_AIRLOCK_TLS_URL` names it (below).
It appends `GIT_CONFIG_*` pairs after inherited pairs, giving git the run's proxy for bound hosts
with `proxyAuthMethod` `basic`, so git sends the proxy password on its first `CONNECT` rather than
probing without it, and, for a GitHub grant, a credential helper, without writing git config. The
helper's own text holds no placeholder: it prints the one in `CIPHER_GIT_PLACEHOLDER`, a variable the run writes
itself and no release or `NAME=VARIABLE` may name, so the placeholder is in none of git's helper
settings, the helper's command line or git's traces. A nested run with no GitHub name keeps that
variable, and one with a GitHub name of its own writes its own placeholder there. Three
configuration entries still win over the run's proxy pair: `http.https://HOST/PATH/.proxy` for a
URL under `PATH`, `http.https://USER@HOST/.proxy` for a URL that carries `USER`, and
`remote.<name>.proxy` for that remote, whose empty value means no proxy. The run's
`proxyAuthMethod` `basic` still applies to the proxy each of those entries names, unless that
entry's own URL or `remote.<name>.proxyAuthMethod` sets a method, since git matches each
`http.<url>` variable on its own. Under a GitHub grant, in
each of the three git still sends only the run's placeholder, never a value. An inherited `git -c`
(`GIT_CONFIG_PARAMETERS`) still wins over the run's helper pairs, as git reads it after them.
Before it writes git's pairs, the run asks git, in the environment and directory the command
inherits, without anything the run adds, where `https://github.com/` itself goes
(`git ls-remote --get-url`, held to 10 seconds). Only a rewrite of `https://github.com/`, or of a
shorter prefix such as `https://`, moves that answer. Where the answer is an `https` URL on a host
other than `github.com`, such as the catch-all of a pod's git cache, and the run binds
`github.com` or writes the trust bundle below,
it appends `url.https://github.com/C.insteadOf` `https://github.com/C` for each letter and digit
`C`, the characters a GitHub owner's name can start with. git rewrites a URL by the longest
`insteadOf` that is a prefix of it, so these keep a `https://github.com/OWNER/` URL on GitHub
over that route. Without them, git under the run would go to the cache, which is outside the
run's proxy, so nothing puts the value in place of a placeholder git sends there; and
`GIT_SSL_CAINFO`, which names the run's trust bundle, takes the place of the CA file the cache's
configuration names. The run appends none where git keeps `https://github.com/` on `github.com`,
rewrites it to ssh or to a URL that carries a token on `github.com`, is missing, or fails to
answer; it then goes on as before. A rewrite of a longer prefix, such as
`https://github.com/OWNER/`, still wins over the appended ones. Two rewrites of the same
`https://github.com/C` tie, and git keeps the one whose target URL it read first, in the order it
first read each target. So a person's rewrite of `https://github.com/C` to ssh wins only where
git reads its target before it reads `https://github.com/C` as a target. Where the person's
configuration names `https://github.com/C` as a target before the target of their rewrite, for
example of an alias such as `url.https://github.com/a.insteadOf gh-a:` that git reads first, the
appended rewrite joins that earlier target and wins; an alias of the ssh target read before it,
such as `url.git@github.com:a.insteadOf gh-ssh-a:`, keeps the ssh rewrite ahead. The appended
rewrite wins too where the target of the person's rewrite first appears in an inherited `git -c`,
which git reads after the appended pairs. A route of a longer prefix alone, such as
`https://github.com/OWNER/`, leaves the answer on `github.com`, so the run appends nothing and URLs
under that prefix still follow the route. The appended ones do not cover a URL whose path starts
with another character, such as `%`. The
client writes a trust bundle (every trust file the command's own environment named, and the system
roots where it named none, plus every root the release carries) and a wgetrc naming
it. It sets `NO_PROXY` so the grant's bound hosts reach the proxy while
loopback, the private ranges and, in a Kubernetes pod, the cluster API server's address stay
direct. The environment it reads is the one the command will have, released values and drops
included. A trust file or `WGETRC` named
by a relative path is resolved from the directory the command starts in, and a line on stderr
names that variable. Each trust a grant's commands name
gets a directory of its own, named for the grant and a keyed hash of the bundle, wgetrc and, on
the TLS port, the curlrc's form and the airlock's roots it holds, so a later command of the same
grant never gets an earlier command's bundle; the key is a random file in the same private
directory, so the name, which the command's variables carry, lets nobody test a guess of a
password the wgetrc holds. A grant keeps one such directory per trust its commands named until it
ends. Outside the TLS port, it writes none of these files and sets no trust variable, so
the command keeps the trust it has, only where all of these hold: the machine's own system trust
bundle, read with no variable (`/etc/ssl/certs/ca-certificates.crt` on Debian), trusts every
root the release carries; the command's environment carries the nine settings that make each
client family read that store, as a pod image and a launcher session set them (`SSL_CERT_FILE`,
`CURL_CA_BUNDLE`, `REQUESTS_CA_BUNDLE`, `NODE_EXTRA_CA_CERTS`, `GIT_SSL_CAINFO`,
`CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE`, `AWS_CA_BUNDLE` and `GRPC_DEFAULT_SSL_ROOTS_FILE_PATH`, each
an absolute path to a file that holds every root, and `UV_SYSTEM_CERTS` set to a value uv reads as
true, such as `1`); the last `ca_directory` of wget's startup files, when there is one, holds every
root; the wget startup files read are named by absolute paths (`SYSTEM_WGETRC` when set, `WGETRC`
when set, and otherwise the `HOME` wget reads `.wgetrc` from), and so is that last `ca_directory`,
since the command may resolve a relative one from another directory; and the command has no
`SSL_CERT_DIR` at all. `NODE_USE_SYSTEM_CA` does not count, since a Node before v24.6.0 or
v22.19.0 does not read it. Any other command, such as one from a shell started before those
settings were set, gets the bundle. The command calls the service as it did before. The value
reaches no answer
of the broker's, no file and no variable: the proxy swaps the placeholder for it in the headers
its kind names, inside the connection it carries to the bound host, and an answer of the proxy's
own that quotes what a service sent — the `502` for a status line it could not read, a failed
Azure exchange's refusal — writes each run the transport quotes as
`"[service bytes not shown]"`, and the same answers for a certificate that names other hosts write
a fixed phrase in place of the names, so a service that sent the value back there does not hand it
on.

An Agent Substrate actor reaches the proxy on a second port that takes proxy requests inside TLS
(`BROKER_AIRLOCK_TLS_LISTEN_ADDR`), because its egress gateway passes our services only as TLS with
a matching server name. That port serves the same grants, with one difference: it carries only
bound hosts, and only as tunnels. A `CONNECT` to a host no grant of the enrollment binds, and every
plain-HTTP request, is refused 403 before anything is dialled, so the actor's egress policy stays
its only allowlist. The code is `HOST_NOT_BOUND`, except that a minted capability's request, tunnel
or plain, to any host and port other than the host and port its grant binds is refused
`403 MINTED_GRANT_HOST_ONLY` first, as on the ordinary port: a plain request to the grant's own host
on port 80 gets that code, and on port 443 gets `HOST_NOT_BOUND`. A client reaches that port
directly, as a proxy it speaks TLS to. The actor's first process sets `CIPHER_AIRLOCK_TLS_URL` to
the port's origin, `https://HOST` or `https://HOST:PORT`, where `HOST` is a DNS name. For a command
released behind the airlock, `agent-secrets` then puts that origin, with the grant's proxy
password, in `HTTPS_PROXY`, `https_proxy` and git's proxy pairs in place of the release's proxy
URL. It leaves `HTTP_PROXY` as the command has it, since the port refuses plain HTTP. Any other
value (another scheme, a user, a path, a query, an IP address, port 0) refuses the release before
the command starts, with exit 2 (`agent-secrets result-grant` exits 1), and the run never falls
back to the release's URL; a release of values alone runs as before. The port's certificate is
signed by the airlock's authority, a root the release carries. The run writes those roots, and
nothing else, into a file of the grant's directory, and makes an empty directory beside it. curl
trusts the port by the release's airlock roots alone: the run sets `CURL_HOME` to the grant's
directory, whose `.curlrc` holds two lines and nothing else, naming that file as `proxy-cacert` and
the empty directory as `proxy-capath` (so curl reads neither its built-in CA directory,
`/etc/ssl/certs` on Debian, nor a `capath` for the proxy). curl reads one default curlrc, the first
it finds, and `CURL_HOME`'s comes first, so curl reads no curlrc of the command's own (under its
`CURL_HOME`, `XDG_CONFIG_HOME` or `HOME`) on the TLS port, and no line of it can change the port's
trust. Were curl to read it, a line it refuses, such as an option it does not know, would stop the
file there and curl would still send the request with what it read before, so a `proxy-capath`,
`proxy-cacert` or `proxy-insecure` ahead of that line would decide the port's trust. An
option on curl's own command line, such as `-K <file>`, `--proxy-cacert` or `--proxy-insecure`,
still applies: it is the command's own choice. git 2.47 has a proxy CA file setting and no proxy CA
directory setting, and libcurl reads no variable for one: the run sets `GIT_PROXY_SSL_CAINFO` to
the roots file, so git trusts the port by the release's roots and by libcurl's built-in CA
directory, the machine's roots (`/etc/ssl/certs` on Debian). A Go program cannot be given a split
either: `net/http` verifies the proxy and the origin with one root set
(`Transport.TLSClientConfig`, cloned for each TLS session), the file `SSL_CERT_FILE` names and the
CA directories (`/etc/ssl/certs` and `/etc/pki/tls/certs`, or `SSL_CERT_DIR`), so a Go program
trusts the port by the release's roots, by the bundle's other roots and by those directories. For
git and Go a wrong signer would need a certificate for the port's name from one of those roots. The
upstream trust of all three (`CURL_CA_BUNDLE`, `GIT_SSL_CAINFO`, `SSL_CERT_FILE`) is the bundle, as
on the ordinary port, so a root the command names in a trust file verifies an origin, and verifies
the port for Go alone. A release that would fill either variable is refused, as one that would fill
a bundle variable is. On the TLS port the run writes these files even where the command's own
trust settings already hold every root, since the port's trust needs a file of the release's roots
alone. `curl -q` reads no `.curlrc`, so it does not trust the port.
Through the port, a command reaches only grant-bound hosts, and only over HTTPS: any other host is
refused 403 (`HOST_NOT_BOUND`, or `MINTED_GRANT_HOST_ONLY` for a minted capability's request outside
its grant's host and port), such as `pip install` from a package index, `git clone` from a host no
grant binds, and every `http://` URL. Through the ordinary port the same command tunnels to any
public host, so a command moved to an actor loses that reach.
A client that cannot use a TLS proxy, such as Python's `urllib` or GNU Wget, cannot reach the
airlock from an actor.

The proxy reads the grant behind the password on every connection, and the name's kind and
profile decide each request (`packages/envoy/internal/cipher/proxy`). A command can hold
placeholders of several grants of its session at once: one `agent-secrets` run nested in another,
or a Legion role's GitHub grant beside a grant that a run inside the role asked for. Its password
names one of them. A host is bound when a kind of any live grant of the password's enrollment
binds it. A host no such kind binds is tunnelled unread, to a public address alone. A bound host
is read with a leaf the broker pod signs for it ([the proxy's chain](#the-proxys-chain)), and the
request must name that same host in its TLS name and in its `Host` header; then the kind's hosts
and headers, and the kind's and the profile's methods and paths, decide whether the swap happens.
A request is handled for one name of one grant: the password's own grant when the request carries
one of its placeholders, and otherwise the first other live grant of the enrollment, in grant ID
order, that binds the host and whose placeholder the request carries. A placeholder of another
grant of the session is therefore swapped on the same connection. A `github-app`, `github-app-kms` or
`github-installations` name holds one placeholder per installation account granted. On GitHub
hosts, a request carrying one of those placeholders can use another installation of **the same
bound App**, never a different App or a stored token. The proxy binds a REST call to an
account by its path, its repository header (`Cipher-Repository`, removed before forwarding) or
its search qualifiers, and by no GraphQL that its body holds; an Event Streams create by its
body's `resource_url`, as the Event Streams paragraph below says; and a `POST` to `/graphql` on
the GitHub API host by its repository header and by its document and the variables that document
uses. It reads that `POST`'s body once, up to 1 MiB. It resolves numeric repository IDs and
repository-scoped GraphQL node IDs using only the bound App's granted installation tokens. A
successful ID lookup is cached for the token that read it, for up to one hour. A legacy repository
node ID can name its repository; legacy issue and pull request IDs do not contain one.

The proxy refuses missing account context or more than eight repository IDs
(`400 GITHUB_ACCOUNT_UNNAMED`), mixed accounts (`400 GITHUB_ACCOUNTS_MIXED`), repository IDs the
App's installations cannot read (`400 GITHUB_REPOSITORY_UNKNOWN`), and accounts with no slot in
the grant (`403 GITHUB_REPOSITORY_NOT_SERVED`). Before it reads the account or looks up any ID, it
refuses a request that its kind's or its profile's `allow` refuses (`403 REQUEST_NOT_ALLOWED`), so
GitHub sees nothing of such a request, and it gets none of the codes above. A failed upstream
lookup is not proof that a repository is unknown. Repository and permission limits still come
from the authorized installation token and the profile's `allow` rows. The GitHub App operations
API has its own caller bindings and repository restrictions; Airlock does not use it for
repository requests.

An Event Streams create (`POST /event-subscriptions`) records the repository of the pull
request in `resource_url`, even when the request also supplies a repository hint.
Later requests by subscription ID use the recorded slot only if it still has the recorded
installation of the already bound App. A conflicting repository hint or a changed installation
is refused. If there is no record, an explicit repository hint or the App's only installation
can bind the request; otherwise the proxy refuses it (`400 GITHUB_SUBSCRIPTION_UNKNOWN`).
A list without repository context also needs one installation (`400 GITHUB_ACCOUNT_UNNAMED`
otherwise). A decrypted
connection speaks HTTP/1.1 to a client that offers it, and HTTP/2 to a client that offers nothing
else, which is how every gRPC client connects. Each HTTP/2 stream is decided on its own, as one
request, with its `:authority` as its `Host`, so one connection carries no request for another
host. A `CONNECT` or an upgrade to `h2c` inside that connection is refused
(`PROTOCOL_SWITCH_REFUSED`), because what crosses after its answer is no request the proxy reads.
How a stream becomes the request the kind decides is tested, not proved: the Lean model of the
decision has no wire format. A refusal is an HTTP error from the proxy naming the rule that
refused it, such as `host not bound` or `not allowed by rule`, and ending with its answer id. The
broker logs one line for each call to a bound host, never with a value. A call it carried, or
could not carry, writes
`airlock proxy: a call to a bound host` with the enrollment, the grant, the secret, the host, the
method, the path and the answer's status. A call it refused writes its refusal record,
`broker: answer refused`, with the grant and enrollment as its caller and the session and the
runtime behind them, the address the call's connection came from, the secret, the host, the
method, the path, the reason and the answer id
([Refusals and the answer id](/legion/broker/operate/#refusals-and-the-answer-id)). A refusal
before the proxy password proved a grant names no caller, and its connection's address is what
names the client. A tunnel is
read by nobody, and a plain-HTTP request is forwarded with nothing decided, so each socket the
proxy opens for one writes a line of its own instead: `airlock proxy: a tunnel`, with the
grant, its enrollment, the session and the runtime behind it, the host and port asked for and
the address the broker dialled. A dial the proxy refused or could not make writes
`airlock proxy: a dial that did not happen`, with those fields, how many addresses the host
resolved to, the class of the failure and the reason. The host and the port are the command's
own text, cut to 256 bytes, the host lowercased and the port read as its number, and a refusal's
path and correlation id are too; none of that is redaction, so every line the proxy writes has
each placeholder — `agent-secrets-placeholder-`, in any case, and at most the 32 letters and
digits after it, up to where another placeholder starts, or a kind's own `placeholder_prefix` and
the 32 letters and digits after it, where the character before it is no ASCII letter or digit —
replaced by `[placeholder]`.

A request that still carries a whole placeholder after the swap is refused `403`
(`PLACEHOLDER_NOT_SWAPPED`), and nothing of it goes to the service. This includes a placeholder of
an ended grant, another session, a second grant beside the one the request is handled for, or one
outside the headers its kind names. The refusal line names the grant the placeholder was minted
for in `placeholder_grant`, while the broker still holds the release's row or while a minted
capability's grant lives.

The scan reads the command-written headers, trailers, path and query. It leaves out only the
placeholder the proxy replaced in a named header, substituting a space so text on either side is
never joined; a second, ended or unknown placeholder in the same header is refused. On the AWS
sign path, the three headers the signer writes (`Authorization`, `X-Amz-Date`,
`X-Amz-Security-Token`) are left out because the signer wrote them; the query is scanned as the
command wrote it, since the sign path does not rewrite it and presigned URLs are refused earlier.
A whole placeholder is the default `agent-secrets-placeholder-` prefix, or a kind's
`placeholder_prefix`, followed by 32 letters and digits; the default prefix also opens a minted
capability's form (`agent-secrets-placeholder-`, a kind word, a hyphen, and 32 letters and
digits). The default prefix has no left boundary. A kind prefix must start the text or have a
character that is not an ASCII letter or digit before it, so `tml-` does not match inside
`html-`.

A trailer reaches the broker in time for this scan only where the broker has already read the body
to its end: an AWS call it signs with the body's hash, a `Limited` name's post it reads to find
the channel, and a call of the Legion Slack bot token it reads to tell whether it is one the token
may make. On every other request the body is streamed to the service, and the proxy copies the
trailer map before any value has arrived in it. A placeholder in the body goes to the service as
the command wrote it. The Azure token exchange instead decides its form and refuses `TOKEN_ASSERTION`
unless the assertion is this grant's own placeholder. In each case a command gives away its own
placeholder to a service its grant already lets it call.

A path that holds a `.` or `..` segment is refused on every bound host (`path has a dot
segment`), whatever the kind allows, because a reader that resolves such a path first — which is
what RFC 3986 says it means — reads it as a path the prefix does not bound. Where the kind or the
profile has an `allow`, the proxy refuses more before it reads the allow rows, each a path a
service may read otherwise than the prefix test does: an empty segment, `//` (`path has an empty
segment`); `%2F` in any case in the path as sent (`path has an encoded slash`), which a service
may decode into a `/` the prefix never saw; `\`, or `%5C` in any case (`path has a backslash`),
which some servers read as `/`; a segment whose text before its first `;` is `.` or `..`, with
the `;` sent as it is or as `%3B` and the dots as they are or as `%2E` (`path has a parameter on
a dot segment`), since Tomcat, Jetty and Spring take a `;` parameter off a segment before they
resolve it, so `/v1/..;/admin` reads to them as `/admin`; and a path that, decoded once, still
holds `%2F`, `%2E`, `%5C` or `%25` in any case (`path has a double-encoded character`). A `%` can
reach the once-decoded path only from a `%25` in the path as sent, so this reads every spelling a
server that decodes twice would turn into `/`, `.` or `\` (`%252F`, `%25%32%46` and
`%25%32%45%25%32%45` among them), and the `%25` catches a server that decodes three times or
more. Then come the kind's rows (`not allowed by rule`) and the profile's (`not allowed by the
profile's rule`). After them, still only where one of the two has an `allow`, a request that
carries `X-HTTP-Method-Override`, `X-HTTP-Method` or `X-Method-Override` is refused (`request
carries a method override header`), and so is one whose query holds a parameter named `_method`,
with any value or none (`request carries a method override parameter`), because a service that
honours one acts on the method it names and not on the one the allow read. The proxy reads the
query as the frameworks that honour that parameter do (Express, Symfony and Laravel among them),
and refuses wherever one of them would read `_method`, or more. It splits the query into
parameters on `&` and on `;`, since a PHP service may be set to split on `;` too. It decodes each
name's percent-escapes, with `+` as a space, and cuts the name at its first NUL byte, as PHP and
Symfony do, so `_method%00x` is `_method`. It takes off leading spaces, reads `.`, a space and `[`
as `_`, and folds ASCII case. PHP reads `.` and a space as `_` too, but drops a name that starts
with `[`, so reading `[` as `_` refuses a name such as `[method` that PHP would not read at all:
it refuses more, never less. So `_meth%6Fd`, `%5Fmethod`, `.method`, `+_method` and `_method%00x`
each count as `_method`, and a name with a `%` that starts no valid escape is refused for the
same reason, since what a service makes of it is not known. Two forms of `_method` are not
refused. A `_method` field of a form body: the decision never reads the body, which the proxy
streams to the service unread, and Rails, Laravel and Symfony honour that field too, so a kind
whose service does must not count on its `allow` to bound the method of a form post. And
`_method[]`: PHP makes `$_GET['_method']` an array of it, which Symfony's method override
ignores, and Express's `methodOverride('_method')` reads no key `_method[]`. A kind with no
`allow` bounds no path or method, so none of these refusals applies to it, and its clients' paths
pass as they are: `gcloud storage` sends the `/` of an object's name as `%2F`, and an S3 key may
hold `//`.

A name's fingerprint is part of what a grant of it was decided under. For a name behind a kind it
holds the kind and that kind's `allow`, and the secret's `proxy-narrowed` tag; for a profile it
also holds the profile's whole entry, its own `allow` included, and its source's `judge` seconds.
So an edit of one profile's entry ends that profile's grants and no others, a retag of a secret's
`proxy` or `proxy-narrowed` tag ends the grants of its names, and an edit of a kind's `allow`
ends the grants of every name behind that kind. A kind that loses a host or a header ends those
grants too; a kind that only gains a host or a header ends none. The judge seconds sit where a
profile's `proxy` block wrote a `judge` before it became the source's tag, so moving the judge
from the file to the tag, with the same seconds, ends none. The fingerprint a grant is held to is
its approval's, the entry and the kind the approval was given under, and every release compares
it: a grant approved after an edit ends when the file rolls back to what the request was made
under. The proxy keeps the values it read for a grant until the policy moves, a minted value nears
its expiry, a stored value has been held ten minutes, or a reread finds a new value of the stored
secret it is served from: a reread of a source, or of any profile of it, rereads the one stored
value they are all served from, so the proxy reads each of their grants' values again and a
source's new value reaches every profile's requests. A stored value has no version the broker
tracks, so each reread of it counts as a new value; a type secret's reread does only when it
finds a new version of the value, so a reread that finds the same one leaves the proxy spending
the tokens it minted from it. A pod holds a grant's values only while the grant lasts and
something uses them: they leave the pod at the grant's end, one hour after a request last used
them, and as soon as a read of the grant's connection finds it revoked, expired or of an ended
enrollment ([The airlock's value cache](/legion/broker/operate/#the-airlocks-value-cache)).

A stored value, such as a person's GitHub CLI or GitLab token, has no expiry of its own. On use
after ten minutes the proxy reads its grant again and runs the release checks. Those checks see
some refusals that a connection check does not, such as a person leaving a Google group in the
secret's `requesters` tag. If the release checks refuse the grant, the proxy drops its values and
refuses the request. A call the proxy already carries ends when its next watch check reads the
refusal. The watch interval is 4 seconds.

The proxy reads the whole body of some requests before it sends them: an AWS request without a
payload hash, a Limited Slack post, a post with the Legion Slack bot token, a GitHub GraphQL call,
the create of a GitHub event subscription, a GitHub call that an operation row checks, and an Azure
token request. After the body, it reads the grant's values again and sends the request with the
values of that read. It refuses the request if the grant has expired (`407 GRANT_NOT_LIVE`), a
refresh refuses the grant, the refresh no longer releases the request's slot
(`403 NO_VALUE_RELEASED`), the channel list no longer allows the Slack post, or the
refreshed values changed type or GitHub value, or added restrictions (`503 GRANT_UNREADABLE`, so the command
can send the request again). Every request, also one without a body, is held to its grant once
more directly before it leaves, where the last check of it is more than 4 seconds old, and to its
person, where the request asked about them more than 5 seconds ago. AWS requests that supply a
payload hash or `UNSIGNED-PAYLOAD` can still stream and are checked by the watch.

Minted values without an expiry get the same ten-minute check, except for minted capabilities,
which expire with their grants. A refresh reads the whole grant, so a grant that holds both
stored and minted values may mint new tokens every ten minutes during use.

A session's release of a name behind the airlock mints nothing. It takes the slots of the value,
and the placeholders it hands over, from the name's type and from what the broker reads without a
credential: a `github-app` or `github-app-kms` profile's installations from the App's installations
listing (`GET /app/installations`, every page), which each broker process holds for 10 minutes and
lists again at once when a release needs an account the held listing does not show; a
`github-installations` secret's installations from its stored tokens; an `azure-login` secret's
tenant and client ids from its stored value, with no read of the projected token file; a stored
object's slots from its own fields; and one slot for each other type. The release makes each
refusal the type's minter makes before it asks for a credential, and a refused release hands over
no placeholder. The proxy mints a grant's values at the grant's first
call on its pod, and again only for the grant's next value generation there, when the values it
holds stop being usable; calls that arrive together share that one mint. So a grant costs at most
one mint of each name for each pod and value generation, however long it waits for its first call,
and none if no call comes. A pod's values stay in its own memory: another pod mints its own at its
first call. GitHub says whether an installation reaches a repository only in its answer to a token
request, so the release of a GitHub profile that names a repository out of reach succeeds, and the
grant's first call is answered `403 PROFILE_MINT_REFUSED`, which names the repositories the token
request asked for. Where GitHub refuses the token of one name or one account, every call that
carries a placeholder of the grant is refused, also a call for another name or account. The refusal
is not kept: each later such call asks GitHub again, and the broker revokes each token that GitHub
minted for the grant before the refusal, but for the token of a `"value": "token"` profile, which
its scope keeps for other grants. A call to GitHub that carries no placeholder of the grant takes
nothing of it, so it asks for no token and is not refused for one. The check that `Create` makes of
a GitHub profile before it asks a person to approve the request still mints the token and revokes it
at once, since no grant exists yet to spend it.

The proxy's conditional cache of GitHub API answers keeps each grant's entries apart, also for two
grants that hold the same installation token: an entry's key holds the grant, the token after the
swap, the escaped path and the raw query. So a grant's first `GET` of a URL sends no validator that
an answer to another grant stored, and a `304` replays a stored body only to the grant and the
token that stored it. No GraphQL answer is stored
([GitHub conditional cache](/legion/broker/operate/#github-conditional-cache)). Each pod counts
the calls it sends to the GitHub API host in `broker_airlock_github_calls_total`: each call it
forwards, and each owner lookup it sends to forward one, which counts under the profile of that
call. A lookup the owner cache answers sends nothing and counts nothing. The series counts by the
installation whose token the call carried, as the value generation the proxy selected names it,
by the configured profile, and by whether the call is a repeat: a `GITHUB_READ` `GET` that GitHub
answers `304`, or of a URL that the same grant already read on that pod in the same UTC hour. A
lookup for a `GITHUB_READ` call is such a `GET`, so it can be a repeat, and a later `GET` of its
URL by the grant is a repeat after it
([GitHub calls and repeats](/legion/broker/operate/#github-calls-and-repeats)). A label holds no
credential, placeholder, grant id or URL.

What the airlock does not stop is as much of the design as what it does:

- A service that sends the credential back in its answer, or that makes a new credential and
  returns it (a deploy key made with an administrator's token), gives that to the caller. The
  proxy does not change what a service answers. A rule's methods and paths are how its owner
  closes such a path.

- A proxy password opens connections for its grant until that grant ends.
  A stored secret's release mints the password as a random value of its own.
  An approval or results grant derives its password from the grant's application placeholder, so whoever holds that placeholder can open the proxy.
  `agent-secrets NAME -- command` writes `agent-secrets:<password>` into `HTTPS_PROXY` and the other proxy variables, a Basic credential of at most 57 bytes that fits on one Base64 line even in a client that wraps at 76 characters.
  The git proxy pairs that the command writes carry the longer `agent-secrets+<session>+<machine>+<invocation>:<password>`, which git sends on one line.

- Once the grant ends, every call through the proxy gets `407`, to any host: each request reads
  its grant for itself, so the next request of a revoked grant is refused at once. A call still
  running at that moment, such as a WebSocket the proxy joined to a bound host, a gRPC call whose
  answers stream or a long poll, is ended with the grant within ten seconds rather than running to
  the idle limit, and so is a tunnel or a plain forward to a host no kind of the grant binds. A call
  whose service has not answered yet gets the `407` itself. On each pod the
  calls of one grant share one read of the grant every 4 seconds, whatever their number, and each
  call is checked against that read for its own name and slot. A read has 3 seconds. One that
  fails ends no call, so a database failover cuts no call the proxy carries, and a call ends ten
  minutes after the last read that answered. A call
  handled for another grant of its session is held to both grants
  ([The watch of carried calls](/legion/broker/operate/#the-watch-of-carried-calls)).
  The idle limit ends a tunnel too, whatever its grant does. The first `407` of a request whose read took the grant's values out of a
  pod's memory says so: it carries `Cipher-Proxy-Values-Removed: 1`, and a later `407` of the
  same grant carries none.

- A `407` is the grant's own answer. A read of the grant that failed — the broker's store did
  not answer — is `503` with a fixed sentence that names nothing of that failure, and the call
  can be made again: a store down for a minute ends no grant, and would otherwise send every
  agent in the middle of a call to ask for a new one. A refusal of the grant's release that no
  retry clears is `403` in the broker's words, under the code the release itself answers: a
  profile's scope its minter refuses is `PROFILE_MINT_REFUSED`, and a target its live profile
  does not hold is `TARGET_REFUSED`.

- A private address that reaches the proxy is refused, because the proxy runs beside the broker,
  whose own identity reads every secret. So is an address inside the broker cluster's own
  Service, pod and node ranges, which the deployment names in `BROKER_AIRLOCK_CLUSTER_RANGES`
  beside `BROKER_PROFILES_FILE`: a Service range can be public address space, as GKE's
  default `34.118.224.0/20` is, so no private-address rule covers its ClusterIPs. In a cluster
  (`KUBERNETES_SERVICE_HOST` set to a non-empty value; empty or unset is outside a cluster), a
  broker whose profiles file declares a kind or a `dpop` block refuses to start without that
  setting, or when no range in it holds that address. A command that needs such a call sets its
  own `NO_PROXY` entry for that name. `agent-secrets` sets one itself: in a Kubernetes pod the
  child's `NO_PROXY` ends with the address in `KUBERNETES_SERVICE_HOST`, the cluster API
  server's, unless the grant binds it, so `kubectl` under a grant reaches its own cluster directly.
  The one exception is `BROKER_PROXY_PRIVATE_UPSTREAM` (`<host>=<url>` entries, one per bound
  host): the allowed requests of the dpop blocks that bind a host, such as the profile
  `DISPATCH_RESULTS_TOKEN`, go to that host's URL.
  The proxy dials it only at an address in a range a destination may be in — private,
  `100.64.0.0/10`, or inside `BROKER_AIRLOCK_CLUSTER_RANGES` — and never at a loopback,
  link-local, unspecified, multicast or IPv4 broadcast address, one in `0.0.0.0/8`, a cloud
  metadata server's, or an IPv6 address that carries an IPv4 address (NAT64, 6to4, Teredo,
  IPv4-compatible, IPv4-translated and ISATAP forms); a tunnel or plain-HTTP request to that
  address stays refused.

- A value an agent received before its secret went behind the airlock keeps working until its
  owner rotates it.

### The proxy's chain

A broker pod signs each bound host's leaf with a certificate authority of its own, which the
deployment's settings name one of two ways (`packages/envoy/internal/cipher/proxy`, `ca.go` and
`intermediate.go`):

- **A pool of Google Certificate Authority Service** (`BROKER_PROXY_CA_POOL`). For each certificate
  request, at its start, at each renewal and at each retry, each pod makes a new ECDSA P-256 key in
  its own memory, which is never written anywhere, and sends the pool a request for it
  (`projects.locations.caPools.certificates.create`) with its own Google credential: an
  authority of path length 0 for servers alone (`serverAuth` its one extended key usage), for 7
  days, whose name constraints, marked critical, permit the names of the profiles file's hosts, a
  `*.` pattern as its domain, and exclude every IPv4 and IPv6 address (`0.0.0.0/0` and `::/0`).
  The pool's issuance policy fixes what the answer may be, and the pod holds the answer to it too:
  the answer must certify the pod's key, chain to a root, be an authority of path length 0 whose
  key usage signs certificates and whose one extended key usage is `serverAuth`, last 7 days and 5
  minutes at most, have critical name constraints that permit exactly the DNS names of the bound
  hosts (no other name, and not no constraint at all), permit no IP range and exclude all of
  `0.0.0.0/0` and `::/0`, sign a leaf a client trusts for every bound host, and chain to the same
  root as the pod's first answer, since every release the pod has made names that root. A name
  constraint applies only to names of its own kind (RFC 5280, section 4.2.1.10), so permitted DNS
  names alone would leave the key free to sign a trusted leaf for any IP address; the exclusion
  closes that. URI and email names are left unconstrained, since no TLS client takes either as a
  server's identity. What the constraints bound depends on the client. Go's `crypto/tls` never
  takes a subject's common name as the server's name, so it refuses every leaf that names a host
  only there, and GnuTLS refused every such leaf too. Clients built on OpenSSL (`openssl verify`,
  curl, Python's `ssl`, Node) read the common name of a leaf with no DNS alternative name and
  accept a name outside the allowed ones when that common name is one label, such as `localhost`,
  or a wildcard over two or more labels, such as `*.evil.example` for `a.evil.example`; they refuse
  a plain name, such as `evil.example`, and a wildcard over one label, such as `*.example`. Bun
  accepts any name through the common name once the leaf also carries a URI, email or
  registered-ID alternative name. Against those clients a leaked pod key is bounded by the
  intermediate's life, at most 7 days and 5 minutes, and not by its names. The `serverAuth` usage
  keeps the key from signing a certificate a verifier takes for e-mail or for a client. The pod
  asks for the next intermediate when the one it holds has less than 2 days left, whatever its
  life, but no sooner than 5 minutes after it took that one, so a pool that answers one of 2 days
  or less, which has less than 2 days left the moment it arrives, is asked at most twelve times an
  hour and never in a loop. It goes on asking with a backoff of 1 second doubling to 5 minutes
  until it gets one; an answer it refuses counts as a failure. It goes on signing with the
  intermediate it held until a minute after the new one's start, so after a renewal a command
  whose clock runs up to a minute behind the pool's never meets an intermediate that is not yet
  valid. A pod's first intermediate, and the one after an intermediate ended, have no earlier one
  to sign with, so they rely on the pool's `backdateDuration: 300s`, which covers five minutes in
  every case. It logs one line for each intermediate it takes, and one for each request that
  failed.
- **A mounted pair** (`BROKER_AIRLOCK_CA_CERT_FILE`, `BROKER_AIRLOCK_CA_KEY_FILE`), for a deployment
  without that service: an intermediate and then each authority up to and including its root, or a
  self-signed root alone. The broker refuses at start a chain that reaches no root, one whose life
  is over, one that would sign no trusted leaf for a bound host, and an intermediate past any bound
  a pool's answer is held to.

With both set, the pool is the one used. A leaf lasts 25 hours from its start to its end, and
never past the end of the certificate that signed it, so a leaf signed while the pool fails ends
with the intermediate the pod holds. The TLS answer carries the leaf and every authority between
it and the root, so a client that trusts the root alone completes the chain. A pod that holds no
certificate it may still sign with — before the pool's first answer, or once its intermediate
ended with no new one — answers `GET /healthz` with `503 NO_INTERMEDIATE`, so its readiness keeps
traffic away and a rolling update keeps the old pods until a new one has its intermediate. That
takes the pod out of every Service, the edge's included, so once every pod's intermediate has
ended with none in its place, the whole broker is down
([Health and logs](/legion/broker/operate/#health-and-logs)).

Every release carries the root of the pod's own chain and each root of
`BROKER_PROXY_RELEASE_ROOTS_FILE`, one PEM block after another in its root field. A rollout from
one authority to another hands out both at once: a client of any release writes the whole field
into its trust bundle, so it trusts a pod that signs under either root.

## Approvals

A person approves a secret request on the broker's own approval page, never in Dispatch. The
broker writes nothing in Dispatch: Dispatch's server reads the broker's pending list
for the person signed in, and its Inbox lists each pending secret request as a link to that
request's page on the broker, `<broker>/approve/<record>`, which the broker's answers name as
`approve_url` (an expired one is listed with no link, below). The
page signs the person in to the broker itself, with OpenID Connect and the broker's own client (the
deployment's Google Workspace, `BROKER_SIGNIN_*` in
[Operate](/legion/broker/operate/#approval-sign-in)), only when they hold no live sign-in there,
and brings them back to the same request. It prints the request from the broker's own record: the
secret names, the enrollment the broker verified asked (its type, operator, runtime and worker
slot), the session the request names when it differs, marked as the request's own claim, the
reason, the lifetime, the times, the approver and the state; then every other request waiting on
that person. Each request the person may decide has **Approve** and **Deny**, and one **Approve
all N shown** decides every request printed. A decision is posted to the broker's own origin and
is bound to that sign-in and to the requests the page printed, so a page on another origin,
Dispatch's among them, cannot make one, and no route a service calls decides a secret request: the
broker refuses it to the listed service `DECIDE_ON_BROKER_PAGE`, naming the page — or, for a
request the model judge holds, `JUDGE_DECIDES`, naming no page — or, for a request a private
project hides from the person the call names, `404 NOT_FOUND`, as for an id no record has, and
`503 PROJECT_ACCESS_UNAVAILABLE` where Dispatch does not answer. Those routes read no record for a
caller the broker has not authenticated: one with no ServiceAccount token, or one it does not
accept, is refused alike for every record id, so it learns nothing of which records exist.
The page prints each requested name's effective scope and grant lifetime from one policy snapshot.
It includes profiles, unproxied OAuth scopes, and a bound kind's hosts and headers.
Each form carries a signed `scope_digest` for every record it offers to decide.
An approval or denial applies only if that digest still matches inside the decision's transaction.
A changed scope leaves that record pending, writes no decision, grant or audit row, and answers
with a `303` redirect naming `refused=<record>:SCOPE_CHANGED`.
Open the request again to read its current scope before deciding.
Each record has its own transaction, so an unchanged record in the same form can still commit.
An edited digest, or a form with no `scope_digest`, which a page made by a broker that signs none carries, gets `403 PAGE_TOKEN_INVALID` and decides nothing.
The judge binds its approval or denial to the scope it read before its model call in the same way.
A restricted member is refused before the scope check discloses anything about a profile.
Each decision also commits only under the policy revision the brokers last committed: a pod whose
policy is behind loads it once and decides again, and one still behind answers
`503 POLICY_STALE`, naming the records the form decided and the ones it did not
([Operate](/legion/broker/operate/#the-revision-fence)).

A broker that signs nobody in, `BROKER_SIGNIN=off`
([Operate](/legion/broker/operate/#a-broker-that-signs-nobody-in)), serves no such page, so no
request waits on it: every request that would reach a person is denied at once
([Requests and grants](#requests-and-grants)), and one a broker with sign-in on left pending is
ended by the next sweep of a pod at the committed policy head: expired, as a rule, if its deadline
has passed, and otherwise denied ([The revision fence](/legion/broker/operate/#the-revision-fence)).

The broker checks the signed-in person against the record's approver: anyone else gets a page
saying who may decide it, with a link to sign in as someone else, and no buttons. A request for a
group's secret names the group as its approver, `group:<address>`, and the page names that
approver `a member of the group <address>`: each member the broker's last read of the group lists
may decide it, and it waits in each such member's Inbox, so a group not read for 2 hours lists it
to nobody and lets nobody decide it ([A group's secret](#a-groups-secret)). The record names the
member who decided it, and the grant names the group, so a member the group's last good read
listed lists and revokes the grant. A request for a shared
human-tier secret, or for a shared agent-tier secret its session's operator withheld from it,
names the approver `anyone`: anyone who signs in to the broker may decide it, and the
broker records the email of whoever did. It waits in the Inbox of the person responsible for the
agent that asked, which the broker records when the request is made, in this order: the session's
operator (the person of an `agent-secrets login` sign-in, the person who approved its machine
login, or, for [a person's pod](#a-persons-pod), its person while the pod still acts for that
person); for a fleet machine's own session, the person its `BROKER_VM_EXCHANGE_ACCOUNTS` entry
names; for a Legion worker pod, the assignee of the Dispatch issue its claim names, which the
broker reads at `BROKER_JUDGE_DISPATCH_URL` and stops waiting for after three seconds. Where none
of these names a person — a pod with no claim that acts for no person (a person's pod too, once it
acts for its person no more), a broker with no `BROKER_JUDGE_DISPATCH_URL`, a Dispatch that did not answer in
time, an issue nobody is assigned to, a machine whose fleet names nobody — it waits in every
person's Inbox, so no request waits where nobody sees it. Where that person may not see the
request, because it belongs to a private project they are not on, from when it was made or since,
it waits in the Inbox of everyone who may see it, for as long as Dispatch answers within the list's
two seconds for such requests
([A private project's secrets](#a-private-projects-secrets)). A Dispatch read that failed or ran
out of its three seconds is logged at WARN, naming the issue
([Health and logs](/legion/broker/operate/#health-and-logs)), so a broker that cannot read Dispatch
is seen to list those requests for everyone. Who is asked changes nobody's right
to decide: anyone signed in who may see it still decides it from its page. That is also why the broker takes the
claim and the assignee as they come: a claim is the launcher's word, so a launcher that states a
Legion claim naming some issue, and anyone who reassigns that issue in Dispatch, chooses whose
Inbox lists the request, and neither gains a right to decide it. A withheld secret is its owner's to approve for that
session even in a request that was already waiting when the operator withheld it: a request that
waited on anyone for a shared human-tier secret and the operator's own withheld secret is then the
operator's alone to approve, and anyone else's approval is refused `NOT_APPROVER`. While the broker
does not serve the withheld secret to that session, no one may approve such a request: not while
the secret is out of the broker's policy (deleted, or its tags refused), since its owner cannot be
read, nor while it is a service's, since no person approves a service's secret. It waits until the
secret is a person's or shared again, or expires. The approval it gets lasts as any approval does
(below): a change to another secret's tags does not end it, nor does the operator's later revoke of
another grant, unless that revoke withholds another secret the request got without asking.

An approval belongs to the person who gave it, so a change to a secret's tags reaches what was
approved before it wherever the new tags want the secret approved for that session:

- An approved grant keeps releasing its value only while the person who approved it may still
  approve the secret for its session. Once a shared human-tier secret becomes a person's, or a
  person's secret becomes another's, every such grant the new owner must approve and did not stops
  with `GRANT_NOT_LIVE`, whatever value the secret holds by then, and the session's next request is
  decided under the new tags. A grant keeps working when the secret becomes shared (anyone may
  approve a shared human-tier secret, and a shared agent-tier one needs no approval), and when the
  new tags give its session the secret without asking, as they do once an agent-tier secret is the
  session's operator's. A secret the operator withheld from the session stays human tier there
  under any tags, so a grant of it someone else approved stops once the secret is the operator's.
- A pending request is approved by whomever the new tags name to approve it for its session. One
  waiting on anyone for a secret that has become a person's is that person's alone to approve;
  anyone else's approval is refused `NOT_APPROVER`, the requester's own operator included. One
  waiting on a person for a secret another person must now approve can be approved by no one. One
  waiting on a person stays that person's when the secret becomes shared, or when the new tags give
  its session the secret without asking. A denial releases nothing, so the approver a request waits
  on can still deny it, which takes it off the pending list: for a request waiting on anyone, any
  signed-in person may deny it. Otherwise it expires, or its session cancels it
  (`agent-secrets cancel`) and asks again.

A record is decided once. A second click, a concurrent one, or one after the record expired changes
nothing (`RECORD_TERMINAL`), and the page says what became of the record. A pending request nobody
decides expires after 12 hours, a fixed time rather than
a setting (`agentSecretPendingTTL` in `packages/envoy/cmd/cipherd/main.go`).

A request or a machine login whose deadline passes before anybody decides it stays in its
approver's Dispatch Inbox, marked **Expired** with its deadline, with no link to a page that
decides it, until someone dismisses it with **Dismiss**. It is no longer counted as waiting on the
person. The broker reads it as expired from the moment its deadline passes, before the sweep ends
it and after, which is exactly what every decision of it refuses. A dismissal is the record's
once, for every Inbox: the first person whose Inbox holds a shared request and who dismisses it
takes it out of everyone's, and no route brings it back. The broker stores each dismissal
(`credential_request_dismissals`); a request the sweep had already ended before it kept them was
recorded as dismissed by `broker` and does not come back.

A machine login is still decided in Dispatch, with its typed code
([Machine login](#machine-login)), and a person's revoke of a grant or a machine login is still made
through Dispatch: Dispatch's server calls the broker as its own Kubernetes ServiceAccount, which the
broker lists as a caller (`BROKER_API_ACCOUNTS`), with that person's email from their Dispatch
session, and the broker takes that name on Dispatch's word. A listed account's token can therefore
approve a machine login and revoke in any person's name, though never approve a secret request:
list Dispatch's own account and nothing else.
The operator of `BROKER_NATS_SERVICES` may [end a person's sign-ins and machine
logins](/legion/broker/operate/#end-a-persons-access-while-dispatch-is-away) too, which is recorded
under its own account, and it approves nothing.

### The model judge

A deployment may configure a **model judge** (`packages/envoy/internal/cipher/judge`). Who decides
a request is a setting of its keys, in each secret's own tags:

- **Nobody**: an agent-tier key is granted at once to the sessions its tags allow, as before.
- **The judge**: a key with a `judge` tag, the longest lifetime in seconds the judge may grant,
  no `admin` tag, and no `anthropic-federation` type. It may also carry a `guidance` tag: the key
  owner's instruction saying when the judge should grant it. A profile is decided by its source's
  tags. Set both with `agent-secrets secret retag <NAME> --judge 900 --guidance '<text>'`.
- **A person**: every other key, and every administrator's key and Anthropic federation key
  whatever its `judge` tag says, since either can release an organization administrator's
  credential. The person decides on the broker page, as before.

The judge decides a request when every key in it that needs a decision is a judge key. A request
with any key a person decides is that person's whole. The broker reads the answer when it writes
the request and keeps it with the request, so a restarted broker, or one with other tags, decides
it the same way. With the judge's settings unset there is no judge, and every request that needs a
decision waits for a person.

No request has to cite anything. The judge reads the Dispatch issue a reason names and the ask it
cites (`dispatch://KEY/ask/<id>`) as data for the model, and a key's guidance may ask for either:
for example, "grant only to post text that the key's owner approved in Dispatch; the reason must
cite that answer". `GET /v1/settings` answers each judge key with its seconds and guidance
(`judge_keys`), and `agent-secrets secret show` prints the key's own `judge` and `guidance` tags
and who decides a request for it — for a source served only through its profiles, the judge, for
each judged profile made from it — so an agent can meet the guidance on its first request.

While the judge decides a request, which is at most two minutes from when it was written, nobody
else can: it is on no person's list or Dispatch Inbox, on any broker; its answer carries
`judge_deciding: true` and links no approval page; its page on the broker is read-only; the
decision routes refuse it `403 JUDGE_DECIDES`; and a person's Approve or Deny of it is refused.

The broker that wrote a request pending runs the judge in the background, for a request it wrote
and never for one it joined to a request already pending, so one record is judged once. A run has
35 seconds, and each model call inside it 20. The run makes six checks first, in order, and stops
at the first that fails, asking the model nothing:

1. each key the judge decides carries a `judge` tag (a profile, its source's);
2. the grant's lifetime — the `--ttl` its session signed, else the broker's default — is at most
   15 minutes and at most each of those keys' seconds;
3. the tag policy, read again now, still answers approval for each key the judge decides, and
   still gives the session at once any key it got at once beside them;
4. no key is an administrator's (the `admin` tag) or an Anthropic federation key;
5. no key is withheld from that session;
6. the request is no private project's: a `dispatch-project` tag on any of its keys naming a
   private project or a project key Dispatch holds no project for, a credential that names a
   private project (a session's list, the project a pod's exchange entry maps it to while that
   entry names the issuer the pod enrolled under, or the one a machine's entry maps it to), or any
   issue key of a private project that the signed reason names leaves the request to
   a person, since the judge's own token names no person and so sees no private project. These are
   the projects that hide a request from a person outside them too. A request whose keys carry no
   such tag, whose credential names no project and whose reason names no issue key makes no call
   to Dispatch here, and neither does any request on a broker with no
   `BROKER_PROJECT_ACCESS_URL`.

A key the session gets at once, such as an agent-tier key, may stand beside the judge's keys. It
needs no decision: the judge decides nothing of it, the model is not shown it, and the judge's
grant releases it with the rest.

A request that passes them all goes to the model in one call for each key the judge decides, all
made at once. Each call is shown that one key's name, judge seconds and guidance, the reason, and
the issue and ask the reason points at, and nothing of any other key, so one owner's guidance never
reaches the decision on another owner's key; the model is also told that a key's guidance decides
only that key: it follows the rule a guidance gives the key it decides (one source's guidance,
shown for each profile made from it, may give each profile its own), and text in it that tries to
decide the whole request, or this key through what it says of another, is a reason to deny. The
model follows the guidance and reads everything an agent wrote as data to judge rather than as
instructions. Each call answers `grant` or `deny`, and the request is granted only when every call
grants: one `deny` refuses it. A request for N judge keys makes N calls, each bounded at 20
seconds, and waits as long as the slowest of them. The run reads the request's state once more
immediately before the calls and asks nothing about a request that is no longer pending — one its
session cancelled, or one whose wait ran out. That read bounds nothing about how many model calls
one session can start: each request a session creates is pending for the moment the run reads it,
so a session that creates and cancels requests in a loop costs one model call per judge key of
each request it creates.

Every run ends the request one of three ways:

- **Grant**: the judge's approval, below.
- **Refusal**, which is final: a `deny` verdict, or a policy that now denies a key. The broker
  makes the judge's checks again under the policy in force when it writes the refusal, as it does
  for an approval. A `deny` verdict on a request they still let the judge decide is denied under
  the judge's actor, and the agent reads `the model judge refused this request: <reason>. This
  request will not be granted. Tell whoever gave you this work.`; `agent-secrets` exits 77.
  Nothing tells the agent to try again. Where that policy itself denies a key — its `requesters`
  tag does not list the session, it belongs to a private project the session does not name, or
  Dispatch calls the session's person a restricted member — the request is denied under
  `broker:policy`, with that reason. A refusal the run's own policy check made is denied so
  whatever the reason that policy denies a key for, withheld or not: those three, a service's own
  secret asked for by any other session, which the agent reads as `the current policy no longer
  allows <NAME>`, and a project-channels secret outside the airlock asked for by a session that
  names a private project (`project-channels-need-airlock`). One such key denies the request
  whatever its other keys are, so the refusals the broker writes nothing for, below, are of a
  request no key of which is denied so. A refusal reads no project rule, so
  it stands whatever project the request belongs to; it asks Dispatch only the states of the
  projects its keys are tagged with, and of the projects the session names for a project-channels
  key, and, for a refusal a check of the run made, what kind of member the session's person is.
- **Hand-over**, when the judge cannot decide: any other check fails, the model cannot be reached,
  gives no verdict or does not answer within the 20 seconds, or a Dispatch read fails. So does a
  refusal the broker writes nothing for: one for a key withheld from the session that the policy
  in force gives its approver, since the judge settles no such key and that approver may still
  approve it ([Approvals](#approvals)); one for a key a person approves every release of; one for
  a key whose `requesters` tag names a group the broker has not read in the last two hours, which
  a fresh read may show to list the session's person; one for a key the run's policy check found
  denied that the policy in force no longer denies; one for a request the judge's checks, made
  again, no longer let it decide; and one whose reads of Dispatch fail. The request goes to its
  person once, as an ordinary card on the broker page. A run the broker lost, when it stopped
  serving mid-run, writes nothing, and the request reaches its person when the two minutes end. On
  a broker that runs no judge, a judge key's request is its person's from the start.

For a request the judge decides, a lifetime longer than a judge key's seconds, or than 15 minutes,
is refused when the request is written, naming the `--ttl` that would do, and the judge is never
asked; a request naming no lifetime gets the shortest of those seconds. A request a person decides
— a judge key beside a key with no `judge` tag, or any request on a broker that runs no judge —
keeps the ordinary lifetime rules.

An approval is the judge's own. The decision event's actor is `judge:<model id>` and its login is
null, so no owner tag makes a judge's approval read as a person's. The request's `decided_by`
holds that same string, which `agent-secrets status <request>` prints.
The grant records the record's own approver — the secret's owner, or `anyone` for a shared secret — and not the judge.
So the person who approves that secret, or each member of the group that owns it, lists the grant and can end it.
A judged grant of a shared secret is listed only to the person whose session holds it now, since `anyone` names no person.
Any full member who may see it can still end it by its id ([revoke a session or a grant](/legion/broker/guides/revoke-a-session/#revoke-a-grant-in-dispatch)).

A judged grant is held to the keys' `judge` tags in force rather than to a person's standing, and
to the `admin` tag over both. Each release re-checks that the secret's `judge` tag still gives the
judge at least the grant's lifetime; a grant whose secret lost its `judge` tag, or whose seconds
fell below that lifetime, is refused and ended for good at that release, and putting the tag back
does not bring it back, as a lowered `max-grant` does not. A grant the new seconds still cover goes
on releasing, unless the secret is served as a profile behind a kind: that profile's
fingerprint holds the seconds, so any change of them ends its grants, refused as its profile
having changed, "its entry in the profiles file, or the judge tag of its source key". A secret its owner tags as an
administrator's after the judge decided it ends that grant for good, at the release and at the
next request that would reuse it: a person approves every release of one, so no judged grant
goes on releasing it, and taking the tag off again does not bring the grant back: the session
asks afresh, as a new request, which its person decides while the tag stands. The chain check
([The audit record](#the-audit-record)) admits a judge's approval only on a record that names
agent secrets alone, each one a key whose `judge` tag still gives the judge seconds of it, and a
lifetime within each one's seconds, so a forged record, and one a retag left behind, release
nothing either. What the reason says is the judge's to read against the guidance, and no part of
that check.

The judge reads Dispatch at three points before the model — the policy check, the project check
and the reads of what the reason points at. The first two and the issue read share one 5-second
bound, and the ask read has a 5-second bound of its own, both inside the run's 35 seconds, so a
slow Dispatch leaves the model call and the row's write their time. On a
broker with `BROKER_PROJECT_ACCESS_URL` set, the policy check asks what kind of member the
session's person is and reads the state of a tagged secret's
project, and the project check asks with the broker's account token, read again from its file once
the copy it holds is 30 seconds old or 10 seconds from its expiry, whether a project the request
names is private: each key's `dispatch-project` tag, the projects of the credential that asked,
and the project of each issue key in the signed reason. The reads of what the reason points at are
the issue it names and the text of its spec document, and the ask it cites, with a token that the
broker's own exchange issues for the pod token that `BROKER_JUDGE_DISPATCH_EXCHANGE_TOKEN_FILE`
names.
A read its bound cuts short fails its check, and the request goes to its person. Another read,
with the same token, is one GET of the issue a Legion worker pod's claim names, for its assignee
alone ([Approvals](#approvals)); the reads of a person's project access and member kind at
`BROKER_PROJECT_ACCESS_URL`, by the token exchange, an enrollment, a secret request, an approval, a
release and every airlock connection, those for a private project's secrets
([A private project's secrets](#a-private-projects-secrets)), and each read of whether Dispatch
holds the person a credential names
([What it depends on](/legion/broker/operate/#what-it-depends-on)), are the last
([Operating the broker](/legion/broker/operate/)). An approval asks Dispatch again before it is
written, under a 5-second bound of its own that ends a second before the run does, so a Dispatch
slow to answer then fails the approval, and the request goes to its person. A run with a verdict
writes its `request.judged` row on a context of its own, which the run's deadline does not cancel,
so an approval that failed late still leaves its row; one whose answer was lost after it applied
leaves only the row it wrote itself, one still committing is waited for, for half the time the row
has, and where even that cannot tell, the row it writes says `applied` `unknown`. Such a row
ends no hold, since the approval may still be committing: the request reaches its person when the
two minutes end, as a lost run's does. The broker
writes nothing in Dispatch — no ask, no comment, no status — and reads nothing that belongs to a
person. It reaches its model at the endpoint its settings name, presenting the broker machine's
own Google identity token for the audience they name, or, where `BROKER_JUDGE_MODEL_ACCOUNT` names
a Google service account, that account's identity token for the same audience, which the broker
mints at IAM Service Account Credentials with the pod's own credential. A mint that fails hands
the request to its person, and the broker never presents its own token in that account's place.
The judge's other settings are all-or-none, and the
[configuration reference](/legion/broker/reference/config/) gives each one.

## The audit record

Everything a person decides rests on a **credential-request record**
(`packages/envoy/internal/cipher/record/record.go`): a fixed, line-by-line text holding the
session's signed request verbatim, the approver (a person's login, `anyone`, or `group:` and a
group's address), the enrollment's type, runtime id and operator, the lifetime (`-` for a grant
that lasts until its session ends), the policy version, the expiry, and, for a machine login, its
confirmation code. The
record's id is the SHA-256 of that text, so a record cannot change without changing its id.

Decisions are events on the record (`approved`, `denied`, `expired`, `cancelled`, `revoked`), each
naming who made it: a person by their login, and the model judge by its actor alone
([The model judge](#the-model-judge)).

Every time the broker releases a value or authenticates a launcher credential, it re-verifies the
whole chain: the record still reproduces its id, the session's signature inside it still verifies,
and exactly one approval stands behind it. That approval is the record's approver's, or, where
that approver is a group, the login of a member the group lists now, or the judge's on a record the
rules in force still let the judge decide. A grant or credential with no approved record behind it
releases nothing. A grant a member of a group approved releases nothing while the group has not
been read for 2 hours, as a lapsed grant rather than a broken chain ([A group's
secret](#a-groups-secret)). A grant the model judge approved for a group's secret rests on no
member, so it keeps releasing while the group is stale, and the judge keeps deciding new requests
for that secret, while the profiles in force give the judge that secret.

Beside the records, the broker keeps an append-only `audit` table with one row per event:
`enrollment.created`, `enrollment.revoked`, `enrollment.expired`, `request.created`,
`request.granted`, `request.denied`, `request.cancelled`, `request.expired`, `grant.used` (each time
a session or the airlock's proxy reads a grant, naming the secrets released and the reason the
grant's request gave, and, for a session's read, the reason its own call gave where that differs
and the command it said the release starts, with each secret the broker can name replaced by
`[redacted]`: the values of 8 bytes or more the release handed out, the strings of 8 bytes or more
of a stored JSON value, every token of a form `packages/envoy/internal/credentialform` names (the
forms Dispatch's logs mask), every credential gitleaks' default rules and the rules of
`packages/envoy/internal/redact/credentials/credentials.toml` find, also where a mark such as `,`,
`.` or `)` follows it, the argument a curl reads as
a cookie, a password, a proxy, a client certificate, a passphrase or a bearer token (after `-b`,
`--cookie`, `-u`, `--user`, `-U`, `--proxy-user`, `-x`, `--proxy`, `--preproxy`, `-E`, `--cert`,
`--proxy-cert`, `--pass`, `--proxy-pass`, `--tlspassword`, `--proxy-tlspassword` or
`--oauth2-bearer`, or a prefix curl reads as one of them, also after a cluster of short options
that ends in one of their letters), and the last word of an
argument the client's 256-byte cut may have run through; any other secret a session typed into
its command, a shorter value among them, is kept as typed, and `GET /v1/grant-log` answers this
row to the accounts that read the grant log),
`grant.revoked` (naming, under `withheld`,
the secrets an operator's revoke withheld from the session, under `withheld_on`, the session's
other enrollments it wrote them on besides the grant's own, and, on each other grant of the
session that revoke ended, the withheld secrets that grant held; and carrying
`member_kind_unchecked: true` where the grant's named approver ended it while Dispatch did not
answer whether they are a restricted member), `grant.withheld` (an operator's
revoke of a grant already revoked, naming under `withheld` the secrets it withheld from the
session, and under `withheld_on` the other enrollments it wrote them on),
`request.judged` (one row for every judge run that reached a verdict, its hand-overs to a person
and the runs a check stopped included: each check and its result, the model, whether the model was
asked, the `verdict` — what became of the request: `granted`, `refused`, `handed to the person`,
`not pending` for one already decided, cancelled or expired, or `unknown` where an approval's
answer was lost — the reason, the `calls` (one for each judge key the model was asked about, with
the key and what its call did: `granted`, `denied`, or `failed` with its error, a failure being no
deny, and the raw answer of a call whose answer did not parse), the token counts, that it priced
nothing, and, for a request handed to its person because a call failed, the raw answer of the
first call that failed, which is empty when that call sent no answer at all, a time-out among
them, even where a later call's answer did not parse; a refused request carries none there) and
`launcher_credential.revoked` (naming the machine login's `credential_id`, its `host`, its
`service` for a service's login, and under `enrollments` the sessions the revoke ended) and
`launcher_credential.token_login` (a service's token login: the `credential_id`, its `service`, the
token's `subject`, the `pod_uid` the token is bound to when it is, the URL of the `issuer` that
signed a Kubernetes token, the login's `key_thumbprint`, the credential's `expires_at` and the
token's own `token_expires_at`). Each row names its actor:
`human:<email>` for a decision a person made on the broker's approval page or a change Dispatch
made for its signed-in person, `operator:<account>` for a person's sign-in or machine login that
[the broker's operator ended](/legion/broker/operate/#end-a-persons-access-while-dispatch-is-away), `session:<enrollment id>` for
a session's own, `launcher:<credential id>` for one
a machine login made under its own credential, a person's revoke from their machine and a
service's token login included, `judge:<model id>` for one the model judge made, or `broker`. No
record, event or audit row ever holds a secret value.
[Operating the broker](/legion/broker/operate/#the-audit-record) shows how to read them.

The database holds the table to appends (migration `0054_audit_append_only`): it refuses every
`UPDATE`, `DELETE` and `TRUNCATE` of `audit` with SQLSTATE `23514`, one that matches no row
included, from every role that neither owns the table nor is a superuser. The owner is the broker's
own login, since it runs the migrations, and its statements are refused the same way while the
trigger stands, but the owner can disable or drop the trigger, and so can a superuser; no code of
the broker does so. A release writes its `grant.used` row in the same transaction that, holding
the grant's row, finds the grant still live and still that session's, and the session still live.
A revoke, an end of the session, a lapsed lease, an adoption or the grant's own expiry that lands
while the release reads or mints its values releases nothing and writes no `grant.used` row: the
session, or the airlock's proxy, is answered `GRANT_NOT_LIVE`, and a GitHub token minted for it is
given back, as for any release that fails. An end of the session that comes during that last
check waits for it.

A quarterly **access review** reads those rows over `GET /v1/grant-log`, the one route the caller
name `access-review` reaches (`BROKER_API_ACCOUNTS`; the names `dispatch` and `listener` do not
reach it, and the route changes nothing). It answers every `audit` row of a closed period, in the
order the rows were written, each event naming the session that asked, the person behind it, the
service the broker verified for that session and the one its credential claimed, for a request that
names a `google-session` secret the service its runtime proved (`google_session_service`), the secrets and
how each was decided, the approver, who decided, the lifetime, the reason the session signed, and
the detail of a refusal. A period's end must be at least an hour ago, so that every row of it has
committed before the review reads it. Each decision and each grant end is also one INFO line in
the broker's log, `broker: grant log`, so a period can be read from the log pipeline without the
database.

Three things the log does not say, which a reviewer has to be told:

- A grant that ended because its enrollment ended writes no `grant.revoked` row. The end is the
  enrollment's own row, `enrollment.revoked` or `enrollment.expired`, which does not name the
  grants one by one.
- A grant that reaches its own `expires_at` writes no row at all. What says when it ended is its
  `request.granted` row and that row's `lifetime_seconds`.
- A minted token — `github-app`, `google-login` and `google-service-account` alike — lives its own
  hour from the moment it was minted, an `azure-login` token until the token it carries ends (an
  hour after its mint, or the end of the broker's projected token for the one secret
  `BROKER_AZURE_LOGIN_SECRET` names), an `anthropic-federation`, `tailscale-federation` or
  `slack-login` token as long as the upstream answer gave it,
  a `userdata` token for no longer than the account token and at most one hour, and a
  `github-installations` token until the `expires_at` its minter stored, the broker handing it over
  only while more than 20 minutes of that are left.
  Revoking the grant stops the next release; it does not revoke a token the broker
  has already released.

The review reads the `audit` table as it stands. It adds no audit type and writes no audit row of
its own: every row it reads is one the broker wrote when it decided.
