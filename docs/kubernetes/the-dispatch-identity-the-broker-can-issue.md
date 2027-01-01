# The Dispatch identity the broker can issue

The secrets broker also serves an RFC 8693 token exchange at `POST /v1/oauth/token`, which every caller reaches with `client_id=dispatch-token-exchange` (`ExchangeClientID`, `packages/envoy/internal/cipher/oauthwire`).
It takes five kinds of subject token, each under its own `subject_token_type`:
a pod's projected Kubernetes service-account token, minted for the exchange's own audience (`SubjectTokenTypeKubernetes`), a GitHub Actions workflow run's token (`SubjectTokenTypeGitHub`), a machine's Google identity token (`SubjectTokenTypeGoogle`), a person's own Google identity token, carried with the machine's as the actor token (`SubjectTokenTypePerson`, with `ActorTokenTypeMachine`), and a machine login's own access token (`SubjectTokenTypeAccessToken`).

The exchange answers with an opaque Dispatch access token, bound to the key the request's DPoP proof names (`exchangeGrant`, `packages/envoy/internal/cipher/oauth/exchange.go`), or, for a trade that asks for `read` and sends a second proof in the `DPoP-Holder` header, to the key that proof names.
The token lives at most `BROKER_ACCESS_TOKEN_SECONDS`, 900 seconds by default (`packages/envoy/internal/cipher/config/config.go`).
A token whose trade asked for `read` lives no longer than its subject token, nor than the launcher credential it names.
The broker writes and reads a token's claims through one typed declaration, `Claims` in `packages/envoy/internal/cipher/oauthwire/claims.go`: `projects` is a list there and is stored as its keys joined by one space (`JoinProjects`), the empty string for none, and a broker release that reads the stored claims reads a row an earlier or a later release stored.
An issued token carries these claims, among others:

- `session` — the session the token's writes are recorded as.

- `person` — the person the session acts for.

- `service` — the service a token that names no person is, and nothing for a token that names one.
  That service is a machine's fleet, the service a read entry names, the account of a `BROKER_EXCHANGE_ACCOUNTS` entry that names no person and no project (`<account>==`), which that token acts as and Dispatch records its writes under, or, for a job's token, the identity its job entry lists: a pod's `system:serviceaccount:<namespace>:<name>`, a workflow's `<repository>/<workflow path>@<ref>`, or a Google account's address.

- `machine` — the machine a person signed in on acted through, the Google account its actor token named.
  Every other kind of subject token carries none.

- `project_scope` — `named`, `person`, `none`, `public`, `results`, `deploys` or `consented`, which says what `projects` means, or, for a token whose trade asked for the scope `read`, the narrowed word of `named`, `person` or `none`: `read-named`, `read-person` or `read-none`, whose `projects` mean what the word without `read-` means.
  Only a read entry's token carries `none`, and that token writes nothing.
  A token carrying a narrowed word writes nothing either.
  Only a job's token carries `public`: it reaches every public project, which no list names, and the private projects `projects` lists.
  Only a result entry's token carries `results`, and that token writes only the results of its project's spec checks.
  Only a deploy entry's token carries `deploys`, and that token records deploys and writes nothing else.
  Only a token traded from a Dispatch sign-in, a device login its person approved for Dispatch with the scopes they ticked, carries `consented`: its `projects` mean what a `person` token's do, it holds the scopes its person approved and no others, and no trade narrows it to `read`.

