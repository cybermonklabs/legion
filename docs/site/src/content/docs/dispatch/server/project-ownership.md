---
title: Giving a project to another owner
---
### Giving a project to another owner

An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

Migration `20261116015736_project_access` gives each project its default assignee as owner where that person has signed in.
An insert that names no owner, every project create included, takes its default assignee as owner (`projects_owner_from_default`).
A project whose default assignee had never signed in when the migration ran keeps no owner.
Before deployment, give each such project a default assignee who has signed in with `PUT /api/v1/projects/{key}/default-assignee`.
This query lists them:

```sql
select key, default_assignee from projects p
where not exists (select 1 from people where email = p.default_assignee);
```

Keep the ownerless-project refusal free of people's emails because the release pass writes it to the log.
To repair a project with no owner, use this command or set `DISPATCH_PROJECT_OWNER_FALLBACK` to a full member's lowercase email before running `envoy-dispatch migrate`.

### The person a session acts for

A results token ties its session to nobody: its entry can take the runs of every ref that its `RefPattern` matches, so the person that it names need not be the one whose code the run executes.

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
With `--project`, the command reads the named projects alone; without it, every public project.
It takes out of a public project's events what the API's event reads hide of a private project that it does not read (`contracts.DispatchEventProjection`), a child's events whole, so an issue's `seq` can have a gap.
Text that a person wrote can still name such a project's issues and documents, so search the file for each private project's key before it leaves the operators.

