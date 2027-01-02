# A preview of Dispatch with copied production issues

The preview runs Dispatch at a selected Legion commit with copies of operator-approved issues.
Two Jobs on the MultiKueue manager run in the namespace supplied by the deployment.
The operator copies issues from a dev box.

- **Build** (`build-job.yaml`, `build.sh`) checks out the commit, installs the pinned Bun, Go and Tailscale releases, and builds the contracts, dashboard and server.
  It prints a receipt with the commit, object, generation and SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`, `tailnet-join.sh`) requires a receipt for the configured bucket.
  It starts Postgres on loopback, the browser suite's harness with its dev sign-in on `127.0.0.1:8766`, and a Tailscale node with the deployment’s preview tag that serves it through `preview-proxy.ts`.
  The Job runs for up to six hours and its data lives in the serving pod.
- **Copy** (`preview-copy.ts`) reads the source with `dispatch api`.
  It uses the browser suite's client (`e2e/api.ts`) over `kubectl port-forward` to write as the people and sessions who wrote each item.

## The copy scope

Pass an approved JSON scope file to `serve.sh copy`.
`public_projects` lists the projects the copy may read, and `issues` lists the exact issue keys.
The included `scope.json` starts with empty lists.
This example uses an invented project and issue.

```json
{
  "public_projects": ["EXAMPLE"],
  "issues": ["EXAMPLE-1"]
}
```

## Who reaches it

The copy reaches the harness by `kubectl port-forward` to local port 8766, past the proxy: the
server answers only its own `Host`, `127.0.0.1:8766`, so any other local port is answered 421
`HOST_MISMATCH`. The operator needs permission to port-forward in the configured namespace.
On a worker's context, check with
`kubectl auth can-i create pods --subresource=portforward -n "$PREVIEW_NAMESPACE"`.

## What you need

- A kubeconfig whose current context is the MultiKueue manager and whose other contexts are the build workers.
  Use the cluster names, locations and project from the installation you operate.

- A `dispatch` command of pi-envoy 34.1.0, claude-envoy 20.1.0 or later for `copy`, which reads the source at `/api/v2`.

- A deployment profile in the environment with these inputs.
  Use the names and values from the installation's admission, scheduling and accounting policies.
  Each command refuses missing and empty values for the inputs it uses.

  | Commands | Required inputs |
  | --- | --- |
  | `build`, `serve`, `finish` | `PREVIEW_NAMESPACE` selects the Job namespace on the manager and workers. |
  | `build`, `serve` | `PREVIEW_MANAGED_BY` is the expected `spec.managedBy` from admission. `PREVIEW_OWNER` and `PREVIEW_PROJECT` supply the `owner` and `project` label values. |
  | `build`, `serve` | `PREVIEW_SESSION_LABEL`, `PREVIEW_SESSION_TITLE_ANNOTATION`, `PREVIEW_COMMIT_ANNOTATION`, `PREVIEW_KIND_LABEL` and `PREVIEW_SIZE_ANNOTATION` are Kubernetes metadata keys. |
  | `build` | `PREVIEW_BUILD_JOB_PREFIX` supplies `metadata.generateName` for build Jobs. |
  | `serve` | `PREVIEW_SERVE_JOB_PREFIX` supplies `metadata.generateName` for serving Jobs. `PREVIEW_TAILSCALE_TAG` is the Tailscale tag to advertise, such as `tag:example-preview`. |
  | `finish` | `PREVIEW_FINISH_JOB_PREFIX` is the literal prefix that eligible Job names must match. |

- `PREVIEW_BUCKET` for `build` and `serve`, set to the same Google Cloud Storage bucket name.
  The build worker needs permission to create objects there and the serve worker needs permission to read them.

- `PREVIEW_ARCHIVE_PREFIX` for `build`, set to an object prefix such as `previews/dispatch`.
  The build appends the commit, UTC timestamp and pod hostname to that prefix.
  Use a prefix without a trailing slash.

- `OMP_SESSION_ID` (else `DISPATCH_SESSION_ID`, else `PI_SESSION_ID`), the session the Jobs report to.
  Set `PREVIEW_HOSTNAME` to choose the serving node's hostname, which defaults to `dispatch-preview`.

- `PREVIEW_SERVICE_ACCOUNT` and `PREVIEW_TAILNET_TOKEN_AUDIENCE` for `serve`, set to the serving Job's Kubernetes service account name and projected token audience.
  Use the values that the installation's admission policy allows and that its Tailscale workload identity trusts.

- `PREVIEW_TAILSCALE_CLIENT_IDS` for `serve`, a JSON object mapping each allowed worker's exact token issuer to its Tailscale workload identity client ID.
  Get each value from the installation's Tailscale identity configuration.
  Client IDs may contain letters, digits, underscores and hyphens.

- A signed-in `dispatch` command, `bun`, and the approved scope file for `copy`.

## Run it

Load your deployment profile into the environment before running these commands.
Replace the example values with the values from the installation.
Build a commit that includes these preview scripts, since the build runs the selected commit's `build.sh` and the serving Job uses the scripts from that archive.

```bash
export PREVIEW_BUCKET=example-preview-bucket
export PREVIEW_ARCHIVE_PREFIX=previews/dispatch
export PREVIEW_SERVICE_ACCOUNT=example-preview-server
export PREVIEW_TAILNET_TOKEN_AUDIENCE=https://identity.example/preview
export PREVIEW_TAILSCALE_CLIENT_IDS='{"https://worker-a.issuer.example":"example-client-a","https://worker-b.issuer.example":"example-client-b"}'
./serve.sh build <commit> build.json
./serve.sh serve build.json
# The PREVIEW-POD line names the pod and its worker's context.
kubectl --context <ctx> -n "$PREVIEW_NAMESPACE" port-forward pod/<pod> 8766:8766 &
./serve.sh copy http://127.0.0.1:8766/ /path/to/approved-scope.json
./serve.sh finish <job> <run-id>
```

Save the Job name and `run-id` printed by `serve` for cleanup.
Run `finish` from the same local account, manager context, and state directory as the launch.
Records live in `$XDG_STATE_HOME/legion/dispatch-preview`, or `$HOME/.local/state/legion/dispatch-preview` when `XDG_STATE_HOME` is unset.

The copy and any agent reach the harness through that port-forward, never through the tailnet
address, which answers members' own devices alone. A member opens
`https://<name>/auth/_dev/signin?login=<your email>&next=/issues/<issue key>` on their own device.

A new commit needs a fresh build and serving Job.
Run the copy once per serving Job. The loader refuses an issue key that already exists in the preview.

## Offline checks

Run `bazel test //packages/dispatch:preview_wrapper_test`, or run `python3 -B packages/dispatch/e2e/preview/preview_wrapper_test.py` from the repository root with PyYAML and `jq` installed.
The checks use the wrapper and both Job templates with local stand-ins for `kubectl` and `tailscale`.
