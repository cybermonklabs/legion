# Tester-10's notes, task sources-components, #21551 at 0c94ccfd6352

- Play: `packages/envoy/cmd/dispatch/twobuild_tester10_test.go` in commit dc6a75eae9c6 (a child of 0c94ccfd6352 that adds only the test).
- Run 3 passed: 20270102T072357Z-dc6a75eae9c6-be9d. Its full test log is in gs://theorem-build-io-us-central1/results/legion/20270102T072357Z-dc6a75eae9c6-be9d/artifacts.tar.gz, in `ordinary/testlogs/.../test.log`.
- `observed.txt` and `control.txt`: the drafts for `dispatch result --check c-values-kept`.
- Left: the answer of the second fresh reader (CrossCheckSources2), the result, the thread comment, the handoff.
- `implementerProof`: implementer-10 has no recorded c-values-kept yet, and runs the two-build test at 0c94ccfd6352. The body of the pull request is being corrected (migration number, heads, the 410 answers).

## 08:47Z
- Run 4 (commit a0dd01efe5c2, branch scratch/INFRA-10507-tester-10-run4) runs on the cluster since 08:38Z beside v106.0.1 and v102.0.0. Its results: gs://theorem-build-io-us-central1/results/legion/, the directory that ends in a0dd01efe5c2-<four characters>.
- Call the runner with GIT_DIR unset: with it set, legion-remote-test refuses its cached clone ("is not a bare mirror").
- Second fresh reader: no defect. Its two reasons to hold are answered: components and component_facts refer to projects(key) with no update action, so a key cannot change (run 4 also tries it); v102.3.0's architecture package is the same as v102.0.0's. Older pages read only repo and deleted of settings.architecture_source.updated.
- CI at 0c94ccfd6352 is red by open_head_states_test alone, which ran out of time; main split it in #22879.
- Left: run 4's log, the result, the thread comment, the handoff.
