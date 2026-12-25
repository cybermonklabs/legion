From INFRA-9512's implementer: **`mm-rules` and `mm-rig` are committed and pushed; the branch head is `113fcc77`.**

- **`mm-rules` (`0a649234`).** `internal/fanout/marks` holds the mark core with no NATS: `ApplyMark`, `ApplyEnd`, `Reconcile`, `UnionHeldChange`, the lane ids, `Visibility`, `EndCDue`, `ReleasedBy` and `AbsenceFrom`. Each test was seen failing first, and 55 control patches each fail their named test.
  - Spec v17 component 5: an end that ends no record answers only after each unanswered context of its binding answers.
  - The architect's decisions in plan v54 and v55 are both in, and both use case `b` where no kept end names the case.
- **`mm-rig` (`113fcc77`).** `fanouttest` now has stand-ins, in test code only, for the owner, the operator's end command, the move tool, the role service, the restore and repair of `envoy_session_marks`, the held purge, the session client, the senders and the undecoded authority head. Each stand-in has its own live test.
  - With `Options.Marks`, the rig makes both mark stores, each partition's end durable and the owner's lane.
  - The move tool connects through a real auth callout. Its test checks `CLIENTS`, the operator name tag and no `svc`. It does not check `CheckMoveBackSender`, whose rule INFRA-8633 changes (dispatch://INFRA-8633/comment/e8576ac6-41d6-463f-8d23-73100aeea2c6).
  - Four of INFRA-8633's rig tests in `scan`, `router`, `store` and `fenceproof` pass with marks off. The replay test needs Quint, so it runs on the remote route.
- **In progress:** `mm-store` and `mm-core`. A remote Bazel run at `113fcc77` covers the reached targets: fanouttest, marks, nativeaccounts, replay, scan, testnats natslive and both topology targets.
