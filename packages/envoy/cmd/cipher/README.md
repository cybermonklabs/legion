# agent-secrets

The secrets broker's client. An agent session runs it to use a secret:

```sh
agent-secrets DEMO_API_KEY --reason "Deploy the example service" -- ./deploy.sh
```

It looks the command up on `PATH` first, and refuses one it does not find (exit 1) before it asks
the broker anything, so no request waits on an approver for a command that could not run. It then
asks the broker for the named secrets, waits while a person approves them on the broker's own
approval page if the secret's owner and tier require it, and runs the command with each granted
value in its
environment, writing one line to standard error first: the names it injected, that the broker
`AGENT_SECRETS_URL` names gave them, and that store's kind, as `agent-secrets: NAME from the broker
AGENT_SECRETS_URL names (GCP Secret Manager)`, never a value. Every other line about a secret names
its source the same way - `request`, `status` and `self` as a `source:` line, a denial, a pending
request and every refusal as `; asked the broker AGENT_SECRETS_URL names (<store kind>)` - so an
answer of this CLI's is never taken for another secrets CLI's about the same name. An error the
broker answers also ends with its answer id, `(answer <id>)`, for whoever was refused to quote to
whoever runs the broker. For a refusal, from 400 to 499 but a `429`, the id names the broker's own
log line for it. A `429` and a failure of 500 and above name their id in no line: for
`MINT_FAILED`, the broker's `broker: mint failed` line names the secret and the time. This CLI's
lines are quoted wherever an agent's output is, so none names the store's account, region or
project, and
none names the broker's host but two: a broker that could not be reached, named by its URL so a
stale address reads as one, and a pending secret request, whose line names the page on the broker
where its approver decides it, the `approve_url` the broker's own answer carries. The secret
forms below, which call the store itself, name the account or project they read and write. No
printed form of the broker's URL, and no refusal or error that `agent-secrets`,
`agent-secrets-helper` or `agent-secrets-devrelay` prints or logs, holds a credential that URL
carries: the URL prints only when it is provably a plain http(s) URL (no user info, query, fragment,
escape or control byte), and as `(not printed: the value carries a credential or is not a plain
http(s) URL)` otherwise. Beside a URL that does not print, a refusal the broker answers prints its
status and `(not printed: the broker's address is not clean)`: a machine login's device
authorization prints `LOGIN_FAILED: broker <n>: (not printed: the broker's address is not clean)`,
and an OAuth refusal of a trade or of a machine login's refresh prints `the broker answered HTTP
<n>`, with no marker. None prints the refusal's words, its answer id or its
code, which whoever answers at that URL could fill with the credential it carries. A
code prints there only where it is one the program matched against its own list: `renew`'s exit
on a terminal refusal, and the helper's log of a refusal it acts on; the helper's log of a
sign-in the broker refused names its code as that marker. Every value of an answer `AGENT_SECRETS_URL`
answered that this CLI prints - the request, grant and enrollment ids, a request's state, who
decided it and the broker's sentence about it, whom and where a pending request waits on,
`self`'s lines, the cells of `machine list` and `grant list`, and the broker's settings - prints
as the broker's address lets it print: beside a URL that prints, on one line, as it came where it
holds no control character and Go-quoted where it holds one; beside one that does not, as
`(not printed: …)`, except, beside a URL with no user info, query, fragment or `%` (one refused
for its host alone, such as a host with an underscore or a trailing dot), a request, grant,
enrollment or machine login id that is a UUID, the shape of every id the broker makes, and that
the URL does not hold in any case or form: such an id is no credential and prints whole, in every
form and table alike, so `agent-secrets status <id>`
can follow a request. `--json` writes a 2xx body verbatim, every field, since it asks for the body
by name. Of a machine login the helper relays, the `user_code` prints on one line, and the
`verification_uri` as the URL above prints: whole where it is a plain http(s) URL, `(not printed:
the value carries a credential or is not a plain http(s) URL)` otherwise.
The helper's log lines name the `credential_id` of the machine login the broker issued, which the
log's own format escapes the same way.
People and launchers use its other forms to log a
machine in
(`agent-secrets machine
login`), register an agent session (`agent-secrets register --exec -- <agent>`), and inspect the
enrollment's pending requests and grants (`agent-secrets self`). People and agents manage secrets with
`agent-secrets secret list|show|create|set|retag|delete|restore`, which calls the broker's own
store (AWS Secrets Manager, GCP Secret Manager or a 1Password vault, or, on a local stack, the
memory store's file the broker's settings name as `memory_secrets_file`) under whatever credential
its environment gives it - the store's own permissions decide what that credential may do; the
memory store takes none - and
then asks the broker to reread each secret written, so the change
is served at once; those forms need no helper and no session. On GCP, `secret create` makes the
secret, empty and with its tags, before it asks for the value, so a store that refuses the create
asks for none; until the value is added, a failure or a hang-up, interrupt, quit or termination
deletes that empty secret again, and a secret that may hold the value, where the store's answer to
the add leaves that open, is kept. Each store call from the create until the value is stored or
the empty secret deleted has a deadline of 60 seconds, Secret Manager's Go client's own default
for those calls, which AWS's `CreateSecret` takes too, its SDK setting none. That bound is per
call, not per signal: a signal waits out the call in flight, and then its cleanup makes its own
calls, each with the same deadline, so a first signal against a store that answers nothing can
take a few minutes. A second signal ends the command at once, by that signal, naming what the
store may be left holding and the command that clears or checks it. From their own shell on a
machine
that runs the helper, people list and end their own machines' logins and their live grants with
`agent-secrets machine list|revoke` and `agent-secrets grant list|revoke`, under that machine's
login; a service's login is revoked on Dispatch's machine-login page. The helper refuses `machine
list|revoke` and `grant list` to a process inside a registered session's process tree
(`IN_SESSION`), so an agent's own commands cannot act as its operator. `grant revoke <grant_id>`
uses the same route as `agent-secrets revoke` when a launcher key or the helper identifies a
session, or when `OMP_SESSION_ID`, `ENVOY_SESSION_ID`, `CLAUDE_CODE_SESSION_ID` or
`CODEX_THREAD_ID` is nonempty:
it signs as the broker identity the session's use command takes. The broker requires the same
enrollment and, when known, the same session. Other grants get `NOT_YOURS` and stay their
requester's, operator's or approver's to end. A private project's grant the session cannot see is
answered as an unknown grant (`NOT_FOUND`). Processes of a person's sign-in share the enrollment
and its authority. Session IDs keep ordinary requests separate but do not make processes that
share a key separate security principals. The machine-command check covers the registered process
tree only: a process a
session sends out of it (`( cmd & )`, `setsid -f`, a tmux server it started) passes, and the same user can stop
the helper anyway. Such a process can list and revoke its operator's own machine logins, never a
service's machine login, and its operator's grants, which include grants the operator approved on
any session. `agent-secrets enroll --helper` is open to any process of the user, so such a process
can also enroll a box and read the operator's agent secrets. `agent-secrets --help` lists every
form, and each form answers `-h`.

Before the broker spends a stored value, it removes that value's trailing line endings under one
rule, which reads the value itself and no tag at all: the whole trailing run of carriage returns
and line feeds goes only where what is left is not empty and holds no carriage return and no line
feed, so a one-line API key or bearer token loses the ending an editor or a shell left behind,
a PEM document keeps the line feed that ends it, and a value that is nothing but line endings
stays as it is.

The rule reaches the stored value alone, in both of the broker's reads of the store: the value a
session is handed, and the input a minter reads. A token a minter makes is never changed. The
broker writes one line at INFO for each value it changed, `broker: a stored value's trailing line
ending was removed name=<NAME>`, which carries the secret's name and no part of any value.

`secret create` and `secret set` read the value they
store by this same rule, so a value stored through this client and a value stored by any other
writer are spent alike. Where the rule changes nothing, the client still removes one
final line feed, which it has always done, so `echo` and a file that ends in a newline store the
value without one.

`--type` names what the broker mints a release from rather than releasing the stored value as it
is: `github-app`, `github-app-kms`, `github-installations`, `google-login`, `azure-login`,
`google-service-account`, `anthropic-federation`, `slack-login` or `userdata`, or `none` for a
stored secret. The docs site's
[Concepts](https://cybermonklabs.github.io/legion/broker/concepts/#requests-and-grants) page says
what each type's value holds and what its release returns.

A type secret's value is checked before it is written, by the decoder the broker's minter for that
type reads it with: `secret create --type` checks the value it stores, `secret set` checks it under
the type tag the secret holds, and `secret retag` checks the value the secret holds when it
changes the type. A value that minter could not mint
from is refused with the minter's reason, exit 2, and nothing is written. The retag reads the
value for that check and never prints it. A sign-in the store refuses that read still writes the
tags, and the retag says on standard error that the value was not checked and names the
permission the read needs. The broker reads every type secret's value with the same decoder and
refuses a secret whose value it refuses as `value-malformed`. A write after which the secret holds
a type needs a broker that reads the `type` tag, one whose `GET /v1/settings` answers
`secret_type_tag: true`: against an earlier broker, which reads no `type` tag and from
legion-envoy-v16.0.0 on would serve the secret's stored key as its value, it exits 1 before it
writes anything, naming the release to move the broker to. After the write, `create`, `set` and
`retag` each exit 1 when the reread names another type than the secret holds.

A secret can belong to one Dispatch project: its `dispatch-project` tag names the project's key.
A secret of a private project goes only to a session whose credential names that project.
`agent-secrets secret create --project KEY` writes the tag, `secret retag --project KEY|none`
changes it or removes it, `secret show` prints it as a `project:` line, `secret list` prints it as
a `PROJECT` column, and `--json` carries it as `project`, null for a secret of no project. A key
in lower case, two keys and `none` on create are refused before anything is written. A broker
that cannot ask Dispatch whether a project is private refuses a tagged secret
`project-unchecked`, which the write's reread prints, exiting 1.

A Slack bot token can carry the `project-channels` tag, whose one value is `slack`. A session whose
credential names a private project then gets the token only behind the airlock, and the airlock's
proxy carries only a post to a Slack channel that project's owner named in Dispatch; it refuses any
other call `CHANNEL_NOT_ALLOWED`. `agent-secrets secret create --project-channels slack` writes the
tag, `secret retag --project-channels slack|none` writes it or removes it, `secret show` prints it
as a `project_channels:` line, `secret list` prints it as a `PROJECT_CHANNELS` column, and `--json`
carries it as `project_channels`, null for a secret without it. Any other value, and `none` on
create, is refused before anything is written, naming `project-channels-malformed`.

Beside either tag, `create` and `retag` also write the entry `rollback-guard:project-tags` into the
secret's `requesters` tag, after any list it holds, and remove it when neither tag remains. This
broker ignores the entry; a broker from legion-envoy-v29.23.0, the first to read `requesters`, up to
the release before the project tags refuses the secret (`requesters-malformed`) rather than serve it
by owner and tier alone, and a broker older than legion-envoy-v29.23.0 reads no `requesters` tag
and serves it. `secret show` prints the
list without it and a `rollback_guard: yes|-` line, and `--json` a `rollback_guard` field. A tag
written in the store's own console carries no guard: the rule for a rollback is in the broker's
operate guide, "Rolling back past the project tags".

A secret can be served behind the broker's proxy. Its `proxy` tag names a kind of the broker's
profiles file, one lowercase word such as `github` or `anthropic`. A session then gets a
placeholder in place of the value, and the broker's proxy puts the credential into the calls the
kind allows. `agent-secrets secret create --proxy KIND` writes the tag, `secret retag --proxy
KIND|none` changes it or removes it, `secret show` prints it as a `proxy:` line, and `--json`
carries it as `proxy`, `""` for a secret without it. This CLI checks only the form of the name: a
value that is not one lowercase word, and `none` on create, are refused before anything is
written. Whether the profiles file declares that kind is the broker's to check, each time it loads
the secret: it refuses a secret whose kind the file does not declare as `proxy-kind-unknown`,
which the write's reread prints, exiting 1.

`--proxy-narrowed true` marks a secret that is served only through its one profile, whose own
`allow` narrows the kind's. `agent-secrets secret create --proxy-narrowed true` writes the
`proxy-narrowed` tag, `secret retag --proxy-narrowed true|none` writes it or removes it, `secret
show` prints it as a `proxy_narrowed:` line, and `--json` carries it as `proxy_narrowed`, `""`
for a secret without it. Any other value, and `none` on create, is refused before anything is
written.

Beside either proxy tag, `create` and `retag` also write the entry `rollback-guard:kinds` into the
secret's `requesters` tag, after any list it holds and after `rollback-guard:project-tags` where a
project tag brings that one too, and remove it when neither proxy tag remains. This broker ignores
the entry. A broker from legion-envoy-v29.23.0, the first to read `requesters`, up to the release
before the kinds reads no proxy tag, and would release a secret behind the proxy as its value to a
command; it reads the entry as a requester no deployment can register, and refuses the secret
(`requesters-malformed`) instead. `secret show` prints the list without the entry and a
`kinds_rollback_guard: yes|-` line, and `--json` a `kinds_rollback_guard` field: a row whose `proxy`
or `proxy_narrowed` is not `""` and whose `kinds_rollback_guard` is `false` is a tag written in the
store's own console, which such a broker would release as its value. On AWS Secrets Manager the
entry counts toward the 256 characters a tag value holds, so a `requesters` list it would carry
past 256 is refused before anything is written.

On a machine that runs agents directly, `agent-secrets-helper` (`../cipher-helper`) holds
each session's key and signs for it; in a container or a Kubernetes pod, the session's key lives in
`AGENT_SECRETS_KEY_DIR`.

A use command (`agent-secrets NAME -- command`), and every other form that acts as a session,
takes its broker identity from the first of four sources that has one for the calling process, in
this order, and needs no registered agent session:

1. `key-dir`: the `key.pem` and `enrollment` a launcher put in `AGENT_SECRETS_KEY_DIR` (default
   `$XDG_RUNTIME_DIR/agent-secrets`), a box's or a pod's. Absent without `key.pem`, unless the
   directory `AGENT_SECRETS_KEY_DIR` names shows a launcher's enrollment that did not finish: a
   stale `enrollment.pending`, the launcher's `enrollment.error`, an `enrollment` with no
   `key.pem`, an `enrollment.wait` with no `key.pem` (an `enroll --pod` stopped before it wrote
   the key), or a `key.pem` that cannot be read; an entry of one of those names counts whatever it
   is, a link to nothing among them. That stops the command, as do a `key.pem` that does not
   parse, one with no `enrollment`, and a fresh `enrollment.pending` still without `key.pem` after
   `AGENT_SECRETS_ENROLL_WAIT` (a launcher still enrolling), and a directory `AGENT_SECRETS_KEY_DIR`
   names that cannot be looked in. The default directory is never read that way, since a launcher
   always names the directory it enrolls.
   While it waits on a fresh `enrollment.pending`, the command says so on stderr, naming the files
   it waits for, and again once `key.pem` is there and `enrollment` is not.
2. `sign-in`: a person's `agent-secrets login` on this machine. Absent when nobody signed in, and
   when this machine cannot renew the sign-in (no `AGENT_SECRETS_SIGNIN_CLIENT_ID` and
   `AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE`, or another client than the person signed in with)
   and it holds no live enrollment: none in its record, or one that `GET /v1/enrollments/self`,
   signed with the sign-in's key, answers not live. That read is made only for such a sign-in.
   The command then says so on stderr, in one line ending `; using the <source> source` where a
   later source serves, or `; tried the <source> source next` before that source's own refusal.
   `renew` never passes a sign-in over: without `--sign-in` or `--pod-token-file` it sends no
   renewal for a person's sign-in and exits 1, since only `renew --sign-in` renews a sign-in; where
   the sign-in's record names no enrollment, it registers one first.
3. `helper`: `agent-secrets-helper`, asked first whether the caller is in a session it registered.
   Absent when there is no socket and no helper is expected (`AGENT_SECRETS_HELPER_SOCK` unset, no
   helper unit installed), or the helper answers `NOT_A_SESSION`, as it does for a process that
   only inherited `AGENT_SECRETS_HELPER_SOCK`. A stopped helper (no socket where that variable
   names one or the unit is installed), a socket that does not answer, `NO_CREDENTIAL` or any
   other refusal stops the command. The session is the one registered at the caller or its
   nearest ancestor, except under omp's service broker (`omp __omp_worker_daemon_broker`, which
   runs the `bash` services of every omp session in a project): there it is the session of the
   process that asked for the service, which the caller's own `OMP_SERVICE_REQUESTER` names
   (`<boot id>:<pid>:<start ticks>`), by the same rule from that process. pi-envoy sets that
   variable in each omp's environment to name that omp, over any value it inherited, and omp
   passes it to each service it starts; `agent-secrets register --exec` sets it in the
   environment its command starts with, to name the session's root (`register`, below), which is
   what an omp without pi-envoy passes on. A requester that itself runs under the broker (an omp
   run as another omp's service) is followed to the process the variable it was started with
   names, through at most four processes, so its services and its own commands sign as that
   process's session. The helper refuses (`SERVICE_SESSION_UNKNOWN`) a caller whose variable is
   unset in its environment or set empty, malformed, or names another boot's process, a process
   that exited or is another one, or one in no registered session, and one whose chain of
   requesters under the broker repeats a process, runs past four, or meets such a value. The value
   is the requester's claim: any process of the same user can set it, as it can stop the helper
   or run `enroll --helper` (above), and the helper does not authenticate it. The helper knows the
   broker by its argv, an executable and that argument alone, and an executable named `omp` or
   `omp.<suffix>`: the broker a compiled omp starts. A broker of an omp run from source, or of a
   renamed binary, is not known, and its services keep the ancestry rule.
4. `machine`: the machine's own cloud identity, found with no setting from the Google exchange
   audience the broker answers in `GET /v1/settings`: an `external_account` file
   `GOOGLE_APPLICATION_CREDENTIALS` names, of any `credential_source` (an X.509 certificate's
   among them, whose configuration must name a workload certificate and key), or the Compute
   Engine metadata server (`AGENT_SECRETS_MACHINE_IDENTITY` forces `metadata` or `pool` instead;
   `kubernetes` and `github-actions` are refused, exit 2, since the broker mints no launcher
   credential for a Kubernetes identity or a GitHub Actions run, and a pod enrolls through its
   launcher or `enroll --pod`). The settings are read only from an `https`
   broker, or an `http` one on loopback. Once an identity is found, and before a token is minted
   for it, the audience is kept in the cache's `google-exchange-audience` (a machine with no
   identity keeps none): a broker that later names another is refused before any token is minted
   for it. The session it
   registers is kept in the machine cache, `$XDG_STATE_HOME/agent-secrets/machine` (a 0700
   directory, `key.pem` and `enrollment` each 0600), and signs every later command with no
   network call; each registration, the first and each one after the broker says the session is
   not live, makes a key of its own, and a lock in the cache makes commands that find it empty at
   once register one session between them. A broker that names no exchange audience is skipped
   with that reason; a broker that refuses the exchange stops the command.

A source that is present but broken, and any other broker refusal, stop the command with that error
(exit 1); with no source, one refusal names each source and why it had nothing:
`no broker identity for this process: key-dir: …; sign-in: …; helper: …; machine: …`. Since the
cache is read below the sign-in, a person who runs `agent-secrets login` acts as themselves from
their next command on, and the cache stays for every process no person signed in for. A machine
session an older client kept in the key dir (beside a `machine-session` file) is moved into the
cache by the first command that finds it.

A command that signs as a sign-in keeps the sign-in's enrollment renewed while the machine needs
it, so a grant a person approved lasts to its own end and a request waits for its person however
long the session waits between commands. It records its use, and a request it leaves waiting for a
person, in the sign-in's renewal directory beside its record (a 0700 `<hash>.renewal` in the
sign-in store), and starts `agent-secrets renew --sign-in` where no renewer holds that directory's
`lock`: one renewer for each sign-in, in a session of its own, writing to `renewer.log` there and
naming itself by its pid in `renewers` there while it runs. It
renews at a third of the lease while a command used the sign-in less than one lease ago, a recorded
request is still pending, or a grant of the enrollment that has an end is still live, and stops
once none holds, once the record names no enrollment or is gone, once the broker refuses the
enrollment for good (exit 76; the refused enrollment is recorded in `lock` and no later renewer
sends it), or once for 30 minutes, or two leases where that is longer, no renewal got through
or no broker answer said whether anything needs it (exit 1); the lease then lapses within one
lease. The renewer registers no enrollment: a command that finds it ended registers the next,
and keeps that one. While it renews, the renewer also trades the person's identity again, after
its first renewal and each time a third of the sign-in credential's remaining life has passed,
since the broker renews a sign-in's session only while that credential (an hour from each trade)
is live; where the person can no longer be traded, as for a suspended Google account, the
credential lapses, the broker refuses the next renewal, and the enrollment ends one lease later.
`agent-secrets-helper` keeps the same credential live for the sessions it holds under a sign-in,
and for the boxes it enrolled under one, while one of them may still need it, and trades nothing
while none does; a helper that finds no record of its boxes keeps the sign-in on the box traded
until that sign-in leaves the box.
A command that cannot keep the sign-in renewed says so on stderr, for each enrollment it keeps,
and goes on. The docs site's concepts page, "A sign-in's renewal", has the whole rule.

A sign-in can serve several sessions through one enrollment. Each session has at most one
pending request per secret. The enrollment can hold up to 16 pending requests per secret across
its sessions. At the limit, a new request gets `PENDING_REQUEST_LIMIT` and does not wait on
another session's card.
The use form always asks the broker first. A live grant for its session serves before any
pending request. Otherwise the broker joins a request for the same session, names, target and
lifetime. On `REQUEST_PENDING`, it waits behind an overlapping request of the same session
and asks again after the decision. Both waits count against one `--wait`. The renewer uses
the request IDs recorded in `pending/` to keep the enrollment alive; the use form does not
use those files to decide what to wait on.

A process started with no environment of its own, such as a systemd unit or a cron job, reads its
settings from `~/.config/agent-secrets/config`: `KEY=value` lines, `#` comments and blank lines,
no quotes, no `export`, no expansion. It takes `AGENT_SECRETS_URL`, `AGENT_SECRETS_SIGNIN_ISSUER`,
`AGENT_SECRETS_SIGNIN_CLIENT_ID`, `AGENT_SECRETS_SIGNIN_CLIENT_SECRET_FILE`,
`AGENT_SECRETS_MACHINE_IDENTITY`, `AGENT_SECRETS_MACHINE_TOKEN_FILE`,
`AGENT_SECRETS_MACHINE_AUDIENCE`, `AGENT_SECRETS_POOL_AUDIENCE` and `AGENT_SECRETS_POOL_ACCOUNT`,
and refuses any other key, a path that is not a regular file, a file another user than this one
or root owns, and a file its group or others can write, as a usage error (exit 2) naming the
file. A variable that is set and not empty wins over the file. With no `HOME` in the
environment (a system unit that names no `User=`), the file, the sign-ins and the machine cache
are under the home the password database gives the process's user.

`agent-secrets identity` answers by exit status alone (0 for a launcher's key dir or a helper
session, 1 otherwise) and asks nothing of the network. `agent-secrets identity --source` walks the
chain without registering anything and prints the source a command would use — `key-dir:
AGENT_SECRETS_KEY_DIR`, or where it is unset `key-dir: $XDG_RUNTIME_DIR/agent-secrets
(AGENT_SECRETS_KEY_DIR is unset)` or `key-dir: /run/user/$UID/agent-secrets (AGENT_SECRETS_KEY_DIR
and XDG_RUNTIME_DIR are unset)`, `sign-in: <person>`,
`helper: <socket>`, `machine: the cached enrollment in the machine cache (…)`, or `machine:` and
the identity it would trade — then `helper: <socket>` whenever the helper answered and is not
that source; with none, stdout is empty, the refusal above is on stderr, and it exits 1. The key
dir and the machine cache each hold a `key.pem`, so no line names either by its path. A
`helper: <socket>` line ends with the release the running helper reports for itself,
`(agent-secrets-helper <release>)`; a helper from before that report answers `unknown op version`,
and the line ends `(a helper from before this release; its binary is /proc/<pid>/exe)` instead.

A Kubernetes pod an operator launches by hand needs no credential a person installs and no machine
login a person approves: it logs in and enrols itself with the projected ServiceAccount token its
own kubelet mounts. Its ServiceAccount must be one the broker's service logins name, or a person's
pod's (below), and the token must be the pod's own projection, not one `kubectl create token`
minted, since a login bound to no pod enrols nothing. It then holds a session key and its
enrollment id in its key dir, as a box does, and a machine login, which Dispatch's machine-login
page lists; each `enroll --pod` run logs in again with a launcher key it keeps only in memory.

```sh
export AGENT_SECRETS_URL=https://broker.example AGENT_SECRETS_KEY_DIR=/run/agent-secrets
agent-secrets enroll --pod --service k8s-session
agent-secrets renew --pod-token-file /var/run/legion/agent-secrets-token/token &
agent-secrets DEMO_API_KEY --reason "Run the session" -- ./session.sh
```

`enroll --pod` reads `/var/run/legion/agent-secrets-token/token` unless `--pod-token-file` names
another file, takes the pod's UID from that token's own `kubernetes.io/pod/uid` claim as the
enrollment's runtime id, and writes `key.pem` and `enrollment` into `AGENT_SECRETS_KEY_DIR`
(`--out` names another directory), printing the enrollment id, alone, on stdout. Re-running it on
the same directory keeps that key, gets its own live enrollment back and renews that enrollment's
lease; concurrent runs on one directory take turns on `<out>/enroll.lock`. A run that finds that
lock held says so on stderr, then waits for it with no limit of its own. The holder may be waiting
out a lost key's lease (below), a wait it gives up an hour after it made its key. A pod holds its lease
with `renew --pod-token-file <file>`, which re-reads the file before every renewal because the
kubelet rotates the token in place. `renew` finds its identity through `AGENT_SECRETS_KEY_DIR`
and never through `--out`, so the command `enroll --pod` prints names that directory as well —
`AGENT_SECRETS_KEY_DIR=<dir> agent-secrets renew --pod-token-file <file>`, both shell-quoted —
and runs as it reads whichever of the two named the directory. Every other form then reads the
key dir as a box's.

An enrolment the broker refuses leaves the key — a new key while the old enrollment is live is
refused `ALREADY_ENROLLED` — and records what the broker said in `<out>/enrollment.error`, which
every later `agent-secrets` call in that directory reads out to the caller. A run that succeeds
removes it.

One refusal is waited out instead: `ALREADY_ENROLLED` to a key `enroll --pod` made itself, while
an enrollment of another key for the same pod is live. That is a pod whose key directory was
emptied while its enrollment stayed live, as when the pod's microVM restarts and the in-memory
volume that held `key.pem` starts empty under the same pod UID. The broker keeps that slot for the
lost key until its lease ends (`BROKER_LEASE_SECONDS`, 900 s by default, held longer while no
broker serves) and gives a token copied out of a pod no way to push a live key aside. A run that
finds no `key.pem` writes `<out>/enrollment.wait`, naming the new key's thumbprint, when it was
made and the projects the run names, then removes any `enrollment` left from the lost key, so no
command pairs the new key with it, then writes the key. Until the key is there, the directory
holds `enrollment.wait`, which stops other commands as an unfinished enrollment. The run asks
again every minute, and starts no ask that a minute's wait would put past an hour from when it
made the key; every call it makes while it waits, the renewal of an enrollment its key already
holds included, ends by then. A made time in `enrollment.wait` later than the run's clock, as after
that clock was set back, counts as the run's own time, and the run writes that time back to
`enrollment.wait`, so a later run keeps the same hour. Its first such refusal writes one line to stderr and
`<out>/enrollment.error` naming the pod, when it made the key and when the wait ends, and a run
whose slot frees enrols its key and removes both files. A run whose last ask is still refused
exits 1 with a line saying the slot stayed live through every ask: something still renews it, or
a broker outage holds its lease. A later run on the same directory, such as the next of a start
script's tries after a run stopped, finds `enrollment.wait` naming its `key.pem` and keeps every
call and wait inside what is left of that hour, from its first login on; once the hour has passed,
it makes the one ask any run makes, waiting out an outage as any run does, and exits 1 at the
refusal with the line saying the slot stayed live. A run waits only for a
key whose every ask named the same projects: the broker refuses one key under other projects
`ALREADY_ENROLLED` too, as when an earlier run's enrollment went through and its answer was lost,
so a run that names other projects than `enrollment.wait` removes that file and waits for nothing,
nor does any run after it. A run that finds a `key.pem` that `enrollment.wait` does not name, or
one beside an `enrollment`, exits 1 at the refusal, as before. Before each ask, and before each ask
again after an outage's wait, the run reads the token file again, since the kubelet rotates it in
place, and logs in again when its login has two minutes left. A broker that refuses its login
`LAUNCHER_INVALID`, as when another login of the pod replaced it, gets one new login and the same
ask again.

A broker that cannot check the pod's token, because the discovery document or the key set of the
token's issuer cannot be read, refuses nothing: it answers 503 with `Retry-After`. A broker that
turns a call away as one of too many answers 429 `RATE_LIMITED` with `Retry-After`. `enroll --pod`
waits either wait out and asks again, on its login, its enrolment and the renewal of an enrollment
its key already holds, reading a wait above 60 s as 60 s, for at most two minutes from its start
across all three, or, once it waits for a lost key's lease, for the hour of that wait; it then
exits 1 with a line naming the outage and how long it tried, which it records in
`<out>/enrollment.error` where a key is there, as it records a refusal. `renew` waits the larger of
its own backoff (2 s, doubling to 10 s) and the wait of a 503 for the token's issuer before its
next renewal.

A pod whose account the broker's `BROKER_POD_OPERATORS` maps to a person acts for that person, and
names its Dispatch projects as that person's session does: `enroll --pod` sends the list
`AGENT_SECRETS_PROJECTS` holds, or `--projects` over it. The broker takes the list only when
Dispatch says the person may see every project on it. A restricted member's pod enrols nothing,
whatever it names (`RESTRICTED_MEMBER_ENROLLS_NOTHING`). Any other pod names no project: the
broker refuses its list `PROJECTS_NEED_A_PERSON`.

A pod of a role namespace that the broker's `BROKER_PERSON_ROSTER_GROUPS` names, running as an
account no setting names, is a person's pod: it runs `enroll --pod` with no `--service`, logs in as
`person`, and acts as above for the person its `agent-session/owner` label names, while the
namespace's roster group lists them, under a session the broker names for the pod's UID
(`pod/<UID>`). Where the pod's cluster proves the session it runs
(`BROKER_PERSON_POD_ATTESTED_AFTER`), the broker names it for that session's own id instead, and the
pod takes the session's live grants from the person's dev box or from the session's earlier pod.
The broker asks the pod's cluster about the pod at its login, its enrolment and each
renewal, so `renew` must name the pod's token file. A refusal names its cause: `POD_UNOWNED`,
`PERSON_NOT_ENTITLED`, `POD_GONE` (`TOKEN_INVALID` at the login), or `503 CLUSTER_UNAVAILABLE`,
which `enroll --pod` waits out as above. Without `--service`, a pod of any other account is refused
`ACCOUNT_NOT_LISTED`, and the line says to name its service with `--service`.

**Nothing in the pod ends its enrollment.** `unenroll` goes through the machine's
`agent-secrets-helper`, which a pod has not, so a pod cannot end its own; and the broker is never
told the pod is gone, so a pod that dies leaves its enrollment until its lease lapses —
`BROKER_LEASE_SECONDS` after the last renewal, since `renew` dies with the pod, while a broker
is serving. That bound holds only then: a broker coming back from an outage gives every
unrevoked enrollment the time no broker was serving (`enroll.ServingClock.Beat`), so a lease can
outlive the pod by that gap as well (the "When no broker is serving" section of the broker's
concepts page, `docs/site/src/content/docs/broker/concepts.md`). Someone who needs
it ended sooner revokes the machine login it was made under, on Dispatch's machine-login page,
which ends every enrollment under that login at once (the "Revoke a session" guide, built from
`docs/site/src/content/docs/broker/guides/revoke-a-session.md`).

The docs site's "Secrets Broker" section, built from `docs/site/src/content/docs/broker/`, has the
quickstart, the guides and the generated CLI reference.

A CI job uses its own signed workflow identity instead of a session's secret request:

```sh
agent-secrets result-grant -- dispatch result --project ACME --check BUNDLE-c1 \
  --verdict pass --commit "$GITHUB_SHA" --observed 'the command the job ran'
```

A job records its result of a check of an issue's Verification document whose `ci_check` names
the job the same way, with `dispatch result --issue KEY --check c1 --verdict pass --commit
"$GITHUB_SHA"`; the rule entry `DISPATCH_RESULTS_TOKEN` then allows `POST` under
`/api/v1/issues/` beside `/api/v1/projects/`.

`result-grant` trades the job's GitHub identity at the broker's token endpoint for the proxy
placeholder of a result grant (`requested_token_type=urn:envoy:params:oauth:token-type:proxy-placeholder`),
proving the trade with a key it makes in memory and never writes. It refuses an `AGENT_SECRETS_URL`
over plain `http` to a host that is not loopback, with exit 2, before it reads that identity. It needs
`AGENT_SECRETS_MACHINE_IDENTITY=github-actions` (or a run's token in
`AGENT_SECRETS_MACHINE_TOKEN_FILE`), and runs nothing when the broker refuses the trade, nothing
when the placeholder it answers is not of the form the broker mints a result grant's in
(`agent-secrets-placeholder-result-` and 32 letters and digits) or a proxy password of the
broker's own is not 22 to 43 letters, digits and dashes, and nothing when `DISPATCH_URL` names a
host the grant does not bind, or is not `https` on port 443,
since the command's writes would then go around the proxy with the placeholder in them: the
child's `HTTPS_PROXY` covers https alone, and the proxy reads a bound host on 443 alone. In a GitHub job
(`GITHUB_ACTIONS=true`) it first prints an `::add-mask::` line for the placeholder, one for the
proxy's password where the broker answers a password of its own, and one for the proxy's basic
credential, so the job's log shows `***` for each. A line break in the placeholder or that
password would end its `::add-mask::` line and let the broker's answer write workflow commands of
its own after it. A refusal of the broker's answer names what it refuses and quotes no text the
broker chose: of the answer's `error` it prints only a registered code (an OAuth error code or a
Google API status), and it names each other member it leaves out. Such a refusal prints on stderr
before those lines, so the job's log shows it unmasked. The child receives only the
`DISPATCH_RESULTS_TOKEN` placeholder, its
proxy and certificate settings, and no `AGENT_SECRETS_MACHINE_IDENTITY`; the broker's airlock
proxy holds the run's results token and the key it is bound to. No personal sign-in or secret
approval is used. A refused, expired or lost grant never changes to a session's identity.

