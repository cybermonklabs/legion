---
title: Giving a project to another owner
---
### Giving a project to another owner

An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

Keep the ownerless-project refusal free of people's emails because the release pass writes it to the log.
To repair a project with no owner, use this command or set `DISPATCH_PROJECT_OWNER_FALLBACK` to a full member's lowercase email before running `envoy-dispatch migrate`.

### Switching a project's visibility by SQL

A hand-written `UPDATE` of `projects.visibility` also raises the delivery-rank revision of the switched project and of each project whose order counts its issues while it is public.
Run it at READ COMMITTED: at any other isolation the database refuses it with SQLSTATE `55000` and stores nothing, because a fixed snapshot can miss a link that another write committed while the switch waited.
Switch one project in a transaction, or several with one `UPDATE`.
A switch can meet a deadlock with another write, which can be a request to Dispatch, and PostgreSQL then rolls back one of the two transactions whole with SQLSTATE `40P01`.
One `UPDATE` alone can meet it beside a write of the same project, and a transaction that goes on after a switch can meet it beside more writes.
A refused switch stored nothing, so run it again.
An `UPDATE` alone cannot make a project public, because [Dispatch makes it private again](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#restoring-dispatchs-database).

### The person a session acts for

A results token ties its session to nobody: its entry can take the runs of every ref that its `RefPattern` matches, so the person that it names need not be the one whose code the run executes.
Each request under a broker-issued token ties its session to the token's person (`api`'s `recordSessionToken`, `access.TieSession`), and a session acts for the person whose broker token proved it last.
A tie any process writes is announced on `dispatch_session_access_changed`, and each process then forgets every session it remembers, as it does when its notice connection reconnects, so the next proof of each session ties it again.
The broker gives a session's name to another person once its holder has let it go, so a session can be tied to two persons in turn.
A new proof writes a row if its person is absent from the session's newest rows, or shares their time with another person.
The person rule (`refuseSessionOfAnotherPerson`) refuses everyone while the newest time names different persons, and otherwise every person but the one it names; the session content rule reads every row.
Migration `20261227200614_session_owners_from_graph` tied each session the graph had recorded as proved (its `alias_of` tuple to a person) to its person, dated at its newest such tuple; a newer graph proof by a previous owner makes that owner the session's newest row again.

### The records of a project's issues, for a reader outside Dispatch

A reader outside Dispatch that derives each issue's timeline itself takes the project, event, hand-off and step records in one bulk read, which an operator runs with the database credential alone:

```sh
envoy-dispatch issue-records [--project <KEY>]... [--since <RFC 3339 time>] > records.jsonl
```

Carry each `project` record's visibility into derived rows so a private project's records remain private outside Dispatch; a project made private after an import shows as private only in a run that names it.
Key imported events by issue and `seq`, hand-offs and runs by `id`, so a second import does not create duplicates, and replace the stored row at each import: a later edit or deletion changes an earlier event's line.

Dispatch's own derived facts (`issue_facts`) and what it observed of Legion (`legion_observations`) are not among the records, so the reader's derivation can differ from its own.
Each event carries its stored payload, marked where its comment or message was edited, and marked and without its text where it was deleted, so an ask event can lack the `revision`, the part ids and the counts that the events route adds.
The text leaves only the deleted post's own events: its words can still stand in the `reply_body` or `reply_block` of a reply to it, in the `renamed_version` of its `comment.deleted` event, and in the name and the `diff` of the version that accepted a suggestion (`artifact.version`), so look for them there before the file leaves the operators.
An `ask.answered`'s `null` or absent `selected`, which that route answers as `[]`, is printed as stored.
No event carries a member that Dispatch stores for its servers alone: `result_sources`, `event_projects`, `references_changed_truncated_projects` and the `project` of a `references_changed` entry.
With `--project`, the command reads the named projects alone; without it, every public project.
It takes out of each record what names a private project that it does not read, also where the record is of a private project that `--project` names.
An event loses the issues and references of such a project (`contracts.DispatchEventProjection`), and the issue there that recorded a check result.
While there is such a project, a reference that does not say its project goes too: one to a question in a project's document is lost even where the document is visible.
A check's state then loses each result that was recorded there or is deleted, and each role that only such results count for, but it keeps its answer.
A delivery then has an empty `title`, and its error reads `the delivery failed`, because each of the two can hold the key of a private project's issue.
A child's events stay out whole, so an issue's `seq` can have a gap.
An agent of such a project reads as `dispatch` where it is the actor of an event, the author or the step's session of a hand-off, or the session or the role of a step.
Inside an event's payload it reads as `dispatch` too, but a list of authors loses it, and a `session` that repeats the id of the agent beside it becomes empty.
The project of an agent is the one on the actor, each one in the name of a Legion daemon or role, or the one that `agent_sessions` stores for the session; an agent that none of them places keeps its name and its session's title.
An event's payload can still give the bare id of a session of such a project or of a result recorded there, or the name of its Legion role, as in a message's target, a delivery, a follower or a role's holder.
Text that a person wrote can still name such a project's issues and documents, so search the file for each private project's key before it leaves the operators.

