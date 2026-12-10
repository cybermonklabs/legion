# The providers Secret

This subsection is the retired TypeScript daemon's;
for the pods Legion runs today see [Anatomy of a Sandbox pod](anatomy-of-a-sandbox-pod.md#anatomy-of-a-sandbox-pod), and for what an operator gives the live runtime [Operator configuration](operator-configuration.md#operator-configuration).

`legion-<project>-providers` (where `<project>` is `legion.yaml`'s `project` lowercased with non-alphanumerics removed) is created per deployment, never by the daemon, with one key per variable OMP or the extension reads:
`ANTHROPIC_API_KEY`, `GEMINI_API_KEY`, `OPENAI_API_KEY`, `DISPATCH_TOKEN`, and `ENVOY_TOKEN` when the Envoy listener requires a bearer.
It is mounted read-only into every main container, and every pod's `ENVOY_TOKEN_FILE` points at its `ENVOY_TOKEN` key
— so a daemon that runs outside the cluster over a kubeconfig and has an `envoy_token_file` must put that same token in this Secret, or its pods' listener calls are refused.
The daemon cannot `get` or `list` Secrets through the API (its Role grants neither).
The orphan sweep never touches it: the sweep deletes only the per-pod Secret named after an orphan pod.
Nothing else belongs in it — every worker pod mounts the volume and the shim exports each file that has no `<NAME>_FILE` pointer in the pod into the OMP child's environment, so a GitHub App private key here would reach every worker.
And a key must not be named like a variable the pod already carries
— `OMP_SESSION_STORAGE`, `OMP_SESSION_SQL_DSN_FILE`, any `LEGION_*`, `DISPATCH_URL`, the deliberately empty `GH_TOKEN`:
that export lands over the pod's own environment, so such a key would replace the daemon's value without anything saying so (a stale `OMP_SESSION_STORAGE=file` would quietly move a Postgres deployment back to files).
The shim refuses to start instead, before Oh My Pi is spawned, with a message naming the key and its file (`legion worker-shim: --provider-env-dir key OMP_SESSION_STORAGE
(/var/run/legion/providers/OMP_SESSION_STORAGE) is already a variable of this pod's environment; …`);
the pod is `Failed` and the daemon counts the launch failure as it does any other.
A key the pod reads through a `<NAME>_FILE` pointer (`DISPATCH_TOKEN`, `ENVOY_TOKEN`) is skipped, not refused.
