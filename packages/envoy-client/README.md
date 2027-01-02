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

Each of a session's two paths to Envoy has servers of its own, since a NATS client may use any server of its list.
`envoy.natsUrls` in `envoy.json`, or `ENVOY_NATS_URL`, names those of the relay.
`envoy.nativeNatsUrls`, or `ENVOY_NATIVE_NATS_URL`, names those of the native path, in the same form.
Where one set of servers carries both paths, name it in both settings.
A session without a server for the native path asks only for the relay, and never dials the relay's servers for the native path.
Where the file alone asks for the broker's token (`natsAuth`), that token goes only to the servers that the file names.
If `ENVOY_NATIVE_NATS_URL` names others, the session leaves that list out, says so in its start notice and stays on the relay.
If `ENVOY_NATS_URL` names others, the session takes no inbound messages.

This package's two stall files run from this directory
through a script each, `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:nats`
(`src/__tests__/nats-stall.test.ts`) and `LEGION_E2E_ENVOY_STACK=1 bun run test:stall:session`
(`test/session-stall.ts`, whose name `bun test` does not discover).
The newer-subject delivery rows and the live held-frame and written-frame repeat rows
(`src/__tests__/newer-subject-delivery.test.ts`) run through
`LEGION_E2E_ENVOY_STACK=1 bun run test:newer-subject`.
In Bazel, run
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
`packages/envoy` to run the commands above with `LEGION_ENVOY_STACK_BIN=<dir>`. The first two builds
have `-tags testhooks`, which the stacks' Dispatch server needs for the `DISPATCH_TEST_*` settings
they start it with, and the second also takes the flags of `scripts/nats-server-stamp.sh`, since
`natsd` and `fixturebuckets` link nats-server:

```bash
go build -tags testhooks -o <dir>/ ./cmd/listener \
  ./cmd/dispatch ./cmd/cipherd ./cmd/dev-oidc-issuer ./cmd/dev-proxy-stands ./cmd/ci-report \
  ./cmd/spec-check ./internal/testnats/cmd/calloutd
go build -tags testhooks $(scripts/nats-server-stamp.sh) -o <dir>/ ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets
go build -o <dir>/agent-secrets ./cmd/cipher
```

The Bazel targets start their own `//packages/envoy:envoy_stack_binaries` runfile.
They do not inherit a path from the CI job or build binaries during the test.

## The listener's relay socket

A session whose settings say `ENVOY_INBOUND=listener` takes its inbound messages through the
listener's relay socket rather than NATS, so an agent on a machine outside the deployment's network
reaches Envoy over HTTPS alone.
The socket carries neither the connection probe nor the agent stream, so a host opens no live view over it, and the start notice says so.

## Messages through Envoy's program

With `ENVOY_INBOUND=off` or `"inbound": "off"`, `envoySettings` answers `chosen: true`: Envoy's program beside the agent receives the session's messages.
`view` then holds the NATS servers and the credential for the live view, or why there is none.

## Session mail

`openSessionMail` receives a session's messages over one NATS connection, follows topics for it, and holds its roles.
It gives each message to the host in the order in which the messages were stored, and sends a receipt after the host has handled it.
`@legion/envoy-client/session-mail` exports it, with `brokerSignIn` and each type of the host.

This program opens the mail of a session with a record of its own.
`Store` is that record, and each of its writes is on disk once its promise resolves.
It keeps the id of everything that the host was given, a gap and a message that cannot be read included, before the program answers `handled`:

```ts
import {
  openSessionMail,
  type RoleGiven,
  type SessionGiven,
  type SessionMail,
  type SessionMailOpening,
  type SessionMailOptions,
  type SessionNews,
  type TopicChange,
} from "@legion/envoy-client/session-mail";

export interface Store {
  start(): SessionMailOptions;
  isHandled(id: string): boolean;
  handled(id: string, listConfirmedAt?: number): Promise<void>;
  save(news: SessionNews): Promise<void>;
  topics(): Promise<readonly TopicChange[]>;
}

export function openMail(
  opening: Omit<SessionMailOpening, "host" | "start">,
  store: Store,
  show: (text: string) => Promise<void>,
  handledBefore: readonly string[] | Promise<readonly string[]> = []
): SessionMail {
  const mail: SessionMail = openSessionMail({
    ...opening,
    start: { ...store.start(), handledBefore },
    host: {
      give: async (item) => {
        const { id, text } = read(item);
        if (store.isHandled(id)) {
          item.answer("handled-before");
          return;
        }
        await show(text);
        await store.handled(id, mail.status().listConfirmedAt);
        item.answer("handled");
      },
      tell: ({ role }, { kind }) => opening.log("info", `role ${role}: ${kind}`),
      tellSession: ({ kind }) => opening.log("info", `session: ${kind}`),
      save: (news) => store.save(news),
      wholeList: () => store.topics(),
    },
  });
  return mail;
}

function read(item: RoleGiven | SessionGiven): { readonly id: string; readonly text: string } {
  switch (item.kind) {
    case "message": {
      const { ciWithoutText: ci, envelope, givenAgain, givenAt, mail } = item;
      const text =
        ci === undefined
          ? envelope.payload_summary
          : `CI event ${ci.kind} ${ci.action} in ${ci.repository} at ${ci.commit}, without its text: ${ci.reason}`;
      return { id: givenAgain ? `${mail.message_id} ${givenAt}` : mail.message_id, text };
    }
    case "copy":
      return { id: item.mail.copy, text: item.envelope.payload_summary };
    case "gap": {
      const [id, since] =
        "gap" in item
          ? [item.gap.gap_id, item.gap.since]
          : [`gap ${item.role.role} ${item.at}`, item.at];
      return { id, text: `mail since ${new Date(since).toISOString()} can be missing` };
    }
    case "unreadable":
      return {
        id: "messageId" in item ? item.messageId : item.copy,
        text: "a message cannot be read",
      };
  }
}
```

