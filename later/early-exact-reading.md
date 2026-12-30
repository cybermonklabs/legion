# Exact no-direct listener comparison

## Plan before completed results

Question: does the listener candidate recover a topic post for released plugins when no direct message exists at registration, without another visible old copy? Compare three real hosts on candidate1b38c3b6 and base2241f3a0 using driver9ce4f057. Both named listener processes stop, then the offline post P is stored, then both restart. The old handled record is retained except its resume field is removed. Before return, no consumer or resume record exists, follows remain, stopped is false. Once the real host registers, the direct subject must still be empty. Record its consumer config before asserting candidate start1 or base start beyondP. Store the first direct D1 only after this boundary.

Read every raw wire copy, received/done array, visible conversation and host version/pins. Expected T1/P/D1 counts: base1/0/1 and candidate1/1/1. Candidate replays T1 at wire but must not show another T1. Unexpected gap/loss notice or unnamed wire copy fails. A missed registration/stop premise is setup-unqualified. Synthetic removal of resume is labelled synthetic and never described as spontaneous released-host loss. No final C/D/E check pass is inferred.

All six selectors, isolated bundle and strict driver types passed; independent source/lifecycle reread found no remaining blocker. Candidate fixture d17694d9; base fixturecc2bc64c. Await workflow completion events; no polling or rerun.

## Results

Both runs completed, and a fresh reader read the raw files of all six subcases: [candidate 52508870644](https://github.com/cybermonklabs/legion/actions/runs/52508870644) and [base 52509201054](https://github.com/cybermonklabs/legion/actions/runs/52509201054).

| Host | Listener | T1 / P / D1 stream sequence | Consumer start | Copies after the return | Shown T1 / P / D1 |
| --- | --- | --- | --- | --- | --- |
| Oh My Pi | candidate | 3 / 4 / 7 | 1 | 3, 4, 7 | 1 / 1 / 1 |
| Claude Code | candidate | 3 / 4 / 7 | 1 | 3, 4, 7 | 1 / 1 / 1 |
| Codex | candidate | 4 / 5 / 8 | 1 | 4, 5, 8 | 1 / 1 / 1 |
| Oh My Pi | base | 3 / 4 / 7 | 7 | 7 | 1 / 0 / 1 |
| Claude Code | base | 3 / 5 / 8 | 8 | 8 | 1 / 0 / 1 |
| Codex | base | 4 / 5 / 8 | 8 | 8 | 1 / 0 / 1 |

On each released host the base listener starts the returned session behind the topic post P, and P never shows. The candidate starts it at 1, and P shows once. T1 comes again on the wire and shows no second line. Every copy has one `received` and one `done`; there is no gap or loss notice.

The two fixture trees have the same drivers and the same plugin packages. They differ in the listener's `api.go`, `session_delivery.go`, one test and one build file. The two arms' other built programs have different hashes, which nobody explained, so "only the listener differed" is not shown.

Not shown by this pair: a natural loss of the `resume` field, a deleted replay file, a longer conversation, expired handled records, or any behaviour of the final C, D or E.