The child's `NO_PROXY` keeps none of its fixed entries that covers a host the grant binds:
Dispatch's tailnet name is under `.ts.net`, so with Dispatch bound `.ts.net` leaves the list
and Dispatch's writes reach the proxy, while the broker's own name stays. The broker's own name
is held to the bound hosts the same way: a broker host that is a bound host, a parent domain of
one or a name under one is left out, so that bound host's writes still reach the proxy. An entry
is compared without one trailing dot, its fully qualified spelling, so `dispatch.example.test.` is
left out as `dispatch.example.test` is. An IPv6 address written without brackets is compared
whole: the digits after its last colon are a group of the address, not a port. In a Kubernetes pod
the list ends with the cluster API server's address, the IP address in `KUBERNETES_SERVICE_HOST`,
unless the grant binds it: a Service range can be public address space (GKE's default is
`34.118.224.0/20`) that no private range covers, and through the proxy that address is the
broker's network's, whose cluster ranges the proxy refuses: without the entry, `kubectl` under a
grant gets `Forbidden`. See
[`ci-results.md`](../../../envoy-client/docs/ci-results.md) for the job and broker settings.

## Install

Each `legion-envoy-v*` release of this repository ships the client. The release tag names the Envoy
package, not `agent-secrets`, and the repository's newest release can be another package's, so
look the tag up rather than reading `releases/latest`. These commands need `curl`, `tar`, `sort`
and `sha256sum` (on Ubuntu: `apt-get install -y curl ca-certificates`), and install into
`~/.local/bin`. On Linux arm64 run `asset=agent-secrets-arm64.tar.gz` first, and on macOS
`asset=agent-secrets-darwin-arm64.tar.gz` (Apple silicon) or `asset=agent-secrets-darwin-amd64.tar.gz`
(Intel); the block uses `agent-secrets-amd64.tar.gz` otherwise. The install steps run in a subshell
with `set -eu`, so a failed download or checksum stops them before anything is installed:

