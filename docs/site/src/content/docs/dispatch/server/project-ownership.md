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

The session content rule (`access.SessionContentClause`) reads the person a session acts for (`session_owners`).
Each request under a broker-issued token ties its session to the token's person before the request does anything else (`api`'s `recordSessionToken`, `access.TieSession`), a read and a refused request as much as a write.
A token that names a service and no person ties its session to nobody.
Neither does a results token: its entry takes the runs of every ref its `RefPattern` matches, so the person the entry names is not the one whose code the run executes.
A token of another entry that fixes one session for every token it mints, a Kubernetes account's, a GitHub workflow's or a Google machine's, acts for the person it names and ties its session to that person.
Each process remembers, for the 4096 sessions it saw last, the person it tied each to, so a session's later requests with the same person send no write; another person, or a session the memory dropped, costs the next request the write again.
A write that fails answers the request 500.
A tie any process writes is announced on `dispatch_session_access_changed`, and each process then forgets every session it remembers, as it does when its notice connection reconnects, so the next proof of each session ties it again.
The broker gives a session's name to another person once its holder has let it go, so a session can be tied to two persons in turn.
A new proof writes a row if its person is absent from the session's newest rows, or shares their time with another person.
The person rule (`refuseSessionOfAnotherPerson`) refuses everyone while the newest time names different persons, and otherwise every person but the one it names; the session content rule reads every row.
Migration `20261227200614_session_owners_from_graph` tied each session the graph had recorded as proved (its `alias_of` tuple to a person) to its person, dated at its newest such tuple; a newer graph proof by a previous owner makes that owner the session's newest row again.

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

