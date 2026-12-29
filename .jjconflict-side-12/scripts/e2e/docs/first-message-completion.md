# first-message-completion.sh

This proof runs the whole daemon with a real listener, scratch Dispatch, PostgreSQL, NATS and local Oh My Pi workers.
A future tester starts on a retained message and tries to complete the implementer's current phase through the Legion tool.
Its request must be refused without advancing the issue or recording a completion: the daemon's record of the issue names no completion phase for this tester's claim, which runs no run at the issue's generation, so the tester's Legion tool refuses the completion before it sends the completion request.
The real implementer then completes its own phase as a positive control.
The model and GitHub responses are stand-ins; Dispatch holds the handoff records.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/first-message-completion.sh
```

The workers run locally, not in Kubernetes.
Set `FIRST_MESSAGE_COMPLETION_EVIDENCE_DIR` to keep the transcript.
For inputs and teardown see [lib/live-rig.sh](lib/live-rig.md).
