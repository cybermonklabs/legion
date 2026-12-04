---
title: The controller
description: The controller.
sidebar:
  order: 3
---
<span id="the-controller"></span>

The controller is the one Legion agent a person talks to directly. By default (`controller:
operator`) the operator starts it with `legion controller start` in a terminal on their own machine,
and it runs there as an interactive Oh My Pi session; closing that terminal leaves the project
without a controller until someone runs the command again.
Under `controller: daemon` the daemon launches it and relaunches it when it dies, as a pod in the
cluster or a pane under tmux.
A person reaches it through Dispatch.
The daemon wakes it when something needs a judgment no tree owns:

- a `triage` issue labelled `legion` by an agent session, to admit, park or leave to you (a
  person's label is queued by the daemon: the issue moves to `todo` without the controller);
- a tree its own architect escalated, or one whose architect ran out of launches.

The daemon also wakes it when an admission slot frees and on a timer, every
`controller_wake_interval_seconds` (an hour by default), and on its first turn of each UTC day the
controller posts a report on what Legion finished, closed and is running. That same timer runs the
daemon's status repair, which puts back the Dispatch status of any issue Legion works whose status
is not the status of the phase it stands in, so a longer interval slows that repair as well. A free
slot is never a reason for the controller to take an issue: it takes only what a person hands over
and the clear defects Legion's agents report.

No Legion agent files an issue for a problem it finds outside its own issue. The agent fixes a
defect with a clear fix itself, in a separate pull request of its tree, from `main`, in
whichever repository the defect is. When its token does not reach the repository, the controller
files the issue with the `legion` label, so Legion works it without
asking you; the controller passes no message from one agent to another. A problem that needs a
decision of yours goes into a Dispatch ask instead, naming the
issue it came from and where the fix belongs (the repository or layer, and saying so when it is
not Legion), with its evidence and a recommendation, and you decide whether it needs an issue.
The controller files that issue, with the `legion` label only when your answer asks Legion to work
it. An architect also files the children of its own issue.

The only statuses the controller sets are `todo`, `backlog` and `icebox` (`triage` is set by
whoever files an issue). It reads pull requests as the review App.

