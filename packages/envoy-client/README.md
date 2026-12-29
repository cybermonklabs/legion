# Envoy client

## Running the suite

`bun run test` runs two `bun test` commands, each with the row-deadline preload (which
`bunfig.toml` loads for every `bun test` here) and one
`--timeout`, the command's guard: 45000 ms for the first, and 120000 ms for the second, which runs
the two files whose rows take far longer than the rest once they set no guard of their own
(`broker-credential-signins.test.ts` and `dispatch-write-outcomes.test.ts`); the first runs every
other file.

Bun reads the guard from the command line alone.
So a bare `bun test <file>` here has the command-line guard of Bun's 5,000 ms default.
For the whole local suite, run `bun run test`.

In Bazel, `//packages/envoy-client:bun_test_dispatch_io` covers the raw Dispatch
API over HTTP and the subprocess cases of `dispatch-bin.test.ts`,
`dispatch-delivery-rank.test.ts` and `dispatch-next-issue.test.ts`.
`:bun_test_dispatch_config_cli` and `:bun_test_dispatch_config_shapes` each run one
config subprocess file under its own 60-second limit, so neither file's process starts
count against the other's deadline or against `:bun_test_dispatch_io`'s.
In `BUILD.bazel`, the `bin/dispatch.ts` entry of
`_RUNTIME_READS` names each test file and test helper in this package that starts
it under Bazel. Targets in other packages take the CLI through the public
`:dispatch_cli` filegroup.
`:bun_test_dispatch_subcommands` runs focused command cases such as artifact uploads
and historical reads.
`:bun_test_device_login` runs the device sign-in and cross-process credential refresh tests.
`:bun_test_dispatch_cli` and `:bun_test_dispatch_proxy_process` each run part of
one test file, `dispatch-cli.test.ts` and `dispatch-proxy-process.test.ts`.
The targets that `envoy_bun_test_parts` names after them in `BUILD.bazel` run the
file's other rows, so running a whole file takes them all.

## NATS connection

A `wss://` server uses TLS WebSocket with the runtime's trusted certificate authorities; its
default port is 443. WSS and TCP addresses cannot be mixed in one server list. WSS reconnects to
the configured addresses, not server-advertised addresses, so a private load balancer remains the
route after a hub restart.

This package's two stall files run from this directory
through a script each, `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:nats`
(`src/__tests__/nats-stall.test.ts`) and `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:session`
(`test/session-stall.ts`, whose name `bun test` does not discover). The newer-subject delivery row
(`src/__tests__/newer-subject-delivery.test.ts`) runs the same way, through
`LEGION_E2E_ENVOY_STACK=1 bun run test:newer-subject`. In Bazel, run
`//packages/envoy-client:bun_test_nats_stall`, `:bun_test_session_stall`, or
`:bun_test_newer_subject_delivery` without setting that variable. Each target sets it
and starts the toolchain it declares. `:bun_test_nats_auth` also starts a declared
NATS binary for the session authentication and reply grant tests.

The local client tests run in separate small Bazel targets: `:bun_test_connections` covers broker,
NATS and token-file tests, `:bun_test_settings` covers settings, and `:bun_test_transport` covers
listener calls. Each retains the same tests and the small target's 60 s limit.

Run `bazel test //packages/envoy-client:bun_test_delivery` for the delivery and
card-rendering tests, including the deeply nested payload cases.

`LEGION_ENVOY_STACK_BIN`, when nonempty, names an absolute directory of the Go commands the stacks
start, each built from this checkout as a regular file named as `go build` names it, but
`./cmd/cipher`, which is `agent-secrets`: `natsd`, `fixturebuckets` and `listener` for the Envoy
stack, `dispatch` for the Dispatch stack, `cipherd`, `dev-oidc-issuer`, `dev-proxy-stands` and
`agent-secrets` for the CI results stack, `ci-report` and `spec-check` for the fixture CI job's
suite, and `calloutd` for the broker credential suite. A start refuses a relative directory, or one
that lacks what it starts or holds it as no regular file. Build them from this checkout in
`packages/envoy` to run the commands above with `LEGION_ENVOY_STACK_BIN=<dir>`. The first build has
`-tags testhooks`, which the stacks' Dispatch server needs for the `DISPATCH_TEST_*` settings they
start it with; that one `go build` gives the tag to every command it builds:

```bash
go build -tags testhooks -o <dir>/ ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/listener \
  ./cmd/dispatch ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/ci-report \
  ./cmd/spec-check ./internal/testnats/cmd/calloutd
go build -o <dir>/agent-secrets ./cmd/cipher
```

The Bazel targets start their own `//packages/envoy:envoy_stack_binaries` runfile.
They do not inherit a path from the CI job or build binaries during the test.

## The listener's relay socket

A session whose settings say `ENVOY_INBOUND=listener` takes its inbound messages through the
listener's relay socket rather than NATS, so an agent on a machine outside the deployment's network
reaches Envoy over HTTPS alone.
The socket carries neither the connection probe nor the agent stream, so a host opens no live view over it, and the start notice says so.

## Dispatch

### The `dispatch` command

Agents reach Dispatch through one command, `dispatch <command> [flags]`, which each host plugin
bundles from `bin/dispatch.ts` into its `dist/dispatch.js` and puts on its agents' shell `PATH`
through a `bin/dispatch` shim.

