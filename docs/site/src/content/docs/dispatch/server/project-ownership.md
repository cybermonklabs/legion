---
title: Giving a project to another owner
---
### Giving a project to another owner

An operator gives any project to another full member with the database credential alone, with no server running if need be:

```sh
envoy-dispatch project-owner <KEY> <email>
```

### The person a session acts for

A results token ties its session to nobody: its entry takes the runs of every ref its `RefPattern` matches, so the person the entry names is not the one whose code the run executes.

### The records of a project's issues, for a reader outside Dispatch

A reader outside Dispatch that derives each issue's timeline itself takes every record that timeline is derived from in one bulk read, which an operator runs with the database credential alone:

```sh
envoy-dispatch issue-records [--project <KEY>]... [--since <RFC 3339 time>] > records.jsonl
```

A `project` record holds the project's `key` and its `visibility`, `public` or `private`, which the reader carries with each row it derives, so a private project's rows stay private there.

The same records print the same bytes, so a reader that keys events by issue and `seq`, hand-offs by `id` and runs by `id` stores no record twice from a second run.

`issue-records` prints records, not rows derived from them: the reader derives what it shows, so the reader's own derivation holds what a stage of an issue is for that reader.
The per-issue facts Dispatch derives for its Legion board (`issue_facts`) are not among the records, and the reader's derivation can differ from them.

