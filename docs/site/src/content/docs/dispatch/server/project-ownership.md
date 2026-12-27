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

### The person a session acts for

A results token ties its session to nobody: its entry takes the runs of every ref its `RefPattern` matches, so the person the entry names is not the one whose code the run executes.

### The records of a project's issues, for a reader outside Dispatch

A reader outside Dispatch that derives each issue's timeline itself takes every record that timeline is derived from in one bulk read, which an operator runs with the database credential alone:

```sh
envoy-dispatch issue-records [--project <KEY>]... [--since <RFC 3339 time>] > records.jsonl
```

Carry each `project` record's visibility into derived rows so a private project's records remain private outside Dispatch.
Key imported events by issue and `seq`, hand-offs and runs by `id`, so a second import does not create duplicates.

Dispatch's own derived facts (`issue_facts`) are not among the records, and the reader's derivation can differ from them.
Each event carries its stored payload, marked where its comment or message was edited, and marked and without its text where it was deleted, so an ask event can lack the `revision`, the part ids and the counts that the events route adds.
An `ask.answered`'s `null` or absent `selected`, which that route answers as `[]`, is printed as stored.
Name each private project with `--project`: without that flag, the command reads public projects only.

