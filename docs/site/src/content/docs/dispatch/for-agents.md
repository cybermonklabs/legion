---
title: Dispatch for agents
description: How a coding agent uses Dispatch - the dispatch command, when to ask, comment or message, documents, and whose turn it is.
sidebar:
  order: 6
---

An agent works in Dispatch through one shell command, `dispatch`. The Envoy plugin for the
agent's host (Oh My Pi or Claude Code) puts it on the agent's `PATH` and tells it which session
it acts for. `dispatch --help` lists the commands, `dispatch <command> --help` gives a command's
flags and an example, and `--dry-run` checks a command's arguments as the call would and prints
them as given (before the call fills in an issue from `LEGION_ISSUE` or a ref). A dry run stores
nothing, except that Dispatch keeps its record of comparing the question of a `dispatch ask` dry run
with the questions a person already answered. `dispatch artifact` and its dry run refuse alike, with exit 1, a document's text past
1 MiB, and one holding a NUL character or a byte that is not UTF-8, whether it is read from
`--content-file`, from stdin (`--content-file -`) or from a Markdown `--path` file (one whose
`--name` ends in `.md` or `.markdown`, whatever the path, where a trailing extension of the digits
0 to 9 alone in the name does not count, so the name `plan.md.1` reads as `.md`; or one whose
`--name` has no extension while the path, as the command resolves it, ends in `.md` or
`.markdown`, which the path `plan.md.1` does not): once the flags are read, before the arguments
are checked and before anything that needs
Dispatch, so with Dispatch off too. Then the dry run asks Dispatch, as the call does.
For text given inline, in `--content-file` or on stdin, it asks how Dispatch would store the
text, and refuses a text that Dispatch would store under another spelling.
Differences in a typed block's attribute order or escaping do not cause a refusal if the attribute values stay the same.
For a Markdown `--path` file, it asks Dispatch to check the file's bytes, and never refuses their spelling.
In both cases it also refuses what an upload refuses for the text alone, such as a text that makes more elements than
one write may, or that holds markdown the parser refuses. Without `--force` that includes what
Dispatch refuses only of a new document, such as an ask block that breaks its content rule or a
block id written twice. With `--force`, which may replace a document Dispatch judges by looser
rules, the dry run asks for none of those, so it passes with no warning a text the call can then
refuse for one of them: under a name the owner does not hold, because the call uploads a new
document; under a name the owner holds, because a replacement holds those rules for the blocks it
adds or changes, and refuses a rendering that grows past the bytes one document holds over the
version it replaces. When Dispatch cannot answer, the dry run says so on stderr and passes; an
empty text given inline, in `--content-file` or on stdin, which it asks Dispatch nothing about, it
passes with no warning.
`dispatch proxy --dry-run` checks the proxy's arguments and its environment instead. It prints the
Dispatch server, the session and the socket that the proxy would use, and starts nothing.
`dispatch login` takes no `--dry-run`.
The `using-dispatch` skill, `skills/using-dispatch/SKILL.md`, explains work records and delivery answers.
The `asking-well` skill, `skills/asking-well/SKILL.md`, covers questions for a person.
The [command reference](/legion/dispatch/reference/tools/) lists every command's flags.

Dispatch is a record for the people who decide, not a log of the agent's work. Progress belongs in
the agent's own transcript and its pull request. Anything a person must read, answer, or approve
goes through a `dispatch` command.

Identifiers such as session ids, document names and labels keep their existing handling when a
write sends a lone carriage return (a CR that no line feed follows); Dispatch does not rewrite
stored identities.
During this warning release, the server logs a warning naming the route and field, never the
value or an escaped spelling, at most once per caller (address and User-Agent) every 10 minutes
across all routes and fields.
The warning says a later release will refuse the lone CR and tells the caller to remove it.
Existing field validation and trims still apply; a CR LF or a line feed causes no warning.

## Connecting an agent

An agent signs in, and no person copies a token to it.
On a box where its person signed in with `agent-secrets login`, each session trades that sign-in.
To give that box sign-in `approve`, the person runs `agent-secrets login --approve` and confirms the request in Dispatch.
A session whose box sign-in token holds `approve` sends reviews straight to Dispatch.
Every other box sign-in uses Cipher's proxy for reviews if the broker serves the approve capability.
Otherwise the broker refuses the placeholder trade and the client sends no review.
The refusal names `agent-secrets login --approve` and confirmation in Dispatch.

On a laptop, a small computer or any other machine with no identity of its own, the person signs the session or tool in once, in a terminal of their own, since the command waits for their approval:

```sh
AGENT_SECRETS_URL=<broker> dispatch login --device --person <you> --scope person
```

This works only where the deployment serves Dispatch sign-ins: its secrets broker turns them on (`BROKER_DISPATCH_SIGNIN`), and Settings → Agent tokens then shows **Sign in a session or tool**.
A broker whose `BROKER_DISPATCH_SIGNIN` is off refuses the command in its own words, "DISPATCH_SIGNIN_OFF: this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off".
A broker that predates sign-ins knows no such refusal, and the command prints its own sentence: "this broker serves no Dispatch sign-in: it predates them, or BROKER_DISPATCH_SIGNIN is off".