- `projects` — the token's list of projects: for a `named` token, the one project key its operator's entry names, or none for a `BROKER_EXCHANGE_ACCOUNTS` entry that names none (`<account>==<person>`, the shared public-session account's, and `<account>==`, an entry naming no person either); for a `person` or `consented` token, the keys its trade asked for in the `projects` form parameter, each one Dispatch said the token's person may see; for a job's token, its job entry's whole list, whatever its trade named: the one project of a `named` token, or the 0 to 16 private projects of a `public` one; for a `results` token, the one project key its result entry names, whose results alone it may write.
  A `person` or `consented` token whose trade named none, a machine's token that names a service and no person, a read entry's `none` token and a deploy entry's `deploys` token carry none.

- `issued_projects` — an answer's member and no claim of the token: every project that the token's trade named, also one that the broker left out of `projects` at the trade already.
  It grants nothing: a project that stands there and not in `projects` is one that the token lost, since its person or service may not reach it.
  The broker sends it to a listener that asks with `envoy_projects=current`, and to nobody else yet.
  Dispatch does not ask, and is ready for it: a token that names lost projects and lists none any more gains nothing by the loss.
  It still refuses such a `named` token the writes of the whole deployment and such a `results` token every result, and a restricted member's token reaches no project at all.
  A reader refuses an answer that has `issued_projects` and no `projects`, one that lists a project which `issued_projects` does not name, and one whose `issued_projects` is no list that the token could have had.

- `project` — for a `named` token naming one project, that project again, under the name a broker before the list stored it by.
  No reader of this release reads it and introspection never answers it: it is there so an older broker replica answering introspection beside this one answers `"project":"<key>"`, which this release's readers refuse, rather than a named token naming no project.
  Every other token carries none.

- `scope` — the OAuth scope the token holds, RFC 7662's `scope` member: `read` for a read entry's token and for a token whose trade asked for `read`, `read person` for such a token that carries `read-person` and names a person, `results` for a result entry's token, which holds no other scope, `legion-status` for the token of a `BROKER_EXCHANGE_ACCOUNTS` entry whose fixed session is `legion-daemon:<its own project>`, a Legion daemon's own entry, whose trade did not ask for `read`, `issue-create` for the token of the one pod `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for a `BROKER_EXCHANGE_ACCOUNTS` entry naming one project and a person and fixing no session, such as a project's controller pod, whose trade did not ask for `read`, and for a `consented` token the scopes its person approved, sorted: `person`, `p0`, both or neither.
  The broker grants the named pod `issue-create` only if the trade proves the key bound to its live registration.
  Dispatch reads `legion-status` as the proof of a Legion daemon's own token for its step records, its plans, its role-holder publications and its project's one outage issue (`POST /api/v2/projects/{key}/legion-outages`), and `issue-create` for issue creation (`DISPATCH_ISSUE_CREATE_SCOPE`).
  With that setting on, the daemon's token, which never holds `issue-create`, opens its outage issue only where Dispatch's `DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS` names its project.
  A deploy entry's token holds `deploys`, and no other scope.
  Every other token carries none, whatever session it carries.

- `ci` — the GitHub Actions run a result entry's token was minted for: its `repository`, `workflow_ref`, `ref`, `sha`, `event_name`, `run_id`, `run_attempt`, `runner_environment` and `check_run_id`, as the run's own GitHub token names them (`CIRun`, `packages/envoy/internal/cipher/oauthwire`).

- `as_of` — the cut a token whose trade asked for `read` reads at, the trade's `as_of` form parameter, in UTC to the microsecond.
  Every other token, and such a token whose trade named no cut, carries none.

- `introspectors` — the readers a token's entry is bound to (`BROKER_EXCHANGE_INTROSPECTORS`), each spelled `<kind>:<account>`: listed callers, such as `kubernetes:system:serviceaccount:example-ns:example-dispatch`, and `nats:auth`, the broker's NATS auth service, where the entry names `nats`.
  Introspection and the NATS auth service answer the token live to them alone, and answer this claim to nobody.
  The token of an entry that setting binds to no account carries none, and neither does a workflow run's token, a person's sign-in or a machine login's token.

- `person_pod` — `true` on the token of a person's pod, which no exchange entry lists and which acts as the person its cluster says it acts for (the kubernetes provider's `personPod`), and introspection answers it as the member `person_pod`.
  Dispatch carries it on the credential it builds, and refuses that token the answer, the approval, the decline and the hand-on to another person of its person's ask, and the close without an answer of an approval request another session asked for, `403 PERSON_POD_TOKEN`.
  Every other token carries none.

- `legion_owner` — `legion-<project token>` on the token of a session whose name a project's Legion daemon holds, where the project token is the project's key in lower case with every other character than a letter or a digit dropped.
  The broker writes it when it mints the token, from the exchange entry of whoever holds the name, which must fix the session `legion-daemon:<its own project>`: the account that registered the pod's session, the machine that registered the pane's, or the daemon that asks for a registered session's token.
  The project comes from that entry and never from the request, so a session that any other account or machine registered carries none.
  It is a claim of its own beside an actor's `owner`, because a broker release that knows only `owner` refuses that claim without a binding generation.
  Introspection answers it inside `authority` alone.

- `credential_id` — the launcher credential the exchange minted for a machine presenting its Google identity token, which that machine enrols its session under.
  That credential names the machine's fleet and no person, whatever the fleet's entry says, so the sessions it enrols read the secrets that service owns and no person's.
  A token traded from a person's own Google identity token, a person's sign-in on a machine, carries the launcher credential that sign-in holds, keyed by the person, the machine's account and the box key (`google.PersonSubject`): an ordinary trade mints, moves or extends that credential and names it (`personCredential`), and a read trade names the one the sign-in already holds and mints, moves and extends none (`signInCredential`).
  A token traded from a machine login's own access token carries that login's credential, which the subject token's session names, and for a `consented` token, a Dispatch sign-in's, introspection answers it as the member `sign_in`: a verifier builds the token's principal from it and the person, `consented:<person>:<sign-in>` (`oauthwire.ConsentedPrincipal`), and refuses a `consented` answer that names none.
  Every other kind of subject token carries none, and introspection answers `sign_in` for no other token.

The subject token's own kind decides those claims, each kind in its own identity provider
(`packages/envoy/internal/cipher/identity/kubernetes`, `/github` and `/google`, which the
registry composes; the rules they share are `packages/envoy/internal/cipher/exchange`).
A pod's token needs an entry for its service account, which gives the person and the project, or no project for an entry that names none (`<service account>==<person>`), and may fix the session, and Kubernetes must have bound that token to a pod (the kubernetes provider's `pod`).
A read entry for the account (`BROKER_EXCHANGE_READ_ACCOUNTS`, `<service account>=<service>=<session>`) gives a service and a fixed session in their place.
The token it mints for a trade that asks for no scope holds the scope `read` and the project scope `none`, names that service and that session, and names no person and no project.
That token reads every read of Dispatch's read class that needs no OAuth scope, for every project:
each issue, closed and iceboxed ones included, with its documents, comments and asks.
No setting holds a read entry to some projects.
The broker refuses to start on an account that both settings list, because one account mints one kind of token.
A pod no entry lists gets a person's token where the broker's decision of whom a person's pod acts for (`podperson.Persons`, `BROKER_PERSON_ROSTER_GROUPS`) calls its account a person's pod's and answers the person its cluster says the pod acts for (the kubernetes provider's `personPod`).
That token acts as the person, as a token of the person's own machine login does: the `person` scope and the projects its trade names, each one Dispatch says the person sees, under the session its trade names; the broker refuses the trade of a person Dispatch calls a restricted member (`personPodKind`).
The broker holds that session name for the person (`exchange.PersonPrincipal`), as it holds the names of the person's machine logins, so the pod needs no registration.
Envoy reads the token as the person's own (`person:<email>`, `ciphertoken.Caller.Principal`), as it reads the person's dev box token, so a session that moves between the person's pods, or from the person's dev box into a pod, keeps its Dispatch name and its Envoy principal: the listener hands its messages over and Dispatch routes its replies, both of which compare that principal.
The introspection of such a token marks it as a person's pod's (`person_pod`), which Dispatch carries on the credential it builds and reads on the routes that make a person's decision on an ask: it refuses that token the answer, the approval, the decline and the hand-on to another person of its person's ask, and the close without an answer of an approval request another session asked for, `403 PERSON_POD_TOKEN`, since each is the person's own decision, and takes its every other write.
A `BROKER_EXCHANGE_ACCOUNTS` entry whose fixed session is `legion-daemon:<its own project>` mints a token that holds the scope `legion-status` as well (`isLegionDaemon`, `oauthwire.LegionDaemonSessionPrefix`), and no read entry does, whatever session it fixes.
The broker reads the session the entry fixes, case included, and never a session the request names, so a pod of an entry that fixes no session gets no `legion-status` whatever session it names.
The entry decides the scope of a trade that asks for none, and a request that names `legion-status` is refused `invalid_scope`, under every entry.
A result entry decides its scope whatever the request asks:
its run's trade that asks for `read`, and a request under any entry that names the scope `results`, are refused `invalid_scope`.
A deploy entry decides its scope the same way: its run's trade that asks for `read`, and a request under any entry that names the scope `deploys`, are refused `invalid_scope`.
A trade may ask for `read` (`scope=read`, alone or beside `machine`), but not under a job, result or deploy entry, for the actor pilot, from a Dispatch sign-in or a registered session, for a proxy placeholder, or beside `approve=true` or `launcher_credential=true`:
its token keeps the session, person, service, machine and projects the same trade would have carried, carries the narrowed word of its project scope and holds `read`, with `person` beside it for a `read-person` token that names a person, and nothing that writes.
A Legion daemon's trade that asks for `read` holds no `legion-status`.
Such a trade may also name a cut (`as_of`, an RFC 3339 time with at most six fractional digits, no later than the trade);
a cut on a trade that does not ask for `read`, a later one, one at the zero time (`0001-01-01T00:00:00Z`, under any offset), which would read as no cut, and one in any other form are refused `invalid_request`.
A token that holds `read` is never the subject of a trade.
It is never bound to a key a live launcher credential is bound to:
a trade whose proof key holds one binds its token to a key made for the token's holder, which it proves in a second DPoP proof in the `DPoP-Holder` header, and a person's sign-in always does.
The broker also refuses to mint or move a launcher credential onto a key a live read token is bound to, so no key signs both a read token's proofs and launcher proofs.
A read trade makes, moves and extends no launcher credential:
a person's read trade names the credential the sign-in already holds, so once that credential lapses (with the identity token the sign-in's last ordinary trade presented) read trades are refused `invalid_grant` until one ordinary trade of the sign-in, which `agent-secrets` makes, renews it, and the read tokens it named end with it.
A driver that renews a copy's read token keeps the sign-in trading ordinarily as well.
A workflow run's token needs an entry for its repository, its workflow path and its ref (the github provider's `workflow`).
The path is the token's `workflow_ref` without its repository and without `@` and its `ref` claim (`oauthwire.WorkflowPath`), since a workflow file's name and a branch's name can each hold an `@`, and a `workflow_ref` of any other form is refused.
A result entry (`BROKER_EXCHANGE_RESULT_WORKFLOWS`, `<repository>=<workflow path>=<workflow ref>=<ref pattern>=<project>=<person>`) lists a workflow by its repository, its path, the ref it takes the workflow file at, and a pattern of refs in its place, such as `refs/heads/*`, where a `*` stands for one segment of the ref.
The workflow ref is a branch's ref spelled out whole with no wildcard, and must be the repository's default branch, such as `refs/heads/main`: a run is the entry's only where its job is written in that copy of the file, its token's `job_workflow_ref` exactly `<repository>/<workflow path>@<workflow ref>` and its `ref` matched by the pattern, so a workflow on the run's branch calls the entry's workflow as a reusable workflow, and the token must carry `job_workflow_sha`, the commit of that file the job ran.
An entry of the old five-field form refuses the broker's start.
A result entry's run asks for `requested_token_type=urn:envoy:params:oauth:token-type:proxy-placeholder`, the one placeholder type of every capability the broker mints and holds, and is answered a proxy placeholder and a result grant, which the broker keeps in its database (`result_grants`) for fifteen minutes, or for `BROKER_ACCESS_TOKEN_SECONDS` when that is shorter, and never an access token:
the same run asking for an access token is refused `invalid_request`, and no other entry is granted a result grant.
The grant holds the scope `results` and the project scope `results`, names that person and that project, writes under the session `ci-results:<repository>/<workflow path>`, and carries the run as `ci`.
Each broker pod mints its own results token for a grant when the airlock proxy first carries one of the grant's writes there (`Provider.MintGrantToken`, `packages/envoy/internal/cipher/oauth/minted.go`):
the token carries the grant's claims, ends with the grant, and is bound to a DPoP key that the pod makes at start, holds in memory alone and logs by its thumbprint (`broker: the proxy's DPoP key`).
Only the airlock proxy holds the token: it puts it into each write to Dispatch's host that carries the grant's placeholder as its one `Authorization` header, signs a proof of the pod's key for Dispatch's public origin, and sends the write without the command's forwarding headers (`mintedTransport`, `packages/envoy/internal/cipher/proxy/dpop.go`).
A stored secret under a proxy block of kind `dpop` is never released: a session's release of it, and the proxy's read of it, are answered `403 MINTED_ONLY`.
The policy serves no profile of kind `dpop` as a secret (`profile-minted`):
the result grant alone serves `DISPATCH_RESULTS_TOKEN`, so the profile writes no `agent secret policy refused` line, counts in no `refused=` of the `broker: profiles applied` line and exports no `broker_unservable_secrets` series, and a stored secret of its name is served as nothing too.
Every broker that reads `BROKER_PROFILES_FILE`, with result entries or not, runs the start check of the proxy blocks of kind `dpop` (`config.ProxyMintedRules`) and of the profile `DISPATCH_RESULTS_TOKEN` (`config.ResultsEntryRules`), since every broker with an airlock port serves every minted grant of its database and mints that grant's token:
the profile's proxy block is of kind `dpop`, and, as every `dpop` block, it has a non-empty allow list none of whose entries names every path (the path prefix `""` or `/`), is carried in `Authorization` alone, and binds one exact host and no `*.` name, which is a host `BROKER_PROXY_PRIVATE_UPSTREAM` names (the run's token and a proof of the pod's key go to every host the block binds, and the private destination is the one setting that names where Dispatch is);
no proxy block of another kind binds that host, and each host `BROKER_PROXY_PRIVATE_UPSTREAM` names is a `dpop` block's.
Result entries need the profile; the broker refuses to start otherwise, naming the setting and the fault.
`envoy-broker profiles check <file> --private-upstream '<host>=<url> ...' --cluster-ranges <CIDR prefixes>` runs the same check on a profiles file, with the values the broker's `BROKER_PROXY_PRIVATE_UPSTREAM` and `BROKER_AIRLOCK_CLUSTER_RANGES` have, and holds each destination's address to the start's whole rule:
`localhost`, an address no broker takes as a destination, and an address outside the private ranges and outside every range given exit 2, as a value the setting does not take.
Without `--cluster-ranges`, an address outside the private ranges, which only the broker's `BROKER_AIRLOCK_CLUSTER_RANGES` can admit, prints one line saying it was not judged against the cluster ranges, so a deployment's check passes both values its broker is given.
Each result grant records the results entry it was made under (`result_grants.entry_digest`, the SHA-256 of the profile's fingerprint and of the private destination's scheme, host name and port), and a pod whose entry is another answers the grant's writes `407 GRANT_NOT_LIVE` before it mints a token, so pods of the old entry and of the new refuse each other's grants during a roll that changes either, until those grants end.
The entry binds the destination's text, not the address its name resolves to:
each pod resolves that name with its own resolver, so brokers that share one database, one profile and one destination text serve each other's grants even where their resolvers answer differently.
With `BROKER_PROXY_PRIVATE_UPSTREAM` (`<host>=<url>` entries, one per bound host, such as `dispatch.example-tailnet.ts.net=http://dispatch.dispatch.svc.cluster.local:8766`), the proxy sends the allowed writes to that host to the URL's address inside the cluster in place of the host's own address;
each write keeps the host as its `Host` header, and its proof still names the host's public origin.
The proxy dials the URL's host only when every address it resolves to is in a range the destination may be in (private, `100.64.0.0/10` or inside `BROKER_AIRLOCK_CLUSTER_RANGES`) and none is loopback, link-local, unspecified, multicast, the IPv4 broadcast address, in `0.0.0.0/8`, a cloud metadata server's IPv6 address (`fd20:ce::254`, `fd00:ec2::254`), or an IPv6 address that carries an IPv4 address (the NAT64, 6to4, Teredo, IPv4-compatible, IPv4-translated and ISATAP forms, whatever address they carry, and `64:ff9b:1::/48`);
the cluster ranges widen the private ranges and nothing else (`netaddr.DestinationRefusal`), and a tunnel or a plain-HTTP request to those addresses stays refused.
When the proxy refuses the destination or the destination does not answer, the command is told the rule that refused (`ADDRESS_REFUSED`, or `UPSTREAM_UNREACHABLE` for a destination that did not answer) and never the destination's in-cluster name or address, since a CI step's log is public; the broker's own log line names both.
An informational answer (`1xx`) a bound host's service sends, the destination's among them, reaches the command without `Cipher-Proxy-Forwarded` and `Cipher-Proxy-Code`, as a final answer reaches it with `Cipher-Proxy-Forwarded: true` and no `Cipher-Proxy-Code`.
The broker refuses to start with the setting unless each entry names its own lower-case host and an `http` or `https` URL with no user, no query, no fragment, no path but `/` and no port outside 1 to 65535, whose host is no address the dial refuses (one outside the destination's ranges, such as a public address outside `BROKER_AIRLOCK_CLUSTER_RANGES`, or one of the forms above that the destination never is;
`netaddr.DestinationRefusal`) and not `localhost` or a name under `.localhost`, with or without a trailing dot, unless `BROKER_AIRLOCK_TEST_DIAL_ALLOW` names that host and port;
`BROKER_PROFILES_FILE` is set; and the proxy blocks bind the hosts as the check above says.
No refusal quotes the URL's user, path, query or fragment.
The person is the entry's configuration and ran no test, so Dispatch writes that person on no result and in no answer: a result names its run as the recorder.
The run's token must carry every claim of the run, the `check_run_id` of its job among them, and a run whose ref two patterns match is refused.
The broker refuses to start on a workflow that both settings list, because one workflow mints one kind of token.
A deploy entry (`BROKER_EXCHANGE_DEPLOY_WORKFLOWS`) has six required fields: `<repository>=<repository ID>=<caller path>=<ref>=<recorder path>=<session>`.
Only the session may contain `=`.
The broker checks the signed `repository` and `repository_id` claims against the entry.
The ID must be a string of decimal digits starting with `1`–`9`.
The signed `ref` must be the exact branch ref in the entry.
The signed `workflow_ref` must be `<repository>/<caller path>@<ref>` and `job_workflow_ref` must be `<repository>/<recorder path>@<ref>`.
A direct job or any mismatch is refused `invalid_request`.
Both paths must name literal `.yml` or `.yaml` files directly in `.github/workflows/`.
Neither path may be listed as an ordinary, job or results workflow at any ref.
Several deploy callers can share a recorder, but the recorder cannot also be a caller.
The token names the caller, `<repository>/<caller path>@<ref>`, as its service, writes under the entry's session, and names no person or project.
Its project scope and OAuth scope are both `deploys`.
Asking for `read` or `deploys` is refused `invalid_scope`.
A machine's Google identity token needs an entry for the account its `email` claim names (`BROKER_VM_SERVICES`, the google provider's `machine`), which gives the service, may pin the Compute Engine project and instance names the machine may carry (`BROKER_VM_PROJECTS`, `BROKER_VM_INSTANCES`), and may give a person and a project as a pod's entry does (`BROKER_VM_EXCHANGE_ACCOUNTS`);
an entry that gives neither mints a token that names its service and no person at all.
A request under an entry that names a person may name that entry's project or nothing, and is refused when it names any other;
a machine's token that names no person is refused any project.
A job entry gives each of those three kinds a job's list in place of a person and a project (`exchange.JobProjects`):
`BROKER_EXCHANGE_JOB_ACCOUNTS` for a pod (`<service account>=<projects>[=<session>]`, or `<service account>=<projects>=[<session>]=<issuer name>[,<issuer name>…]` beside named issuers in `BROKER_K8S_OIDC_ISSUER`, for a token of an issuer the entry names, the first issuer alone where it names none, as a `BROKER_EXCHANGE_ACCOUNTS` entry; beside one bare issuer URL an entry gives no issuer field and its session is everything after the second `=`), `BROKER_EXCHANGE_JOB_WORKFLOWS` for a workflow run (`<repository>=<workflow path>=<ref>=<projects>[=<session>]`) and `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` for a machine (`<service account email>=<projects>[=<session>]`, of an account `BROKER_VM_SERVICES` lists).
`<projects>` is one project key, or `public` followed by `,<key>` for each of at most 16 private projects; `public` counts toward none.
The token a job entry mints names the listed identity as its service and no person, holds no OAuth scope, and carries the entry's project scope and whole list, whatever the request names:
`named` and its one project, or `public` and its private projects.
A request under a job entry may name no project or only projects of the list, and is refused when it names any other, a public project's key under a `public` entry included, since the broker cannot tell a public project's key from a key no project holds.
The broker asks Dispatch nothing for a job's token: the operator's entry chose the list, and it names no person whose sight of a project there is to check.
An entry of `BROKER_EXCHANGE_JOB_ACCOUNTS` may fix several sessions, its session field listing them joined by `>`:
each trade then names one session of the list, and the broker refuses a trade that names any other session or none.
A job entry that fixes no session takes the session the trade names, and the broker refuses a trade that names none;
a job pod's entry that fixes no session takes a registration as a person's pod entry does, and one that fixes its session, or a list of them, refuses a registration `409 SESSION_FIXED`.
The launcher credential a machine's job trade mints still records the account's `BROKER_VM_SERVICES` service.
Every machine of a `BROKER_VM_EXCHANGE_JOB_ACCOUNTS` account trades for a job's token and writes to Dispatch as the job, for no person, so list an account there only when every machine that runs as it is the job's.
The broker refuses to start on an identity that a job setting and the setting of its kind that names a person both list, and on an account that `BROKER_EXCHANGE_JOB_ACCOUNTS` and `BROKER_EXCHANGE_READ_ACCOUNTS` both list, because one identity has one answer.
A machine login's token needs no entry at all: the person is the login's approver and the scope is `person` (`exchange.Set.Machine`, which every provider shares).
A person's own Google identity token needs the machine's own as the actor token, of an account an entry lists (the google provider's `person`):
the person's `hd` claim must name the Workspace domain `BROKER_SIGNIN_DOMAIN` gives, the scope is `person`, and the token names that person and that machine.

A `person` token names the projects its trade asks for (`projects`, keys separated by spaces, at most 16, each a project key; `AGENT_SECRETS_PROJECTS` is where a session's client reads them from).
Before it mints, the broker asks Dispatch, with its own projected ServiceAccount token, whether the token's person may see each one (`BROKER_PROJECT_ACCESS_URL`, `BROKER_PROJECT_ACCESS_TOKEN_FILE`, `packages/envoy/internal/cipher/projectaccess`), and refuses `invalid_request` naming the first it may not see, in the same words whether Dispatch holds that project or not.
A trade that names no project is refused only for a person Dispatch calls a restricted member, who sees only the projects that name them.
Their own sign-in that names none is refused only where it asks for a read token or a placeholder.
Any other such trade of theirs keeps the launcher credential, and its token has already ended, which the answer says with `"projects_required": true`.
The sign-in of a person that names projects asks for a member kind only where its request asks for the word `member` (`envoy_member=true`), since the broker checked its Workspace domain itself.
An operator's entry is held to Dispatch the same way: a `named` token is refused when the entry's person may not see the entry's project.
Dispatch's answers are kept 30 seconds, and the questions are asked before the exchange's database transaction begins.
A broker with neither setting asks Dispatch nothing: it mints every token that names no project as before, mints an entry's token as before, and refuses a `person` trade that names a project.
A broker whose Dispatch cannot be asked mints a token that names no project as before, logging one line naming each, but gives no good one to a person whom Dispatch last called a restricted member, or of whom it cannot read what Dispatch last answered.
It refuses every trade that names a project `temporarily_unavailable` for the client to ask again, an entry's token naming its project included.
A Dispatch that answers 401 or 403 to the broker's own account token does not list the broker's account as one that may ask, or does not accept that token (one minted for another audience, say); a broker that cannot read that token from its file, and a Dispatch answering a member kind the broker does not know, are refused the same way: every trade that asks is refused `server_error`, saying so, and nothing is minted unchecked.
One case is refused `temporarily_unavailable` instead: a member kind that the broker does not know, about a person whom Dispatch last called a restricted member.
A 404 is Dispatch holding no such project only with the code `PROJECT_NOT_FOUND`; any other 404 is a failure to ask.
A `named` token naming a project fails until every broker replica, Dispatch and listener run the release that carries the list: this release's readers refuse an older broker's `project` answer, the broker also stores a named token's one project under `project` so an older replica answers it that way, and an older Dispatch refuses this release's named answers.
The grant issues no refresh token, so each renewal is a fresh trade that Dispatch is asked about again.
A restricted member's token reaches Envoy and Dispatch and no secret: with `BROKER_PROJECT_ACCESS_URL` set, an enrollment under a machine login or a pod login whose person Dispatch calls a restricted member is refused `403 RESTRICTED_MEMBER_ENROLLS_NOTHING`, and a session such a person already had is denied every secret `restricted-member` (`packages/envoy/internal/cipher/enroll`, `packages/envoy/internal/cipher/requests`).
While Dispatch cannot say what kind of member a person is, every enrollment under that person's login and every secret request and release of their sessions is refused `503 MEMBER_KIND_UNCHECKABLE`, and nothing is released.

A session name belongs to one principal: a service account, workflow, result entry's workflow, Google account, person or one Dispatch sign-in of a person.
A service account is that principal by its name alone, whichever cluster's issuer signed its token.
A result entry's workflow keeps its principal across refs.
Another principal naming that session is refused, except for the transfers and the admission below and the ordinary trade, under the holder's enrolled key, of a machine whose token names no person and no project (`claimSession`, `packages/envoy/internal/cipher/oauth/exchange.go`).
Such a machine is held to the Dispatch hold of the person whose name it is: the holder or, where a machine holds the name, the person that machine acts for (`enrolledKeyHolder`, the same file).
That is the person whom the holding machine's entry names, or, for a name it took in a pane's trade, the person of the pane's registration (`holdingPerson`, `packages/envoy/internal/cipher/oauth/pane_sessions.go`).
While Dispatch holds that person, the trade gets no token for as long as the name's binding stands, and each token that the machine got before answers `held` at introspection.
Where that is nobody, the broker asks Dispatch nothing.
The name's binding stands until 90 days after the last token under the name has expired; then the next claim takes the name, also while the person is held.

An account that `BROKER_SESSION_ACCOUNT_PAIRS` pairs with the holding service account can take the name.
The broker logs that paired-account take at WARN as `broker: the token exchange took a session name from the account paired with its own`.
See the item on moving the daemon's pods in [Operator configuration](operator-configuration.md#operator-configuration).

A person's own principal can take the name from a Dispatch sign-in of that person (`SignInOfPerson`, `packages/envoy/internal/cipher/oauthstore/session_bindings.go`).
A pane's trade can take it from another machine, if the name belongs to the pane's person and that machine last claimed it through a pane's trade (`samePersonHolder`, `packages/envoy/internal/cipher/oauth/pane_sessions.go`).

`BROKER_SESSION_HANDOVERS` also permits a registered pod's account to take a retained name.
The session and the account's principal must match the declaration's `session` and `to`.
The exchange must first prove the declared `registrar` registered that pod under that name.
The registration must be live, and its key checks must pass.
The holder read under the name's row lock must equal the declaration's `from`.

A handover changes only the name's claim.
It moves no grant, request, login or withheld secret, and an enrollment never takes a name by it.
A committed handover logs at INFO as `broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares`.
The line names the session, the replaced principal and the new principal.

A person's sign-in is admitted under a live name its machine's Google account holds, without taking it (`actingMachine`, `packages/envoy/internal/cipher/oauth/exchange.go`).
The actor token of the trade must prove a machine of that account, and that machine's own trade under the name must be granted at that trade: its entry and the session its entry fixes, the Dispatch hold of the person its entry names, and that person's sight of its project.
The account keeps holding the name, and the person's claim carries its hold forward.
The admission is account-wide: every person whose sign-in proves a machine of that account is admitted the same way, and none of them can exclude another or the machine.
What such a trade mints under the name, its token or its approve grant and the tokens minted for that grant, ends within five minutes of the check, and no later than the moment Dispatch serves the entry's person until, so a hold of that person reaches the session at its next trade.
The person's own launcher credential is not bounded so; it enrols nothing under the machine's name.
Where that hold or project cannot be decided, the trade is refused `temporarily_unavailable`; only a failed read of the name's holder is `server_error`.
An enrollment is never admitted this way.

A claim holds the name for `oauthstore.SessionRetention`, 90 days past the issued token's expiry.
This also applies to each transfer above (`BindSession`, `BindExchangeSession`, `packages/envoy/internal/cipher/oauthstore/session_bindings.go`).
A name an entry fixes is held for that entry with no expiry.
The broker reserves it for the entry unless another principal holds it (`ReserveSessions`, the same file).
The entry's own exchange takes it from any other holder.
No other transfer, and no admission, takes or reaches a fixed or reserved name.

A resource server reads such a token back with `POST /v1/oauth/introspect` (`packages/envoy/internal/cipher/api/handlers_introspect.go`).
It authenticates with its own Kubernetes service-account token, or, on a machine that holds no Kubernetes token, with that machine's own Google identity token, of an account the broker lists in `BROKER_API_ACCOUNTS` (`<caller>=system:serviceaccount:<namespace>:<name>`, or `<caller>=google:<service account email>`).
The answer carries `active` and, for a live token, the members that `Introspection` declares (`packages/envoy/internal/cipher/oauthwire/oauthwire.go`).
A token whose entry `BROKER_EXCHANGE_INTROSPECTORS` binds (`<account>=<API account>[,<API account>…]`, each account written as `BROKER_API_ACCOUNTS` writes one) is live to the accounts it names alone: to every other listed caller the answer is `{"active":false}`, as for a token the broker never issued, and the broker logs `broker: introspection answered a token bound to other accounts as not live` at WARN, naming the caller's account, the accounts the token is bound to and its session, never the token.
So two Dispatches that share one broker each read back their own deployment's tokens alone, which nothing else in a token decides: a token names no Dispatch, and its holder signs the URL its DPoP proof names.
List each resource server that reads the entry's tokens, since a Dispatch and the Envoy listener its sessions call each introspect them.
The word `nats` among an entry's accounts names the broker's own NATS auth service, which reads a session's token as the reader `nats:auth` (`natsIntrospect`, `packages/envoy/cmd/cipherd/main.go`): a session whose token's entry leaves `nats` out is refused at the hub, and one whose entry names it, or whose entry is bound to nothing, is admitted.
A token records its binding when it is minted, so a change reaches the tokens minted after it, and an earlier broker build neither records nor checks one.

A broker that sets none of `BROKER_EXCHANGE_K8S_AUDIENCE`, `BROKER_EXCHANGE_GITHUB_ISSUER` and `BROKER_GOOGLE_OIDC_AUDIENCE` accepts no pod's token, no workflow run's token and no machine's identity token, and says so at boot with the log line `token exchange state=unconfigured`.
With any one of them set it logs `token exchange state=on`, naming which issuers it accepts and how many entries it holds, read entries (`read_accounts`), result entries (`result_workflows`), deploy entries (`deploy_workflows`), machine entries (`machines`) and job entries (`job_accounts`, `job_workflows`, and `job_machines`, which `machines` counts too) included (`packages/envoy/cmd/cipherd/main.go`).
A machine login's access token is exchanged in both cases, because its subject type is always registered (`ExchangeConfig.tokenTypes`, `packages/envoy/internal/cipher/oauth/exchange.go`).
For the settings themselves, read the broker's generated configuration reference, which `docs/site/generators/broker-reference.sh` writes from the doc comments in `packages/envoy/internal/cipher/config/config.go`, and the walk-through in `docs/site/src/content/docs/broker/guides/run-locally.md`, its sections "Exchange a pod's token" and "Exchange a job's token".

Of what Legion runs, the operator-launched controller can present such a token, and under `dispatch_token_broker: true` so can the daemon, each role it starts in a pod that carries the exchange identity, and each Oh My Pi pane it starts under `runtime: tmux` ([The daemon's own Dispatch credential](the-daemons-own-dispatch-credential-dispatch_token_broker.md#the-daemons-own-dispatch-credential-dispatch_token_broker)).
Without that setting the daemon's boot refuses a configured `dispatch_url` (`readBoot`, `packages/daemon/internal/daemon/bootreads.go`), so no daemon, issue pod or controller it launches presents the shared bearer.
A tmux Oh My Pi pane trades for a token of its own Oh My Pi session under the subject token type `urn:envoy:params:oauth:token-type:pane-session`, which the exchange admits only under the registration its daemon wrote for that session and the pane's key (`POST /v1/oauth/exchange/pane-sessions`); the token names the person and the project of the daemon machine's entry and never `legion-status`.
A tmux Claude Code pane presents the bearer `dispatch_token_file` names, and a tmux daemon's own calls present the token it trades.
An operator-launched controller presents the token its own file names, or, under `dispatch_token_broker: true`, a token it trades for at this exchange.
Dispatch decides a broker token wherever `DISPATCH_AGENT_SECRETS_URL` names the broker (`brokerTokenVerifier`, `packages/envoy/cmd/dispatch/startup_auth.go`): it acts as the session and the person or the service the token names (`packages/envoy/internal/dispatch/api/core/requestkit/broker_token.go`).
A `named` token whose entry names one project writes every project's objects that a token naming no project may write.
The one exception is a private project that the token does not name, or that the person it acts for does not see.
Such a write writes nothing, and the token gets the answer of a target that does not exist at the same check.
A Legion daemon's own token, which holds `legion-status`, writes in the private project it names whether or not its entry's person sees that project.
It is refused there while that person does not see the project if the write goes by the id of an ask, a comment, a message, a result or a document, or creates an issue other than its project's outage issue.
On a route classed as a project's write, Dispatch still refuses such a token a write to a target that resolves to no project or to nothing (`packages/envoy/internal/dispatch/api/usecases/project_scope.go`, `docs/site/src/content/docs/dispatch/server/credentials-and-scopes.md`, "Project scope").
A `person` token's list of projects limits no Dispatch write at this release, and neither do the private projects of a job's `public` token.
Dispatch refuses every write of a token that names a service and no person `403 SIGN_IN_REQUIRED`, unless its project scope is `named`, `public` or `deploys`: a job's token and a deploy entry's token write under their session, for their service and under no person, and a machine's `person` token, which no person signed in for, writes nothing.
Dispatch serves a read-only token, one that holds `read`, on the routes classed as reads and on caller-introspection routes; the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/#the-scopes-a-route-or-field-value-needs) says how the other routes refuse it, and how a token that carries a cut reads.
The read class is each route file's `Read`, in its file under `packages/envoy/internal/dispatch/api`, which a test hook keeps at its `/api/v2/_test` path too, and each `routeRow`'s `Read`, in the row's own file there, for every route a `routeRow` mounts: each other `/api/v2` route, and the `GET` rows of the INFRA-979 tree at their `/api/v1` paths too.
The Envoy listener answers every read-only token `401`, because a verifier accepts one only where its service asks for it (`ciphertoken.Options.ServesReadOnly`), and the listener does not ask.
Dispatch serves a result entry's token on caller-introspection routes and on the routes whose declaration states `ResultsScope` (`ResultsScope` in each route's file under `packages/envoy/internal/dispatch/api`), currently `POST /api/v1/projects/{key}/results` and `POST /api/v2/projects/{key}/spec-check-results`.
Other routes and `GET /ws/live` refuse it with `403 RESULTS_ONLY_TOKEN`.
The Envoy listener answers a result entry's token `401`, because its verifier does not ask for it (`ciphertoken.Options.ServesResults`).
Dispatch serves a deploy entry's token on `POST /api/v1/deploys`, `POST /api/v2/deploys`, `GET /api/v1/whoami`, `GET /api/v2/me` and caller-introspection routes.
Caller-introspection routes declare `CallerIntrospection`, currently `POST /api/v2/me/capability-checks`, `GET /api/v2/openapi` and `GET /api/v2/me/invocations/{id}`.
The capability check tells the caller what its credential may do; OpenAPI describes the public API contract; the invocation read answers the steps that the caller's own named invocation stored.
None of them grants another write.
On either deploy endpoint, the verified workflow service and session must own the requested repository and program in `DISPATCH_DEPLOY_RECORDER_ROWS`.
Set it to whitespace-separated `SERVICE=SESSION=REPO=PROGRAM` entries, with exactly one owner per repository and program.
An unset list grants no deploy-only writes.
The recorder separately refuses any repository/program pair not granted to that service and session with `403 DEPLOYS_ONLY_TOKEN`, `the deploy token cannot record this repository and program`, also where the program already has that deploy.
A repeat under the same `Idempotency-Key` gets its first answer before the recorder runs, so it passes no such check.
Other mounted routes, `GET /ws/live` and `GET /ws/doc/{room}` refuse it with `403 DEPLOYS_ONLY_TOKEN` before the handler runs.
The route-admission refusal lists the deploy and caller-introspection routes the server mounts, with the same message on `/api/v1`, `/api/v2` and both sockets.
The Envoy listener answers a deploy entry's token `401`, because its verifier does not ask for it (`ciphertoken.Options.ServesDeploys`), and so does a Dispatch of a build that predates it.
`dispatch://INFRA-267` is where Legion's pods and its daemon get tokens of their own, and the daemon hands none out.

## A token's authority

The answer of a trade and the answer of an introspection both carry `authority`, one JSON object that says what the token may do.
A session cannot introspect its own token, and it needs the object to send to a role: the subject of a role send ends in the context id, a digest of the session's id and of every member of this object but `approve_only`, and the broker's NATS auth service grants that one subject to that session, unless its program is too old for the session's stored path.
Both sides read the same values (`oauthwire.Authority`), which come from the claims that the token was minted with, so a later change of a setting or of a registration moves neither until the next trade.

```json
{"scope":"named","read_only":false,"approve_only":false,"projects":["EXAMPLE"],"owner":"legion-example","binding_generation":0,"on_behalf_of":"person:ada@example.com"}
```

- `scope` — the token's `project_scope` without a narrowing: `named` for `read-named` and for a delegated token, `person` for `read-person` and for `consented`, `none` for `read-none`.
  It is not the `scope` at the top of the answer, which is OAuth's.

- `read_only` — whether the token holds the OAuth scope `read`.

- `approve_only` — whether it holds `approve` without `person`.

- `projects` — the token's projects, each once, in the order of their bytes, and `[]` for none.

- `owner` — `legion_owner` where the token carries it, the binding's owner for an actor, and `theorem-session` for a person's pod.
  It is left out for every other token, and never empty.

- `binding_generation` — the generation of an actor's binding, and 0 for every other token.

- `on_behalf_of` — who stands behind the session, and nothing about its rights: `person:<person>`, `service:<service>` for a token that names no person, or `consented:<person>:<sign-in>` for a token of a Dispatch sign-in that the person approved (`oauthwire.OnBehalfOf`).
  It is always there, 1 to 512 bytes of visible ASCII (0x21 to 0x7e), and a reader compares it and reads nothing out of it.
  It is personal data: nothing writes this member into a log line, a metric or an error text, or sends it to another session.
  A trade never fails because of it: a token whose person or service does not fit is answered with no `authority`, and the broker logs one line that names the member and not its text.
  Such a session connects and can send to no role.

- `member` — whether the person sees every public project: `full` or `limited`.
  It is there only where the token request asked for it with `envoy_member=true`, which the clients send exactly where their program names its mail paths (`envoy_paths`).
  Any other value of that field, or the field twice, is refused `invalid_request`.
  Without the word a reader counts the session as `limited`.

  - `full` is a person whom Dispatch calls a full member, and one without an entry at Dispatch whose address is on one of the Workspace's domains.
    A token that names no person, such as a program's, has `full` too, except where a person stands behind the name of its session, or nobody can tell whether one does (below).

  - `limited` is a restricted member, and a person without an entry at Dispatch whose address is on another domain.

  - A broker without `BROKER_PROJECT_ACCESS_URL` asks nobody, so the person's address decides alone: `full` on one of the Workspace's domains (`BROKER_SIGNIN_DOMAIN` and `BROKER_SIGNIN_WORKSPACE_DOMAINS`), and `limited` on another domain.
    Such a broker does not know whom Dispatch calls a restricted member.

  - A machine that writes with the key that a person, or a person's machine, enrolled for the session has the word of that person, though its token does not name them.

  - A request that asks gets no word in three cases: for an actor's token, for a person on a broker that has neither `BROKER_PROJECT_ACCESS_URL` nor a Workspace domain, and for a machine that writes with an enrolled key where the session's name belongs to a machine that no exchange entry lists and no pane registration names its person.
    The broker then logs the session's name and the reason.

  While Dispatch cannot say what kind of member the person is, a trade that asks is refused `temporarily_unavailable`, unless the broker keeps a `full` of the last hour.
  A trade that does not ask for the word is not refused for this.

  The word is no proof.
  At each sign-in at the hub the auth service compares a `full` with Dispatch's answer about the person, and refuses the session `member_limited` once the person is limited; its client then trades for a new token, which says `limited`.
  A sign-in lasts at most ten minutes, and the answer that it compares with can be 30 seconds old.
  While Dispatch cannot be asked, the sign-in takes a kept `full` that is up to an hour old.
  So a session acts on an old `full` for up to ten and a half minutes, and for up to an hour and ten minutes while Dispatch cannot be asked.

  An auth service without `BROKER_PROJECT_ACCESS_URL` compares a `full` with the person's address in the same way.
  So `cipherd` and `envoy-broker` need the same `BROKER_PROJECT_ACCESS_URL` and the same domains, since one writes the word and the other compares it.
  Where the one that compares does not name the person's domain, it refuses each sign-in with a `full`, and the next token says `full` again: as `path_try_again` where it names no domain, and as `member_limited` where it names others.
  Where the one that writes the word does not name it, a colleague's session counts as limited.

  The sign-in compares nothing for a token that names no person.
  So a machine that writes with a person's enrolled key acts on the word of its trade until its token ends.
  It ends when Dispatch tells the broker that the person became a restricted member, else when it expires, `BROKER_ACCESS_TOKEN_SECONDS` after that trade (900 seconds by default).

The object alone has one text, its members in this order with no white space, and a reader of that text refuses any other (`DecodeTokenAnswer`, `packages/envoy/listenerwire/native`; `decodeTokenAnswer`, `packages/contracts`).
Inside an answer a JSON writer may escape a character of it, as Go writes `&` as `\u0026`, so a reader of an answer takes the members' values, refuses a member that is unknown, missing, malformed or there twice, and computes the digest from the values.
Both clients keep the object with the token that came with it, so a renewed token brings its own, and only a caller that uses it sees that refusal: `Token.Authority` of the Go client (`packages/envoy/internal/cipherclient`) returns an error, and `authority` of the TypeScript client's token (`packages/cipher-client`) is `null`.
A placeholder's answer carries none, nor does a machine login's own token, which no exchange decided.
A broker of an earlier release answers none, and its sessions can send to no role until it is upgraded.