```sh
asset=${asset:-agent-secrets-amd64.tar.gz}
tag=legion-envoy-$(curl -fsSL 'https://github.com/cybermonklabs/legion.git/info/refs?service=git-upload-pack' \
  | grep -aoE 'refs/tags/legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+([^-0-9]|$)' | grep -aoE 'v[0-9.]+[0-9]' \
  | sort -u -t . -k 1.2,1n -k 2,2n -k 3,3n | tail -n 1)
(
  set -eu
  test "$tag" != legion-envoy-
  echo "installing $tag"
  base=https://github.com/cybermonklabs/legion/releases/download/$tag
  curl -fsSLO "$base/$asset"
  curl -fsSLO "$base/SHA256SUMS"
  grep " $asset\$" SHA256SUMS > "$asset.sha256"
  if command -v sha256sum >/dev/null; then sha256sum -c "$asset.sha256"; else shasum -a 256 -c "$asset.sha256"; fi
  tar -xzf "$asset"
  mkdir -p ~/.local/bin
  install -m 0755 agent-secrets/bin/* ~/.local/bin/
)
export PATH="$HOME/.local/bin:$PATH"
agent-secrets --version
```

Broker API requests carry `User-Agent: legion-cipher/<version>` so operators can identify the
client release. A container build reports `legion-cipher/commit-<sha>` instead.

