---
title: The retro after a close
description: The retro after a close.
sidebar:
  order: 13
---
<span id="the-retro-after-a-close"></span>

An issue can close before its retro. An architect can end a child with `done`, and you can close
an issue, also one that waited in `backlog`, `icebox` or `triage`. When an issue that Legion
started closes and its last run had no retro, Legion runs that retro after the close. Legion runs
the production check after a merge in the same way. An issue counts as started when its own first
phase, or the first phase of an issue beneath it, started. An issue whose last run had its retro
gets no other, and an issue that Legion never started gets none. A move to `backlog`, `icebox` or
`triage` starts no retro: the close after it does.

Legion gives the retro to the agent that does the issue's retro, as the `retro` row of the table in
[Phase workers](/legion/legion/concepts/phase-workers/#phase-workers) names it. That agent works in the session that Legion kept for it.
Where that agent never started, Legion starts it for the retro. A retro that runs when the issue
closes keeps its turn and counts as the run's retro. The close keeps the agent and its pod while
the retro runs. An issue that waited in `backlog`, `icebox` or `triage` has no pod at its close, so
its retro resumes the kept session in a new pod.

The retro's task says that the issue is closed. The retro moves the closed issue nowhere. The steps
of the retro skill that move work back do not apply to it, and the daemon refuses a backward move
of a closed issue. A requirement that the retro finds unmet goes to the architect of the tree's
root, which puts it to you as one decision. A requirement that another open child of the same
parent carries is pending and goes to no one. The retro of an open issue whose pull request merged
sends its findings in the same way.

The retro ends with its report, which rates the plan as every retro does, or 24 hours after it
starts, with no rating. A `todo` that runs the issue again also ends it. The issue's status stays
as the close left it. `dispatch steps --issue <KEY>` shows the retro as a run of the issue's retro
step.

The retro holds no other issue. The linger of a finished tree ends at its deadline, as it does
with no retro: Legion hands over each child that waits and closes the rest of the tree. Only the
retro's agent and its pod stay. When the last retro of a tree past its linger ends, the tree
closes one hour later, so that a finding the retro sent at its end still wakes the root architect.

