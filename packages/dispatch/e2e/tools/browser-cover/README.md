# Browser coverage

Run these commands from `packages/dispatch`.
To collect JavaScript and Go coverage, use a commit that contains the browser shard driver.

- `bash e2e/tools/browser-cover/run.sh <sha> <real|stub> <shard> <shards>` runs one shard.
- `bash e2e/tools/browser-cover/all.sh <sha> <real shards> <out dir>` requires a positive integer count and submits one build Job per real shard plus one stub Job.

The launcher requires Bash, `kubectl`, `jq`, GNU tar, `gzip`, `base64`, `awk` and standard GNU command-line tools.
The local packaging test also requires Python 3 and `yq` v4. It runs the same `assemble.py` shipped with the Job.
Keep new payload helpers in `plant/` with a `.plant` suffix. The renderer packs these files and the assembler, and strips `.plant` on the worker.

## Operator inputs

Both commands use the operator's kubeconfig and the same environment:

- `BS_NAMESPACE` is the build namespace for the Jobs. Supply its Kubernetes DNS name.
- `BS_MANAGER_CONTEXT` is the context that can submit Jobs in `BS_NAMESPACE`.
- `BS_WORKER_CONTEXTS` is a JSON object keyed by the names MultiKueue reports in `.status.clusterName`, such as `{"example-worker":"example-worker-context"}`. It may be `{}` only with `BS_LOG_PROJECT`. Those contexts read worker pods and logs in the same namespace.
  Before admission, the launcher checks that the manager and every configured worker context exist by exact name in the local kubeconfig.
  This check does not contact workers or verify their credentials. Contexts can share an account.
- `BS_STORAGE_CLASS` is the work volume's storage class and `BS_NODE_SELECTOR` is a JSON object of node labels. Pass `{}` to select no node labels.
- Set `BS_RUNTIME_CLASS` to a sandbox runtime approved for building and running the selected commit. The launcher checks the name, not whether the runtime isolates the Job. Do not select an unsandboxed runtime.
- `BS_JOB_OWNER`, `BS_JOB_PROJECT`, and `BS_LABEL_DOMAIN` supply the build farm's accounting labels and label domain.
- Set `BS_DRY_RUN=1` to check admission without creating Jobs. The manager must set `spec.managedBy` to `kueue.x-k8s.io/multikueue`.
- If worker logs also go to Google Cloud Logging, set `BS_LOG_PROJECT` to enable that fallback with the operator's existing logging access.
  With it, a Job on a worker that `BS_WORKER_CONTEXTS` does not name also gives a result: the launcher reads the Job's end on the manager and the log in Cloud Logging. Without the whole log, or where the Job did not complete, the result is unknown.

Except for a dry run, success requires one complete result for the requested commit, stack and shard, a successful suite and at least one passing row with mapped source coverage.
JavaScript coverage is sufficient. A real-stack row can also qualify with per-row Go coverage alone, excluding the coverage collector itself.
The launcher refuses a missing, empty or ambiguous result before writing the result file. A failed shard makes `all.sh` fail after all shards finish.

On exit, the launcher asks the manager to delete the Job without waiting for deletion.
If the request fails, it identifies the Job, manager context and namespace and preserves the shard's exit status.
Reuse the same kubeconfig selection, including a command-scoped `KUBECONFIG`, and verify the Job identity before retrying cleanup.

## Historical replay

Unlike general coverage collection, historical replay requires both coverage and timing rows from `c89f1689fdcb5c82da5b73da42e5a3df68f4e2a0`.
Set `BS_REPO` to a local clone of `cybermonklabs/legion` containing that commit.
The replay reads source at this fixed revision. It does not check that the coverage and timing rows came from it.

```sh
python3 e2e/tools/browser-cover/replay.py <coverage dir> e2e/tools/replay/rows.tsv e2e/tools/replay/changes.json <out dir> e2e/tools/replay/defects.json
```