`sha256sum -c` (`shasum` on macOS) prints `<asset>: OK`; any other result stops the subshell.
If `~/.local/bin` is not already on your `PATH`, add the `export PATH=...` line to your shell
profile. The Linux archives hold `agent-secrets` and `agent-secrets-helper`; the macOS archives
hold `agent-secrets` alone. `agent-secrets --version` prints the release tag, such as
`agent-secrets legion-envoy-v28.1.1`. To also check that this repository's release
workflow on `main` built the archive from the commit the tag names, run, in the same shell and with
the GitHub CLI signed in:

```sh
commit=$(gh api "repos/cybermonklabs/legion/commits/$tag" --jq .sha) &&
  test -n "$commit" &&
  gh attestation verify "$asset" --repo cybermonklabs/legion \
    --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/release-envoy-listener.yaml@refs/heads/main \
    --source-ref refs/heads/main --source-digest "$commit" --deny-self-hosted-runners
```

## Sign in, and give the sign-in `approve`

Run `agent-secrets login` to sign in as yourself on the box.
To request Dispatch's `approve` scope for this sign-in, run `agent-secrets login --approve` instead.

1. Complete Google's sign-in step.
   The command records a sign-in that holds `person` alone.
   It then prints Dispatch's `/credentials/machine` page, a confirmation code and a short box-key thumbprint.
   `AGENT_SECRETS_APPROVE_URL`, if set, supplies the Dispatch origin instead of the broker's verification URL.

