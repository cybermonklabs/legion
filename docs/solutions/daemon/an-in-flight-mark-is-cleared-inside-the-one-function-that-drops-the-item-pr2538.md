---
title: "An in-flight mark is cleared inside the one function that drops the item, and a fold re-reads what it can now change"
category: daemon
tags:
  - delivery
  - restart-recovery
  - invariants
  - refactoring
date: 2026-11-02
status: active
module: packages/daemon/internal/supervise
related_issues:
  - "INFRA-484"
  - "sjawhar/legion#2538"
---

# An in-flight mark is cleared inside the one function that drops the item, and a fold re-reads what it can now change

- When a field means "something may already be out there" — a restored claim's unconfirmed
  delivery, a pending acknowledgement, a dedupe token — clear it **inside the function that
  removes the item**, and make that function the only removal path. Clearing it in each caller is
  a rule every future caller has to remember, and forgetting it is silent.
- Find the paths by grepping the **field's writers**, not the function's callers. A path that
  removes the item by another route is the one that will be missed.
- A field set only in a recovery path has coverage equal to the **cross product** of that recovery
  and every path that can remove the item. Write that matrix down when you add such a field: a
  removal path with no restart test has no coverage of the field at all.
- After folding a step into a shared helper, **enumerate the state the helper can now change and
  re-read every predicate the caller evaluated before it**. A guard that ran before the fold may
  now be stale by the time it matters.

## Evidence (INFRA-484, sjawhar/legion#2538)

The worker-stream carrier used a one-time restart probe to decide whether a turn belonged to a
pending task. Some paths retired that task without clearing the probe. The next task could then
be marked taken by an unrelated turn and retired without reaching the worker. A test that retired
a task without first restarting could not catch the stale probe.

Clearing the probe inside the retire path fixed that omission but made the path able to discover
an open turn. The update-round caller then needed to recheck whether it could replace the process:
the earlier check could have been made before the probe found that turn.

Envoy delivery separates these decisions: the daemon probes a restored working claim for a
lost turn end, but only a card matching a stored publication can take a task.
