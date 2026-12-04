---
title: Phase workers
description: Phase workers.
sidebar:
  order: 5
---
<span id="phase-workers"></span>

The daemon starts each phase's worker itself, one phase at a time, and runs only the phases of the
steps the issue's [plan](/legion/legion/concepts/the-plan-of-an-issue/#the-plan-of-an-issue) names, in the order the plan names them; the table
below lists them in the order of the default steps. A role keeps
its session between its assignments, and also after its issue leaves the workflow, so its next task reaches
the same session. Under the Kubernetes runtime the pod is shorter-lived than the session: the
daemon releases an issue's pod once no role of it has a turn in progress or a turn due for ten
minutes and no working copy or bookmark of its workspace holds a commit that origin does not hold,
nor the working copy a change, and the next wake for one of its roles — a
task, a notice, a message to the role or to its session, or a CI settlement on the pull request's
head — brings the pod back and resumes the same sessions where they stopped. A commit that no
working copy and no bookmark reaches, such as a side head, is not kept.

| Phase | Worker | What it does | GitHub identity |
| --- | --- | --- | --- |
| `awaiting_person` | none | The root keeps its admission slot while its live architect waits for and reads a person's answer to a question on the root. | none |
| `awaiting_children` | none | A parent whose phases started waits here while Dispatch shows an open child under it. It holds no admission slot, Dispatch shows it `in_progress`, and no role of it works. It goes back to the phase it held once no child is open, a held test, review or acceptance as the first step of its plan after the implementer's (`testing` on the default steps) unless its pull request merged during the wait. | none |
| `planning` | planner | Writes the implementation plan into the issue's `plan.md` document. | review App |
| `implementing` | implementer | Writes the change, proves it works, pushes `legion/<KEY>` and opens the pull request. | implement App |
| `testing` | tester | Runs the changed surface for real, tries to break it, judges whether the tests would catch what breaks, and reads CI for everything static; reports `pass` or `fail`. | review App |
| `reviewing` | reviewer | Reviews the pull request and submits an approval of the head, or changes requested. | review App |
| `accepting` | the architect | Where the issue's plan has the step `acceptance:owner`: reads each check of the issue's Verification document with its latest result, the tester's handoff and the reviewer's approval of the head where those steps come before the acceptance, and accepts the issue (on to the task's next step, or to retro where the acceptance is its last step) or sends it back to an earlier step of its task. The acceptance is the step of the issue's own architect, never of an architect above it: the daemon tells that architect the acceptance as an `owner-step` notice at the move into `accepting`, and tells it again when no turn of it heard the step (see [An acceptance waits and its architect says nothing](/legion/legion/troubleshooting/#an-acceptance-waits-and-its-architect-says-nothing)). The daemon refuses the acceptance while an issue beneath it is still in the workflow, and an open child moves it to `awaiting_children`. No worker holds this phase; the issue's Dispatch status stays `needs_review`. | review App |
| `retro` | implementer | Writes down what the work taught, as one comment on the issue, and brings up to date whatever the repository's instructions require the pull request description to say about the paths it changes. It commits nothing. | implement App |
| `merging` | merger | Reads the pull request and merges it itself, at the head it read and under a message it writes, which GitHub completes under the base branch's own rules. The merge closes the issue; a root whose tree still runs records the merge and stays here until the last other issue of its tree is done or parked. | implement App |

A failed test or a review that requests changes sends the issue back to `implementing` from
testing or review, and the change goes through the issue's steps after the implementer again: in
the default steps, the tester before the reviewer sees it. A head that starts conflicting with its
base moves no phase ([below](/legion/legion/concepts/review-signalling/#review-signalling)). Red CI sends nothing
back from anywhere: the review round and CI are two rules, each read on its own.
The round reads no check's conclusion, since the reviewer reads the code commit's checks on GitHub
before it approves ([review signalling](/legion/legion/concepts/review-signalling/#review-signalling)). An approved head that GitHub holds
blocked keeps the issue in `reviewing` while a check or a commit status of that head is still
running, while GitHub has not yet computed whether the head merges cleanly, and while GitHub holds
a review request open on the pull request. Once the head is mergeable, nothing of it runs, its own
checks have concluded and no review is asked for, the approval ends the round even though GitHub
still reports the head blocked: that state is GitHub's answer to the reader, and a rule about the
reader or another pull request's checks on the same commit can hold it where the merge would not
be held. The merger's merge is then what GitHub answers, accepted or refused with its reason,
and the merger brings a refusal to the architect. What a red check does is reach the architect
that owns the issue, the worker of the issue's current phase and the implementer, as one message
naming each check and its conclusion; and hold the merge, where GitHub applies the base branch's
own required checks.