2. Open the printed page in a browser signed in to Dispatch as yourself.
   Enter the confirmation code.
   Select **Approve as you** only if the page shows the same short box-key thumbprint as the terminal.
   Select **Approve** to confirm the request.
   A token cannot decide this request.

3. Check the command's exit status:

   - `0`: You confirmed the request, and the broker issued a `person approve` token for this sign-in.
     Restart sessions that started before this sign-in so they use the new box key.

   - `75`: The request expired undecided, the wait timed out, or you interrupted the wait.
     The sign-in holds `person` alone unless you confirm a still-pending request before it expires.

   - `77`: You denied the request. The sign-in stays live with `person` alone.

   - `1`: The command failed, the sign-in was revoked while it waited, or the broker did not open a request.
     If the broker did not open a request, the recorded sign-in stays live with `person` alone.

In Dispatch's **Settings → Sign-ins**, the **Approve scope** column shows `approve` for a confirmed sign-in.
Revoke a sign-in there to end its tokens.
A new `agent-secrets login --approve` uses a new box key and leaves the earlier sign-in live until you revoke it.

On a broker that serves no approve capability, a box sign-in approves only after its person confirms it as Dispatch's human caller.
Only that caller decides whether to give a box sign-in `approve`.

On a broker that serves the approve capability, every person's box sign-in can approve, whatever its `approve` column holds.
A sign-in whose person confirmed `approve` sends its reviews and answers straight to Dispatch.
Every other sign-in approves through Cipher's proxy (`grantApprove`), as before.
A broker serves the capability when its profiles file holds a `dpop` block named `DISPATCH_APPROVE_TOKEN` (`approveCapabilityOf` in `cmd/cipherd/approve.go`).

