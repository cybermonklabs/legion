# Scripts of INFRA-10513, change A of release 3 (pull request #22160)

This branch is not for main. It keeps what the runs of #22160 need.

- `packages/envoy/cmd/dispatch/twobuild_thread_follows_leave_proof_test.go` and its target `//packages/envoy/cmd/dispatch:proof_thread_follows_leave_test`: a server of `legion-envoy-v102.3.0` fills keys while the migration runs, under load. Run it with `"$LEGION_REMOTE_TEST" --ref <head of this branch> --bazel <target>`.
- `control_proof_test.go.txt`: the same test for main without the migration. It must fail at "our step".
- `commit2.sh <base> <branch> <proof file>`: makes such a branch on another base.
- `run7.sh <commit>`: the tests that the change reaches, in six Jobs. It reads and writes beside itself in `$TMPDIR/rt5`.
- `fails.py`, `match.py`, `summary.py`: read the logs of these runs.
- `follow-check.py`, `compare-follows.sql`: the check `c-follow` with the servers of release 1.
- `in_pod_proof_test.go.txt`: the first form of the test, for a run in the pod.
- `b-notes.md`: the notes for change B.
