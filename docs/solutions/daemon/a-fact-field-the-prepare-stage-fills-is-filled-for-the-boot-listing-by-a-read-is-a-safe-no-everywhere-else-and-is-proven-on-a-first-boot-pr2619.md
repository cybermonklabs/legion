---
title: "A fact field the prepare stage fills is filled for the boot listing by a read, is a safe no everywhere else, and is proven on a first boot after the act"
category: daemon
tags:
  - prepare-stage
  - boot-listing
  - admission
  - design-gate
  - actor
  - status-write
date: 2026-11-01
status: active
module: packages/daemon
related_issues:
  - "sjawhar/legion#2619"
---

# A fact field the prepare stage fills is filled for the boot listing by a read, is a safe no everywhere else, and is proven on a first boot after the act

Extends docs/solutions/daemon/a-decider-in-a-no-io-transaction-reads-a-seq-fenced-mirror-the-first-handler-writes-INFRA-225.md.
That note sends the boot listing through the same fenced write as a live event. This one is about
a decision that needs something the event carried and the listing does not.

A decider in `intake.ApplyFact` does no I/O. A decision that needs outside state, such as who
set a label, gets it as a field of the issue fact. The consumer fills it in `PrepareRepository`.

- **Fill it for the boot listing too, by the same read.** The listing carries no actor and no
  payload beyond the summary, so whatever the event carried that the decision needs is re-derived
  by a read per listed row, and the decision runs in `applySummary` *before* its existing
  status early-return, which would otherwise drop the row. Widen the listing loop's lazy
  `listingAncestry` build to the rows that now need a record lookup.
- **Check every other construction of the fact.** Make a missing field a safe no, and test that case.
- **A failed read fails the fact; never mint the zero value.** The zero (`LabelSetter == ""`) is
  also what a legitimate log yields when nothing added the label, and it falls back to the old
  behaviour, so a read error that produced it would be indistinguishable from a real answer. Return
  the error so the consumer redelivers.
- **Derive "who did this" by folding only the event types that move the attribute**, read from
  sequence 0, and pass every other event over: a comment between a session's label and a person's
  unrelated edit leaves the session the setter.
- **Distinguish a person's act from a copy Dispatch writes in their name.** An approval's
  `carries_version` gives the original version. The reason text does not identify a carry.
- **Write the status that already means "queued" rather than teaching admission a second admissible
  state.** The daemon writes `todo` and the existing line, holds and blocked-by rule take the root;
  `record.Waiting`, `record.RankLess` and `record.Issue`'s columns stay untouched.
- **Prove the listing path on the first boot after the act.** `createConsumer` uses
  `DeliverNewPolicy` for a durable consumer with no stored position, so a daemon booted for the
  first time after the act never receives its event and only the listing can see it; a reboot
  resumes the consumer and delivers the event. Assert the one log line names the listing as the
  source and that the event source logged nothing, then boot again on the same store and assert
  nothing more is written.

## Evidence

sjawhar/legion#2619 (LEGION-755), which has the daemon queue a person's handover itself:

- The listing fill and its placement: `packages/daemon/internal/admit/admit.go:619-622` queues
  before `if summary.Status != "todo"` returns; `packages/daemon/internal/daemon/workflow.go:507-526`
  reads the setter per labelled triage row whose record is nil, inside the widened lazy-walk guard.
- The read, shared by the event and the listing: `packages/daemon/internal/daemon/repositories.go:1280`
  (`labelSetter`), called from `prepareIssue` at `:1241`; a failed read or decode is the fact's
  error (`person_handover_prepare_test.go`, "a failed read of the log", "a log that does not decode").
- The fold over event types: `packages/daemon/internal/intake/label_setter.go:25-49`, pinned by
  `label_setter_test.go` ("a person's comment between a session's label and the person's unrelated
  label counts for nothing", "an issue.closed carrying the label moves nothing").
- The status write, not a new state: `queuePersonHandover` in `packages/daemon/internal/admit/admit.go`
  writes `todo` only for the person's `legion` label on a `triage` root. A review does not queue a
  `todo` write.
- The first-boot proof: `TestABootListingQueuesAPersonsLabelAgainstScratchDispatch`
  (`person_handover_scratch_dispatch_test.go:956`), whose doc comment names the premise at
  `packages/daemon/internal/intake/consume.go:248` (`DeliverNewPolicy`) and whose assertions read
  one line with `source=listing`, none with `source=event`, and no second row after the second
  boot; the tester re-ran it on a rig of its own (the `E2E (tester)` line of sjawhar/legion#2619).