A process that copies a sign-in's file holds that sign-in's `approve` where the person granted it.
With it, the process reviews documents, answers approval asks, settles decision blocks, and keeps blocks.
It also revokes the person's credential grants, machine logins, sign-ins and personal tokens.
On a broker that serves no approve capability, such a process creates or approves no credential, since such a credential would outlive the sign-in's revoke.

The exception: on a broker that serves the approve capability, `grantApprove`'s approve-only token reaches the machine-login and `dispatch login` decision routes, as before.
There, such a process can approve a machine login or a `dispatch login` sign-in.

## Give a new machine access

A machine that runs agent sessions needs the helper and a machine login that its operator (the
person whose agents it runs) approves in Dispatch. The helper runs on Linux only, as a
`systemd --user` service. Replace `<broker URL>` with your deployment's broker address and
`<you@example.com>` with your Dispatch login:

```sh
export AGENT_SECRETS_URL=<broker URL>
mkdir -p ~/.config/agent-secrets
echo '<you@example.com>' > ~/.config/agent-secrets/operator
agent-secrets-helper install --url "$AGENT_SECRETS_URL"
loginctl enable-linger "$USER"
agent-secrets machine login
```

`loginctl enable-linger` keeps your `systemd --user` services, the helper among them, running
after you log out; without it, the helper stops when your last login session ends.

`agent-secrets machine login` prints a confirmation code and waits. Open Dispatch's machine-login
page (`/credentials/machine`; set `AGENT_SECRETS_APPROVE_URL` to Dispatch's address and the
command prints the full link), type the code, check that it matches your terminal, and approve. The
command then exits 0. Only the person named in the operator file can approve. The helper keeps the
login in `~/.config/agent-secrets/machine.json` and refreshes it itself, so you log a machine in
once; `agent-secrets machine login-status` prints `issued` while it holds the login.

Put `export AGENT_SECRETS_URL=<broker URL>` in the profile your shells and agents start from, and
start each agent as a machine session, so the helper signs for it:

```sh
agent-secrets register --wait 10 --exec -- <agent command>
```

A session whose launcher learns its omp session id only after the agent starts (omp opens its
transcript seconds in) registers unnamed with `--exec` and then runs `agent-secrets register
--session-id <id>` again from inside the session, so the session keeps one broker identity across a
restart of the helper or the machine. Run without `--exec`, `register` never makes its own process
the session's root, since that process ends with the command: inside a registered session (one
started with `--exec`, for `omp` or any other command) it names that session, and otherwise it
attaches the session to the launcher (`omp`) above it. It prints `enrolled` only once the helper
answers a session rooted above it. With neither a session nor an `omp` launcher above it, or
against a helper from before this (one that would pin the ended command), it refuses with exit 1
and says to relaunch the session under `register --exec -- omp …`, rather than print `enrolled`
for an identity nothing can use; upgrade the helper before the client.

