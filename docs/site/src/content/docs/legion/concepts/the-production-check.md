---
title: The production check
description: The production check.
sidebar:
  order: 12
---
<span id="the-production-check"></span>

The merge closes the issue: the daemon reads the merged pull request, writes `done`, and nothing is
left of the issue to develop. A root whose tree still runs, and a child with an issue beneath it
still in the workflow, are the issues the merge does not close at once: the daemon records the
merge, and the issue stays in `merging` with its workers while the issues beneath it reach their
own merges.
It stands there on no admission slot, as `accepting` and `retro` do, so no wait of it changes the
cap.
Its architect is told once which issues the close waits for,
and the close comes when the last of them is done or parked. What is
left after the close is to see the change work in production, and that is
work after the close, where your project asks for it: `projects.<KEY>.production_check` in
`legion.yaml` takes `off` or `tester` and is `tester` by default, so the tester is handed a
production check as the issue closes, in its own session or, where the issue's plan had no tester
step, a fresh one, and a project that sets `off` opens no
check at all — a child's close retires every claim of the child and releases its pod, and a
root's close suspends every claim of its tree for the linger, whose end retires them, but for the
agent of a [retro after the close](/legion/legion/concepts/the-retro-after-a-close/#the-retro-after-a-close). The loader
refuses any other value, naming the key and the value it read. The check's record carries the
role, written when the check opened, so changing the setting leaves an open check with the role
it started under, and only that role may report on it. Each look of the check reaches the deploy
as your
deployment instructions say (the merge commit published to your deploy role, with no reply
awaited), reads whether production carries the merge, and ends one of three ways: `pass`, once
the agent drove the change in production through a user's own access path, drove each
requirement of the issue only the deploy can show as the requirement names it, and recorded the
result of the issue's `after_merge` check, naming the merge commit and what woke the look, with
that result's line on the pull request; `pending`,
when production does not carry the merge yet, or an observation a requirement names has not
happened yet; or `fail`, a requirement observed as not met, one still unobserved at the last
look whether or not production carries the merge, or a defect, naming the issue, the pull
request, the merge commit, what it drove and what failed. A defect with a clear fix goes to the
controller, which files an issue.
Only one that needs a decision is a Dispatch ask, so you decide whether it needs an issue.
The record is that result and the pull request: a closed issue takes a result for an `after_merge` or `default_branch` check, a comment and a message.
Each look's report gives `check_opened_at`, the RFC 3339 opening time its task gives, with the stored microseconds unchanged, and `look_id`, the secret id of that look, which only its task gives.
The daemon takes the report's look from that id, never from the turn the agent is in, and it refuses a report with no look id, or with an id that is not the current look's, and records nothing.
`check_opened_at` alone selects a report on that check: without it, `handoff_complete` completes a step, never a look, whatever phase the issue is in.
A look's task ends when its look ends, and the daemon sends no task of a look that has ended.
A child set back to `todo` keeps its open check while it runs again, and the check closes as not run when a later merge's check replaces it or when the run leaves with no merge.

Nothing waits for the deploy, and the agent names its own next look. A `pending` on any look but
the check's last carries `wake_at`, an RFC 3339 time: when the agent wants to look again. The
look ends, the pod goes — and its disk
with it, since an issue's disk belongs to its pod — while the conversation is kept in the session
database, and at the time the agent named a new pod comes back and the same session takes the
next look. A time less than 60 seconds ahead becomes 60 seconds ahead, and a time at or after the
check's own bound starts no look of its own, because the look at that bound already stands.
Nothing else wakes a check: no deploy run, no Dispatch `issue.deployed`, no Dispatch build and no
daemon boot, and the daemon reads no deployment's production workflows at all.
A look is bounded at two hours, and a look nobody reported — its two hours or a hold the
operator or the controller put on the agent — starts the next look two hours later. An agent
whose claim fails, in a look or after it ended, backs the check off: the next look comes two
hours later after the first such look, and twice as long after each failed look in a row after it
(four hours, eight, and so on, never past the check's bound), until a look the agent reports sets
it back to two hours. That look tries the agent once more, with one attempt left of the budget its
failure spent, so an agent that cannot start is launched once a look rather than a whole budget's
worth of times; a failure that spent no budget, a provider error's, starts a fresh run. The
architect is told of each such failure, with its cause, how the agent's last pod ended and when the
next look tries it. An operator's `legion claims retry`, or the controller's retry or fresh session,
gives the agent its whole budget again. A look that began before a pause of the project ended
counts its two hours from the resume, or from its agent's last ready after the resume where that is
later, and counts nothing while that agent is still starting.
The whole check is bounded at `production_check_hours` (336, fourteen
days, by default): the look at that bound is the last, and a `pending` there closes the check
as not run, which the agent writes on the pull request. `legion state` prints how many checks
are open and the oldest of them, with when its next look is due.

A child's close deletes its pod, or the end of its retro after the close does, and the disk goes
with it.
Where the close is the child's merge and a production check opens, the pod and its disk go when
each look of the check ends, the next look's wake makes them again, and the check's close takes
them for good; a retro after the close holds the pod until it ends.
A root's close releases any admission
slot its issues still held, which happens once no other issue of its tree is still in the
workflow, and the finished tree **lingers** for
`linger_hours` (72 by default) in case work resumes, each member's conversation kept in the session
database.
Its Sandboxes are deleted at the root's close, except a member's whose retro after a close is
still open, which goes when that retro ends; a production check's next look makes its issue's
Sandbox again for that look.
Closing a root yourself
from the Dispatch dashboard lingers the tree at once, children and all: your decision outranks
that order. What a stop keeps is the conversation and whatever was pushed to the issue's branch: a
workspace lives as long as the pod it was provisioned in, and the next pod provisions it again
from that branch. Setting a done root back to `todo` runs it again as a new generation, starting
from its architect.

