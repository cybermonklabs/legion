# prepush-strace-control.sh

Stage 2 of the prepush strace control: the counted series, which this script records and does not classify.

```sh
bash scripts/e2e/prepush-strace-control.sh     # → "prepush strace control: PASS in <n>s: six runs recorded, ... (evidence: <dir>)", exit 0
gh workflow run e2e.yaml --ref <branch> -f script=prepush-strace-control     # the same, on a GitHub-hosted runner, at the branch's head
```

It runs only after [Stage 1](./prepush-strace-experiment.md) distinguished the arms, on the pull request's final head, once the lint run at that head has passed and the pull request is ready.
The dispatch takes a branch, not a commit, so `revisions.env` binds the run's `HEAD` and the hosted run's `GITHUB_SHA` to the head it ran at.
`.github/e2e-scripts.json` lists it as a hosted proof with `dispatch_only: true`, for Stage 1's reason; its 90-minute limit is a first-run ceiling, not a measurement, and each run's own time is in its `seconds` file.

It readies everything as Stage 1 does (`ps_setup`, [the helpers' document](./prepush-strace-helpers.md)): the base recipe derived from the checkout's with `source.json`'s `patches` emptied, both recorders built by their own recipes' `install.sh`, the corrected recipe built again into another directory to the same SHA-256, the helpers compiled, the overlay written and the test environment fixed.
Then it freezes the commands, the environment, both binaries, the helper, the launcher and the supervisor before its first run (`frozen.sha256`), and runs, one at a time, three base fault arms and then three corrected fault arms (`run-order.txt`).
Each run is the same command with the same overlay bytes and that arm's launcher in `LEGION_PREPUSH_STRACE`:

```sh
cd packages/daemon && env -i <test-environment.env> LEGION_PREPUSH_STRACE=<arm>/launcher \
  go test -json -count=1 -timeout 20m -overlay <overlay.json> \
  -run '^TestPushStepTrustsNoUnlistedDestination$/^jj_git_push$/^a_served_repository_the_role_lists_itself$' ./internal/leakguard
```

The one `-timeout` is fixed in the script and equal in both arms: it covers the rig's own five-minute bound of each of the case's two pushes and the kits' builds, and changes no bound of the rig or of the push.
After the last run the script checks the frozen inputs again.
It passes once all six runs are recorded and the inputs are unchanged, whatever each run's outcome.

It counts nothing itself.
`forced-go.sh` v3 classifies the downloaded evidence later, each run's native stream and exit in its replay form, as each run's `replay.env` names them: `FORCED_GO_EVENTS=runs/<run>/events.jsonl FORCED_GO_EXIT=<exit>`.
An observation needs the outer tracer's witness that the selected `PTRACE_GETSIGINFO` returned the injected `ESRCH` before the helper's kill, in the run's `launches/*/supervisor.log` and `outer.trace`.
A base observation counts only with the real `ptrace(PTRACE_LISTEN,…): Input/output error` and the failure at the original destination assertion with the push's exit `1` or `-1`, recorded as observed; a corrected one only when the push lands and every existing assertion passes.
A missing witness or facility, a failure the helper made, or another failure is unknown, never a pass or a fail, and is never retried with the same inputs.

`PREPUSH_STRACE_EVIDENCE_DIR` (default a fresh directory under `TMPDIR`, kept and printed) keeps what Stage 1's does, with `runs/base-1` to `runs/corrected-3`, and no `stage1-result.json`.
GitHub's artifacts expire, so the job log and the `e2e-evidence` artifact are stored as one hashed packet before the independent read.
