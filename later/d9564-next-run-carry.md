# D 9564 candidate: next-run and evidence decisions

Candidate `9564e8757c78b993e64c3e8beeeca6236896ba44` is not yet frozen.
The complete diff from `8f5c304362c44c4b17773c30b19cf9a40c3676d9` is `d8f5c-to-9564.patch`: one test file, `packages/claude-envoy/tests/transcript-sources-codex.test.ts`.
No running product path changes.
Spec v47 and Verification v42 still define placement.

No mixed check has a qualifying prior pass, so this list carries no check pass.
The final full D list and its controls remain to run once the head is frozen.
The prior source-only list `d-8f5c-run-carry.md` remains the complete requirement mapping, with the architect's 060ab97a additions.

## Next invocation

| Behavior | Decision | Reason |
| --- | --- | --- |
| `follows/lost-controller-lane` | run | No previous behavior result. Run 52585722079 refused at the live baseline because the fixture expected a nested envelope. The repaired parser follows the recorded top-level HTTP response and passed an independent source review. |
| Other final D local behaviors | not in this narrow invocation | They are not marked pass or waived. All final D rows and genuine controls remain pending. |
| Positive torn-sent observations | retained at 8f5c only | Both orders have real runs, but genuine negative controls and independent evidence review remain missing. No qualifying check is carried. |
| Positive container record-before-answer/direct observation | retained at held 8f5c only | Raw archive was decrypted and read. Independent crosscheck pending; no negative control or other kind/cut was run. No qualifying check is carried. |
| Eleven main compatibility suites | retained as package compatibility evidence at 8f5c | The exact eleven main suites passed in run 52589670198 against 8f5c. This is not a check pass or actual-host evidence. No rerun in the narrow lost-lane invocation. |

The new plain driver `ee5aad064c5ede2f1492af3cba0df04a5969e5c7` is package-equal to 9564 and qualifies all 57 plain matrix selections with no driver type diagnostics.
It includes the repaired lost-lane response parser and the new role/Stop fixtures; the latter have separate source reviews and receive no run from this invocation.
Ten unrelated dependency type diagnostics remain; no whole-tree type pass is claimed.
