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
approve the spec, the daemon runs **phase workers** one after another, the steps the architect's
plan for the issue picks, or the project's default steps where it gave none or where an experiment
drew the issue into a group that runs them. Unless your project sets others, the default steps are
a planner, an implementer, a tester, a reviewer and the architect's own acceptance. The implementer
writes the change and opens a pull request, and a merger follows every plan. Each agent is an
[Oh My Pi](https://github.com/cybermonklabs/oh-my-pi) session, or a Claude Code one for a phase
worker your deployment puts there, and under Kubernetes every agent of an issue runs in that
issue's one pod.

When the plan's steps have passed (in the default steps, the change is tested, reviewed and
approved), the merger merges the pull request itself, at the head it read, under the repository's
own branch protection. The architect accepts the change before that, where its plan has that step.
The pass of the last step starts the merger and the implementer's retro together: the retro writes
down what the work taught, moves no work back and holds neither the merge nor the close, and on a
plan with no acceptance step it reports a requirement it finds unmet as a defect. An issue whose
run started before the retro moved beside the merge keeps the retro before the merge. The merge
closes nothing by itself: the role your project's `production_check` names, the tester by default,
then drives the merged change in production, once your deploy carries it, and records what it saw
on the pull request. The issue closes when its checks pass, and a check that fails after the merge
starts the next change of the same issue. Every step leaves a record you can read: the spec, the
questions and each phase's handoff in Dispatch, and the code and the reviews on GitHub.

The diagram follows the default steps: a plan can leave steps out and name the rest in another
order, with the implementer before each step that reads its pull request.

```mermaid
flowchart LR
  issue["Dispatch issue<br/>labelled legion, in todo"] --> admission["Admission<br/>a free slot"]
  admission --> architect["Architect<br/>writes the spec"]
  architect --> gate{"You approve<br/>the spec"}
  gate --> planner
  subgraph pods["Phase workers, all in the issue's one Kubernetes pod"]
    planner --> implementer
    implementer --> tester
    tester --> reviewer
    merger
    retro["retro<br/>(the implementer, beside the merge)"]
    tester -. fails .-> implementer
    reviewer -. changes requested .-> implementer
  end
  reviewer --> accepting["The architect<br/>accepts the change"]
  accepting --> merger
  accepting --> retro
  accepting -. sends back .-> implementer
  merger --> merge["The merger merges the head it read;<br/>the repository's rules land it"]
  merge --> verifying["Production check<br/>(the role production_check names, on the pull request)"]
  verifying --> done["The checks pass:<br/>the issue closes"]
  verifying -. a check fails .-> nextchange["The next change<br/>of the same issue"]
```

## Where to go next

- [Concepts](/legion/legion/concepts/): the controller, the architect, the phase workers,
  admission, the design gate, handoffs, review, the architect's acceptance, the merge, the
  production check your project's `production_check` setting opens after it and the close when the
  issue's checks pass, and how they fit together.
- [Using Legion](/legion/legion/using-legion/): hand an issue to Legion, approve its spec, review
  and merge its pull request, and read what each Dispatch status means.
- [Running Legion](/legion/legion/running-legion/): what an operator needs to run the Legion daemon
  on Kubernetes, how to configure, start, upgrade and watch it.
- [Run the harness in a terminal](/legion/legion/terminal-client/): start and reopen a local
  conversation with Nori CLI or acp-tui.
- [Troubleshooting](/legion/legion/troubleshooting/): the failures Legion reports, and the command
  that shows each one.
- [Walkthrough](/legion/legion/walkthrough/): an issue going through Legion, end to end.
- [Guides for your repository](/legion/legion/repository-guides/): what to write for each kind of
  change and how Legion's agents use those guides.
- Reference: the [CLI](/legion/legion/reference/cli/), the
  [configuration reference](/legion/legion/reference/config/) — every key of `legion.yaml`, its
  nested keys and the example files Legion ships — and the
  [skills](/legion/legion/reference/skills/) Legion's agents load, all generated from the code when
  the site is built.

Legion's agents ask for credentials through the [Secrets Broker](/legion/broker/) when a deployment
enrolls them, and everything a person sees of Legion happens in [Dispatch](/legion/dispatch/).
[How it fits together](/legion/how-it-fits/) shows Legion, Dispatch and the Secrets Broker side by
side.