A CI event comes with its text, as any other message.
Where the library cannot have that text, the message has `ciWithoutText`: what the event is, and a `reason`.
With `ended` the text is no longer stored, with `too_large` it is too large to be sent, and with `unavailable` its store did not answer in time.
Then `mail.body` and `envelope` hold only Envoy's reference to the event, so show the fields of `ciWithoutText` instead, and answer as for any message.

A message with `givenAgain` is one that an operator gives again, or that a server brought late.
The host shows it although it knows the message, once for each `givenAt`, so it keeps the two together.

The host saves each part of a `save` whole, before its promise resolves, and `start` gives the newest of each back:

- **`projectRecord`** says which projects the session had and which it has lost.
  Only the library reads it.
  `start` returns the newest one unchanged, `"none"` where the session never had one, and `"lost"` where the host's record is gone.
- **Without it nothing of a lost project is shown either.**
  But a start cannot know that a project was lost while the program was away, and a project that only a sign-in showed as lost comes back as `mail-may-be-missing`, without its name and times.
- **`list`** comes back as `savedList`, and the changes that `answered` names are dropped from `changes`.
- **`notices`** are lines for the agent, and each comes once: `project-lost` and `project-back` name a project and its times.

`tellSession` says `project-gone` at the moment at which a project is lost: the host then answers "not-now" for each open message of it that it has not shown.
It says `sign-in-refused` where another connection of the session holds another list of projects, and the library tries again by itself.

`opening.signIn` is what `brokerSignIn` returns.
`change` follows a topic and ends one, `want` asks for a role, `close` stops the program, and `end` ends the session.

### At `/clear`

The next conversation is a session of its own, and it gets what the one before has not read.
This is what the host does, with a record for the new session:

```ts
import type { SessionMail, SessionMailOpening } from "@legion/envoy-client/session-mail";
import { openMail, type Store } from "./readme-session-mail";

export interface OldSession {
  readonly session: string;
  readonly mail: SessionMail;
  /** From here on `give` answers "not-now". It resolves once each open call has its answer, and after five seconds in any case. */
  stop(): Promise<void>;
}

export interface NextStore extends Store {
  /** Puts the name first in the `replaced` that `start` returns. */
  replaces(session: string): Promise<void>;
}

export async function clear(
  old: OldSession,
  opening: Omit<SessionMailOpening, "host" | "start">,
  store: NextStore,
  show: (text: string) => Promise<void>
): Promise<SessionMail> {
  await store.replaces(old.session);
  const handledBefore = old
    .stop()
    .then(() => old.mail.end(5_000, "replaced"))
    .then(({ handled }) => handled);
  return openMail(opening, store, show, handledBefore);
}
```

- **The name is on disk before anything else happens.**
  A program that crashes here starts the new session with it, and then every unread message comes.
- **The new session's first list waits for `handledBefore`.**
  The ids are those that the old session has handled and that no answered receipt covers, so none of them shows a second time.
  After a crash and in another program there are none, and a message can come that the old session has already shown.
- **`stop` answers each open call**: "handled" for what the old conversation was shown, and "not-now" for the rest, which then comes to the new one.
  With "replaced" the end waits for no call that still has no answer.
- **A role that moves along** is wanted by the new session at once, as `want(role, old.session)`.
  `stop` then waits until the new session has had a word on each of them, for the same five seconds at most.
- **`save` brings `replaced`**: what became of each name.
  `start` returns each answer with its name, and the service is asked again for a name without one.
  It also brings `leftOut` where more than 1,000 sessions were replaced, since the mail of the oldest does not come any more.
  The answer `unknown` also stands for a session whose mail still comes by the old path: none of it comes here, so tell the agent once that mail of that session can be missing.
