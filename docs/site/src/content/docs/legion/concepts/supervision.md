---
title: Supervision
description: Supervision.
sidebar:
  order: 14
---
<span id="supervision"></span>

The daemon counts what goes wrong with each agent: launches that fail, deaths while it had work
outstanding, prompts it acknowledged without taking a turn, and the times it was relaunched for
that. When a budget runs out (`launch_failure_limit`, `prompt_failure_limit` and
`prompt_retire_limit` in the configuration) the daemon stops relaunching that agent and **holds**
the issue. A held phase worker is its architect's to retry or escalate to the controller. A root's
architect that runs out goes to the controller, which restarts a running tree when it finds no
cause or the cause is gone, and otherwise asks a person whether to park it. A child's architect
that runs out holds nothing: the architect above it is told and takes the child's notices, and
the daemon starts the child's architect again, with fresh budgets, at the child's next phase
start.
[Troubleshooting](/legion/legion/troubleshooting/) shows how to see each of these.

The daemon says why the claim failed rather than leaving that in its log alone. It keeps one word
for it — the runtime refused the launch, the process died, the agent never registered, its plugin
was stale, its prompt retirements ran out, or a provider error ended its turn — with the sentence
written beside that word, the moment, and the four counts against the limits above. The
architect that owns the issue reads it on the claim, the controller reads it with the limits
beside it, and the notice of the hold carries it as well, so the first reader of a hold already
knows what ran out. The held issue names the phase the hold took it out of.

Four moves release a held issue. The architect's own retry puts it back in that phase. Setting a
held root to `todo` releases the hold the same way, whether you move it in the Dispatch
dashboard, the controller sets it, or an operator runs `legion issue status`: the issue returns to
that phase and its worker starts again at the same generation, in the same pod and at the same place
in the admission line. Where the pull request's head is red, the issue goes on to implementing
instead, and a held review whose round is already decided goes where that decision sends it; the
board then shows the phase the issue ends in. Starting the worker's claim in a fresh session
does the same at the cost of that session. A restart, the root set to `backlog` and then to
`todo`, runs the whole tree over as a new generation, which is the move for a tree that must start
from its architect.

**The Dispatch claim of a session the daemon leaves behind.** A fresh session leaves the claim's
old session behind, and so does a retry or any other start of the claim in a new session. The
daemon then releases the Dispatch claim that the old session holds on the claim's issue, so the
new session can claim the issue. It leaves that claim where the operator holds the issue's tree
(an operator's root spawn opened the tree under its root's key, and the tree's cleanup is not yet
confirmed), and the issue's record says why (`operator-tree`). It also leaves the claim, and writes
nothing, where the workflow does not record the issue: an operator can put a claim on such an
issue with `legion claims spawn`. A move of an issue out of the workflow, to `backlog`, `icebox` or
`triage`, releases the Dispatch claim that a session of the issue's tree holds: the current
session of a claim of the tree, or a session that such a claim left behind. Dispatch keeps a claim
while it reads the holder as live, and refuses the release with 409 `ISSUE_CLAIMED`. The daemon
tries again for up to an hour. A release that leaves the claim of an issue the workflow records
writes why into the issue's record, and the `legion` tool's `read_record` returns it as
`claimLeft`: the holder, the reason and the time. The reason is one word, such as `person` (a
person holds the claim), `other-tree` (a session of another tree holds it) or `held-an-hour`
(Dispatch refused the release for an hour).
[Contract entry 20261127202231 (claim-left)](https://github.com/cybermonklabs/legion/blob/main/packages/daemon/internal/api/contract_20261127202231_claim-left.go)
lists all eleven reasons.

A launch failure that is charged is spaced from the next try by a backoff: 2 s after the first,
doubling after each further one, each wait drawn between half its step and the whole of it. A
launch the runtime refused is tried again after it, and so is a process that died or was retired at
its registration deadline, so the three tries of `launch_failure_limit`'s default span three
seconds at least, never the moment one fault lasts. The wait logs `supervise: waiting before the
next launch` with its length. The try it waits for is stored, with the charge, before the wait
begins, so a daemon stop during it forgives nothing; the next boot launches the claim again.

**What the daemon records of every worker.** Each agent's claim carries a step record: when the
daemon last saw that agent step, when the turn that step belongs to began, and the tool call it is
in — the tool, the call id the stream's start and end frames pair by, when the call started and,
once it has, when it ended, with the arguments' length and a fingerprint of them, never their
text, since a shell command routinely holds a credential. It is what says a worker mid-turn is
still moving, and a call that carries a start and no end is the shape a turn that stopped moving
leaves behind. The daemon's own backstop reads that record and nothing else before it ends such a
turn (`worker_stall_backstop_hours` in
[legion.yaml](/legion/legion/running-legion/#legionyaml)), and a person reads the same record
three ways: `legion state`'s `agents in a tool call` line, which names each working claim in an
open call by issue and role ([Observe](/legion/legion/running-legion/#observe)); `legion claims
list`, whose last column is that call for each claim, the project controller's — which is on no
issue, and so on no part of the `legion state` line — included; and `GET /legion/v1/state`, the
bytes `legion state --json` prints, under `issues.<KEY>.architect.step` and
`issues.<KEY>.workers.<role>.claim.step`.