The command prints a code.
The person opens Dispatch's **Machine login** page (`/credentials/machine`), types the code, reads what the session or tool asks for, and approves the scopes they tick.
Whatever is ticked, the session writes in Dispatch and works on Envoy as its own session within its person's projects; `person` adds acting as the person.
A session that needs the `p0` scope asks for it at sign-in (`--scope person,p0`).
The sign-in holds `p0` only if the person selects **Set P0**, which starts clear.
A sign-in cannot ask for `settings`: a session that changes settings uses a personal token holding it, or is its project's registered Legion controller writing one of the four project settings listed under `dispatch config` below.
A registered Legion controller can [make work P0 in its own project](/legion/dispatch/issues-and-projects/#priority) with a broker credential that proves its session.
It does not need the `p0` scope.
Dispatch binds a controller for P0 only when its project's daemon, running under `dispatch_token_broker` with `controller_p0` on, publishes the controller's session.
`--scope none` asks for no scope: the session reaches no route that needs `person`.
Without `--scope` the command makes a [machine login](/legion/broker/concepts/#machine-login), and a session under one works on no private project.
A sign-in made with `dispatch login` does not hold `approve`, enroll a session at the secrets broker or read any secret.
Each session of the machine then sets `AGENT_SECRETS_MACHINE_IDENTITY=device-login` beside `AGENT_SECRETS_URL`, and reads no token.
A sign-in's scopes never change, so a session that later needs another scope, `p0` among them, needs a new sign-in.
After any new login of the machine, a new sign-in or a scope change among them, the session starts as a new session, under a new session id, not as the same session again.
The broker keeps a session's name for the principal that wrote under it in the last 90 days and refuses it to any other (`invalid_grant`), and each Dispatch sign-in is a principal of its own, as is each person's machine login, so the same session started again is refused, except where a machine login replaced the same person's machine login, which the client cannot tell, since the login file names no person.
A session still running when the new login is kept refuses to trade it and says to start a new session.
The person ends a sign-in in the list on the same page.

Where neither sign-in serves the work, a person mints a personal token:

1. A person signs in to Dispatch and opens **Settings → Agent tokens**.
2. They choose **New token**, which opens a dialog: they type a label, keep or change the scopes, pick when the token expires (90 days by default; 7, 30 or 366 days, or a date), and choose **Create token**. The token is shown once; copy it then. Each personal token expires: 90 days after its mint by default, or at an `expires_at` time the mint names (after now and at most 366 days after it; otherwise `400 AGENT_TOKEN_INPUT`). A token is never extended: from its expiry on, Dispatch refuses it `401 TOKEN_EXPIRED` naming the expiry (a revoked token stays `401 TOKEN_REVOKED`), and its owner mints a new one. Every answer to a request made with a live personal token carries the `Dispatch-Token-Expires` header (RFC 3339 in UTC), and in the token's last 7 days each run of the `dispatch` command prints one warning on standard error naming the expiry and telling the agent to ask its owner for a new token.
   To change settings, tick **Change settings** in the dialog; it is not ticked by default.
3. They give it to the agent in the `dispatch` section of its `envoy.json`:

   ```json
   {
     "dispatch": {
       "enabled": true,
       "serverUrl": "https://dispatch.internal.example",
       "token": "<token>"
     }
   }
   ```

   A session under an Oh My Pi profile other than `default` or a Claude Code `CLAUDE_CONFIG_DIR`
   reads the `envoy.json` in that directory and no other. Any other session reads the file
   `ENVOY_CONFIG_FILE` names when it is set, else `~/.config/legion/envoy.json`
   (`$XDG_CONFIG_HOME/legion/envoy.json` when that is set). The `dispatch` command reads the
   file its session's plugin chose, which the plugin hands it in `ENVOY_CONFIG_FILE`; in a
   Claude Code shell that gets nothing the plugin hands on, as a subagent's can, it still reads
   the session's `CLAUDE_CONFIG_DIR`. `dispatch login` reads no `envoy.json`, and
   `dispatch proxy` reads it only under `DISPATCH_TOKEN_BROKER=1`. A token written as
   `!<command>`, such as `!secrets get DISPATCH_TOKEN`, is a command, and what it prints is the
   token.

   The environment variables `DISPATCH_URL` and `DISPATCH_TOKEN` override the file's other fields,
   but a `dispatch.enabled: false` in the file keeps Dispatch off. The file's token goes only to
   the server written beside it, so a `DISPATCH_URL` naming another server needs `DISPATCH_TOKEN`
   as well. An agent that reaches Dispatch at an address people cannot open, such as a Legion pod's
   in-cluster one, also needs `DISPATCH_PUBLIC_URL`, Dispatch's dashboard as people open it: every
   link the `dispatch` command prints points there, and a pasted dashboard link on either address
   resolves. Beside the `dispatch` command's token files (`DISPATCH_BROKER_TOKEN_FILE` and
   `DISPATCH_BROKER_DPOP_KEY_FILE`), the origin of `DISPATCH_PUBLIC_URL` is also the one each proof
   names when `DISPATCH_URL` is a Kubernetes Service name (a host that ends in
   `.svc.cluster.local`), and any other `DISPATCH_URL` off that origin stops the command at start.

   The same file holds the agent's `envoy` section, the listener its session connects to.

Dispatch attributes a personal token's writes to its owner, shown beside the agent's name.
An issue an agent creates without an explicit assignee normally takes the person its token acts
for, else its same-project parent's assignee, else its project's default. An API create with
`unassigned: true` leaves the issue unassigned. `dispatch issue` names the assignee Dispatch
chose, and `dispatch whoami` names the person the token acts for.

To select an ask's recipient at creation, send `asked_of` with the person's email to `POST /api/v2/issues/{key}/asks` or `POST /api/v2/artifacts/{id}/asks`.
Name somebody who can read the project: Dispatch answers `400 ASSIGNEE_NOT_ALLOWED` and writes nothing for anybody else, also where the ask names nobody and would wait on such a person.
An approval request is refused in the same way: assign the issue to somebody who can read the project, then ask again.
To find email addresses, use `GET /api/v2/users`.
Each item holds `login`, the person's email, and `name`, which is null until a sign-in supplies it.
A page holds 50 items by default and 200 at most (`limit`), and `offset` reads the next one.
A time-cut token cannot read this present-only list.

## The commands

Use `dispatch read --issue <KEY> --view plan` to read the Plan of an issue and its descendants.
It follows all pages and identifies each task by its issue and block ID.
It lists tasks after their prerequisites, groups cycles, and marks unscheduled tasks.

| Area | Commands |
| --- | --- |
| Issues | `dispatch issue` creates one; `--blocked-by <key>`, repeated, names up to 20 issues it waits on, each of any project. `dispatch issue blocker add --issue <KEY> --blocked-by <key>`, repeated, adds blocked-by links to an issue that exists, and `dispatch issue blocker remove` removes them. Each changes only the links it names and keeps every other link, inside Dispatch's own write, so the agent reads no list first; on a Dispatch server older than the command, it exits 1 and changes nothing. To move a wait to another issue, add the new link first, then remove the old one, so the issue always has a blocker. `dispatch issue-update` changes status, title, labels, priority, assignee, parent, links, components, or the priorities the issue advances, and refuses `--blocked-by` and `--clear-blocked-by` (exit 2, naming the two blocker commands); `--assignee <email>` sets the issue's assignee and `--clear-assignee` clears it. Asks without an explicit recipient follow that assignee, or the project's default while the issue is unassigned. `--parent <key>` sets its parent and `--clear-parent` clears it; `--expected-sequence <n>` sends the issue's `last_seq` from the agent's own read of it (`dispatch api --path '/api/v2/issues/<KEY>?exclude=artifacts'` answers it), and Dispatch then refuses the write with 409 ISSUE_CHANGED when the issue changed since that read; a sequence that is stale when the call arrives changes nothing, but with `--include-children` or `--unlink-children` the status change route checks the sequence again at each step, so another writer's event between two steps stops the call at the next step with 409 ISSUE_CHANGED, the steps that committed before it stay, and the refusal names them; the command refuses `--expected-sequence` beside `--reason` or `--status done` before it sends anything (exit 2), since a close posts its reason first and that moves the sequence; `--advance <id>`, repeated, replaces the priorities the issue states itself, and `--clear-advances` drops them all; without `--advances-revision <n>`, Dispatch adds or removes one priority at a time and refuses a change of two or more with 409 ADVANCES_REVISION; `<n>` is the revision that the `Advances:` line of `dispatch read --issue <KEY>` prints and the refusal names, sent with the whole set; `--before <KEY>` and `--after <KEY>` move it in the one board order across every project (rank, then creation time, then key), directly above that issue, below it, or between the two, each an issue of any project the agent may see. In a project where Dispatch enforces the [parent-status rule](/legion/dispatch/issues-and-projects/#statuses), a closed issue cannot have open issues below it. A `PARENT_STATUS_CONFLICT` lists the visible issues that block the write and what to do next. Reopening an issue also moves closed ancestors in listed projects to `in_progress`. `--include-children` moves the open issues below the issue with it, including when closing them; `--unlink-children` unlinks only its open direct children. These flags go with `--status` alone, with `--reason` beside `done`, and with `--expected-sequence` beside any other status. `dispatch claim` claims an issue before work starts. `dispatch issues` lists a project's issues, or with no `--project` every project's issues in the one board order, a page at a time, each line naming its project; `--json` prints the list as one JSON object for a program to read. |
| Priorities | `dispatch priorities` lists every live priority the deployment works towards, in rank order, with the work under each — its open issues by status, how many are claimed, their open asks, what closed in the last seven days, and when anything under it last moved — then the two faults: the work in flight under no priority and the work under a priority parked in backlog or icebox. `--project <KEY>`, repeated, narrows the counts and both lists to those projects. A priority belongs to no project, so this reads the whole deployment, and the id each row names is what `--advance` takes. |
| Projects | `dispatch project` creates a project from a key and a name; a key that is already taken is refused. `--default-assignee <email>` names the person the project's unowned work lands on, and without it the project takes the person creating it, else the person the agent acts for; an agent that acts for nobody must name one. `dispatch projects` lists every project's key and name, and adds `proven sessions on` to a project whose proven-sessions setting is on. `dispatch config set proven-sessions true --project <KEY>` enables proven sessions. Only a Legion daemon's own broker token can publish role holders: the project's daemon, or another project's daemon on a token that names its own project. A stored holder grants no authority without that proof. An agent must also use its own session credential for Dispatch to count its role on a child status change, on a new child under a priority-zero parent without the `p0` scope, or on a result. Only the project's rollout issue turns the setting on, once the project's daemon and pods use tokens of their own. Until then, enabling it refuses shared-token role-holder publications and records shared-token results without a role. After all Dispatch replicas have the update, restart the project's Legion daemon with its own broker token. Wait for its boot publications to record proof for live holders before enabling the setting. `dispatch config unset proven-sessions --project <KEY>` turns it off. Both need the `settings` scope, which the shared token and a pod's token do not hold, or the project's registered Legion controller on a broker credential that proves its session, which Dispatch registers only when the project's daemon, running under `dispatch_token_broker`, publishes it. |
| Asks | `dispatch ask` opens one. `dispatch edit-ask` rewords an open one. `dispatch resolve-ask` retracts or resolves one; an approval request is closed only by the session that asked for it or by a credential holding the person scope, and any other session is refused `403 NOT_AUTHOR`. A reword or a close of another session's ask made with a credential holding the person scope, other than a person's pod's token, is recorded in the name of the person the credential names, as an answer is; one of the session's own ask is recorded as the session. `dispatch answer --ask <id> --edited-at <time\|null>` answers an open one in the name of the person the credential names, with `--option <label>`, repeated for a multi-select ask, `--text-file <path>`, or both. `--edited-at` is the time the ask's `Edited:` line in `dispatch read` shows, or `null` for an ask with no such line; Dispatch refuses the answer with `409 ASK_EDITED` when the ask changed since, and records nothing. The credential must hold the person scope. An approval request is refused: the person reviews the document on its page in Dispatch. `dispatch follow --ask <id>` follows an ask's thread and `dispatch unfollow --ask <id>` leaves it; `--comment <id>` in place of `--ask` does the same for a comment thread. `dispatch open-asks` lists open asks. `dispatch answers` lists, in full and newest first, every answer, comment and message a person wrote to the session in the last 72 hours. |
| Comments | `dispatch comment` comments on a document or replies in a thread. Use `--mention-person <login>` or `--mention person:<login>` to put the thread in a person's Inbox. Use their lowercase email login, such as `bob@example.com`. Use `--mention-role <name>` or `--mention role:<name>` to deliver a comment to the session that holds a role. Use `--mention session:<id>` to deliver a comment to a specific session. Repeat these flags to name several targets, but do not repeat a target. People do not count toward the agent delivery limit. `dispatch suggest` proposes replacement text; `dispatch accept-suggestion` writes a suggestion's replacement into its document as a new version and prints the changed sentence and the version from before, and `dispatch reject-suggestion` takes the suggestion out of it. `dispatch edit-comment` replaces the body of a comment the agent wrote, and `dispatch delete-comment` withdraws one; [the command reference](/legion/dispatch/reference/tools/) states what each does. `dispatch resolve-comment` resolves a thread, and `dispatch reopen-comment` reopens a resolved one. |
| Messages | `dispatch message` posts a message or replies to one. `dispatch edit-message` replaces the body of an issue message the agent wrote, and `dispatch delete-message` withdraws one; [the command reference](/legion/dispatch/reference/tools/) states what each does. |
| Documents | `dispatch doc-read` reads a document, or the text of an uploaded file; with `--blocks` it lists the document's block ids, tokens and table rows that `dispatch doc-edit` addresses. `dispatch doc-edit` edits one in place. `dispatch artifact` uploads a file or a new document. `dispatch artifact-rename` corrects a document's name, and keeps its slug and its `dispatch://` reference. `dispatch request-approval` asks a person to approve a document. `dispatch artifact-delete` removes, for good, a document of an open issue that nobody wrote in, nothing points at and nothing links to; only a person's credential removes one (a session's is refused `403 OAUTH_SCOPE_REQUIRED`). A document an earlier Dispatch marked deleted is answered `204` and left as it is. Any other document is refused, saying why: a closed issue's with `409 ISSUE_CLOSED`, a project's with `400 ARTIFACT_PROJECT_DOCUMENT`, and every other with `409 ARTIFACT_NOT_UNTOUCHED`. This Dispatch does not restore documents yet: `dispatch artifact-restore` is refused `409 RESTORE_NOT_AVAILABLE`. |
| Reading | `dispatch read` reads an issue, ask, comment, message, or document summary; an issue read lists the issue's last 10 events, `--events N` the last N, and `--all-events` every one. Its References and Referenced by list every link set on purpose to or from the issue, and at most the 50 newest mentions each way. Referenced by also lists each risk and each lens that ends at a part of the issue, such as a check of its Verification document, with the address of that part after `at`. Where there are more mentions, the section's last line gives their count and the command that lists the rest, 100 at a time: `dispatch read --issue <KEY> --references in\|out --offset N`. A comment or message read prints a line for each delivery attempt that failed: its target, its reason, and when Dispatch first tried it and gave up, in UTC. Where a later attempt to the same target did not fail, it prints the state of the newest one too. `--history`, with a `--ref` naming one comment or message, lists the bodies an edit of that post replaced; a delete writes an entry of its own, and a deleted post's entries carry no body ([the command reference](/legion/dispatch/reference/tools/)). `dispatch search` searches the issues, documents, comments, asks and messages of the projects that the credential may read. `dispatch related --project <KEY>` runs the related-item check a new issue or ask gets on a `--title` and `--text`, and writes nothing. `dispatch whoami` reports who Dispatch takes the agent for, and the OAuth scopes its credential holds. `dispatch inbox` lists what the Inbox page of the person the agent acts for shows — Needs you, Waiting on agents, Later, Unread threads and Credential requests, in that order, each with its count and its rows — read with the agent's own credential, which must hold the `person` scope; a thread's line names its owner (the issue key, the document slug, or the session of an Agent row), its kind, the first 80 characters of its subject, who wrote the newest reply, how long ago and the thread's reference; a Dispatch sign-in's line under Credential requests names it as one, the scopes it asks for (`no scope` for none) and, in place of a session, the reason its request gave, marked as the requester's own words and unchecked, since anybody who reaches the broker's device route writes one; it is the person's Dispatch Inbox, not the Envoy tool `envoy_inbox`, which lists what was delivered to this session. `dispatch api --path <route>` sends one request of a route under `/api/v2` or `/api/v1` — a GET, or, with `--method POST`, `PUT`, `PATCH` or `DELETE`, a request whose JSON body `--body-file` reads — with the agent's own credential; a write that a named command makes goes through that command. `dispatch proxy` also sends an issue comment POST that carries an `Idempotency-Key`. `dispatch api` prints Dispatch's JSON indented, for `jq`, and a stored file or a `?download=true` read byte for byte, whatever its type; of a session move that Dispatch takes it prints a short JSON object of its own with the status, and of a refused one a line with the HTTP status. When Dispatch answers as of a past time, under a token that carries one or with `as_of` in the path, `dispatch api` writes to standard error the `Left out at <time>:` line that every read at a past time prints, naming each field the answer left out, so standard output stays the body alone. |
| Reading the past | `--as-of <text>` on `dispatch read`, `doc-read`, `search`, `answers`, `open-asks`, `inbox` and `results` reads Dispatch as it stood at that time, an RFC 3339 time such as `2026-11-10T12:00:00Z`. The first line of text output, `Left out at <time>:`, names each part the command did not read and each field Dispatch cannot give at that time, or says `nothing`. For issue results with `--json`, this notice goes to standard error. Every age and window counts from that time. `results` takes no `--at` beside it. A token that carries a cut reads at its cut, and its cut replaces `--as-of`. Under such a token `dispatch issues` lists the issues as of the cut too, with no `Left out at` line. [The command reference](/legion/dispatch/reference/tools/) says what each command reads at a past time. |
| Handoffs | `dispatch handoff-write` records a phase handoff on an issue as the agent's session: `--phase <phase>` and `--body-file <path>` (`-` reads stdin), one JSON object stored as sent, with each CR LF and lone CR of its whitespace written as a line feed, which leaves its JSON value unchanged; each write is the phase's next version. `dispatch handoff-read` prints one line naming the phase, version, id, writing session and time, then the body exactly as stored; `--version <n>` reads an earlier version. |
| Steps | `dispatch steps --issue <KEY>` prints each task of an issue and each step that ran on it, as the Legion daemon recorded it at the step's start and at its end: a line `<KEY>: <n> steps in <m> tasks`, where `<m>` counts each task listed, a task of the plan with no run included; where the records of the issue's newest run name an experiment, a line `Experiment <experiment>: variant <variant>.`, and no such line where they name none; then, task by task, the tasks of the issue's plan first, a line `task <task> needs <needs>: <place> <step> <state>, …` for a task of the plan (its needs as a list, `[a,b]`, `[]` where it needs none, or `-` where its plan node recorded none, and each planned step at the state Dispatch answers: `not started`, `running`, or its newest run's result), and one line per run, naming its task, step, kind, role, type, attempt, agent, model, start, end and result. The model is the one that answered the agent last. After the result, the line prints `set` and the model the role was set to, or `-` for none. Then it prints `answered` and each model that answered, with its calls and its share of the step's calls in whole percent. The models are in the record's order, as `anthropic/claude-opus-5-5=41(93%),anthropic/claude-opus-5=3(7%)`. It prints `running` for a run not yet ended, `unknown` where Legion does not know the counts, and `none` for no call. A record that Legion wrote before it recorded set models prints `set - answered unknown`. A run whose record names the role profile its agent's launch ran then prints `profile <profile>`, and one whose record names the pull request the run worked on then prints `pr <owner>/<name>#<number>`; a record that names neither prints nothing of them. A run whose record holds a commit then prints `at <start>..<end>`: the commits its task's head was at when it started and when it ended, each its first 10 characters, or `-` for one not recorded yet. A fix of a failed CI check then prints `fix of <check>`, the check's id, which is the rest of the line: as it stands where it is a plain word, and otherwise as one JSON string, so that an id holding a space or a line break neither hides where it begins nor prints a line of a run nobody ran. A field with no value prints `-`, and a run that has not ended prints `running` for its end and its result. An issue that has no plan and that no step ran on prints `<KEY>: 0 steps in 0 tasks`, and a key Dispatch does not hold fails with `ISSUE_NOT_FOUND: no issue <KEY>`, exit 1. |
| Plans | `dispatch plans --project <PROJECT>` prints the 20 newest finished issues of a project that have a plan or a rating, newest close first, under a line `<PROJECT>: <n> of <m> finished issues with a plan or a rating; <total> finished in all; --since <RFC 3339 time> prints every finished issue closed since then`. With `--since`, an RFC 3339 time, it prints every finished issue closed at or after it, under a line `<PROJECT>: <n> finished issues`; `--until`, also an RFC 3339 time, keeps the issues closed before it. Each issue prints one line, `<KEY> closed <closed_at> plan <source> (<n> tasks: <steps of the first task>) ratings <rating>/5 "<reason>", … time <h>h<m>m failed steps <n> on set model <n> off <n> unknown <n> fixes <n>`, which ends with `variant <experiment>/<variant>` where the records of the issue's newest run name an experiment. The plan is the one of the issue's newest run, each rating is the one a retro gave the plan, 1 to 5, with its reason as a JSON string, the time runs from the first start of a step to the last end, and failed steps counts the runs of a step that failed. The three counts after it take the issue's step records that name an agent. `on set model` counts those that name a set model, know their counts and name no other model. `off` counts those that name a set model, know their counts and name another model. `unknown` counts every other record with an agent. Each of the three prints `-` where the Dispatch server is older than these counts. `fixes` counts the runs of a step that ran as a fix of a failed CI check; a Dispatch server older than that count sends none, and the line then leaves `fixes <n>` out. An issue with no plan prints `plan none`, one with no rating `ratings none`, one whose time is not known `time -`, and one whose newest run's records name no experiment nothing after `fixes <n>`, or after `unknown <n>` where the line leaves `fixes <n>` out. |
| Architecture | `dispatch config set architecture-sources/<owner>/<repo> <branch> --project <KEY>` adds a source repository or moves it to that branch; `dispatch config unset architecture-sources/<owner>/<repo> --project <KEY>` removes it with the components it projected. `dispatch architecture-source --action list --project <KEY>` prints each source with its last imported commit, component count and last error. `dispatch architecture-sync` imports a project's architecture model now, from every source repository with a line for each, or from one with `--repo <owner/name>`. |
| Milestones | `dispatch milestone list\|set\|done\|reopen\|due\|remove` reads and writes the milestones of an issue. While Legion holds the plan, its architect writes the name, order, tasks and completion and can remove the milestone. Set a due date only when a person gave it and you can set the issue's due date. Create a milestone with `set --name` before setting a due date. |
| Settings | `dispatch config list --project <KEY>` reads the deployment and project settings. |

