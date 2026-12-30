---
title: Giving a project to another owner
---
### Giving a project to another owner

Every project has one owner, a full member recorded in `projects.owner`.
Changing its owner does not change its public or private visibility.
An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

It reads `DATABASE_URL`, as each subcommand that opens the database does (the setting's row in the [configuration reference](/legion/dispatch/reference/configuration/) names each one), and makes the change in one transaction that appends `project.access_changed` with change `owner`, written by the actor `{"kind": "system", "id": "envoy-dispatch project-owner"}` (`access.SetOwner`).
Who owned the project before, and whether that person is still a member, makes no difference.
It exits 0 once the change commits;
2 for a key no project holds, for an email that is not a full member's (a restricted member, or a login nobody has signed in with), and for arguments that are not exactly a key and an email, writing nothing;
and 1 when the database cannot be opened or written.
No write clears an owner: an update that would is refused with `check_violation` (`23514`, the trigger `projects_owner_kept`), and so is an owner that is empty or not lowercase (the column's check).
Giving a project to the person who owns it already writes nothing, and the command says so.

Migration `20261116015736_project_access` gives each project its default assignee as owner where that person has signed in.
An insert that names no owner, every project create included, takes its default assignee as owner (`projects_owner_from_default`).
A project whose default assignee had never signed in when the migration ran keeps no owner.
Before deployment, give each such project a default assignee who has signed in with `PUT /api/v1/projects/{key}/default-assignee`.
This query lists them:

```sql
select key, default_assignee from projects p
where not exists (select 1 from people where email = p.default_assignee);
```

Should a project still have no owner at boot, the boot refuses to serve while any project has none, naming each one by its key, and both repairs, and no person's email, since it writes the refusal to its log (`projectowners.EnsureProjectOwners`, run at boot, before the server serves):
set `DISPATCH_PROJECT_OWNER_FALLBACK` to the lowercase email of a full member who has signed in, and the next boot makes that person the owner of every such project, each grant recorded as the command's is (`project.access_changed`, written by the actor `{"kind": "system", "id": "DISPATCH_PROJECT_OWNER_FALLBACK"}`);
or give each one an owner with the command above.

### The person a session acts for

Dispatch records the person a session acts for in `session_owners`, to address deliveries.
That record lets nobody see the session.
Each request under a broker-issued token ties its session to the token's person before the request does anything else (`api`'s `recordSessionToken`, `access.TieSession`), a read and a refused request as much as a write.
A token that names a service and no person ties its session to nobody.
Neither does a results token: its entry takes the runs of every ref its `RefPattern` matches, so the person the entry names is not the one whose code the run executes.
A token of another entry that fixes one session for every token it mints, a Kubernetes account's, a GitHub workflow's or a Google machine's, acts for the person it names and ties its session to that person.
Each process remembers, for the 4096 sessions it saw last, the person it tied each to, so a session's later requests with the same person send no write; another person, or a session the memory dropped, costs the next request the write again.
While every project is public and no member is restricted, a request that waits 200 ms for a lock on that record goes on without it.
The process then remembers no tie, so a later request tries again.
Otherwise, and while Dispatch cannot read whether that is so, the request waits longer, and past the bound of one server transaction it answers `503 TRANSACTION_TIMEOUT` and can be sent again.
Any other failure of the write answers the request 500.

Who may see a session is read from its row in `agent_sessions`, which Dispatch writes when a credential first uses the session.
The session takes the project of the first credential held to one project that uses it, and keeps that project.
Whoever sees the project sees the session (`access.SessionClause`).
A session with no project is seen by every full member, by the session itself, and by the one person that its complete history names.
Its transcript is read only by a person who sees that project and every other project that a credential used with the session could read (`access.SessionContentClause`).

### A session that only an edge listener has reported

An edge listener stands at a public address, and whoever breaks into it can report any session with any credential.
So its report of a session that Dispatch does not know hides the session in the project it names, and marks the session's row in `agent_sessions` (`placed_by_edge`).
The mark ends with the first use that a broker's credential proves and that no edge listener reports: the session's own request to Dispatch, or its registration at a listener in the cluster.
Until then nobody reads the session's conversation while a project is private.
While a project is private or a person is a limited member, a message, a mention or a broadcast to the session answers a person who sees it `503 ENVOY_UNAVAILABLE`.

A session that never gets a broker's credential keeps the mark, and an operator can end it.
Each refused write leaves a log line, `dispatch: could not read a receiving registration before a write`, whose `session` is the session's id and whose `error` is `only an edge listener has reported this session, and no broker credential has proven it yet`.

First check that the session is real.
`GET /v1/sessions` at a listener in the cluster lists each registered session with its `machine_id`, `host` and `dir`.
Ask the person who runs the agent on that machine whether the session is theirs.
Leave the mark on a session that the list lacks or that nobody knows, since the edge listener can have made it up.

Then run this one statement as the login that owns the tables, with the session's id in place of `<session id>`:

```sql
update public.agent_sessions set project_key = null, placed_by_edge = false,
  session_use_times = case when seen_before then session_use_times else coalesce(session_use_times, '{}') end
where id = '<session id>' and placed_by_edge;
```

`UPDATE 1` says that the mark and the project are gone.
`UPDATE 0` says that the session has no mark, and nothing changed.
The rows that copy the session's project follow in the same transaction, or within seconds for a session that more than 200 graph facts name.
The edge listener's reports are the whole history of a session without `seen_before`, so the statement also says that its uses are known, and what it writes or gets waits no longer for them.

The session then belongs to no project, so every full member sees its name and can write to it.
`target_project_keys` keeps the projects that the edge listener reported, so only a full member who sees each of them reads the title and the conversation.
A limited member sees none of it.
A broker's credential that is held to one project still gives the session that project later, and another report of an edge listener does not bring the mark back.

### The records of a project's issues, for a reader outside Dispatch

A reader outside Dispatch that derives each issue's timeline itself takes every record that timeline is derived from in one bulk read, which an operator runs with the database credential alone:

```sh
envoy-dispatch issue-records [--project <KEY>]... [--since <RFC 3339 time>] > records.jsonl
```

Each line is one JSON object whose `record` member names what it holds (`issuerecords.Write`):

- `project`: the project's `key` and its `visibility`, `public` or `private`, which the reader carries with each row it derives, so a private project's rows stay private there.

- `event`: one event of an issue, with the members `GET /api/v1/issues/{key}/events` answers it with, its `actor` as the event log stores it, and its `payload` as stored but for the marks every read of the log puts on an event of an edited or deleted comment or issue message (`refs.MarkEventPayload`): a deleted post's own events carry none of its words, and an edited post's carry the time of its last edit as `edited_at`.
  An event of an ask, of a type `asof.AskStateTypes` names, keeps its payload as the write stored it, so the fields the events route derives at read time from the ask as it stands (`attachAskEventFields`) may or may not be there, and an `ask.answered`'s `null` or absent `selected` in its `answer` or `previous_answer`, which that route answers as `[]`, is printed as stored.

- `handoff`: one hand-off of an issue, with every column of its row (`issuerecords.Handoff`): its `id`, which the issue's `handoff.recorded` event names as `handoff_id`, its `check_states_serial` and `step_session` only where the row holds them, as every hand-off read of the API carries them (`step_session` is the session of the step that a hand-off the Legion daemon wrote as itself reports), and its `body` as stored, where the reader finds what the stage waits for.

- `step`: one run of a Legion step of an issue, as `GET /api/v1/issues/{key}/steps` answers each run (`workflowstore.StepRead.Record`).

The projects come first, by key, then each issue's events by `seq`, issue by issue in key order, then each issue's hand-offs by phase and version, then each issue's runs in the order they ran.
Each `--project` names one project whose issues it reads; with none, it reads every public project, so a private project's issues are read only for an operator who names its key.
`--since` keeps the issues updated at or after that time, and those given a hand-off, or a write of a run of a step (a start, an end, a rating, an experiment or commits), at or after it, whatever time the write states, since a run's write appends no event of the issue (its `step.recorded` is a row of `events` that no issue owns) and so moves no issue's `updated_at` (`workflowstore.StepWrittenSince`); each issue it keeps comes with all its events, hand-offs and runs.
It reads the database `DATABASE_URL` names in one read-only transaction that sees one snapshot (`issuerecords.Write`), and writes nothing.
The same records print the same bytes, so a reader that keys events by issue and `seq`, hand-offs by `id` and runs by `id` stores no record twice from a second run.

It prints records, not rows derived from them: the reader derives what it shows, so one derivation, the reader's, holds what a stage of an issue is, and Dispatch holds none that could drift from it.
It exits 0 once every line is written, with a count of each record on stderr;
2 for a key no project holds and for a usage error, writing nothing;
and 1 when `DATABASE_URL` is unset or the database cannot be opened or read (`issueRecords`, `cmd/dispatch/issue_records.go`).