`--exec` also starts the command with `OMP_SERVICE_REQUESTER` naming the session's root: the
command itself where it became a new session's root or the helper did not answer, and otherwise
the root of the session it joined. A register run inside an existing session's tree joins that
session and makes no root of its own (from under omp's service broker, the session above the
broker). The helper names that root by its pid alone, so `register` reads its start ticks after
the answer and names it only while it is still an ancestor of the command; otherwise the command
names itself. An omp with pi-envoy names itself in its own environment over that value, and the
helper follows the value the command started with when that omp is itself under the broker
(`helper`, above). Its limits:

- An omp that loads no pi-envoy and was not started by this release's `register --exec` names
  nothing itself. Where its environment lacks the variable, it hands its services the broker's
  own value: the broker gives a service whose environment lacks the variable its own, that of the
  omp that started the broker. Those services sign as that omp's session, as every service under
  the broker did before this release, or are refused where the broker holds no value either.
  Where it inherited another session's value, it hands its services that value, and they sign as
  that session, also where the omp runs its own broker (before this release they signed as the
  session of the omp that started the broker). A launcher that starts omp without `register`, as
  when no helper answers, should export `OMP_SERVICE_REQUESTER=` (empty) first: its services
  then carry the empty value, which the helper refuses.
- An omp launched without the variable (not under `register --exec`) in a project whose `.env`
  file declares `OMP_SERVICE_REQUESTER` drops pi-envoy's value from the environment it gives
  commands and services, so its services take the broker's value as above.
- A service started with an `OMP_SERVICE_REQUESTER` of its own (in the environment its start
  names) carries that value.
- A service signs only while the process its value names lives: a service that outlives the omp
  that asked for it, a nested omp's included, is refused once that omp exits, even while the
  session's root lives on.
- An omp run as a service through `register --exec` names the session above the broker, which
  is the session of the omp that started the broker, not always the one whose service it is.
- `register` checks that the root it names is still its ancestor by reading each ancestor's
  parent by pid, as the helper's own walks do, so a pid an ancestor gave up during that walk and
  another process took is read as that process.

Start omp under `register --exec`.