`dispatch config list` prints each setting with its scope.
Without `--project`, project settings have no value; add `--project <KEY>` to read them.
A refused read remains in the list as a row with its error.

`dispatch config get <setting> --project <KEY>` reads one project setting.
`gated-steps` is read-only: the daemon publishes its configured steps at every boot.
`dispatch config set legion-daemon https://daemon.internal.example --project CORE` sets a daemon address, and `dispatch config unset legion-daemon --project CORE` removes it.
For architecture and spec sources, use `architecture-sources/<owner>/<repo>` or `spec-sources/<owner>/<repo>` as the setting and the branch as the value.
`dispatch spec-source --action list --project <KEY>` lists the spec sources.
An architecture source save can keep a completed import when the default branch is still at the imported commit and the CI checks map and dependency types are current.
A save that schedules an import usually makes it due about 5 minutes later. Saves during that wait share the import.
`dispatch architecture-sync` reads the source at once when no read holds it. Otherwise it waits for that read, answers with it when the read looked up the branch head after the command's mark, and reads the source again if it needs a newer answer.
Every `dispatch config set` and `unset` needs the `settings` scope, which the shared token and a pod's token do not hold.
Where the project's daemon runs under `dispatch_token_broker` with `controller_p0` on (Dispatch binds a controller for P0 and settings only from that daemon's publication), the project's registered Legion controller, on a broker credential that proves its session, sets and unsets its own project's four project settings, `default-assignee`, `proven-sessions`, `architecture-sources` and `spec-sources`, without it.
It writes no other setting without it, and no setting of the whole deployment.
`dispatch config set new-issue '{"label":"new","session":"sess-1"}'` sets the deployment's new-issue defaults; `unset` restores the environment defaults.
A setting Dispatch cannot clear or write is refused.

The dashboard's List is a live table over a project's issues, not a separate search index.
Its Queue is Todo issues labelled `legion`, ordered by Board rank; **Start next** makes ordinary rank writes using `before` keys, as `dispatch issue-update --before <KEY>` does.
Listings include the creator actor (`created_by`, nullable) and creation time (`created_at`).
Start next waits for each predecessor rank write and stops at a refusal, reporting which issues did not move up; a selection already at the head of the queue is reported, not rewritten.

