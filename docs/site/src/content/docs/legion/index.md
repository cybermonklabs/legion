---
title: Legion
description: The coordinator that runs coding agents on the Dispatch issues handed to it.
sidebar:
  label: Introduction
  order: 0
---

Legion is a team of coding agents that works the issues you hand it. You write an issue in
[Dispatch](/legion/dispatch/), label it `legion` and set it to `todo`. When a slot is free, the Legion
daemon admits it and starts an **architect**, an agent that owns the issue from start to finish. The
architect turns your issue into a spec and asks you the questions only you can answer. Once you
approve the spec, the daemon starts ready tasks from the architect's selected plan.
Without a selected plan, the standard workflow runs planning, then implementation, then testing and review together, then architect acceptance.
Each task has one role. Independent tasks assigned to different agents can run at the same time.
An issue can deliver in several pull requests.

A merger follows the repository's branch protection when a planned merge has its required results.
The retro can start alongside the merger and records what the work taught.
Dispatch closes the issue once the required work has reached its protected bases, the applicable checks pass, its children have closed and no defect or request remains open.
For checks due after delivery, the architect can test a build that contains the merge and record the result, or add a task with role `design` to do both.
A defect found after delivery goes into a new task on the same issue.

Agents report their exact attempts and revision evidence in Dispatch.
They run as [Oh My Pi](https://github.com/cybermonklabs/oh-my-pi) or, for supported roles, Claude Code sessions.
On Kubernetes, the issue's workers run in its pod.

The diagram follows the standard workflow.
See [The plan of an issue](/legion/legion/concepts/#the-plan-of-an-issue) for a custom plan with a join and separate check tasks.

```mermaid
flowchart LR
  issue["Dispatch issue<br/>labelled legion, in todo"] --> admission["Admission<br/>a free slot"]
  admission --> architect["Architect<br/>writes the spec"]
  architect --> gate{"You approve<br/>the spec"}
  gate --> planner
  subgraph pods["Task workers in the issue's Kubernetes pod"]
    planner --> implementer
    implementer --> tester
    implementer --> reviewer
    merger
    retro["retro<br/>(the implementer, beside the merge)"]
    tester -. fails .-> implementer
    reviewer -. changes requested .-> implementer
  end
  tester --> accepting
  reviewer --> accepting["The architect<br/>accepts the change"]
  accepting --> merger
  accepting --> retro
  accepting -. sends back .-> implementer
  merger --> merge["The merger merges the head it read;<br/>the repository's rules land it"]
  merge --> verifying["Verifying<br/>Dispatch checks delivery and applicable results"]
  verifying --> done["The checks pass:<br/>the issue closes"]
  verifying -. a check fails .-> nextchange["The next change<br/>of the same issue"]
```

## Where to go next

- [Concepts](/legion/legion/concepts/): the controller, the architect, the task workers,
  admission, the design gate, handoffs, review, the architect's acceptance, the merge and
  verified close.
- [Using Legion](/legion/legion/using-legion/): hand an issue to Legion, approve its spec, review
  and merge its pull request, and read what each Dispatch status means.
- [Running Legion](/legion/legion/running-legion/): what an operator needs to run the Legion daemon
  on Kubernetes, how to configure, start, upgrade and watch it.
- [Troubleshooting](/legion/legion/troubleshooting/): the failures Legion reports, and the command
  that shows each one.
- [Walkthrough](/legion/legion/walkthrough/): an issue going through Legion, end to end.
- [Guides for your repository](/legion/legion/repository-guides/): what to write for each kind of
  change and how Legion's agents use those guides.
- [Run the harness in a terminal](/legion/legion/terminal-client/): chat with a Legion harness
  session from Nori CLI or acp-tui, and reopen it after a restart.
- Reference: the [CLI](/legion/legion/reference/cli/), the
  [configuration reference](/legion/legion/reference/config/) — every key of `legion.yaml`, its
  nested keys and the example files Legion ships — and the
  [skills](/legion/legion/reference/skills/) Legion's agents load, all generated from the code when
  the site is built.

Legion's agents ask for credentials through the [Secrets Broker](/legion/broker/) when a deployment
enrolls them, and everything a person sees of Legion happens in [Dispatch](/legion/dispatch/).
[How it fits together](/legion/how-it-fits/) shows Legion, Dispatch and the Secrets Broker side by
side.
