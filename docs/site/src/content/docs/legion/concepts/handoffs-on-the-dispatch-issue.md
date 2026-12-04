---
title: Handoffs on the Dispatch issue
description: Handoffs on the Dispatch issue.
sidebar:
  order: 9
---
<span id="handoffs-on-the-dispatch-issue"></span>

Each phase ends by writing a **handoff**, a small JSON record on its Dispatch issue, kept under the
phase's word: `plan`, `implement`, `test` and `review`. The worker writes it with
`dispatch handoff-write` under its own session, and every write adds a version; the next phase's
task names the version the daemon accepted, which it reads with
`dispatch handoff-read --version <n>`. A handoff is the copy that survives: when a worker
comes back after a restart, or a memory disagrees with a record, the record wins. The issue's
Conversation in Dispatch lists every version, and opens each to its fields. The merger writes
none, and nor does the architect.

A handoff's body is `head`, the commit the phase ended at, and, where the role has one, a `note`
of at most 1,000 characters that tells the next role how to run the issue's checks in the worker
pod or an order of work it must keep. The tester's body also keeps `implementerProof`, `failures`
and `failed`. A worker writes its handoff once, when it completes its phase. What other records
hold stays out of it: the diff, the pull request body, each check's result, the GitHub review,
and `plan.md` with its plan checks and its departures from the spec.

A worker's completion names its record, and the daemon reads that record back from Dispatch before
it moves the issue: it refuses a record another session wrote, one of another issue, phase or
version, and the record the role named for its previous phase. No handoff is a commit, so the
issue branch carries only work, every push gets its own CI, and the merge brings no handoff onto
the default branch. Retro commits nothing, so nothing of retro's sits above the head the issue's
last step passed — the head the reviewer approved, where its plan has a review step — and nothing
in Legion compares the head that merges with it: a repository that wants a later push reviewed
says so in its own rulesets, and GitHub holds the merge to them.

