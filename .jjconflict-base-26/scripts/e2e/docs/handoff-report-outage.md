# handoff-report-outage.sh

Run the real Oh My Pi `legion handoff_complete` tool with the Legion daemon, Dispatch, PostgreSQL and NATS on the [single-node live rig](../../../packages/daemon/internal/daemon/RIG.md).
The default run uses a scripted model; `--gateway` uses a real model in Oh My Pi. GitHub is a stand-in in both runs.

```sh
LEGION_OMP_PATH=/opt/omp/bin/omp \
  LEGION_TEST_PG_DSN='postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable' \
  bash scripts/e2e/handoff-report-outage.sh
```

Use the [live rig prerequisites](lib/live-rig.md), including a private loopback PostgreSQL with the extensions and privileges scratch Dispatch uses.
The rig needs Git and jj for the worker's local workspace and origin, plus Bun with the checkout's dependencies installed.
The default run needs no model key. Neither run uses a deployed Dispatch.
The script prints the evidence directory; its named subdirectories hold the daemon and pane logs and the receipts read from `GET /api/v2/issues/{key}/runs/{id}/report`.
The script fails if its test is missing or skipped.

| Driver subtest | What it checks |
| :--- | :--- |
| `outage` | Hold ready until Dispatch acknowledges the implementer's binding, then hold the pane's original turn and stop the daemon. Release one real tool call. Dispatch returns one accepted receipt and writes one handoff and one acceptance event; no tester starts. On restart an unavailable GitHub read leaves the same receipt accepted. Once GitHub answers again, the same receipt becomes applied and the tester takes its task, without another completion call or a second implementation run. |
| `returned-report` | Dispatch accepts the report while the daemon is down. After restart, the daemon sees a different pull request head, returns the receipt and sends the reason and the original task identity to the same session. After the evidence changes, the worker sends the same facts with `after_receipt` from that notice. A new receipt is applied and the tester starts. |
| `late-binding-in-reused-session` | The tester sends the work back, and the same implementer process and session get a second task. Hold Dispatch's binding reply until the task reaches the model. After the reply, submitting a changed completion with the old identity still targets the old run and is refused. The unbound turn then completes through the legacy route, leaving the old receipt unchanged and no direct receipt for the second run. |
| `in-flight-report-wins-relaunch` | Hold the original pane's report request after receiving it, then kill that exact worker process group. Hold the daemon's retirement request, let Dispatch accept the report, and release retirement. Dispatch returns the standing receipt instead of retiring the launch. The tester starts without a replacement implementer. |

Pass one subtest name to run it alone, for example `bash scripts/e2e/handoff-report-outage.sh outage`.
The test holds actual requests or model turns to establish ordering; it does not infer that nothing happened from a quiet interval.

On an unpatched checkout with only the proof files added, run `bash scripts/e2e/handoff-report-outage.sh --baseline` with the same prerequisites.
This test passes only if the old tool attempts to read its daemon during the outage and returns an unreachable error after its retry budget, with no receipt, handoff or next worker.
A baseline pass is evidence of that refusal, not evidence that outage reporting works.

## Real model in a build Job

Use the same off-box build and isolated services as for the default proof. With the remote test runner, select a gateway-authorized build workload and pass `--model-gateway --model-audience "$GATEWAY_AUDIENCE" --expected-tokens "$EXPECTED_TOKENS"`.
The runner opens the pod's gateway route and installs `/work/bin/model-token`, which reads an identity token for the Job's Google service account from the metadata server. The network route does not authorize an identity on its own.
Take `GATEWAY_BASE_URL` and `GATEWAY_AUDIENCE` from the deployment's gateway guide, and choose `MODEL_ID` from the identity's allowed Anthropic models. The base URL ends before `/v1`.
Inside the Job, leave shell tracing off. Oh My Pi reads the helper's output directly; the token does not appear in the Job manifest, shell arguments, or evidence.

```sh
: "${GATEWAY_BASE_URL:?}" "${MODEL_ID:?}"
unset LEGION_E2E_MODEL_KEY_FILE
export LEGION_E2E_MODEL_BASE_URL="$GATEWAY_BASE_URL" LEGION_E2E_MODEL="$MODEL_ID"
export LEGION_E2E_MODEL_KEY_COMMAND=/work/bin/model-token
bash scripts/e2e/handoff-report-outage.sh --gateway
```

Use the Job's isolated `LEGION_TEST_PG_DSN`. The remote runner's `--omp` provides `LEGION_TEST_OMP`; set `LEGION_OMP_PATH` to that executable. If using a prebuilt kit, follow the [live rig's prebuilt route](live-rig-smoke.md#live-rig-smokesh).
If a runner already has an approved model credential file, set `LEGION_E2E_MODEL_KEY_FILE` to that path and unset `LEGION_E2E_MODEL_KEY_COMMAND` instead.
Do not run the token command on its own or print the contents of a credential file. A Job with no authorized route cannot run the gateway proof; do not substitute the stand-in.

`TestGatewayHandoffReportSurvivesDaemonOutageLive` asks the actual implementer to verify the pushed head and an implementation file in its own working copy.
Its shell tool sends those bytes to a loopback work check. The driver holds the reply, sees the implementer working, stops the daemon, and only then answers the work check.
The model then calls the original `legion handoff_complete` tool. The original session transcript identifies the one call, its model and its successful receipt, and the driver reads the same accepted receipt from Dispatch with the daemon still stopped.
After restart the same receipt is applied and one tester takes the next step. The driver checks that the implementer did not launch or complete a second time.
Keep `proof.log` and `model.txt` from the script's printed evidence directory, and `TestGatewayHandoffReportSurvivesDaemonOutageLive/gateway-handoff.json`, the receipt files, and the daemon and pane logs under that directory. Do not publish raw pane logs.
