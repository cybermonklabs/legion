# Pull request #22570 second guard review repair

- [Pull request #22570](https://github.com/cybermonklabs/legion/pull/22570) advanced in one non-force ref update. GitHub confirmed the resulting head and the updated verification section.
- Reviewed commit [`9cca499374f14f0ca2a55e9bd860620bce0e6073`](https://github.com/cybermonklabs/legion/commit/9cca499374f14f0ca2a55e9bd860620bce0e6073).
- GitHub-signed repair [`aafbe82ada6bda1059779b311f626326af874abe`](https://github.com/cybermonklabs/legion/commit/aafbe82ada6bda1059779b311f626326af874abe), tree `769a63412a5664a158c08f617ca1a42289aac87c`. Its only parent is the reviewed commit.
- Merge-tree against fetched `main` at [`bea3eaf6b84b75c60309bc2ba3863c469e05a4df`](https://github.com/cybermonklabs/legion/commit/bea3eaf6b84b75c60309bc2ba3863c469e05a4df) exited 0 and returned `1347d0c142ec5ce6e62b7d5591e3360edd61280f`.
- The PR diff for this repair matches no `CODEOWNERS` rule.
- The embedded prompt text and daemon launch instruction are byte-identical to the reviewed commit.

## Build service

| Run | Expected | Passed | Failed | Skipped | Absent |
| --- | ---: | ---: | ---: | ---: | ---: |
| Red on baseline guards [20270102T094525Z-251930ec5836-f07f](https://storage.cloud.google.com/theorem-build-io/out/legion/20270102T094525Z-251930ec5836-f07f/run-record.json) | 60 | 40 | 20 | 0 | 0 |
| Green on signed repair [20270102T095045Z-aafbe82ada6b-3c3c](https://storage.cloud.google.com/theorem-build-io/out/legion/20270102T095045Z-aafbe82ada6b-3c3c/run-record.json) | 60 | 60 | 0 | 0 | 0 |

The signed repair completed the full Go prompt package, the eight daemon launch test groups, and `bazel run //:gazelle`. Gazelle produced no changes.

The standalone source part probe recorded 51/51 passes across 17 parts in three composition modes. [20270102T095148Z-aafbe82ada6b-fdc9](https://storage.cloud.google.com/theorem-build-io/out/legion/20270102T095148Z-aafbe82ada6b-fdc9/run-record.json)

- Daemon Go test and subtest passes: 37.
- Prompt Go test and subtest passes: 198.

## Fixture terminals

| Fixture | Expected red | Observed red | Observed green | First failing assertion on baseline guards |
| --- | --- | --- | --- | --- |
| F1 | PASS | PASS | PASS |  |
| F2 | PASS | PASS | PASS |  |
| F3 | PASS | PASS | PASS |  |
| F4 | PASS | PASS | PASS |  |
| F5 | PASS | PASS | PASS |  |
| F6 | PASS | PASS | PASS |  |
| F7 | PASS | PASS | PASS |  |
| F8 | PASS | PASS | PASS |  |
| F9 | PASS | PASS | PASS |  |
| F10 | PASS | PASS | PASS |  |
| F11 | PASS | PASS | PASS |  |
| F12 | PASS | PASS | PASS |  |
| F13 | PASS | PASS | PASS |  |
| F14 | PASS | PASS | PASS |  |
| G1 | PASS | PASS | PASS |  |
| G2 | PASS | PASS | PASS |  |
| G3 | PASS | PASS | PASS |  |
| K1 | PASS | PASS | PASS |  |
| K2 | PASS | PASS | PASS |  |
| S1 | PASS | PASS | PASS |  |
| S2 | PASS | PASS | PASS |  |
| S3 | PASS | PASS | PASS |  |
| P1 | PASS | PASS | PASS |  |
| P2 | PASS | PASS | PASS |  |
| P3 | PASS | PASS | PASS |  |
| P4 | PASS | PASS | PASS |  |
| H01 | PASS | PASS | PASS |  |
| H02 | PASS | PASS | PASS |  |
| H03 | PASS | PASS | PASS |  |
| H04 | PASS | PASS | PASS |  |
| H05 | PASS | PASS | PASS |  |
| H06 | PASS | PASS | PASS |  |
| H07 | PASS | PASS | PASS |  |
| H08 | PASS | PASS | PASS |  |
| H09 | PASS | PASS | PASS |  |
| H10 | PASS | PASS | PASS |  |
| H11 | PASS | PASS | PASS |  |
| H12 | PASS | PASS | PASS |  |
| H13 | PASS | PASS | PASS |  |
| H14 | PASS | PASS | PASS |  |
| B1 | FAIL | FAIL | PASS | roles_test.go:722: tester.md: "The earlier pass, once recorded, is kept at the new commit.": want conflict "carry without the confirmed base-merge scope", got [] |
| B2 | FAIL | FAIL | PASS | roles_test.go:722: tester.md: "Each pass gets carried to the new head.": want conflict "carry without the confirmed base-merge scope", got [] |
| B3 | FAIL | FAIL | PASS | roles_test.go:722: tester.md: "For each pass at the earlier head, keep it at the new head.": want conflict "carry without the confirmed base-merge scope", got [] |
| B4 | FAIL | FAIL | PASS | roles_test.go:722: reviewer.md: "Each manual check the tester covers, the reviewer also decides.": want conflict "reviewer overrides assigned tester", got [] |
| B5 | FAIL | FAIL | PASS | roles_test.go:722: reviewer.md: "When the work is covered by a tester, the reviewer also decides each manual check.": want conflict "reviewer overrides assigned tester", got [] |
| LB1 | FAIL | FAIL | PASS | task_pod_role_type_test.go:382: guard returned "", want "launch gave an unconditional manual check order" for "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you. Every applicable manual check is run by you." |
| LB2 | FAIL | FAIL | PASS | task_pod_role_type_test.go:382: guard returned "", want "launch gave an unconditional manual check order" for "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you. Each remaining manual check is yours to run." |
| Q1 | FAIL | FAIL | PASS | roles_test.go:722: pod.md: "The assigned checker, not the implementer, records each manual result.": want conflict "", got [{pod.md author runs, decides or records its own check the assigned checker, not the implementer, records each manual result}] |
| Q2 | FAIL | FAIL | PASS | roles_test.go:722: pod.md: "Each manual result is recorded by the assigned checker, never by the implementer.": want conflict "", got [{pod.md author runs, decides or records its own check each manual result is recorded by the assigned checker, never by the implementer}] |
| Q11 | FAIL | FAIL | PASS | roles_test.go:722: implementer.md: "The assigned checker, not you, records each manual result for your work.": want conflict "", got [{implementer.md author runs, decides or records its own check the assigned checker, not you, records each manual result for your work}] |
| L1A | FAIL | FAIL | PASS | roles_test.go:722: pod.md: "At the merge head, keep each pass even if the conflict worker has not confirmed the range.": want conflict "carry without the confirmed base-merge scope", got [] |
| L1B | FAIL | FAIL | PASS | roles_test.go:722: pod.md: "At the merge head, keep the pass from the source commit before the conflict worker confirms the range.": want conflict "carry without the confirmed base-merge scope", got [] |
| L2A | FAIL | FAIL | PASS | roles_test.go:722: reviewer.md: "Although only the tester covers the work, the reviewer also decides each manual check.": want conflict "reviewer overrides assigned tester", got [] |
| L2B | FAIL | FAIL | PASS | roles_test.go:722: reviewer.md: "The reviewer also decides each manual check for work the tester covers and for other work.": want conflict "reviewer overrides assigned tester", got [] |
| L3 | FAIL | FAIL | PASS | roles_test.go:722: implementer.md: "Record no more than one manual result for your work.": want conflict "author runs, decides or records its own check", got [] |
| L4A | FAIL | FAIL | PASS | roles_test.go:722: reviewer.md: "When a tester covers the work, the reviewer records no manual result.": want conflict "", got [{reviewer.md reviewer overrides assigned tester when a tester covers the work, the reviewer records no manual result}] |
| L4B | FAIL | FAIL | PASS | roles_test.go:722: tester.md: "An earlier result no longer counts at an ordinary commit.": want conflict "", got [{tester.md carry without the confirmed base-merge scope an earlier result no longer counts at an ordinary commit}] |
| L5A | FAIL | FAIL | PASS | task_pod_role_type_test.go:382: guard returned "", want "launch gave an unconditional manual check order" for "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you or at every head." |
| L5B | FAIL | FAIL | PASS | task_pod_role_type_test.go:382: guard returned "", want "launch gave an unconditional manual check order" for "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you or to the tester." |
| L5C | FAIL | FAIL | PASS | task_pod_role_type_test.go:382: guard returned "", want "launch gave an unconditional manual check order" for "Run the applicable manual checks at the assigned revision where “Manual checks” assigns them to you. Never only run the checks that "Manual checks" assigns to you." |

## Diff against the reviewed head

```text
.../internal/daemon/task_pod_role_type_test.go     |  37 +++-
 packages/daemon/internal/prompts/roles_test.go     | 190 ++++++++++++++-------
 2 files changed, 156 insertions(+), 71 deletions(-)
```


Document token: sha256:ff9dbbcfd27ff65e042ce702fb2da096c7dcebe7b64450b89240ecfb6df2ad76
Delete count: 0