A session that works on a private Dispatch project names it when it starts, so the broker
releases that project's secrets to it: set `AGENT_SECRETS_PROJECTS` to the project keys, separated
by spaces (`AGENT_SECRETS_PROJECTS="PRIV CORE"`), or pass `register --projects` (and
`enroll --helper --projects` for a box, or `enroll --pod --projects` for a person's pod). The
session's token trade reads the same variable. The
broker takes the list only when Dispatch says your person may see every project on it, and the
list is fixed for the session's life. `agent-secrets self` prints it as a `projects:` line. A
request for a private project's secret from a session that does not name the project is denied
`project-not-named`, and the denial says how to name it.

A Kubernetes pod or a Google Cloud VM does not use the helper or a person's approval: the Legion
daemon enrolls its pods with their service-account tokens, and a VM enrolls itself (above). The
docs site's [Log a machine in](https://cybermonklabs.github.io/legion/broker/guides/log-a-machine-in/)
guide covers each step in full.

## Common commands

Each grant is for one session, and lasts until that session ends or for `--ttl`. What happens to a
request depends on the secret's `owner` and `tier` tags. Your own `tier=agent` secret is granted at
once to a session on a machine you logged in, and goes to you for approval from any other session.
Your own `tier=human` secret always goes to you for approval. A secret a Google group owns
(`owner=group:<address>`) is each member's as if it were their own: its `tier=agent` secret is
granted at once to a member's own session, and every other request for it waits for any member's
approval. A `shared` agent-tier secret is
granted at once; a `shared` human-tier one waits for anyone who signs in to the broker. A
service's secret goes only to that service's pods and VMs. Approvals happen on the broker's
approval page, which the approver's Dispatch Inbox links to. The docs site's
[Concepts](https://cybermonklabs.github.io/legion/broker/concepts/#owner-and-tier-who-may-have-which-secret) page has the full
table.

`--reason` is necessary wherever a person approves: a request naming a secret that goes to
someone for approval, and carrying no reason, is denied whole, and the session reads
`<NAME>: a reason is necessary; ask again with --reason` and exits 77. Write what the
credential is for, in a sentence the approver can decide on. A request every name of which is
granted at once reaches nobody and needs none.

```sh
agent-secrets DEMO_API_KEY --reason "Deploy the example service" -- ./deploy.sh
agent-secrets METADATA_READ=GCLOUD_READER_TOKEN --reason "Read project metadata" -- ./read.sh
agent-secrets request DEMO_API_KEY --reason "Deploy" --ttl 1h
agent-secrets status <request_id>
agent-secrets self
agent-secrets revoke <grant_id>
```

In order: get a secret and run a command with it in its environment; put a value (or a placeholder
of a kind that declares at most one variable) in another variable alone; ask without running
anything; show a request's state; show this enrollment's pending requests and live grants, with the
session and reason for each; end one of this
session's grants. For a secret behind the airlock, its placeholder goes in each variable its kind
declares and in the variable of its own name where that name is a shell name. An AWS key pair
fills `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` and, with a session slot, `AWS_SESSION_TOKEN`
from its slots and takes no `=VARIABLE`.

Such a run points the command's `HTTPS_PROXY` at the proxy URL the broker's release names. In an
Agent Substrate actor, whose first process sets `CIPHER_AIRLOCK_TLS_URL` to the airlock's TLS port
(`https://HOST` or `https://HOST:PORT`), it points there instead, a proxy the command speaks TLS
to, and sets `GIT_PROXY_SSL_CAINFO` and `CURL_HOME` (whose `.curlrc` the run writes, so curl reads
no curlrc of the command's own there) so that curl verifies that port by the release's airlock roots
alone and git by those and the machine's CA directory, since git has no proxy CA directory setting
(a Go program verifies it by those, its own trusted roots and its CA directories, since Go has one
root set for the proxy and the origin); any other value of the
variable refuses the release before the command starts (exit 2; `result-grant` exits 1). Python's
`urllib` and GNU Wget cannot use a TLS proxy, so they do not reach the airlock from an actor.

`agent-secrets status` shows an invalid stored session name as a Go-quoted ASCII string.
Its JSON response marks that case with `session_id_escaped: true`.
If you compare session IDs, decode the string only when that flag is present; a valid ID can
itself look like an escaped string.
A `REQUEST_PENDING` refusal names the pending request's session and reason.
It also shows the printable title reported with that request, from `ENVOY_SESSION_TITLE` or the matching Oh My Pi session's Dispatch title file.
The broker does not look up a title from the claimed ID.

From your own shell (outside every agent session), under this machine's login:

```sh
agent-secrets machine list
agent-secrets machine revoke <credential_id>
agent-secrets grant list
agent-secrets grant revoke <grant_id>
agent-secrets-helper sessions
```

`machine list` shows your machines' logins and your pods' logins, `grant list` your live grants
(each grant, on any session, whose recorded approver is you or a group that lists you, and each
grant of a session that acts for you now), and `agent-secrets-helper sessions` the sessions this
machine's helper holds.
`grant revoke` takes a grant's ID whether or not `grant list` shows it. From an operator's own
shell with no agent session, it acts like **Revoke** on Dispatch's **Live grants** page. From an
agent session, it revokes only a grant of the calling enrollment and, when known, the calling
session. Otherwise it returns `NOT_YOURS`.

Owners manage the secrets themselves, with no helper, under the credential of the first source
the command finds: on AWS, the AWS SDK's own order, in the broker's account (access keys in
`AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY`, then `AWS_WEB_IDENTITY_TOKEN_FILE`, then
`AWS_PROFILE`, then `AWS_DEFAULT_PROFILE`, then the rest of the SDK's default chain); on Google
Cloud, `CLOUDSDK_AUTH_ACCESS_TOKEN`, else the credentials file `GOOGLE_APPLICATION_CREDENTIALS`
names, else the gcloud configuration or login `CLOUDSDK_ACTIVE_CONFIG_NAME` or
`CLOUDSDK_CORE_ACCOUNT` names, else the well-known credentials file, else the active gcloud
account, else the metadata server; on 1Password, a service account's token in
`OP_SERVICE_ACCOUNT_TOKEN`, through the 1Password SDK, else whatever your own `op` is signed in as
(`OP_ACCOUNT` chooses among its accounts), every value given to `op` on its standard input and
never among its arguments. The memory store of a local stack takes no sign-in: the forms
write the file the broker's settings name, which names no person, so `--owner me` is refused
there and the owner is named outright. On 1Password `secret delete` moves the item to the vault's
Archive, and `secret restore` refuses, since neither the SDK nor `op` has a call that restores an
item: restore it from the 1Password app's Archive. Each store opens through the store registry, and a broker
whose settings name a store this build does not hold is refused before any store is called. A
source that is present but broken stops the command, and so
does a profile variable that names a profile the AWS config does not hold; every form prints the
source it used (`using …`) before its first store call, and a store refusal names it and how to
choose another from that source. The store's IAM decides what each may do. `--owner me` is the
email of the person that credential names, and is refused where it names none (a machine's role,
a service account, a token without an email scope); `--owner <email>` names the owning person
outright, and `--owner group:<email>` a Google group by its lowercase email, each member of which
decides the secret's requests as the one owner would:

```sh
agent-secrets secret list
agent-secrets secret show NAME
agent-secrets secret create NAME --owner me --tier agent
agent-secrets secret create NAME --owner group:approvers@example.com --tier human
agent-secrets secret set NAME
agent-secrets secret retag NAME --tier human
agent-secrets secret delete NAME
agent-secrets secret restore NAME
```

`--requesters` lists who may ask for a secret at all — people by their lowercase sign-in email,
Google groups as `group:` and the group's lowercase email, which admits each member's sessions,
and services by their registered name, separated by spaces; `--requesters none` removes the list
on retag. The list bounds no grant by itself. A `google-service-account` or
`anthropic-federation` secret names its owner in the list exactly once, beside the registered
services a human-tier one may list: `--owner <email> --requesters <email>` for a person, and
`--owner group:<email> --requesters group:<email>`, with no person, for a group. A `userdata`
secret names a list of people and groups alone, since each person who asks gets their own prefix
and a service's pod acts for no person. `secret create`
and `secret retag` check those rules before they write, but neither can
check whether an entry naming a service is one your deployment registers: this CLI holds no list
of registered services, so only the broker knows. The reread that follows the write is what
catches an unregistered name — the broker's refusal prints with its reason and the command exits
1, with the tag already written — so correct the name with another `secret retag`.

`agent-secrets --help` and `agent-secrets-helper --help` list every form and environment variable.

## Build

```sh
cd packages/envoy
go build -o bin/agent-secrets ./cmd/cipher
go build -o bin/agent-secrets-helper ./cmd/cipher-helper
```

On macOS, build `agent-secrets` alone: the helper builds for Linux only. Each
`legion-envoy-v*` GitHub release ships both binaries for Linux, as `agent-secrets-amd64.tar.gz` and
`agent-secrets-arm64.tar.gz`, and `agent-secrets` alone for macOS, as
`agent-secrets-darwin-amd64.tar.gz` and `agent-secrets-darwin-arm64.tar.gz`.

The hidden value prompt is available on Linux and macOS for amd64 and arm64. Other targets,
including Windows, FreeBSD and other Linux architectures, build without a prompt and require
the value on stdin, for example `agent-secrets secret set DEMO_API_KEY < value.txt`.

## Read-only GitHub CLI sessions

An observation launcher can run stock `gh` through the broker without giving `gh` a GitHub token.
Start this foreground process inside the launcher's authenticated broker session:

```sh
agent-secrets github-session --runtime-dir "$dir" --profile "$profile" \
  --target "$owner/$repository" --ready-fd 3
```

Pass an empty canonical absolute directory with mode `0700`, owned by the supervisor's user.
No ancestor may let another user replace part of the path. Keep the path short enough for the
Unix socket: on Linux the full path including `/github.sock` must be at most 107 bytes.
The observer must see the directory at the same path. The launcher selects one broker profile which grants
`GET` and `HEAD` on the target repository through Airlock. The profile must release a single
token placeholder for `api.github.com`, not a token or an installation list.

Pass a dedicated pipe on file descriptor 3 (or specify another descriptor at least 3). Read
one `ready\n` line, followed by end of file, before starting `gh`. The relay gives startup
20 seconds to read the launcher's existing identity and release the grant. Use a supervisor
deadline and stop the child on timeout. End of file without that line also means startup
failed. Set `GH_CONFIG_DIR` to `"$dir"` for `gh`. That directory contains
`config.yml`, `hosts.yml` and `github.sock`; the value in `hosts.yml` is valid only as a
marker for this socket. Do not give `gh` any inherited GitHub tokens. Keep the launcher
enrollment alive outside the observer. Run the observer without direct network access,
operator configuration, a keyring, or broker identity files or sockets.

Keep the write end of a different pipe in the supervisor only and attach its read end to
the relay's standard input. Close that pipe (or send `SIGTERM`) to stop the relay. The relay
closes its listener and removes the three files. The launcher owns the directory and removes
it after the process exits, including if the process is killed without cleanup.

The relay accepts only GitHub REST reads bearing its marker. Cipher enforces the repository
scope. A redirected read may reach a storage URL recently returned by GitHub; the relay
does not send a GitHub credential to storage.
The relay asks the broker for a successor to a finite grant before it expires. It keeps the
current grant during a temporary failure to obtain a successor. It stops with an error
after a permanent grant refusal or at the current deadline if no later grant is available.
It does not change profiles, try a direct GitHub connection, or swap tokens for other callers.

## Daemon-authorized GitHub CLI sessions

Legion's worker shim starts the same relay inside a signed Cipher session.
The daemon records the active role and Cipher selects its GitHub profile.

```sh
agent-secrets github-session --runtime-dir "$dir" --profile GITHUB_SESSION --ready-fd 3
```

The private directory and readiness and liveness pipes follow the pilot's
contract. The daemon authorizes the role for the current delivery and ends
that authorization when the delivery retires. The live role profile determines
which GitHub requests Cipher permits.

## Test

```sh
cd packages/envoy
go test -tags testhooks ./cmd/cipher/... ./cmd/cipher-helper/...
```

On Linux, Bazel starts PostgreSQL and runs both pinned GitHub CLI releases:

```sh
bazel test //packages/envoy/cmd/cipher:cipher_github_session_test
```

For a native Go run on Linux, set `GH_PILOT_TEST_BIN` to the absolute paths of both stock
clients (`/path/to/gh-2.98.0:/path/to/gh-2.106.0`) and `BROKER_TEST_DATABASE_URL` to a test
PostgreSQL server, then run from `packages/envoy`:

```sh
go test -tags testhooks ./cmd/cipher -run '^TestGitHubSession' -count=1 -v
```