- A message from a replaced session has `from`, the session to which it was sent, and `handledElsewhere` where another session has or may have handled it.

The interface stands in `src/native/mail-open.ts`, `src/native/mail-options.ts` and `src/native/host.ts`.
What the host has to save is in [`ARCHITECTURE.md`](ARCHITECTURE.md#what-a-host-relies-on).

### Messages that a session sends

`sends.send` stores a message to an agent, a team's topic or a role, on a stack that lets its sessions do so (`sends.isAllowed`).
Its answer is `stored`, `refused` with a reason, or `kept`.
A kept message needs nothing more from the agent: the library sends it again until it is stored, and `later` resolves with the last word.
Before the program ends, call `sends.close` with the time that it can wait, and show the messages that it returns, since nobody knows whether those are stored.

### A session that moves between the two mail paths

The session's token says on which path its mail is, and `openSessionMail` opens a connection on the new one alone.
A host whose sessions can move passes `movingHost` of its own host, so that a message which both paths bring is shown once.
`handling` is the work on a message that the old path gave and that is not handled yet.
`start` opens the old path, which takes the changes first and in this order:

```ts
import type { SessionMailHost, TopicChange } from "@legion/envoy-client/session-mail";

export interface OldSide {
  handling(id: string): Promise<void> | undefined;
  start(changes: readonly TopicChange[]): void;
}

export function movingHost(host: SessionMailHost, old: OldSide): SessionMailHost {
  return {
    ...host,
    give: async (item) => {
      const handling = item.kind === "message" ? old.handling(item.mail.message_id) : undefined;
      if (handling === undefined) return host.give(item);
      await handling;
      item.answer("handled-before");
    },
    tellSession: (notice) => {
      host.tellSession(notice);
      if (notice.kind === "old-path") old.start(notice.changes);
    },
  };
}
```

Before a move to the new path, stop the old one.
Then call `openSessionMail` with each change that had no answer there in `start.changes`.
`wholeList` gives the topics that the old path followed.
The service says "try again" until the old path is through, and the library waits for that.
A topic that the service has added from the old path comes in `save`, in `takenOn` with the reason `move`.

While no path is known, `path-unknown` has the reason that the token gives.
No connection opens meanwhile, one that stands goes on while the token's rights stay the same, and the library asks for a token again by itself.

After a move back, mail and receipts go on until the connection ends, and then `old-path` comes; other rights end it at once.
Its `changes` are those that have had no answer.
The library opens nothing any more, so `close` it, and open a new one after a later move.
The roles that the session had asked for with `want` end with it: ask for them again on `openRoleMail`.
A change that the agent makes on the old path takes the place of one of the same topic that still waits, so leave the older one out of the next `start.changes`.

## Dispatch

### The `dispatch` command

Agents reach Dispatch through one command, `dispatch <command> [flags]`, which each host plugin
bundles from `bin/dispatch.ts` into its `dist/dispatch.js` and puts on its agents' shell `PATH`
through a `bin/dispatch` shim.

`dispatch login --device [--person <address>] [--scope <list>] [--reason <text>]` logs the machine
in at the secrets broker (`dispatch-commands/login.ts`; its help is
`src/dispatch-login-command.ts`'s).

### Close an issue

Run `dispatch issue-update --issue EXAMPLE-123 --status done --reason "Work completed."` with a credential authorized to close the issue.
Add `--include-children` to close its open descendants when the credential can close those issues too.
The command writes the call's other changes first, then sends the close and its reason in one `PUT /api/v2/issues/{key}/state`.
So a refused close stores no reason, and the refusal names the changes that are already written.
The answer names the comment that holds the reason.
A Dispatch without that route leaves the issue open, and the command says so.
The command sends your session actor with the status write and with the cascade preview.

If a direct `PATCH /api/v2/issues/{key}` that sends `include_children` or `unlink_children` with a personal bearer returns `400 ACTOR_KIND`, supply an `actor` with `kind: "session"` and your nonblank session `id`.
Dispatch records that session as unproved and takes its owner from the token.
If your credential proves a session, omit `actor` or name the session from `GET /api/v2/me`.
For a status move that requires a person's authority, use a signed-in browser or an authorized personal credential.
A person's pod token uses the session's authority.

### `dispatch proxy`

`dispatch proxy --socket <path> [--dry-run] -- <command> [<argument>...]` runs `<command>` with a
proxy to Dispatch on a unix socket (`src/dispatch-proxy.ts`). No Dispatch spec defines it.
`src/dispatch-proxy-command.ts` holds its parser, its help and its exit line, and
`dispatch proxy --help` prints the help.