A command that a Dispatch spec defines, given several problems, is refused once with every problem
listed, so the next run can fix them all. It exits 0 when it wrote or read. It exits 1 when Dispatch
refused it, Dispatch failed, the command could not reach Dispatch, its trade for a token at the
secrets broker failed, or Dispatch kept no answer for a call that writes nothing.
`dispatch issue blocker add` and `dispatch issue blocker remove` also exit 1 when Dispatch
answers without `needs_change` (a Dispatch older than the command), or when their write's answer
is lost. A spec command exits 2 on a usage error, such as flags it refused before any request,
and on a session or configuration it cannot use. For that session or configuration, the refusal goes
to standard error alone, so standard output stays empty. An unknown command exits 2 too.
With Dispatch configured, `dispatch whoami` and `dispatch read --message` without a host and without
`DISPATCH_SESSION_ID` are the exception: they print that refusal on standard output and exit 1.
The commands that no spec defines exit by rules of their own,
which each one's help gives. `dispatch proxy` exits with the status of the command it runs. It
exits 127 for a command that does not exist, 126 for a command that cannot run, 128 plus the
signal's number for a command that a signal ended, and 2 on a usage error or when it cannot start
([The proxy](#the-proxy)). `dispatch login --device`, which a person runs once to log a machine in
at the secrets broker and which takes no `--dry-run`, exits 0 once the login is kept, and 1 when
the broker could not be reached or refused it, the person denied it, its code expired, or the login
could not be kept. It exits 2 on a usage error, before any request.

Long text, such as a message body or a document, goes on stdin through a quoted here-document, so
the shell expands nothing in it:

```sh
dispatch message --issue LEGION-1 --body-file - <<'EOF'
Shipped in owner/repo#7.
EOF
```

Only one flag of a call may read stdin. The command refuses `--body -`, and its refusal names
`--body-file -`. A text flag that has a `-file` twin, such as `--question`, `--body`, `--summary` or
`--query`, refuses a value that is only `/dev/stdin`, `/dev/fd/0` or `/proc/self/fd/0`, which would
send that path as the text; the refusal names the twin, such as `--question-file -`.
`artifact --path /dev/stdin` still uploads what stdin holds.

## Reading delivery rank

`dispatch delivery-rank --project <KEY>` reads the project's delivery rank without changing Dispatch.
It sends no `Idempotency-Key` because Dispatch neither stores nor replays this read-only answer.
Transport failures, interrupted answers and Dispatch 5xx or 408 refusals are read failures, never possible writes.
Its JSON body requires `returned` and `starting`, each an array of strings.
`holding` and `waiting` are optional arrays of strings.
Without `--project`, `dispatch delivery-rank --body-json '{"issues":["CORE-1","OPS-2"]}'`
reads the rank of issue keys from any projects through `POST /api/v2/delivery-rank`.
This form requires `issues`, an array of strings, and forbids `returned`, `starting`, `holding` and `waiting`.
The project form forbids `issues`.
Dispatch checks key validity, duplicates, waiting membership and bounds.
The command prints the complete JSON answer, including `unread` and fields a later server adds.
A Dispatch refusal prints its code and exits 1.
Malformed JSON or an invalid body shape exits 2 before any request.

Before the worker image includes this command, run the source entry from the checkout root.
Use the agent's existing Dispatch session and install the checkout's dependencies first.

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
After the worker image includes the command, replace `bun packages/envoy-client/bin/dispatch.ts` with `dispatch`.

## Ask, comment, suggest, or message

Each kind of write reaches people differently. Pick by what you need from them.

| You need | Use | Where it lands |
| --- | --- | --- |
| A decision only a person can make | An ask (`dispatch ask`, or an ask block in the spec) | The Inbox of its explicit recipient, else the issue's assignee, else the project's default assignee |
| To point at a passage in a document | A comment with a quote (`dispatch comment`) | The document's margin and the issue's Conversation |
| To change specific text | A suggestion (`dispatch suggest`) | The margin, where a person accepts or rejects it |
| To tell people a deliverable landed, or answer a person's message | A message (`dispatch message`) | The issue's Conversation |

Never post progress, "starting work", or status on a timer as a message. If you need a decision
from a person, open an ask. A mention puts the thread in the person's Inbox but does not ask them
for a decision.

Run `dispatch answers` to read what people wrote to your session in the last 72 hours, newest first and in full.
This includes answers to your asks, replies to your comments, mentions and direct messages.
Oh My Pi does not add this list to model requests.
Claude Code includes a capped list when the session starts, resumes or compacts, and when a subagent starts.

`dispatch ask` checks the authored question before it adds links and images.
The server checks an ask with pictures and assigns each picture its address before the CLI
uploads anything. An online `--dry-run` runs the same check and uploads nothing. For a new ask
this check is the one that compares the question with answered ones, so `--force` makes no such
check (a `--force --dry-run` still does), and an ask whose check the CLI could not read is created
as not compared. A 408 or 429 answer counts as one the CLI could not read; any other 4xx answer,
401 and a proxy's included, ends the command before it uploads anything. The pictures of an ask
made with `--force` or created as not compared are checked only as they upload and as the ask is
written. If the ask fails after
uploads, the error lists the picture versions the CLI stored.
A server older than the CLI cannot make that check, so with such a server `dispatch ask --image`,
`dispatch edit-ask --image` and `dispatch edit-ask --clear-images` are refused before the CLI
uploads or writes anything. Send the ask without pictures, or retry after the server update.
`dispatch edit-ask` keeps the attached reference and pictures unless you change them.
Use `--ref <address>` to replace the reference or `--clear-ref` to remove it.
Use `--image <file>`, once per picture, to replace the pictures, or `--clear-images` to remove them.
These change only what `dispatch ask` attached. You can change a paragraph you wrote in the
question by editing the question text.
An older server changes the reference only together with new wording, so also send
`--question`. Without it, the edit is refused before the CLI writes anything.
To change a reference or picture in a document's ask block, edit that block.
When the question offers choices, give each choice its own `--option` so the reader can select it.
Put supporting facts in the issue or in a document it links to.

The server applies separate size limits. It refuses rather than truncates and names the limit
the write exceeded. `dispatch limits` prints the limits of the server you write to:

- The API accepts up to 1,000 UTF-16 code units of authored text in a new question.
  Older servers count the appended reference toward the same 1,000-unit limit.
- an approval request's summary may have at most 1,000 UTF-16 code units, before Dispatch adds the document name and version;
- an ask's question and its options together are at most 32,000 characters, with at most eight
  options;
- a comment or message body is bounded block by block: each block — a paragraph, list, quote,
  table or code block — is at most 32,000 characters, and one body holds at most 32,768 blocks.
  A body holding an ask block (`:::ask`) is refused whatever its length, `400
  DECISION_BLOCK_IN_BODY`: nobody can answer a question there, so it belongs in the issue's own
  document, as an ask block, or in an ask opened with `dispatch ask`. To show one as an example,
  put it in a fenced code block;
- a comment anchored to a document is also projected into that document's margin, which is bounded
  in bytes and not by that character limit: 256 KiB per thread, and 1 MiB per document margin. A
  few long anchored comments therefore fill a thread or a margin where many short ones used to
  fit, and a comment or suggestion past either bound is refused `413 CAP_EXCEEDED`; a document
  keeps every comment it has had, so one whose margin is full takes more once it is split;
- a Markdown document is at most 1 MiB, and any other file at most 25 MiB.

To show a picture inline, pass its local path with `--image` on `dispatch message`,
`dispatch comment` or `dispatch ask` (PNG, JPEG, GIF or WebP, at most 25 MiB each), once per
picture. The command uploads it to the issue — to the project for a comment or ask on a project
document, and to the agent's own conversation for a reply to a direct message — and appends one
`![<file name>](dispatch://…@vN)` line per picture. These lines count toward the server's limits.
`dispatch doc-read` and `dispatch read` write the pictures they return to files and print each
one's path; `dispatch read` returns the pictures the messages, asks and comments it shows embed,
newest first, at most eight and 10 MiB per read. A picture over 3,750,000 bytes (5 MB once
base64-encoded, the model providers' bound), or of another type, is described rather than shown. A
session is shown each picture once: a later `dispatch read`, or an Inbox delivery on Oh My Pi,
names a picture the session was already shown instead of sending it again, because every request
carries the session's history and Anthropic refuses one over 32 MB. `dispatch doc-read` always
shows the picture, which is how an agent gets one back after compaction.

Write every ask so that a person who has not read the code answers it with no other reading. Put
the problem, what constrains the answer, and your recommendation in the question, and what each
option costs in its description.

### When `dispatch ask` refuses a question

Before it creates your question, `dispatch ask` has Dispatch compare it with the questions that a person already answered in the project and on the parent issue.
If an earlier answer may settle yours, the command creates no question, notifies nobody and exits 1.
It prints up to five earlier questions with their answers, dates and links, and the person's own answers first.
A line that starts with `|` goes on with the question or the answer above it, whatever it says.

1. Read each answer.
   It allows only what it names: an approval of one pull request, file or run approves no other, unless the answer states a rule for them all.

2. If an answer settles your question, act on it and do not ask.

3. If none does, say in the question what is different, and run the same command with `--force --refusal <id>`, as the refusal prints it.
   That is right where your question is about another thing, where your case needs an approval of its own, or where something newer changes the answer.

`--refusal` records which answers you had read.
Do not send `--force` before a refusal, because the comparison then does not run.

The comparison takes some seconds and at most 15.
Where it cannot be made, the command creates the question and prints `Not compared with earlier answers:` with the reason, and there is nothing for you to do.

## Documents

Every issue has one spec, its main document. Read it with `dispatch doc-read` and change it in
place with `dispatch doc-edit`. Do not upload a file named `spec.md` to change it: that replaces the
whole spec with your text. Use `dispatch artifact` for real files, such as a report, an image, or a
draft to send as-is.

An upload that does replace a document the owner already holds under that name says which version it replaces.
Read the document with `dispatch doc-read`, which prints `Document token: sha256:…`, and upload with `--force --precondition-json '{"document":"sha256:…"}'`: `--force` asks the command for the document's next version, which it otherwise refuses before it sends the upload, and Dispatch checks the token against the live document under the write's own lock.
The read also prints `Delete count: <n>` under the token, the document's count of deletes; send it with the token as `--delete-count <n>`, so the upload is judged at the read its content was made at, and Dispatch refuses it `409 DOCUMENT_DELETED_SINCE_READ` if the document was deleted since that read.
The count goes in that flag alone: `--precondition-json` holds no count, and a `delete_count` inside it is refused before anything is sent.
`dispatch doc-edit` and `dispatch edit-ask` take the count the same way, and `dispatch doc-edit` prints the count it was made at.
An edit that carried the document's token also prints the document's new token, which the next guarded edit sends; after any other edit, read the document again before you send a token.
Dispatch refuses an edit without a token that removes text it does not quote, such as a delete by block id, with status 428, and nothing is written; `dispatch doc-edit --help` lists these edits.
The count is the number the read printed, never the number of blocks or deletes in your own change: a document never deleted has count 0, and a write naming a count above the document's is refused `400 DELETE_COUNT_NOT_READ`, with a message that names both counts, and nothing is written.
A call that names no count reads the document's text just before it writes and sends that read's count.
An upload naming a token the document has moved past is refused `409 PRECONDITION_FAILED` and nothing is written: the refusal tells you to read the document again with `dispatch doc-read`, which prints the token it carries now, decide what that version says, and upload again naming that token.
An upload that names no token is refused `428 PRECONDITION_REQUIRED` (`400` under `/api/v1`) and nothing is written, and the refusal says how to read and name the token.
An upload over a document whose content does not fit Dispatch's block schema (a read of it answers `DOC_SCHEMA`), or over a file at the issue's plan or Verification name that Markdown turns into a document, has no token to name and is taken without one.
An upload over a document that holds content of a newer Dispatch is refused `409 DOC_NEWER_CONTENT` and nothing is written.
An upload that replaces a file or a picture names the token of the version it replaces the same way, and one that names none is taken unchecked: `dispatch doc-read` of the file prints its latest version's `Document token: sha256:…` line in the header, before the file's text, and an upload naming any other token is refused `409 PRECONDITION_FAILED` as a document's is; a named version's read prints its hash as `Content: sha256:…` instead.
An upload under a name the owner holds, without `--force`, is refused before the upload is sent, and the refusal prints no token: for a file or a picture it names `--force` with the token your own `dispatch doc-read` printed, or `--force` alone where the version standing under the name states no token; for an upload of another kind than the name holds (Markdown is a document, PNG, JPEG, GIF or WebP bytes a picture, anything else a file) it names another name, since Dispatch keeps one kind under one name.
The command checks a Markdown text before it reads which names the owner holds, with a round trip to Dispatch that stores nothing.
A text that check refuses for the text alone gets that refusal under a held name, as it does under a new one, even where the name holds a file or a picture.
A text that is not blank, given inline, in `--content-file` or on stdin, and whose check got no answer from a Dispatch that has the round trip, is refused there too, before the held-name read: `Dispatch could not say how it would store this text, so nothing was uploaded`.
A first upload of a name replaces no version, so it names no token.

A question the spec needs a person to decide is an **ask block**: an `:::ask` block at the end of
the section that discusses it.

```md
:::ask{urgency="high" multiple="false"}
Should we ship the migration this week?

- Ship: Release the verified change now.
- Hold: Wait for another review.
:::
```

The block becomes an ask in the person's Inbox, and their answer lands next to its context.
Where the person it would wait on can't read the document's project, no ask opens and the block says why: assign the issue to somebody who can, then edit the document again.

A choice you made yourself is a `decision` block in the spec's `## Decisions` part: the choice
first, then its reason and the options you weighed. Its attributes are `shaped`, the spec blocks
the choice shaped; `from_ask`, the answered ask it carries out; `uncertainty` (`low`, `medium` or
`high`) with `uncertainty_reason`; and `replaced`, set on a decision that is no longer the design.
It asks nothing, and the person reviews it on the issue's Decisions tab
(`/issues/<key>/decisions`).
A person's answered ask is their decision: it stays in the spec, and your reading of it goes inside
it as a `:::reading` block. An edit of what the ask asks does not last: Dispatch writes the decided
words back, and the answer to your `dispatch doc-edit` names the ask.

When every ask block is settled and the spec proposes something the person has not already
agreed to, run `dispatch request-approval` with a short `--summary` of what is new.
The command checks the length before it sends a request. The person
approves that version, or requests changes with a reason. Their answer to an ask block, its
resolve or decline, and the issue's close or reopen each write one version. When the answer,
resolve, decline, close or reopen is that version's whole change, the version changes only that
block's `state` and, where the ask is answered, `answered_by` and `answered_at` (the block of
an open ask holds no `state`). No version holds the answer's words or the options chosen: they
stay on the ask. Such a version carries no approval of its own. Dispatch carries an approval
across the version an answer, a resolve, a decline or a reopen writes, and not across a close's.
The version carries an approval only when the person's answer, resolve or decline is its whole
change. If text that a person was editing in the browser is settled into the same version, the
approval does not carry, and the request goes back to its agent.
Any other later version leaves the approval stale, unless Dispatch carries the approval to it.
Dispatch carries it when that version's text is the approved text, or when every change in
it is a reading inside a decision or an answered ask, or an ask block attribute the server owns.
Dispatch then records the approval in the person's name at
the new version, so request nothing for it. When an answer means text outside the block must
change, rewrite that text and request approval again with a one-sentence `--summary` naming what
changed since the earlier approval; the card shows that approval and a **Show diff** control that
carries the detail.

## Whose turn it is

Every open ask is waiting on a person or on an agent, and a person can group their Inbox by that
(**View → Group by → Waiting on**).

- Opening an ask puts it in front of the person, waiting on them.
- When the person replies without answering (**Ask back**), the turn is yours. Answer in the same
  thread with `dispatch comment --reply-to-ask`, or reword the question with
  `dispatch edit-ask`. Either puts the ask back in front of them. Do not open a second ask.
- A progress note on an ask, such as "checking the release branch, back shortly", goes with
  `--turn agent`. The ask then waits on you, and the person is not asked to act.
- A question a person writes in the issue's conversation tree and asks of nobody waits on agents:
  its `waiting_on` is `agent`, no person's Inbox counts it, and its `ask.opened` reaches the
  session that holds the issue's claim, or the sessions the issue's spec credits where no session
  claims it. Answer it in its thread with `dispatch comment --reply-to-ask`, which puts it in front
  of the person it waits on, and close it with `dispatch resolve-ask` once your answer settles it.

Close what you opened. When an ask's answer arrives some other way, or the question no longer
matters, resolve it with `dispatch resolve-ask`, giving the reason.

## What reaches you

You follow every ask you open or reply to. Its answer, edits, resolution, and replies reach you
directly. A person's reply in a comment thread you wrote in reaches you directly. A person's
comment on a document you wrote reaches you directly too: a new comment on a passage, on the whole
document, or as a suggestion, and a reply in a thread on the document. A new comment on your ask
or document that mentions you arrives once, as the mention, when the mention reached you; when the
mention's send fails, the comment still reaches you directly.

To stop a comment thread's replies, leave it: `dispatch unfollow --comment <id>`, where `<id>` is
any comment of the thread or its `dispatch://` reference. Its later replies, their edits and
deletes, the edit and delete of its first comment, and, where you wrote that first comment, its
resolution and reopening stop reaching you, whether you wrote in the thread, wrote the document it
is on, or wrote the issue's spec on an issue nobody routes or claims; a reply that mentions you
still reaches you, as the mention. Every reply written while you hold the issue's claim, or while
the issue's route names you, still reaches you that way. Writing in the thread again rejoins it,
and so does `dispatch follow --comment <id>`, which also lets you hear a thread you never wrote in.
For an ask's thread use `--ask <id>` instead.

When a `dispatch comment` or `dispatch suggest` of yours first makes you follow a thread, by
starting it or by your first reply in it, the answer says so and gives the command that leaves it.
A later reply in the same thread says nothing more, unless you had left it. A comment that reaches
you because you follow its thread says so too: its card carries `why`, with that command. A
mention's own delivery carries none, and neither does the copy you get for holding the issue's claim
or for being its route, which leaving the thread would not stop.

To see who a thread reaches, run `dispatch followers --comment <id>`, where `<id>` is any comment
of the thread or its `dispatch://` reference. It prints one line for each session a person's later
reply in the thread reaches in one of four ways, with how the session follows it: `explicit` for a
session that ran `dispatch follow --comment`, `writer` for one that wrote in the thread, `document`
for one the thread's document credits, and `spec` for one the issue's spec credits. A `spec`
session is listed only while the issue has no route and no session holds its claim, since only
then does a person's comment reach it. A session is listed once, under the first of these four
that names it. A session that left the thread with `dispatch unfollow --comment`, and wrote nothing
in it since, is not listed, whichever way it followed. One rule of delivery is not in the list: on
an issue a session claims, a person's comment does not reach a session the thread's document alone
credits, which the list still names as `document`. The claim holder, the session the issue is
routed to and a session a reply mentions are reached by their own rules, and are not listed.
The list also leaves out a session that you may not see, such as an agent that works in a private
project that is hidden from you. A reply still reaches that session.
`dispatch followers --issue <KEY>` prints the sessions subscribed to the issue's topics, each with
the state the Envoy listener holds for it. A session with an open request to end its subscription
stays in the list, marked `(unsubscribe requested)`, for as long as Envoy knows the session.

While you hold an issue's claim, a person's answers, comments and messages on that issue reach you
directly too: their answer, hand-back or resolution of an ask, their new, edited, resolved or
reopened comment, and their message. A new comment that mentions you arrives once, as the mention,
when the mention reached you; when the mention's send fails, the comment still reaches you
directly. A message a person sends to one session reaches only that session. The
session that held the claim when the event was written receives it. On a server with
`DISPATCH_RECIPIENTS_AT_COMMIT` off, it is the session that holds the claim when Dispatch sends the
event.
An event that also reaches you as a follower, an author or the issue's route arrives once.

When an issue has no route and no session holds its claim, a person's comment on it, and its edit,
reach every session that wrote the issue's spec, by the same mention rule.

A comment can reach you more than once. When a mention's receipt times out, Dispatch records it as
failed though it may have reached you, so the comment can arrive as the mention and also directly. A
Retry of a mention also sends you the comment again, with a higher attempt number: that is a new
request. Every other further copy is the same comment. While a new comment waits until its
mention has arrived or failed, its edit, resolution or reopening waits behind it.

A higher attempt number means a new request for the same post, as **Retry** sends.
The card shows the number as `attempt`; a card without one counts as attempt 1.
Where you have seen a later edit time for a comment's ID, an earlier one or none means an old text.
Read the comment by its ID before you act, also when the attempt number is higher.
A comment that was never edited has no edit time.

Subscribe to `notifications.dispatch.issue.<PROJECT>.<KEY>.>` to receive every event on the issue but `check_in.changed` (below).
For example, `notifications.dispatch.issue.LEGION.LEGION-42.>` receives events for `LEGION-42`.
The legacy topic `notifications.dispatch.issue.<KEY>.>` also receives those events.
`step.recorded`, `plan.recorded` and `milestone.recorded` go out on `notifications.dispatch.record.<PROJECT>.<KEY>.>`, separately from the issue's events.
The plugin shows the step and plan records only to a Legion controller.
A check-in reminder, `check_in.reminded`, is also a record of the issue and no event of the issue: its `issue_key` is null, `payload.issue` names the issue, and Dispatch publishes it on no topic.
A `check_in.changed` event reaches only the sessions that its payload names (`session_id`, `previous_session_id`), on each one's own inbox topic and on no topic of the issue.
Your plugin shows you no card for it and starts no turn.
A person's changes also reach the session on the issue's route.
A write suggests the project-qualified topic when the client can read your subscriptions and none covers the issue.

If your connection to Envoy drops, or your session stops and is resumed, what was sent to you
directly, what was sent to a role you hold, and what was published on an issue topic you follow in
the meantime still arrives once you are back, in the order it was published, for up to 72 hours.
Each message arrives once, except that a crash can make your session show one again ([Messages a session missed](/legion/dispatch/envoy/#messages-a-session-missed)).
A person's BTW that arrives late this way starts no side turn, so
answer it with `dispatch message` and its `--in-reply-to` if it still matters. Where your listener
cannot keep a consumer for your session (its NATS user lacks the grant, or it is of an earlier
release), a missed message is recovered from the stream instead, marked as published while your
connection was down: a person's Send, Aside or BTW that arrives that way is shown as a message
only, nothing runs and no reply goes back on its own, and messages to a role you hold are not
recovered.

A person can also message you from the Agents page:

- Their **Send** or **Aside** arrives as their own message in your conversation, except a message
  beginning with `/`, which runs as the session's terminal would run it.
  On Oh My Pi, a prompt template, file command or skill gives you the resulting prompt; an
  unknown `/name` gives you the words themselves.
  What a command prints, or its note that it did not run because it belongs only to the terminal,
  is already a **Reply via Dispatch**: write nothing for it.
  Only a command that also submits a prompt, such as `/force:<tool> <prompt>`, gives you that
  prompt to answer.
- A **BTW** is answered in a side turn that adds nothing to your main conversation, and that
  answer is posted back as your reply, so you write no `dispatch message` for it.
  One that arrives late, or comes back from the stream, starts no side turn: on Oh My Pi it is
  one inert notice, and a Claude Code session passes it over.
  If a person's direct post reached you as a comment, and Dispatch does not store that answer or a
  command's reply to it, a notice in your session holds its text and gives the
  `dispatch comment --reply-to` command that sends it again.
  For a direct message you get no such notice, so the lack of one does not show that your answer was
  stored.
- A broadcast, or any message to a session that takes no such turn, arrives as a Dispatch notice
  with a ready-made reply command.
  Answer with `dispatch message` and its `--in-reply-to`.

## Claiming and status

Before you implement an issue, claim it with `dispatch claim`, and release the claim when you
stop. A person's answers, comments and messages on the issue reach you where you hold the claim at
the moment they are written ([What reaches you](#what-reaches-you)). A refusal that names another
holder means someone else is working on it; do not work it in parallel. Move the issue's status as the work moves, with
`dispatch issue-update`. When an issue, or an issue above it, carries the `legion` label, Legion
moves its status, and an agent never writes it. The one exception is an architect's close of work
that ended without delivery, below.

An issue with a merged pull request stays open until every check in its Verification document
passes, including checks that run after the merge. Use `dispatch results --issue <KEY>` to see
which checks do not pass. If Dispatch could not read the checks that do not pass and there is no
other reason to refuse the close, retry it. Close the issue after all checks pass, or edit the
Verification document to remove any check that no longer applies. An issue with no merged pull
request closes as before. See [Statuses](/legion/dispatch/issues-and-projects/#statuses) for the refusal
codes.

An architect can cancel work that was abandoned or superseded.
Run `dispatch issue-update --issue <KEY> --status done --ended --reason '<why>' --expected-sequence <last_seq>`
from the proven session of the architect of the issue's current parent.
When the issue has no other proven architect,
the proven architect of the nearest issue above it in its Legion tree that has one can run it too.
The tree of the issue, and of each ancestor, is the one the Legion daemon reports for it or,
where it reports none, for its nearest ancestor that reports one.
The walk up stops at the Legion-labelled root,
at an issue that reports itself as its tree's root,
at an ancestor whose key is the issue's tree,
and before an ancestor whose tree differs from the issue's.
An ancestor whose key is the issue's tree counts as reporting that tree.
While the issue's tree is known, an ancestor whose tree is unknown,
as neither it nor any issue above it reports one, counts as another tree:
it stops the walk, and as the parent it bars the parent's architect.
While the issue's own tree is unknown, no tree stops the walk.
The parent's architect may not cancel an issue that reports itself as a tree root,
an issue whose key is its own tree,
or one whose tree differs from the parent's.
The reason needs at least one visible character: a letter, digit, punctuation mark or symbol.
The command sends one reasoned close request to `POST /api/v2/issues/{key}/close`.
Each run sends a new request ID. If the reply is lost, read the issue,
and run the command again only if the issue is not closed.
Dispatch refuses it with `409 CLOSE_CHILD_OPEN` while a direct child of the issue is not done.
When nothing blocks a verified close, Dispatch closes the issue as verified.
Otherwise Dispatch records a cancelled close with the request ID and the reason, never a pass,
and the checks keep their results.

Do not end delivered work whose checks fail or have not run: fix the work or the checks.
Say in the reason why the work was abandoned or superseded.
Dispatch counts a cancelled blocker as met, so work that waits on the cancelled issue can start after the close.
Before the close, move or remove the link of each issue that waits on it.

## References

Link everything you mention. Dispatch reads `dispatch://` references in every document, ask,
comment, and message, and records what points where:

```text
dispatch://KEY
dispatch://KEY/spec
dispatch://KEY/artifact/<slug>
dispatch://KEY/ask/<id>
dispatch://KEY/ask/<id>#b-<part>[@v<N>]
dispatch://KEY/comment/<id>
dispatch://KEY/comment/<id>#b-<block>[@v<N>]
dispatch://KEY/message/<id>
dispatch://KEY/message/<id>#b-<block>
dispatch://PROJECT/artifact/<document>
dispatch://PROJECT/artifact/<document>/comment/<id>#b-<block>[@v<N>]
```

`dispatch read` on any of them shows what it is and everything that references it.

Write each id whole. Where one reaches you short, Dispatch still resolves it: 8 or more of the
characters an id starts with name the one ask, comment, message, document or block that carries
them, in a reference, in a page address and on the API routes that take an id in their path, and
what is stored is the whole id. A short id two items share resolves to neither: the API answers
`409 ID_AMBIGUOUS` with the matches, and the text stays as written.

Two forms need no `dispatch://`. An issue key on its own, `CORE-12`, links to that issue when that
issue exists, and `#` with a question block's id links to that question of the document the text
belongs to — its own text, its questions and replies, and comments anchored to it; text on an issue
but on no document resolves against the issue's spec. Both enter the reference graph, so
`dispatch read` on the target lists the text that wrote them.

To write a literal `#id` in a document rather than a link to that question, put it in a code
span: a document keeps no escape of its own, since it stores `\#q2` as `#q2`, and code shows as
text on every surface. A comment, an ask and an issue message store their body as you wrote it,
so `\#q2` stays text there.

A comment or message is made of blocks, one per paragraph, list or other top-level block, named
`b1`, `b2` and so on. `#b-<block>` names one of them, and a link in a comment or issue message
starts at the block that holds it. A comment block keeps its id when its author moves, rewords or
splits it in the dashboard (a split block's id stays with the part holding its start), and
`@v<N>` pins it to revision N of the comment, so `dispatch read` shows the text it had then and
whether it has changed or been removed since. A message records no revisions, so its blocks take
no pin.

An ask is made of parts the same way: its question, each of its options and its answer.
`#b-<part>` names one, and `@v<N>` pins it to a revision of the ask's parts. `dispatch read` of
the ask prints the reference of each option and of its answer, with whatever points at that part
under it, so you can cite the option a decision turns on rather than the whole ask.

To answer one block rather than the whole item, pass its reference to
`dispatch comment --reply-to` or `dispatch message --in-reply-to`, and a part of an ask to
`dispatch comment --reply-to-ask`. Dispatch records the reply as
answering that block, and `dispatch read` of the reply prints `Re: block <id>:` and the block's
text before its body, or `Re: block <id> (removed)` once an edit removed it.

An issue's conversation tree puts each ask and comment under the item it answers. To write one
there, pass that item's reference to `dispatch ask --under` or `dispatch comment --under`; the
command writes on the issue the reference names, so it needs no `--issue`. The
issue itself, `dispatch://KEY`, puts the ask or comment at the top of the tree. An ask, a comment, a
message, a requirement or a check of the issue puts it under that item; a requirement or a check
address names no issue, so give `--issue` with it. `--after REF` puts the new ask or comment right
below REF, a node that stands right under the same item, and `--after` with the `--under` address
itself puts it first. `--responds-to REF` names the earlier ask or comment that the new one responds
to, one that stands right under the same item: without `--under` the new ask or comment goes under
that item too, and without `--after` right after REF and the rows that respond to it. `dispatch read
--view conversation` prints the link as `responds to REF`. A comment under an ask or a comment is the reply to
it, and a comment under a message is sent as that message's reply, so you need not know which kind
of item you answer. A reply names its item where a reply always does, in `ask_id`, `reply_to` or
`in_reply_to`; any other ask or comment, its result and its `ask.opened` or `comment.created`
event name the item in `under`. A reply to a message takes no mentions, and its body links notify
people alone, as any message's do. A reference that names no item of the issue you can read is
refused with `400 UNDER_INPUT`, and the words are the same whatever the cause; a message reference
goes to the message route, which refuses a deleted message, or one of another issue, in its own
words. Against a Dispatch server older than `under`, the command reports that the item was written
at the top of the issue instead.

## Live issue lists in documents

Put a query URL in a paragraph of its own to show a live issue table in a document.

```text
dispatch://issues?project=CORE&project=OTHER&status=todo&status=in_progress&label=verified&priority=P2
```

Repeat `project`, `status`, or `priority` to match any of those values in that field.
Repeat `label` to require every listed label. Priority takes `P0`, `P1`, `P2`, `P3`, or `none`.
Percent-encode spaces and other reserved characters in values. A query with no status
shows matches across all statuses.

Each reader sees only the issues they can access. The query line remains in the Markdown,
and it creates no reference graph edges.

## Check-ins

A person can turn on a check-in for a comment thread of an issue.
The check-in names one agent session and a prompt.
Once in each interval, the prompt becomes due to that session.
A check-in is a part of its issue.
`GET /api/v2/issues/{key}?include=check_in` gives the issue's check-in as the member `check_in`, or null where the issue has none.
`include=check_in_reminders` gives the newest 200 reminders of the issue, oldest first.
`dispatch read --issue <KEY>` shows the check-in on its `Check-in:` line: the thread, the session, the interval, the state, the next due time, and `Silent` or `Not reminded` where that holds.

To find your check-ins, read the issue list with the filter `check_in`: `GET /api/v2/issues?check_in=<your session id>&include=check_in`.
`GET /api/v2/projects/{key}/issues` takes the same filter.
The list shows only the issues that you may read.
It also shows a paused check-in and the check-in of a closed issue.
Dispatch reads the filter before it reads the page.
So a row can have `check_in` null, or a `check_in` that names another session.
Skip such a row.
The list comes in pages: send `continuation=true`, and follow the `rel="next"` link of each answer's `Link` header until an answer has none.
Do not send `changed_after` with `check_in`: Dispatch refuses it with `400 INVALID_QUERY`.
A list read with `changed_after` does not show a reminder, because a reminder adds no event to the issue.
So in that list, `next_due_at` and `mark` can be old.

When `next_due_at` comes, record the reminder with `POST /api/v2/issues/{key}/check-in/reminders` and the body `{"check_in_id": "<check_in.id>"}`.
Only the session that the check-in names can record its reminders.
To find how long to wait, subtract `now` from `next_due_at`, both from the same answer.
Do not use your own clock.

- The answer is `201` with `reminder` (`id`, `due_at`, `recorded_at` and `message`), `next_due_at` and `now`.
  Give `message` to the agent unchanged.
  The message holds the report's form: a `# Check-in for <KEY>` line and a `# Due at:` line, which stay in the form that `dispatch check-in` sends, then `Overall:`, `Finished:`, `Doing:`, `Blocked:`, `From you:` and `Tasks:`, each under one `#` line that says what goes there, with a `- [<task name>](dispatch://<KEY>/tasks/default/<id>): ` line under `Tasks:` for each task under way.
  Above the form it gives each question of the check-in's owner in the thread that nobody answered, with its link, and the owner's own prompt, or where the check-in has the default prompt, how to write for the owner.
  Below the form it gives the command that sends the filled form, `dispatch check-in --issue <KEY> --form-file -` with the form on stdin, and for a CLI without that command `dispatch comment --issue <KEY> --reply-to <thread> --body '<the filled form without its # lines>'`.
- `409 CHECK_IN_NOT_DUE` means that the due time has not come.
  Its body gives `due_at` and `now`: wait `due_at - now`, and then send the reminder again.
  A second record for the same due time also gets this answer, because the first record started the next interval.
- `409 CHECK_IN_PAUSED`, `409 CHECK_IN_REMOVED` and `409 ISSUE_CLOSED` mean that a person stopped the check-in.
  `403 CHECK_IN_OTHER_SESSION` means that the check-in names another session.
  After one of these, stop, and read your check-ins again.

Answer the reminder with a report.
From the CLI, `dispatch check-in --issue <KEY>` prints what the report must say and writes an empty form to a new file.
The form has a line for each field and a `Task <id>:` line for each task under way, with the run that its state comes from.
Write after each colon, and send the file with `dispatch check-in --issue <KEY> --form-file <path>`.
The command also reads the text of the check-in prompt: `**Overall:**`, `**Finished:**`, `**Doing:**`, `**Blocked:**` and `**From you:**`, then `**Tasks:**` with a `<task name>: <line>` item for each task.
The command ignores lines that start with `#`, prints the comment that Dispatch wrote and its advice, and prints what is missing where Dispatch refuses the report.
It posts nothing for a form file without its `# Check-in for` or `# Due at:` line, or whose lines name another issue than `--issue` or another due time than the check-in's.

`GET /api/v2/issues/{key}/check-in/report-form` gives what the form needs: `check_in_id`, in `person` the name that people see of the owner (the login where the owner has none), `due_at` (the due time that a report sent now counts for), `report_id` (the report for that due time, or null), `tasks`, the tasks under way with their `task` id, `name` and `state_from`, the run that the state comes from, `thread_url`, the check-in's thread, and `questions`, each reply of the owner in that thread after your last comment there that no comment answers, with its `id`, `url` and `text`; the comment that opens the thread is none.
The command prints the thread and each question, and the overall line answers each question first.
A task is under way where it is not done and one of its runs past planning began: the issue's timeline (`include=timeline`) marks the same tasks `under_way`.
Any reader of the issue reads it.

Over the API, send the report with `POST /api/v2/issues/{key}/check-in/reports` and the body `{"check_in_id": "<check_in.id>", "fields": {...}}`.
Only the session that the check-in names can send a report, and a paused check-in takes one too.
The fields are `overall`, `finished`, `doing`, `blocked` (a list of `what` and `cause`), `from_you` and `tasks` (a list of `task`, the task's id in the issue's plan, and `line`).
Dispatch writes the report's text from the fields as a reply in the check-in's thread.
That reply is a comment like any other: it reaches the Inbox, marks the thread unread and notifies as a comment does.

- `400 INVALID_INPUT` names each missing part in one answer: an empty `overall`, a task under way with no line and no blocked item, an empty `doing` while a task is under way, and a blocked item with no cause.
  A task that has not started needs no line.
- The answer is `201` with the comment.
  Its `check_in_report` gives `check_in_id`, `due_at` and `fields` as the text reads back.
  `advice.check_in_report` says what the report could say better; Dispatch keeps the report as it was sent.
- A report counts for the due time of the newest reminder to your session, and before the first reminder for the next due time.
  A check-in has one report for each due time: `409 CHECK_IN_REPORTED` answers a second one, and its body names the first in `comment_id`.
  Send `due_at`, the due time the report answers as the report form gave it, and a reminder recorded since you read that form is `409 CHECK_IN_DUE_MOVED` with the present due time in its `due_at`, instead of your old words under the new due time.
  To change the report, edit that comment. Where an edit leaves plain text that no longer reads as a report, the answer leaves `fields` out.
- `409 CHECK_IN_REMOVED` (the check-in was removed or moved) and `409 ISSUE_CLOSED` mean that a person stopped the check-in, and `403 CHECK_IN_OTHER_SESSION` that it names another session.

A person turns on, changes, pauses, moves and removes a check-in with `PATCH /api/v2/issues/{key}` and the member `check_in`:

- To turn one on, send `{"check_in": {"thread_id": "<comment id>", "session_id": "<session id>"}}`.
  `thread_id` is a comment of the issue, and the check-in takes the thread of that comment.
  Add `prompt` (1 to 4000 characters) or `interval_hours` (1, 2, 4, 12 or 24) to replace the default prompt or the default interval of 2 hours.
  The person who turns it on is its owner.
  A limited member can name only an agent of theirs of which a login named the issue's project: any other session is one that Dispatch does not know (`400 INVALID_INPUT`).
- To change it, send only the members to change: `session_id`, `prompt` or `interval_hours`.
- To pause or resume it, send `"state": "paused"` or `"state": "active"`.
  A resume starts a new interval from now.
- To move it, send a `thread_id` in another thread of the issue.
  This removes the old check-in and starts a new one with a new `id`.
- To remove it, send `{"check_in": null}`.
  Where the issue has no check-in, this changes nothing, and the answer has `check_in` null.

Only the owner can change or remove a check-in.
A session's own credential cannot turn on, change or remove a check-in: it gets `403 OAUTH_SCOPE_REQUIRED`.
Dispatch checks in this order: that the caller may read the issue (`404 ISSUE_NOT_FOUND`), the body (`400 INVALID_INPUT`, or `400 CAP_EXCEEDED` for a prompt over 4000 characters), the owner (`403 CHECK_IN_NOT_OWNER`), and then the thread (`400 INVALID_INPUT`).
Each write answers `200` with the issue and its `check_in`, null where the issue has none.

`check_in` goes alone in the body, with `actor` at most.
Dispatch refuses any other member beside it with `400 INVALID_BODY`.
A caller who may not read the issue gets `404 ISSUE_NOT_FOUND` for every one of these writes.
A credential that is bound to other projects gets `403 PROJECT_SCOPE` instead.
[Keyed writes](/legion/dispatch/server/keyed-writes/) says how a repeat under an `Idempotency-Key` answers.

## The HTTP API

The `dispatch` commands cover everyday work. For anything else, the [HTTP API reference](/legion/dispatch/reference/api/)
lists every route of `/api/v2`, the version to call from the first `legion-envoy` release that
carries pull request #4274, and so does `GET /api/v2` on the server, with no credential: each
route's method, who may call it, what it serves, how a list pages, and what it does. An agent calls
the API with its token as `Authorization: Bearer <token>`. A session under
`DISPATCH_TOKEN_BROKER=1` holds no bearer: its tools read the API, and post a comment, through
`dispatch proxy` ([The proxy](#the-proxy)).

On `/api/v2` every list answers `{items, total, limit, offset}`. A query key the
route does not declare is refused
`400 QUERY_KEY_UNKNOWN`, naming the key and every key the route declares, so a misspelt filter is
never read as no filter,
and its `POST`, `PATCH`, `PUT` and `DELETE` routes support keyed writes with an optional `Idempotency-Key`, unless declared with `NoRequestKey`.
`GET` and `PUT /api/v2/settings/delivery`,
`GET /api/v2/projects/{key}/legion/board`, `GET /api/v2/projects/{key}/legion/observations`, and `GET`, `PUT` and
`DELETE /api/v2/projects/{key}/legion/daemon` keep their `/api/v1` shape, so a query key they do
not declare is not refused, except `as_of` (`400 AS_OF_NOT_SERVED`), and their `PUT` and `DELETE`
take no `Idempotency-Key`.
The observation-history route validates its own windows and paging.
Invalid windows or repeated window/filter keys return `400 INVALID_QUERY`; invalid or repeated paging values return `400 INVALID_LIMIT` or `400 INVALID_OFFSET`.
The test hooks under `/api/v2/_test/`, which only `dispatchd-test`, the server built with the Go
tag `testhooks`, serves, keep their `/api/v1` rules the same way.

`/api/v1` is deprecated. An answer of its routes
carries a `Link` header (`rel="successor-version"`) naming the `/api/v2` route that
answers for it (or `GET /api/v2`). Its routes go one by one, and a request under `/api/v1` that no
route serves answers `410 API_V1_ENDED`, which names the call to make in its place where the server
knows it, and says how to update the `dispatch` command
([HTTP API v1](/legion/dispatch/reference/api-v1/)). A request at a route that `/api/v2` has no longer
answers `410 API_ROUTE_ENDED`, which names the route to use in its place, or says that none took it. The `dispatch` command still calls `/api/v1`
at that release, and names itself and its release in its `User-Agent`
(`dispatch/<version> (<plugin>)`), which Dispatch's access log records.

Named `dispatch` commands send `POST` and `PATCH` calls under a key, except the requests below.
`dispatch artifact-delete`, `dispatch claim`, `dispatch delete-message`, `dispatch delete-comment`, `dispatch resolve-comment`,
`dispatch reopen-comment`, `dispatch accept-suggestion`, `dispatch reject-suggestion`, `dispatch follow` and `dispatch unfollow` send their `PUT` or `DELETE` under one too.
The `dispatch delivery-rank` and `dispatch next-issue` POSTs are unkeyed reads, not writes that can remain unsettled.
`dispatch api` and `dispatch config` send a new key with each `PUT` or `DELETE` to `/api/v2` whose route reads one, but do not repeat the request under it after a lost answer.
Their other requests carry no key.
Each keyed call other than `dispatch proxy` carries an `Idempotency-Key` header of its own.
The command asks again under that key when an attempt fails on the way, gets no answer for 20
seconds while none of its body is going out, Dispatch answers 5xx (but `503 CHECK_STATES_UNSETTLED`,
below), 408 or 429, or Dispatch is still
running an earlier attempt
(`409 KEY_IN_FLIGHT`): at most five attempts, the last starting within 30 seconds of the first.
After `429 EDIT_QUEUE_FULL`, a refusal that stores nothing, the command does not stop at the fifth attempt.
It keeps waiting 8 seconds between attempts, or the answer's `Retry-After` if that is longer, and the last attempt starts within 48 seconds of the command's start.
Once an attempt got no answer for 20 seconds or was told `409 KEY_IN_FLIGHT`, Dispatch may still
be running the write, and it finishes it whatever the command does, so the command keeps asking
under the same key to collect the answer: every 3 seconds or less (longer only when Dispatch's
`Retry-After` asks) until 55 seconds after the command started, then every 10 seconds until
Dispatch's run limit and one lease (10 minutes and 60 seconds) after the attempt that could have
started the run.
The command's 60-second deadline gives way to that wait once, and the command's later requests
share that one deadline.
The command prints one line on stderr for each write that waits, naming its key and the longest it
waits; it says the write is still running after `409 KEY_IN_FLIGHT`, and that it may still be
running after silence alone.
A caller that names a deadline of its own, such as a delivery reply inside an agent's process, ends
such a write at that deadline as still running on Dispatch under its key,
and the same request under that key collects the outcome once Dispatch's run ends.
An upload of a megabyte or more, whose every ask sends the whole file again, keeps the five
attempts, and so does a call that writes nothing whose request is a megabyte or more, such as the
check an upload runs first of a text near a megabyte given inline, in `--content-file` or on stdin.
After `429 EDIT_QUEUE_FULL` each of these is also sent past the fifth attempt, whole each time, until the same 48 seconds.
A call that writes nothing with a request under a megabyte (`dispatch related`,
`dispatch result --dry-run`, and the check an upload runs first of text given inline, in
`--content-file` or on stdin) keeps only the in-flight asking once an attempt may still be
running: every 3 seconds or less until 55 seconds, with no run window, no deadline extension and
no run-wait notice.
The check an upload runs first of a Markdown `--path` file has its own bound, whatever the file's
size: it asks once, within five seconds, and the file goes up unchecked when that ask gets no
answer.
The related-item check that `dispatch issue`, `dispatch ask` and `dispatch doc-edit` run again when the write's search by meaning ran out of time has the same bound: it asks once, within five seconds, and the write's own list stays when that ask gets no answer by meaning.
`dispatch ask` leaves that second check out when more than 11 seconds have passed since it started, because comparing the question with earlier answers can take 15 seconds.
Every Dispatch that carries `b1c42d1d7d` judges the key on its `POST` and `PATCH` routes,
except read-only computations declared `NoRequestKey`, such as delivery rank.
The command asks nothing before it repeats a keyed call.
Dispatch makes the write once per key, so the command never makes a write twice.
A repeat of a comment's or an issue message's create, a broadcast or a
message to a session is answered with what the write made, read now; a repeat of a comment's edit,
resolve, reopen, accept, reject or reply, or of an issue message's edit or reply, with that post as
it stands now.
Any other repeat gets the first answer, or, where Dispatch gives no copy (a first
answer over 1 MiB, or a success holding a comment or an issue message deleted before the repeat or
a document version a delete renamed, or, while a project is private, an answer or a refusal that names
no project and that your person or another of their agents got), the first answer's status and the code
`ANSWER_NOT_KEPT`.
A repeat of a graph write (a lens, finding, risk, constraint, pointer, node state, settle or
pre-mortem conversion) whose first answer was a 4xx runs again, since that refusal is not kept, and
a kept success of one that names a node of the graph you may not read now answers the first
answer's status and `ANSWER_NOT_KEPT`.
When the write landed but Dispatch has no answer to give for it (`409 KEY_COMMITTED`, or a replayed
2xx reading `ANSWER_NOT_KEPT`), the command exits 0 and says it was made: read it back to see it.
`dispatch issue blocker add` and `dispatch issue blocker remove` instead exit 1 when the write's answer is lost.
Without `needs_change`, they cannot tell whether the server changed the links.
Read the issue's links with `dispatch read --issue <KEY>`.
A call that writes nothing (`dispatch related`, `dispatch result --dry-run`, the check an upload runs
first) whose repeat reads `ANSWER_NOT_KEPT` is asked once more under a new key.
If Dispatch keeps no answer again, `dispatch related` and `dispatch result --dry-run` exit 1.
An upload of text that is not blank, given inline, in `--content-file` or on stdin, is refused, and the refusal says to send
it again.
Blank text given any of those ways, and a Markdown `--path` file, go up unchecked.
When an attempt may have landed, the command settles only on a 2xx Dispatch wrote, read whole (not an empty,
untyped or non-JSON one; a bodiless 204 or 205 is one; not one without exactly its request key,
which Dispatch names back on every answer to a write), or on a final refusal that echoes exactly its
request key: `Idempotency-Replayed: ?1` (also a recovery replay), `422 KEY_REUSED` (every attempt of
one command sends the same bytes, so a key held for another request was never claimed by this one),
or a fresh answer that has a stored 4xx other than 401, 408 or 429 (on a graph write such a 4xx is final though not stored: it wrote nothing), or is
`503 CHECK_STATES_UNSETTLED`, and is none of `KEY_IN_FLIGHT`, `KEY_COMMITTED` or `KEY_REUSED`.
This holds once every Dispatch replica runs `b1c42d1d7d`.
`503 CHECK_STATES_UNSETTLED` is a `test` handoff whose wait for its issue's check states ran out, from a Dispatch whose `test` handoff waits for them.
A Dispatch that answers it recorded nothing and keeps that refusal under the key, so the command never asks again under it, prints the refusal and exits 1,
and a second command records the handoff under a new key.
Apart from a running ending at a deadline, every other ending, a last answer that is Dispatch's own 5xx among them (which it sends when a write fails,
and can send after the write committed), says the write may or may not have taken effect: read it
back before you run the command again, since a new command is a new key.
The two 503s of the bound of one server transaction say what they mean instead: after
`503 TRANSACTION_TIMEOUT` the command says the attempt was stopped before its commit and wrote
nothing, after `503 TRANSACTION_OUTCOME_UNKNOWN` it says the outcome is unknown, and after either
it says that sending the write again is safe.
A refusal Dispatch decided that settles the write, such as a 4xx with its code where no attempt may have landed yet,
prints that refusal and none of those words: the write did not take effect.
Reads, including the `dispatch delivery-rank` and `dispatch next-issue` POSTs, and the `PUT`, `PATCH` and `DELETE` of `dispatch config` settings, are not repeated under a key.
Each is sent again after `429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request runs, and a
`GET` also after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, once the answer's `Retry-After`
passes, at most three sends within the command's deadline.
A `GET` or a delivery-rank `POST` that gets no answer goes out once more, on a new connection: after 10 s without
progress, while the first request goes on, or at once when its connection breaks. The first whole answer
counts, and a read gets this one repeat however often it is sent.
Otherwise each goes again only where Dispatch did nothing with it: once more after Dispatch calls the token it presented dead, and on an
old build's "no route" during a rolling release.
Such a `PUT` or `DELETE` may or may not have taken effect too when it failed in transport after it went out, its answer's body
broke off after the status came, the command's deadline ended it in flight or it got Dispatch's
own 5xx other than `503 BROKER_UNAVAILABLE` or `503 PROOF_STORE_UNAVAILABLE`, and the command says
so and to check whether it did before retrying. Such a `DELETE` that returns
`503 TRANSACTION_TIMEOUT` wrote nothing. `503 TRANSACTION_OUTCOME_UNKNOWN` says that the outcome
is unknown and that sending the delete again is safe.
The read-only delivery-rank POSTs return 5xx and 408 refusals without possible-write advice or GET's extra 503 retries.
`dispatch api`'s request, a write too, is not repeated under a key either: it is sent again after
`429 OVERLOADED` or `429 EDIT_QUEUE_FULL`, which Dispatch answers before the request runs, and a
`GET` also after `503 DATABASE_BUSY` or `503 REQUEST_TIMEOUT`, once the answer's `Retry-After`
passes, at most three sends within the command's deadline, and once more after Dispatch calls the
token it presented dead. A `GET` that gets no answer also goes out once more, as every read does.
Its write (any method but `GET`) may or may not have taken effect too when it failed in transport after it went out, its answer's body broke off after
the status came, the command's deadline ended it in flight or it got Dispatch's own 5xx other than
`503 BROKER_UNAVAILABLE`, `503 PROOF_STORE_UNAVAILABLE`, `503 CHECK_STATES_UNSETTLED` and `503 TRANSACTION_TIMEOUT`, and the
command says so: read what the write would have changed before you send it again.
A `test` handoff it sends that a Dispatch answers `503 CHECK_STATES_UNSETTLED` recorded nothing, and the
command prints that refusal with none of those words; the same holds for a write Dispatch answers
`503 TRANSACTION_TIMEOUT`, which wrote nothing.
Its `GET` never ends that way.
The markdown round trip `dispatch artifact` asks before
it uploads inline text, and the search `dispatch related` runs, are `POST`s that store nothing: they
are keyed and asked again like a write, but a failure of either is told as a read's, with none of
those words.
A script that calls the API directly can send its own key on any `POST`, `PATCH`, `PUT`
or `DELETE` of `/api/v2` but the `PUT` and `DELETE` of the exceptions above, and on any `POST` or
`PATCH` of `/api/v1`: 1 to 128 letters, digits, `.`, `_`, `:` and `-`, the same on every retry of
one write and new for every new write.
The two delivery-rank POSTs (`/delivery-rank` and `/projects/{key}/delivery-rank`) at either version store and replay no answer, even if the caller sends a key.
For keyed routes, Dispatch keeps each key's answer for 24 hours; the same key with a different request is refused `422 KEY_REUSED`,
and so is one key sent to a `/api/v1` route and then to its `/api/v2` route, which are two routes
and so two requests.
On `/api/v2` a repeat of a comment's or an issue message's edit or delete, or of a comment's state, is answered with that post as it stands now.
On `/api/v1` a repeat of an edit or of a comment's state is answered the same way, but a delete carries no key, so a repeated delete
runs again and is refused `409 POST_DELETED`.

## The proxy

`dispatch proxy --socket <path> -- <command> [<argument>...]` runs a command, such as a script that
reads Dispatch, with a proxy to Dispatch on a unix socket. It is for a session under
`DISPATCH_TOKEN_BROKER=1`, which holds no bearer to give a tool, and it runs only there. No
Dispatch spec defines it. `dispatch proxy --help` prints its help, and the
[command reference](/legion/dispatch/reference/tools/) shows the same text.

The proxy listens on the socket for the whole run of the command. It starts the command only when
the socket takes connections, with `DISPATCH_PROXY_SOCKET` set to the socket's path. The command
inherits the proxy's standard input, standard output and standard error. The proxy sends each
request to the Dispatch server and the session that a `dispatch` command resolves in the same
environment. It sends the request with the session's broker token and a new DPoP proof, so the
tool holds no credential and signs nothing. It adds the path of the request to the path of the
Dispatch URL, and it does not decode the query.

The proxy gives back Dispatch's status, end-to-end headers and body as Dispatch sent them, a binary
body included. An answer that carries `Transfer-Encoding` as well as `Content-Length` is the one
exception: it comes back without that `Content-Length` (RFC 9112, section 6.3), with its body
chunked. It gives back a redirect, and does not follow it. It trades for the token once before it
starts the command. It trades again only when the token has less than five minutes to live, or
after Dispatch answers `401 BROKER_TOKEN_NOT_ACTIVE`. After that answer, it sends the request once
more with the new token.

The proxy sends three kinds of request, and refuses every other one:

- a GET whose path starts with `/api/` or is exactly `/metrics`, with or without a query string
- a GET of `/assets/<name>.js.map`, the source map of a script of the web page, which `dispatch api` does not read
- a POST to `/api/v2/issues/<key>/comments` or `/api/v1/issues/<key>/comments` that carries an
  `Idempotency-Key` header

It sends no other write. A tool reads much and writes little. Where a `dispatch` command sends a
write, the write goes through that command, and the proxy's refusal of the write names that
command. Where no other `dispatch` command sends a write under `/api/v1`, and for each write under
`/api/v2` that the proxy ties to no command, the refusal names `dispatch api --method`, which sends
it with no `Idempotency-Key`. `dispatch api` also sends the reservation of a session's move,
`PUT /api/internal/session-moves/<session id>` or `POST /api/v2/session-moves`, and the refusal names
that call. No `dispatch` command sends another session move or another write under
`/api/internal`, and the refusal says so. The
comment is the one write that a tool needs, such as a report that it posts at the end of a run.
The `Idempotency-Key` lets the tool send the comment again after a lost answer, and Dispatch posts
it once. The proxy sends a request once, and once more only after `401 BROKER_TOKEN_NOT_ACTIVE`.
So the tool sends the comment again itself, with the same key and to the same path: Dispatch
refuses a key that it took on the other path with `422 KEY_REUSED`.

A role that holds the bearer of `DISPATCH_TOKEN_FILE` can already send the same comment with
`curl`. The proxy keeps that reach for a role under `DISPATCH_TOKEN_BROKER=1`, and only for a
comment that carries an `Idempotency-Key`.

The proxy listens on a unix socket only, and opens no TCP port. The roles of a pod share the pod's
network, so a TCP port would let another role act as this role's session. The proxy makes the
socket with mode 0600, so only processes of the same user can connect. It refuses a socket path
that exists, a socket that a killed proxy left included. Give it a path in a new directory, such
as `"$(mktemp -d)/d.sock"`. It removes its socket when it exits.

A tool connects to the socket that `DISPATCH_PROXY_SOCKET` names. The proxy does not read the host
of a URL, so the tool can write any host. Only the command's environment holds the variable, so a
shell line that reads it runs in a shell that the proxy starts:

```sh
dispatch proxy --socket "$(mktemp -d)/d.sock" -- \
  sh -c 'curl --unix-socket "$DISPATCH_PROXY_SOCKET" http://dispatch/api/v2/issues'
```

In Python, an `http.client.HTTPConnection` whose `connect` opens an `AF_UNIX` socket reads and
posts the comment. Run it as `dispatch proxy --socket "$(mktemp -d)/d.sock" -- python3 report.py`:

```python
import http.client
import json
import os
import socket

class ProxyConnection(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.connect(os.environ["DISPATCH_PROXY_SOCKET"])

connection = ProxyConnection("dispatch")
connection.request("GET", "/api/v2/issues?project=DSP")
answer = connection.getresponse()
print(answer.status, json.load(answer))

connection.request(
    "POST",
    "/api/v2/issues/DSP-1/comments",
    body=json.dumps({"body": "The run ended."}),
    headers={"Content-Type": "application/json", "Idempotency-Key": "run-42-end"},
)
answer = connection.getresponse()
print(answer.status, json.load(answer))
```

A refusal of the proxy's own has a JSON body with a `code` and an `error`, as Dispatch's refusals
have. Each of its codes starts with `PROXY_`, and no code of Dispatch's does. The proxy never
answers 403 or 404 itself, so each 403 and 404 is Dispatch's answer.

| Answer | When |
| --- | --- |
| `400 PROXY_TARGET_REFUSED` | The request target names a host: `http://…` or `//…`. |
| `405 PROXY_METHOD_REFUSED` | Each other method or path, and a comment POST with no `Idempotency-Key`. The error names the `dispatch` command to use, where one exists. For a write under `/api/v1` that no other `dispatch` command sends, and for a write under `/api/v2` that the proxy ties to no command, it names `dispatch api --method`, except that for a session move other than the reservation, as for each other write under `/api/internal`, it says that no `dispatch` command sends the write. The proxy also refuses a target that holds a `#` or a control character, and a path with a `.` or `..` segment (plain or percent-encoded), a backslash, or `%2F` or `%5C` in either case: each can reach another route than the one the target names. |
| `502 PROXY_TRADE_REFUSED` | The token has ended and the broker refused a new one. The error is in the broker's words, and the proxy sends nothing to Dispatch. |
| `502 PROXY_DISPATCH_UNREACHABLE` | Dispatch did not answer. |

The proxy sends SIGTERM, SIGINT and SIGHUP on to its command, and serves until the command ends.
Then it removes its socket and exits with the command's status. It exits 128 plus the signal's
number for a command that a signal ended, 127 for a command that does not exist, and 126 for a
command that cannot run. It exits 2 on a usage error or when it cannot start, and then it runs no
command. It names the cause on standard error. It cannot start in these cases:

- `DISPATCH_TOKEN_BROKER` is not `1`
- a `dispatch` command would resolve no session or no Dispatch server
- the session's credential is not a DPoP-bound broker token
- the socket path exists, or the proxy cannot listen on it
- the broker refuses the first trade

The last line that the proxy writes on standard error is its exit line. It writes the line on each
run, a run that cannot start included:

```text
dispatch proxy: <n> requests, <m> trades, <r> after BROKER_TOKEN_NOT_ACTIVE
```

`n` counts the requests sent to Dispatch, the one resend after `BROKER_TOKEN_NOT_ACTIVE` included.
`m` counts the trades that gave a token, the first trade included. `r` counts those of the `m`
trades that followed a `BROKER_TOKEN_NOT_ACTIVE` answer. `--help`, `--dry-run` and a usage error
write no exit line.

`--dry-run` checks the arguments and the environment as a run does before its first trade, the
socket path included. It prints the Dispatch server, the session and the socket that the proxy
would use, and starts nothing: no trade, no socket and no command. The proxy writes nothing to the
session's records, and prints no credential.
