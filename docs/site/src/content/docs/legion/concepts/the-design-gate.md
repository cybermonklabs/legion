---
title: The design gate
description: The design gate.
sidebar:
  order: 8
---
<span id="the-design-gate"></span>

By default (`gates.design: [spec]`), no phase starts until a person approves the root issue's
spec, or the ancestor's spec that the root's spec is a view on (the last paragraph of this
section). The architect settles the spec's decision blocks with you first, then asks for approval
with a summary of what the tree will do. Where the tree builds a page you open, or changes one a
lot, the architect shows you that page first — pictures, or a page you can click — and gets your
answer before it asks you to approve the spec; a small change, such as a label or a style fix,
usually carries no pictures, unless the architect is unsure what you want. You approve from the
document's header or from the approval question in your Dispatch Inbox; **Request changes** sends
it back with your reason.

With a Dispatch that sends a digest verdict, the gate follows Dispatch's own verdict on whether your approval still stands for the spec's latest version.
An edit that keeps the approved requirements and checks, such as a prose edit, keeps the gate open, and a change to them closes it until you approve again.
So the gate can stand open while your approval is of an earlier version: `legion state` then shows the step `approved`, with an `approvedVersion` below its `currentVersion`.
A new version can reach Legion before Dispatch's digest of it.
While that version owes its digest, the gate holds each member's first phase and the merger until the digest comes, as a closed gate holds them, and Legion tells nobody of a change; when the digest comes, the gate opens or closes on it, and the tree is told only where that differs from what it was last told.
Just before each of those starts, the daemon reads the approval of each gated document from Dispatch again, and a start whose approval Dispatch does not show standing waits for its next try.

With a Dispatch that sends no digest verdict, the latest version must hold the approval: approval is pinned to a version, and a later edit to the spec closes the gate again until someone approves the new version.
Dispatch carries the approval over a few changes, which [Documents](/legion/dispatch/documents/#approvals) lists: when every change since the approved version is one of them, such as your answer to a decision block, Dispatch records the approval at the new version and the gate reopens, so the architect asks you for nothing; when the answer means the spec's text changes too, the architect rewrites it and asks you to approve again, naming what changed since your approval.

Work already in flight carries on while the gate is closed, and of that work only the merge waits until the gate opens again.
When you approve a new version, each worker that holds an affected issue gets a task that names the sections and checks that changed, and decides whether its work still matches.
A worker whose work is stale moves its issue back, and a planner revises its plan instead and runs the plan review again.
The daemon moves no issue and stops no turn itself, and an issue whose pull request has merged never moves back.
The daemon only reads approvals and Dispatch's verdict on them; nothing in Legion approves a spec on a person's behalf, and the approval Dispatch records at your answer is yours, in your name.

`gates.design` is a list, so a deployment can ask for more than one document of the root issue: `decisions` is the issue's decisions document, `criteria` its Verification document, and `spec` its primary document.
The daemon keeps one gate record for each step listed, and the tree starts only once each of them is open on a person's approval, of its own document or of an ancestor's; each closes on its own document alone, on its next version or, where Dispatch sends a digest verdict, on Dispatch's verdict for that document.
Under a list that names `spec` and not `criteria`, the default among them, the architect can also register the root's Verification document as `criteria`: that tree then waits for both documents, and one approval of a request made with `--include-verification` opens both.
A deployment that does not want the gate sets `gates.design: []`, and the tree starts as soon as the architect has written its spec.

A root under an approved ancestor can have a spec that is a view on the ancestor's spec: it delivers parts of the ancestor's requirements and states none of its own.
Its architect then registers the step on your approval of the ancestor's version, and the step opens with no approval of the root's own spec.
Where that version still waits for your approval, the step opens when you approve it.
With a Dispatch that sends a digest verdict, such a step follows Dispatch's verdict on the ancestor's spec, not on the root's own: it closes when Dispatch reports your approval of the ancestor's spec no longer standing for that spec's latest version.
`legion state` shows such a step as `open_on_basis` or `pending_on_basis` ([Troubleshooting](/legion/legion/troubleshooting/#a-tree-waits-on-a-person)).
The ancestor's own acceptance, and its root's close, wait until each root that rests on its approval is done or out of the workflow (`SIGNOFF_RESTING_ROOT_IN_WORKFLOW`) and until no Dispatch child of it is open (`SIGNOFF_CHILD_OPEN`), and the ancestor's architect is told when a root starts or stops resting on it (`resting-root`).

