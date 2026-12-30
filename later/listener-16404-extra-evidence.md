## Listener-only concurrent answers, then expiry and return

The implementer's build-service run `20261229T204305Z-2c9835146c71-d289` tested exact `2c9835146c71a7fc5d2b3f5dba80ead7bc4234a2`, tree `fc1000f434ee62e628eb77de4ea9c30c12c6cebe`. The tester read the recorded command, extra test body, control replacement and all six outcomes in `dueproofs.qNx4q0/surface-16404/together/run-1/run.log`.

`TestASessionThatAnsweredItsMailTogetherIsToldOfNoLossOnceItExpired` answered all 16 messages, including the last, waited for their acknowledgements and answer judgment, stopped the listener, aged/purged those messages, and returned through the next listener. The head produced no missing-mail notice in three repetitions. Replacing only `settleAnswered`/`writeAnswers` with the pre-#16404 per-answer write produced the exact false-loss assertion in all three control repetitions, with no other failure. Vet was clean and the command exited zero after judging the expected controls.

This is the implementer's listener-only proof, read by the tester, not a new tester-owned host run. Expiry used a clock and the rig's purge; it is not autonomous JetStream MaxAge evidence. The extra test belongs to the next listener change. No result or pass is recorded for mixed check `c-gaps`.
