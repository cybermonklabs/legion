---
title: Skills
parent: legion
paths: [skills]
---
The Markdown instructions that guide the architect, the phase workers, the controller, and every agent using Dispatch and Envoy.

The architect and the planner write an estimate on each plan task they write, its expected working time in minutes or hours, as the block's `size` (`legion-architect/references/plan.md` and the two roles' prompts). The rules against giving a person an estimated duration name that estimate as their one exception. An implementer bases its pull request on another open issue's branch only when its work needs that issue's code, that issue is in the same repository and is no issue above its own, and its task's steps name `acceptance:owner` (`roles/core/implementer.md` of the daemon's prompts), and an architect accepts such stacked work only once that issue has merged and the pull request's base is the default branch, by the rule for stacked work that the daemon's `go/architect-common.md` states whole and that a `base-merged` notice starts; `legion-architect/references/acceptance.md`, "Accepting", points to that rule.

`legion-controller/references/admission.md` says that Dispatch orders the waiting line, returned work first in each band, and that `admission.rank.unread` says why the daemon starts nothing from the line when it has no current decision.

`legion-controller/references/fork-contributions.md` is the controller's opt-in procedure for pull requests from forks, with its commands in `fork-contributions-steps.md`, the commands of each journal unit in `fork-contributions-journal.md`, its activation proof, due population, fork record and list reads in `fork-contributions-lists.md`, its request bounds, journal units and spacing in `fork-contributions-bounds.md`, its run read with its time rules in `fork-contributions-runs.md`, the forms of the fork record's comment lines and the first decision in `fork-contributions-record.md`, and how it posts each comment or review, recovers an interrupted one and caps them in `fork-contributions-posts.md`.
It acts only for a repository that the deployment instructions name as active and whose activation record reads `on`.
The controller subscribes to the fork lane (`notifications.github.<owner>.<repo>.fork.pr.<n>`) at every launch, a resumed session included, and reconciles the repository's fork pull requests at its start and on each tick, spaced by the journal it publishes on its report issue.
It reads each diff as data, approves held runs or comments with the condition that blocks them, has a fresh `reviewer` task review each exact head, posts that verdict as a `COMMENT` review, or as a comment on a closed pull request, asks the owner to approve that head, sends an owner-approved head whose required checks passed to the merge path the instructions name, and takes a queued head out of the queue when the owner's approval of it ends.
Before each comment or review it writes a `pending` line with the whole text on the pull request's fork record, and after GitHub's answer an outcome line.
Each `pending` line, a repeated one included, counts toward the cap of three comment or review POSTs for one head in one context, across every unit and every recovery.
Under that cap, after a turn that stops between a `pending` line and its outcome line, it writes the same `pending` line again and posts the same text, or writes `superseded` and posts none of it when the pull request changed.
It posts an open `pending` line of purpose `verdict` from its stored text, with no new reviewer task.
At the cap it posts nothing more for that change, sends a finding to the brief's destination, and leaves the decision or the review owed.
It records each GitHub request with `legion gh-journal`, and reads a head's runs with `legion fork-runs`.
These writes, and `legion gh-journal` and `legion fork-runs` from bash, are the one exception to the controller's rules against GitHub writes, merges and `legion` from bash: it never posts an approving review, bypasses a check or merges.
Before a unit's first GitHub request, the controller publishes the unit's `unit_open` line to the day's journal on the report issue.
It then uploads the unit's local journal file, which holds only that line, as version 1 of the file `fork-route-unit-<unit id>.jsonl`.
Version 1 of that file is the unit's registration, independent of the day's journal, and readers use that fixed version, not a newer one.
It makes no request for a unit when either upload fails.
Each registration file and each version of each day's journal stays at least 14 days, and the procedure deletes none of them.