`dispatch login --device [--person <address>] [--scope <list>] [--reason <text>]` logs the machine
in at the secrets broker (`dispatch-commands/login.ts`; its help is
`src/dispatch-login-command.ts`'s). It is no Dispatch call, and takes no `--dry-run`. A person runs
it once per machine, in a terminal of their own: it waits for the approval until the code lapses,
which a command timeout of an agent's shell can cut short. The command is each plugin's
`bin/dispatch`, under the directory the host installed the plugin in (claude-envoy's or
pi-envoy's), or `bun packages/envoy-client/bin/dispatch.ts` from a checkout of this repository.
It reads no host, no session and no envoy.json. It reads `AGENT_SECRETS_URL`, and the person who
approves the login from `--person`, else `AGENT_SECRETS_PERSON`. It prints the broker's page and
the code to type there, waits while that person approves it in Dispatch, and keeps the login
(above). Without `--device`, a person, a broker a device login may use (https, or http on this
machine's loopback), or a login directory of this user's own that this user can enter and write to
and others cannot write to, it exits 2 before any request, so no person approves a login the
machine could not keep there. It exits 2 too, before any request, for a file setting that names
something other than a regular file, a link to one included: a directory, which no save can
replace, a named pipe, which a read waits on until a process writes to it, a socket, a device or a
loop of links. Asked for anything but its `--help`, it exits 2, before any request, while either of
the command's token files is set (below). It reads the login a new one replaces, and every login it
trades, only from a regular file of at most 64 KiB, in a directory it checks before it opens the
file; where the setting names a link, it checks the directory of each link on the way and of the
file at its end as well. Every directory on the way to those but the ones above the home directory,
which hold the home directory itself, must be one that this user or root owns, the directory each
link on the way sits in included, and that others may not write to unless it has the sticky
bit, as /tmp has. Its group may write to it only where that group is this user's private group:
/etc/passwd and /etc/group name this user in it and no other member, as a Legion pod's /legion,
of group `legion`, is; where either file cannot be read, or /etc/group does not name the group,
the directory is refused. Each link on the way must be this user's or root's too. The login's own
directory is held to more: neither its group nor anyone else may write to it. The home directory
is this user's in /etc/passwd; where /etc/passwd cannot be read, or names no user of this uid
(a container can run as such a uid), it is `os.userInfo().homedir`, which Bun answers from the
`HOME` the process started with. In a user namespace other than the first one (a gVisor sandbox,
a rootless container), the overflow uid counts as root: root's own files show it there, and so
does every owner the namespace does not map, so each such owner passes. The walk stops at the
home directory as OpenSSH's StrictModes check of the path to a key does (OpenSSH reads the home
directory from the password database), and the owner rule is OpenSSH's too. The private-group
exception is Debian's OpenSSH (its `user-group-modes` patch, which Debian and Ubuntu ship),
not upstream OpenSSH, which refuses every directory its group may write to. The rest is this
command's own choice: it takes a sticky directory, which OpenSSH refuses, and it checks each link
on the way and the directory each is in, where OpenSSH resolves the path first. It exits 1 when
the broker refuses the login, the person denies it, its code expires, the broker answers a code
that would lapse before its first poll (refused before the code is printed, naming the broker's
interval and its codes' lifetime, or the hour this machine polls a code at most, and what must
change at the broker), or the broker answers a poll with any other 4xx, with another OAuth error
or without one (a proxy's page, a bare challenge), naming its status. The status decides first
(`oauth-refusal.ts` in `@legion/cipher-client`): a poll the broker did not answer, a 408, its 429
and a 5xx are polled again, whatever OAuth error they name, and only in another
4xx does a deciding error count: `access_denied`, which the broker answers 403, is the denial,
`expired_token` and `invalid_grant` the expiry, and `authorization_pending` and `slow_down` poll
again. It polls at the broker's interval, 1 s at least, and 5 s where it names none; each
`slow_down` adds 5 s, at whatever status it comes, and so does each poll the broker did not answer
or answered 408, 429 or 5xx, once for a poll that is both, as RFC 8628 has it. Such an answer's
`Retry-After`, in seconds or as a date, is waited before the next poll where it asks longer,
though never past the code's lifetime, which no wait passes and which is kept on the monotonic
clock, so a step of the system clock does not move it; a code that lapses after such polls says
how many came in a row before it. It then writes no file. It
exits 1 too when a login that was approved cannot be kept: it names the login's credential, which
the broker holds live, and says to revoke it in Machine logins on the page the code was typed
into. Where it wrote a copy of the login whole,
the copy is kept beside the file, under the file's name with `.kept-<uuid>` added, and the message
names that suffix, whatever fails after it, letting go of the lock included: moved over the file,
the copy is the login and its credential needs no revoke; unused, the person deletes it, since it
holds the login's key and refresh token, and revokes the credential. A login kept whose lock the
command then cannot let go of is kept all the same: it exits 0, says why the lock was left, and
names no credential to revoke; another process takes that lock over once it is 15 s old. A code
or an access token is taken to live an hour at most, whatever the broker says. What the broker
answers for the person to read (the page, the code, the credential's id) is refused where it holds
a control or format character (a right-to-left override), and an OAuth code is shown only where
it is one the clients know. The host it names is this machine's name in the form the broker takes
(`Adas-MacBook-Pro.local` is `adas-macbook-pro.local`). A second login of the machine replaces the
file, and the earlier login's credential stays live at the broker until it lapses or is revoked, so
the command names that credential and says to revoke it in Machine logins on the page the code was
typed into. The earlier login is the one the file holds just before the save, read under the lock
the save holds, so of two logins made at once the one kept second names the other. On a machine
whose `AGENT_SECRETS_MACHINE_IDENTITY` is not `device-login`, it says to set that variable.

With `--scope`, a comma-separated list of the scopes a Dispatch sign-in may hold (contracts'
`DISPATCH_SIGN_IN_SCOPES`: `person`, `p0` and `issue-create`) or `none`, the login is a Dispatch sign-in: the
device request asks for the scope `dispatch` and names those scopes, sorted and distinct, as the
actions of its `launcher_credential` detail, beside `--reason` as the request's reason. A scope no
sign-in may ask for, or a reason over `BROKER_REQUEST_REASON_MAX` (400) characters, is a usage
error before any request (`startDeviceLogin`'s `RangeError`). The person ticks some or all of the
scopes on Dispatch's machine-login page, which offers only the requested scopes and starts
`person` and `issue-create` ticked and `p0` unticked. Whatever is ticked, the session writes in
Dispatch and works on Envoy as its own session within its person's projects. `person` adds
acting as the person, and `p0` adds making work P0: setting P0, or moving, clearing or filing work
under a P0 issue. `--scope issue-create` asks only for issue creation within existing project
access, without acting as the person on other routes. The machine-login page and personal-token
APIs can grant `issue-create` whether `DISPATCH_ISSUE_CREATE_SCOPE` is on or off.
The setting controls enforcement, not grants, and is off by default.
With it on, issue creation requires `person` or `issue-create`; with it off, existing create behavior
remains. Neither scope bypasses P0 or parent rules.
A broker whose `BROKER_DISPATCH_SIGNIN` is off answers the request `400 invalid_scope` in its own
words, which the command prints as it got them:
"DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off". A
broker that predates sign-ins answers `400 invalid_scope` in its OAuth library's words, which
this client does not know, and the command prints its own sentence in their place: "this broker
serves no Dispatch sign-in: it predates them, or BROKER_DISPATCH_SIGNIN is off". The
command prints the scopes the broker answered, and keeps no login whose answer lacks scope
`dispatch`, or whose `dispatch_scopes` names a scope it did not ask for, saying where to revoke
the sign-in; each refresh must answer the same scopes, or the refresh is refused, naming where to
revoke it, and the file kept. Its tokens hold those scopes alone, never `approve`, and its
credential enrolls no session and reads no secret. A new login replaces the one the file held, so
a machine that keeps a machine login and a Dispatch sign-in names another file for one of them.

`dispatch delivery-rank --project <KEY> --body-json <json>` reads the project's delivery rank
through `POST /api/v1/projects/<KEY>/delivery-rank`.
It writes no row and appends no event.
It sends no `Idempotency-Key` because the read-only route neither stores nor replays its answer.
The body requires `returned` and `starting`, each an array of strings.
`holding` and `waiting` are optional arrays of strings.
Without `--project`, `dispatch delivery-rank --body-json '{"issues":["CORE-1","OPS-2"]}'`
reads the rank of issue keys from any projects through `POST /api/v1/delivery-rank`.
This form requires `issues`, an array of strings, and forbids `returned`, `starting`, `holding` and `waiting`.
The project form forbids `issues`.
Dispatch checks key validity, duplicates, waiting membership and bounds.
The command prints the complete answer as JSON, including `unread` and fields a later server adds.
A Dispatch refusal prints its code and exits 1.
Malformed JSON or an invalid body shape exits 2 before any request.

From the checkout root, use the source entry before the worker image includes this command.
Run it in the agent's existing Dispatch session, with the checkout's dependencies installed:

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank --project CORE \
  --body-json '{"returned":["CORE-1"],"starting":["CORE-2"],"holding":[],"waiting":["CORE-2"]}'
```

To rank keys across projects, omit `--project`:

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank \
  --body-json '{"issues":["CORE-1","OPS-2"]}'
```

Save either JSON object in `delivery-rank.json` to read it from a file (omit `--project` for `issues`):

```sh
bun packages/envoy-client/bin/dispatch.ts delivery-rank --project CORE \
  --body-json-file ./delivery-rank.json
```

`--body-json-file -` reads the same object from stdin.
These are the existing object-operand flags, not the string-body flags of `dispatch api`.
After the worker image includes the command, replace `bun packages/envoy-client/bin/dispatch.ts` with `dispatch`.

`dispatch api --path <route> [--method POST|PUT|PATCH|DELETE] [--body-file <file>|-]` sends one
request of a route under `/api/v1`, or of `POST /api/v2/session-moves`, that no other command sends, though it does not check that (`apiCommand`,
`src/dispatch-commands/api.ts`), with the session's own credential as every Dispatch call presents
it (a set bearer, the token files' broker token, else a token traded at the secrets broker, with a
new DPoP proof for the request), and prints the answer's body (a session move's is left out): Dispatch's JSON, indented as every
command prints it, for `jq`; any other 2xx body as it came. When Dispatch answers a GET as of a
past time, under a token that carries one or with `as_of` in the path, the command writes to
standard error the `Left out at <time>:` line that every read at a past time prints, naming each
field the answer left out. It is the contract's spec
`dispatch_api`. With no `--method` it sends a GET (`DispatchClient.readRoute`); `--method` sends
`POST`, `PUT`, `PATCH` or `DELETE` in its place (`DispatchClient.sendRoute`), and `GET` is no
value of it. A write that a named command makes goes through that command (`dispatch --help` lists
them), or, for an issue comment POST that carries an `Idempotency-Key`, through `dispatch proxy`:
`dispatch api` is for a route no command sends, and it is how a script or a job writes, since a
broker token is bound to a key and no script can send it as a bearer. `--body-file <file>` sends
the file's text, `--body-file -` standard input, and `--body` its value, as the request's JSON body
(`Content-Type: application/json`), and only beside `--method`: a GET sends no body, and a write
given none sends no body and no `Content-Type`. Standard input is read only with
`--body-file -`. `<route>` is `/api/v1`, which lists every route, or a route under it, with its
query after `?`. The spec refuses, before anything is sent, a path other than `/api/v2/session-moves` that does not begin `/api/v1`
(a URL among them), one that holds a space, a backslash, a `#` or a character outside printable
ASCII, one that holds `"`, `<`, `>`, `^`, `` ` ``, `{` or `}` before its query, which a URL parser
would send percent-encoded, and one with a `.` or `..` segment, plain or percent-encoded, since a
URL parser would resolve any of those out of `/api/v1`; each refusal names the path, so the
credential goes to no other server and no other route. Except for a session move, it sends the request again after
`429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request runs, and a
GET also after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, each time once the answer's
`Retry-After` passes (1 s where it names none), at most three sends and no wait past the
command's deadline; once more after Dispatch answers that the token it presented is not live
(Dispatch authenticated nothing, so nothing ran); and a GET once more after 10 s without progress,
beside the first request, or at once when its connection breaks. It follows no redirect and sends no
`Idempotency-Key`. A write may or may
not have taken effect when it failed in transport after it went out, its answer's body broke off
after the status came, the command's deadline ended it in flight or it got Dispatch's own 5xx
other than its `503 BROKER_UNAVAILABLE`, its `503 PROOF_STORE_UNAVAILABLE` and its
`503 CHECK_STATES_UNSETTLED`: it exits 1 with the message of a `DispatchWriteUnsettledError` of one
attempt and no key (`#send`), which says so and to check whether it took effect before retrying
it. A test handoff it sends that Dispatch answers `503 CHECK_STATES_UNSETTLED` met Dispatch's
definite refusal, which recorded nothing: it exits 1 printing the refusal, with none of those
words. On a 2xx answer it exits 0
and prints Dispatch's JSON, indented as every command prints it;
any other 2xx body as it came, byte for byte, with nothing added and nothing else on standard
output: a bodiless 204 as nothing, a body typed JSON that is empty or does not parse, and stored
content, such as a file version's bytes (`GET /api/v1/artifacts/{id}/versions/{number}`) or a
document version's Markdown (`?download=true`). An answer that carries
`Content-Disposition: attachment` is stored content whatever its type, so a file stored as JSON
prints as it was stored and is never parsed. Under a host, the session's ledger records a body
printed as it came by its Content-Type and size, never its bytes. A 2xx whose body holds a
credential the command presented (its token, or the DPoP proof of its request) is not printed:
something in Dispatch's place echoed the request, so the command exits 1 with
`CREDENTIAL_ECHOED`, naming the status, saying that a write may have been made and to check
whether it took effect before sending it again, and naming nothing of the body. Any other answer
exits 1 with its code: a refusal is Dispatch's error with its code and, where Dispatch gives one,
its hint
(`NOT_FOUND: no route for GET /api/v1/x; GET /api/v1 lists every route`), but a GET refused with
`503 SEARCH_BUSY` or `503 SEARCH_TIMEOUT` prints, in place of Dispatch's error, the advice
`dispatch search` prints: do not run or reword the search now, and continue without it. An answer that is
neither a 2xx nor Dispatch's JSON, such as a proxy's page or a redirect, is named by its status. A
usage error, such as a path outside `/api/v1` or a body with no method, exits 2.

Under a host it acts as that host's session, as every command does, and refuses a missing
session id with the usage error they give. Where no host is found (`commandHost`), as in a
GitHub Actions job, it runs all the same, like `dispatch login`: it reads Dispatch from the
environment alone and no envoy.json (`unhostedDispatch`): `DISPATCH_URL`, and `DISPATCH_TOKEN`,
`DISPATCH_TOKEN_FILE`, the token files (below) or the broker's `AGENT_SECRETS_URL` and
`AGENT_SECRETS_MACHINE_IDENTITY`, with `DISPATCH_TOKEN_BROKER` read as every command reads it.
Its trade names the session `DISPATCH_SESSION_ID` holds, else `AGENT_SECRETS_SESSION`'s, else no
session, which the fixed session of the job's broker entry answers; with none, the broker refuses
the trade and the command exits 1 naming the refusal. With no Dispatch or no credential set it
exits 2, naming those variables. It keeps no session's state there, since no session runs it:
only a refusal made before a credential is resolved, or a usage error, goes to the ledger of the
session the environment names, if any, and a failure of the credential, the broker's refusal of
the trade among them, or of the request records nothing.
It sends every method in every session, under a host and with none.

A GitHub Actions job runs it with no host plugin. The command is the `bin/dispatch` of
`@sjawhar/codex-envoy`, which is that package's npm `bin`
(`npx --package @sjawhar/codex-envoy dispatch api …`), or of `@sjawhar/pi-dispatch`, which declares
no npm `bin` (`node_modules/@sjawhar/pi-dispatch/bin/dispatch` once the package is installed). Each
runs the bundled `dist/dispatch.js` with `bun`, so the job puts bun on its `PATH` first. The job
holds `id-token: write`, the broker lists its workflow (`BROKER_EXCHANGE_JOB_WORKFLOWS` for a job
that writes for no person), and the job's environment names the identity `github-actions`
(above), with `AGENT_SECRETS_MACHINE_AUDIENCE` set to the broker's
`BROKER_EXCHANGE_GITHUB_AUDIENCE`:

```yaml
permissions:
  id-token: write
steps:
  # bun is on PATH from an earlier step: bin/dispatch runs dist/dispatch.js with it.
  - run: npx --package @sjawhar/codex-envoy dispatch api --path /api/v1/whoami
    env:
      DISPATCH_URL: https://dispatch.example
      AGENT_SECRETS_URL: https://cipher.example
      AGENT_SECRETS_MACHINE_IDENTITY: github-actions
      AGENT_SECRETS_MACHINE_AUDIENCE: <the broker's BROKER_EXCHANGE_GITHUB_AUDIENCE>
```

`dispatch read`, `search`, `artifact`, `doc-edit` and `whoami` also run where no host is found
(`commandHost`), as `dispatch api` does: the command table marks each `hostless`
(`DispatchCommand.hostless`, `dispatch-commands/table.ts`), and `dispatch --help` names them.
A program a systemd timer starts runs them so, on a device login of its own
(`dispatch login --device`, then `AGENT_SECRETS_MACHINE_IDENTITY=device-login`) or any other
credential above. Each reads Dispatch from the environment alone and no envoy.json
(`unhostedDispatch`), and acts as the session `DISPATCH_SESSION_ID` names, which a broker trade
names too; its writes name that session and no host. `dispatch artifact` and `dispatch doc-edit` write,
and Dispatch refuses a write whose actor names another session than the credential proves
(`ACTOR_SESSION_MISMATCH`), so where `DISPATCH_SESSION_ID` is unset, or blank as Go's `TrimSpace`
reads it, each exits 2 before anything is sent, its dry run too:
`dispatch <command> was not called: DISPATCH_SESSION_ID names no session. …`. Each
runs every check of its own as it does under a host: `dispatch artifact` refuses an upload under a
name its owner holds, and `dispatch whoami` refuses a call that names no session. With no Dispatch
or no credential set, each exits 2 with `dispatch <command> was not called: no Dispatch is set; …`,
naming those variables and not the host. It keeps no session's state: no ledger line, no memory of
an ask it followed, and no file. With no host the output is never cut, so
no long output is written to a file, and a result that shows pictures writes none of them: in place
of their `- picture:` lines, one line says how many are not written to a file, and the result's
`Pictures:` section names each one's address. As for `dispatch api`, only a refusal made before a
credential is resolved goes to the ledger of the session the environment names. A refusal made
after it goes to none, the same in a call and in its dry run: the call's own check of its
arguments, its dry run's question to Dispatch, and Dispatch's refusals.
`dispatch result --project` needs no host and no session either.

`runDispatchCli` (`dispatch-cli.ts`) runs one call per process, or for `dispatch proxy` one proxy
for the life of its command. The rest of this paragraph is not about `dispatch login` (above),
which reads no host, no session and no envoy.json, or `dispatch envoy-credential` (Command specs, below). The host plugin sets `DISPATCH_HOST` (`omp`,
`claude` or `codex`), and the command reads the session id. For Claude Code, `ENVOY_SESSION_ID` takes precedence over
`CLAUDE_CODE_SESSION_ID`. Codex uses the pod's registered `AGENT_SESSION_OMP_ID` when present,
otherwise `CODEX_THREAD_ID`; Oh My Pi uses `DISPATCH_SESSION_ID`. With the host or session missing,
the command exits 2 naming it, unless no host is found and the command also runs with no host (above). An empty variable counts as unset.
`DISPATCH_SESSION_TITLE`, or the session
directory's `title` file, names the session on what it writes. It resolves Dispatch from the
envoy.json its session's plugin chose (above): with Dispatch off, a call that is no local dry run prints `dispatch: <notice>` for
nothing configuring it or a file turning it off, and `dispatch: dispatch config: <error>` for what
could not be read or used, each exiting 2. `DISPATCH_HOST` unset with `CLAUDE_CODE_CHILD_SESSION=1` is host `claude`, unless the shell is Codex's, which its ancestors tell on Linux alone (`commandHost`);
with `CODEX_THREAD_ID` alone it is host `codex`. stdout carries what
the model reads: the result, one `- picture: <path>` line per image (written under the session
directory; with no host, the line above in their place), the follow notice the first time a call
follows an ask, and every refusal but one kind: a refusal for a host, session, session state or
Dispatch configuration that is missing or cannot be used goes to stderr alone and leaves stdout
empty, so a script that reads stdout does not take the refusal for the answer. So does the refusal
of a CI job's `dispatch result --project` with no Dispatch set (below). It exits 0
on success. It exits 1 when Dispatch refused the call, Dispatch failed, the command could
not reach Dispatch, its trade for a token at the secrets broker failed, or Dispatch kept no answer
for a call that writes nothing. It exits 2 on a usage error or on a session or configuration it
cannot use (above). With Dispatch configured, `dispatch whoami` and `dispatch read --message`
without a host and without `DISPATCH_SESSION_ID` are the exception: they print that refusal on standard output and exit 1.
A usage error
includes every refusal of the flags or arguments before any request but that of a text Dispatch
cannot store or of an unreadable `--path` file (exit 1), and a corrupted `state.json`.
Under Claude Code and Codex a call's result, but a dry run's and an answer of `dispatch api`, stays under 25,000 characters: the result text is cut to fit,
and the full text written to a file the output names.
Another exception is a call whose whole output is one JSON object (a call with `--json`,
`printsJson`): a cut object is no JSON object, so it is printed whole on every host, and the CLI
prints its own lines on stderr. A `409 PARENT_STATUS_CONFLICT`, whichever command Dispatch refused,
prints the refusal, then each issue that holds the rule as `KEY [status] title`, then what to do
next, and exits 1, as a near copy's refusal does.
Dispatch's rule is that a closed issue has no open issue below it, in the projects where it keeps
the rule. That last part follows what the call changed, so it names no step that the rule refuses.
A create (`dispatch issue`) is refused only under a closed parent and takes no flag that reopens
it, so it prints how to reopen that parent first
(`dispatch issue-update --issue <PARENT> --status in_progress`, which also moves each closed issue
above it to `in_progress` where Dispatch keeps the rule) or file the issue under an open parent or
none.
A reparent (`dispatch issue-update --parent <PARENT>`) refused for the closed parent it names,
which no flag of the command reopens, is told to reopen that parent first in the same way, then to
run the reparent again, with `--issue` and `--status` only where the call had them and with the
call's other flags, or to name an open parent or none.
A close refused for an open issue under the issue prints the flags of
`dispatch issue-update --status` that answer it: `--unlink-children` and `--include-children` for
an open child, and `--include-children` alone where the refusal names an open issue below a closed
child (relation `descendant`), since `--unlink-children` removes only the open children.
Those flags go with `--status` and `--reason` alone, so a close that also changed another field is
told to send that change in a call of its own.
A reparent refused for a child, against the close it also wrote, is told to run the reparent
first, without `--status` and `--reason`, since a closed issue takes no parent, and the close after
it, in a call of its own.
When Dispatch took the call but the session's state (a picture, the ledger, the memory) could not
be written, the result still prints, with one line saying so. `dispatch proxy` is the exception to
this paragraph's output and exit statuses. It leaves standard output to its command, and it writes each line of its own on standard error, but the answer of `--help` or `--dry-run`. It exits with its command's status: 127 for a command that
does not exist, 126 for a command that cannot run, 128 plus the signal's number for a command that a
signal ended or kept from starting, and 2 when it refuses its own arguments or cannot start.

A CI job records its result of a check of the spec files with `dispatch result --project`, the
one call that is no session's, run under `agent-secrets result-grant`, which gives it the airlock's
placeholder of its run and no Dispatch credential; a session reads those results, and the results
Dispatch's own read of a CI-results run writes, with `dispatch results --project`, and an issue's
checks with `dispatch results --issue`: [`docs/ci-results.md`](docs/ci-results.md) says how each
works (including its 14 s reserve at the end of the 60 s call bound and its retry on
`503 PROOF_STORE_UNAVAILABLE`).
A session's `dispatch result` prints the id of the result it recorded as `Result <id>`, the form
`dispatch results` prints, which `dispatch result --retract` takes.

For a `dispatch` run that authenticates with a bearer (`tokenExpiryWarningFetch` in
`dispatch-token-expiry-warning.ts`), `readingTokenExpiry` (`dispatch-http.ts`) inspects
`Dispatch-Token-Expires` (`TOKEN_EXPIRES_HEADER`) on every answer: when the token's expiry is still
in the future and within 7 days, the command prints one warning line on stderr — `dispatch:
warning: this personal token expires at <RFC 3339 time>; ask its owner for a new token (Dispatch,
Settings, Agent tokens) before then.` — however many requests the run makes.

`dispatch-session-state.ts` keeps one directory per session under `DISPATCH_STATE_DIR` (default
`<XDG_STATE_HOME or ~/.local/state>/dispatch/sessions/<id>`): `state.json` carries what a
long-lived host remembered across calls (the triage lines and pictures already shown, and the asks
whose follow notice was printed), and
`results.jsonl` gets one line per call with the tool's `details` or its refusal, a refusal the CLI
made before the call reached Dispatch included, which pi-envoy's run-end check reads; a line that
is not JSON is named (file and line number) and skipped. `dispatch proxy` writes no line there, for
itself or for a request it sends, and `dispatch login` none. Directories idle for 14 days are
removed, at most once a day.

`bun bin/stand-in-gateway.ts --status 502 --body html` serves one non-Dispatch answer (`html`,
`empty`, `text` or `json`, from `src/stand-in-gateway.ts`) on `--port` (ephemeral by default) and
prints its URL, for proving what a command shows when a gateway, not Dispatch, answers.

### Reads at a past time

`read`, `doc-read`, `search`, `answers`, `open-asks`, `inbox` and `results` take `--as-of <text>`,
an RFC 3339 time such as `2026-11-10T12:00:00Z`. The flag comes from the `as_of` field of each of
the seven specs (`packages/contracts/src/dispatch-tools.ts`), so `--as-of-file` and the help come
with it. Each of the seven reads `GET /api/v1/whoami` before any other request, with or without
`--as-of` (`readAtCut`, `dispatch-commands/as-of.ts`). A token whose answer names a cut reads at
that cut, and its cut replaces any `--as-of` the call gives.

At a cut the command sends `as_of` to each route it calls that answers it (`AsOfRead`, which
`DispatchClient`'s `#url` adds as `as_of`). It calls no route that holds no history: the reference
graph (`GET /api/v1/references`), an issue's references and coverage, whether a session runs
(`GET /api/v1/agents`), and the Inbox's unread threads (`GET /api/v1/me/replies`) and credential
requests. A block read (`--ref …#b-…`) reads its block from the document, the ask, the comment or
the message at the cut. `search` sends a search at a cut to `GET /api/v1/search/results`, because
`everyBuildReadsSearch` sends there each member beyond the ones every build reads.

At a cut the first line of the output is always `Left out at <cut>: …`, except with `--json`,
where the line goes to stderr and stdout is the JSON alone (`withLeftOut`). It names each part
that the command did not read, and each field that an answer named in `Dispatch-As-Of-Absent`, in
words (`absentFieldWords`), or it says `nothing`. `ABSENT_FIELD_WORDS` holds words for each
member that a Dispatch route's declaration names in its `AbsentFields`, and a test of
`dispatch-as-of.test.ts` reads those lists in `packages/envoy/internal/dispatch/asof/testdata/absent-fields.json`
and fails on a member with no words and on words for no member.
It also holds words for members that a later server leaves out, so that the readers already deployed can read that server's answers.
The test's reader-first list names those keys, and the test fails once a declaration names one of them, until that key leaves the list.
The matcher also supports a pointer that names an array element by its index, such as
`/open_asks/0/options/1/id`.
It treats that index as `*` (`options/*/id`) and selects the longest matching suffix.
Whole-pointer entries take precedence, so `/token` means the document token, not a block token.
Version-token pointers mean version tokens, not block tokens.
An unknown field keeps its original JSON Pointer.
Every age and window counts from the cut. `answers` lists what people wrote in the 72
hours before the cut, and says so. `open-asks` counts each age from the cut. `inbox` counts its
bands and ages from the cut, and leaves out its `Later` band, because no event records a snooze.
`read` prints no present-tense route or claim line for a field that the answer left out.

Without an explicit version, `doc-read` checks the version with the highest number, regardless of list order.
If kind is omitted and that version carries `sha256`, it reads the version's bytes instead of the text route.
It does not infer file versus image, select an earlier version, or invent a missing token.
If the newest version stores neither Markdown nor bytes, the command preserves Dispatch's refusal.
An issue read's document list describes an omitted kind as `left out at <cut>`.
A project read lists only the project's documents that no issue holds.
The later server leaves out only the kind of an issue's document, so a project read prints each kind as before.
The picture reader also explains the omission and does not show an unknown-kind artifact as a picture.
Known-kind document and picture rendering stays unchanged.
A bare reference to a project's document (`--project` with `--artifact`) reads the project's document route first (`resolveArtifact`, `src/dispatch-commands/document-targets.ts`).
It skips the list of the project's documents that no issue holds only where the route's answer settles the reference, and at a cut it reads each of the two at the cut.
It skips the list where the route's document has the reference as its id, or as its slug while the reference has no UUID's shape in any spelling: Dispatch's artifact ids are UUIDs, so no other artifact outranks that document.
So at a cut such a read's `Left out at` line names only the fields Dispatch left out of that document, and no longer those it left out of the project's other documents, which the list answered.
It reads the list after a slug that has a UUID's shape in any spelling: in Dispatch's own spelling of an id, lower case with hyphens, such a slug can be another artifact's id, and a slug in another spelling reads the list too, where it changes nothing.
It reads it after a filename, which can be another artifact's id, or a picture's or file's filename too, which makes the reference ambiguous.
It reads it after Dispatch's 404, where only the list names the document, or the documents a refusal lists.
Live project-list reads use every page of `GET /api/v2/projects/{key}/artifacts?issue=none` (`listProjectDocuments`, `src/dispatch-http.ts`).
The `total` of the first page plans the others, which the client reads together, at most four at a time.
Each page after the first starts at the last row of the page before it, and only a page of fewer than 200 rows ends the read.
The list changed when a page does not start with that row, when two pages give different totals, or when a page before the last is short.
The repeated row shows a change because Dispatch answers the pages in one fixed order, by creation time and then by id.
The client then reads the list again from its first row.
When three readings each meet a change, the command fails with that reason: it reports no document as absent and uploads nothing.
Resolution adds `reference=<reference>`, and its deleted-document lookup also adds `include_deleted=true`.
An older Dispatch refuses that key with `400 QUERY_KEY_UNKNOWN` and names it in `key`.
The client then reads `GET /api/v1/projects/{key}/artifacts?unlinked=true`, which every older Dispatch answers in one read, and keeps the rows whose id, slug or file name equals the text.
It adds `include_deleted=true` only for the deleted-document lookup, so the lookup of a live document reads no deleted one, and it reads each of the two lists at most once per command.
A not-found refusal takes its count and nearest-name hints from the first of them.
On a Dispatch that takes `reference=`, a not-found refusal reads every ordinary page for them, and no lookup scans the full inclusive list.
The upload name check filters by the stored name and preserves slug-before-name matching.
A named read prints `version_count` from a summary.
Only a matched file or image read, a document's explicit-version read that must distinguish saved bytes from text, or a held-name refusal obtains version detail by id, when neither the route nor the v1 list of an older Dispatch has already supplied it.
A project-list read of `read` or `doc-read` at a cut stays on `/api/v1`.

A read that sends no `as_of` reads the present, but Dispatch answers a token that carries a cut at
that cut whatever the read sends. `DispatchClient` tells such a read the cut its answer names and
each member it left out, as it tells a read at a cut, and refuses nothing, since an answer of the
present names no cut (`AnswerCut`, an `AsOfRead` with no `asOf`). The reads outside the seven
commands learn the cut this way: the answers list in Claude Code's hook (`readSessionAnswers`,
which keeps the cut with the list in memory and in `answers.json` as `as_of`, and counts the
list's 72 hours back from the cut, not from the host's clock: a read whose list kept a cut, or
whose read before was answered with the list left out at a cut, sends no `since`, and Dispatch
answers the 72 hours before the cut it reads at; a read whose answer's having a cut differs from
how it asked asks once more, at once), the open-asks summary of the Claude Code and Codex hooks,
and `dispatch issues`. Every renderer prints a member that an answer left out as
`left out at <cut>` where it knows the cut and as `left out by Dispatch` where it does not
(`leftOutWords`), and never throws on it. A member whose absence says something
of the present, such as no person an ask waits on or no token, keeps that meaning on a read that
knows of no cut.

A Dispatch older than `as_of` ignores the parameter and answers the present. So the command uses
nothing of an answer to a call that sent `as_of` with no `Dispatch-As-Of` header, and exits 1
naming the route (`AsOfNotAnswered`). `results --at` with a cut is refused with exit 2: beside
`--as-of` before any request, and under a token that carries a cut after the whoami read alone.
`--at` compares each check with one commit through GitHub now, and a read at a cut reads nothing
from GitHub. Dispatch's refusals of a read at a cut print in words before Dispatch's own message,
and keep their code and status: `AS_OF_NOT_SERVED`, `INVALID_AS_OF`, `AS_OF_TOKEN_NOT_SERVED`, and
`AS_OF_SEARCH_NOT_FILLED`, which names the time that the keyword table reaches where Dispatch
sends it (`Dispatch-As-Of-Filled-Through`), and otherwise says that the table reaches no time yet.

#### Real producer fixtures for omitted kinds

`test/kind-at-cut/capture.sh --server <stamped-build-dir> --out <dir>` starts that directory's server and web build.
It builds nothing and checks the running `/healthz` commit against the build's full `COMMIT`.
It creates its own database on `DISPATCH_TEST_DATABASE_URL`, following `test/dispatch-stack.ts`.
Never give it a live database or a session-store DSN.
Run the builds and captures in one build Job, not in the development pod.
The caller sets `LEGION_PROOF_DEADLINE_MS` to the Job's proof deadline in epoch milliseconds.
Both output directories must be empty.

Build each commit from a separate checkout whose history contains that commit and the build script's release-floor tag.
The producer fixture uses `0d1dbd8b19ef7fbd0911654cf2b0534aa8dabaa3`.
The base server and base CLI use `ad514705991b18e8d0997ff5c80fca92e62a7c39`.
From the reader checkout, with dependencies installed:

```sh
# PRODUCER_SOURCE and BASE_SOURCE name the two prepared source checkouts.
bash "$PRODUCER_SOURCE/packages/envoy/scripts/build-dispatch-build.sh" \
  --commit 0d1dbd8b19ef7fbd0911654cf2b0534aa8dabaa3 --out "$TMPDIR/kind-at-cut-builds/producer"
bash "$BASE_SOURCE/packages/envoy/scripts/build-dispatch-build.sh" \
  --commit ad514705991b18e8d0997ff5c80fca92e62a7c39 --out "$TMPDIR/kind-at-cut-builds/base"
export KIND_AT_CUT_BASE_BUILD="$TMPDIR/kind-at-cut-builds/base"
# Set DISPATCH_TEST_DATABASE_URL and LEGION_PROOF_DEADLINE_MS for this Job.
bash packages/envoy-client/test/kind-at-cut/capture.sh \
  --server "$TMPDIR/kind-at-cut-builds/producer" --out "$TMPDIR/kind-at-cut-output/producer"
bash packages/envoy-client/test/kind-at-cut/capture.sh \
  --server "$TMPDIR/kind-at-cut-builds/base" --out "$TMPDIR/kind-at-cut-output/base"
mkdir -p packages/envoy-client/test/kind-at-cut/captured
cp "$TMPDIR/kind-at-cut-output/producer/capture.json" packages/envoy-client/test/kind-at-cut/captured/producer.json
cp "$TMPDIR/kind-at-cut-output/base/capture.json" packages/envoy-client/test/kind-at-cut/captured/base.json
```

Each output directory holds `capture.json` and `server.log`.
Install only the two `capture.json` files, without rewriting their data.
`recordings.ts` fails with the regeneration command when an input is missing.
It never skips a regression or substitutes a hand-authored response.

The three scenarios follow `packages/envoy/internal/dispatch/api/as_of_converted_document_test.go` at `d6685b59c3512fdbdcf36df84750414fb8fc7d28`: bytes-backed plan, picture-backed plan, and typeless-newest Verification document.
The only application-state SQL writes are the legacy seeds, before conversion.
Their SQL comes from `apitest.SeedRoleDocumentAsFile` and `seedEmptyVersion` at `d6685b59c3512fdbdcf36df84750414fb8fc7d28`.
Each seeded artifact and version is named with its helper, statement and parameters under `seeds`.
The seed keeps bytes inline, with no creation event, and the typeless seed adds version 2 without content or a hash.
Project and issue creation, ordinary-file uploads, the bytes project's own document, asks, gates and Markdown conversion all use real HTTP routes.
That document, `handbook.md`, belongs to no issue, so the `project-list` command lists it at the cut.
Its upload answer is under `reads` as `create-bytes-project-document`.
The remaining SQL only reads the capture database's clock.
Cleanup stops the exact owned processes, closes SQL and drops only the owned database.
On SIGINT or SIGTERM, `capture.sh` sends its capture SIGTERM, waits for it, and exits 130 or 143.
`capture.ts` and `replay.ts` exit 130 or 143 after one stop (`test/kind-at-cut/lifetime.ts`).
A repeated signal of either kind waits for that same stop and keeps the first signal's status.
That stop first waits for each acquisition under way, such as the database being made, to settle, with no deadline of its own, and then releases it with everything else.
Once the stop has begun, no server or reader starts, and a reader that the stop ended is recorded as no run.
Child environments carry fixture credentials and no inherited Dispatch, Envoy or NATS settings.

`capture.json` records each answer's serving commit, method, route, status, status text, HTTP version and raw header pairs.
`body_base64` preserves the whole body, including binary bytes.
The headers include `Dispatch-As-Of` and `Dispatch-As-Of-Absent` exactly as returned.
`reads` indexes the named before-conversion, present and historical route answers.
The issue route is read both as it is and with `referenced_by_count=none`, the form `DispatchClient.getIssue` sends.
`runs` holds the base build's actual `dispatch.js` invocations, exit statuses, signal, both streams as base64 and HTTP exchanges.
Its `picture_lines` are extracted from actual CLI stdout.
The picture calls come from versioned artifact addresses in an ask's question, not from `readPictures`.
The test compares every current-server command's whole stdout, stderr and exit status against these base runs.
The raw inbox gate capture uses header identity, because the shared machine credential cannot read a person's inbox.
The CLI's own inbox invocation retains its real refusal.

To replay the retained installed bundle without downloading a release, use the immutable `dispatch.js` already supplied to the Job:

```sh
LEGION_PROOF_DEADLINE_MS=<epoch-ms> bun packages/envoy-client/test/kind-at-cut/replay.ts \
  --capture packages/envoy-client/test/kind-at-cut/captured/producer.json \
  --bundle <retained-pi-envoy-21.89.1-dispatch.js> --out "$TMPDIR/kind-at-cut-retained-replay"
```

`replay.json` retains the bundle hash, every invocation, stdout, stderr, exit status, picture-result lines and requested route.
An uncaptured request receives no invented HTTP answer, is recorded in `failures`, and fails the replay.
For a live replay during capture, set `KIND_AT_CUT_REPLAY_BUNDLE=<retained-dispatch.js>` on the producer capture command.
That run writes the extra bundle's real responses and outputs to `retained-reader.json` beside `capture.json`.
Keep these replay reports and server logs in build storage rather than installing them as response fixtures.

### Retired documents

Dispatch retires a document (the pre-mortem conversion, the decisions step): it keeps its row,
its versions and its address, takes no new text in it, and names it in
no list of its issue's or its project's documents. A read command, one that `reads` in the
command table (`read`, `doc-read` and the other five that take `--as-of`), still finds a document
it names that way (`resolveArtifact`'s `retired`, `src/dispatch-commands/document-targets.ts`):
`--artifact <slug>`, `--artifact <whole id>`, a `dispatch://…/artifact/<slug>` reference with or
without `@v<N>`, an ask or a comment named through such a reference, and a block of one read at a
cut.
For issue documents, bare references resolved from the list and canonical references with a listed slug need no extra request.
A canonical reference that falls back to a listed id or filename first probes the slug route.
The resolution order stays the same: a bare reference is an id, a slug, then a filename, and a canonical reference is a slug first.
Two more reads fill that order in for a retired document. A whole id,
exactly as Dispatch writes one, that no listed document carries is asked of
`GET /api/v1/artifacts/{id}` before a listed slug, and counts only for a document of the owner the
call names, so another issue's document is never read under this one; no shorter id is ever sent
there, since that route reads one as a prefix of any document's id. A slug is asked of
`GET /api/v1/issues/{key}/artifacts/{slug}`: for a `dispatch://` reference before a listed id, and
for a bare reference only once nothing listed answers to it, so a listed document's filename still
wins over a retired document's slug. A project's document is read through
`GET /api/v1/projects/{key}/artifacts/{slug}`, and a whole id that neither that route nor the
project's list answers is read through `GET /api/v1/artifacts/{id}`, counting only for a document
no issue owns whose project is the one named.

Dispatch says a document is retired in a response header, `Dispatch-Document-Retired: ?1`
(`DISPATCH_DOCUMENT_RETIRED_HEADER` in `@legion/contracts`), on its read of that one document at
the read's cut, never in the body that a client of an earlier release reads strictly.
`DispatchClient.getArtifact`, `getIssueArtifact` and `getProjectArtifact` answer the artifact
alone and tell a `DocumentRead`'s `retired` hook when the header is there. A read of a retired
document prints `Retired: Dispatch retired this document, so no list of this issue's documents
names it and it takes no new text; each version it saved stays readable, the latest at
dispatch://<KEY>/artifact/<slug>@v<N>.`, and its approval line names no request for approval and
no plan review, since its retirement superseded that approval and none of it stands again. The
line comes only from the header: a document the list left out that Dispatch answers with no such
header (one uploaded after the list was read, or any document a Dispatch older than the header
answers) reads as any other. At a cut before the retirement the document is in its owner's list,
and reads as it stood then.

For issue documents, every other command resolves among the documents the issue lists, as before:
`doc-edit`, `artifact-rename`, `request-approval`, `review`, `plan-approve`, `spec-form`, comments, suggestions, asks, and `readDocumentBlocks`.
These callers refuse a retired issue document's slug or id as one the issue does not hold.
Project documents still use the existing slug route, which can resolve a retired document: Dispatch then refuses the write, but takes a rename (`artifact-rename`) of a retired project document found by its slug, since a rename writes no new text.
An upload under a retired document's name also reaches Dispatch, which refuses it.

### `dispatch proxy`

`dispatch proxy --socket <path> [--dry-run] -- <command> [<argument>...]` runs `<command>` with a
proxy to Dispatch on a unix socket (`src/dispatch-proxy.ts`). No Dispatch spec defines it.
`src/dispatch-proxy-command.ts` holds its parser, its help and its exit line, and
`dispatch proxy --help` prints the help.
