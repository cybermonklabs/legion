# A preview of Dispatch with copied production issues

The preview runs Dispatch at a selected Legion commit with copies of operator-approved issues.
Two Jobs on the MultiKueue manager run in the namespace supplied by the deployment.
The operator copies issues from a dev box.

- **Build** (`build-job.yaml`, `build.sh`) checks out the commit, installs the pinned Bun, Go and Tailscale releases, and builds the contracts, dashboard and server.
  It uploads one compressed archive to the configured bucket and object prefix with `ifGenerationMatch=0`, so an upload can only create an object.
  It prints a receipt with the commit, object, generation and SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`, `tailnet-join.sh`) requires a receipt for the configured bucket.
  It downloads the exact generation and checks the SHA-256 before unpacking the archive.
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

For each issue in scope the loader copies its spec and Verification document at their newest text, asks with answers and resolutions, comments with replies and resolutions, messages, and results recorded on its checks.
It links the parent if the scope also names that parent.
Other documents, their comments and asks, files, images and children stay in the source.
If a comment's quote is absent from the newest text, the copy keeps the comment without its anchor.
An ask whose question is longer than an ask's create route takes (1,000 UTF-16 units) opens with its question cut to fit, and its writer then edits in the whole question, so the copy shows it as edited.
An approval request cannot be edited, so an approval summary longer than that is cut to fit and counted as left out.
Each document is copied as one version, so once a copied approval request is approved, the server opens no ask for a later request whose documents all stand approved; the copy counts each such request as left out.
An answer, resolution or reply under an item the copy left out is counted as left out too, and one under an item it refused is listed as refused.
The last line of the run counts what it copied and what it skipped per issue.
Its count of copied asks leaves out the asks that a copied document's own ask blocks open, since the document's upload opens them.

## What never reaches the copy

- **Another project's issue.** `preview-copy.ts` refuses a scope that names an issue outside
  `public_projects`, before it reads anything of it, and its production reader refuses a read of
  any issue outside those projects.
- **An author-only item** (visibility `author`), counted as left out.
- **A write that holds a credential's shape** anywhere in its body or its actor (the shapes
  `packages/envoy/infra/scripts/operator-token-minters.sh` refuses, Dispatch's own `dsp_` token
  among them, with Tailscale keys and private keys), counted as left out.
- **A production credential.** The copy reads production with the caller's own `dispatch api`;
  the preview takes writes over its dev sign-in and the harness's test bearer `e2e-token`, a value
  of this public repository. The pod holds no production credential.

## Who reaches it

The serving Job uses the configured namespace, Job prefix, service account, and projected token audience.
The installation’s admission policy must allow that combination for the operator’s account.
The Job templates carry the installation’s scheduling and accounting metadata.
Each worker’s Tailscale workload identity must trust the serving account and audience and allow the tag in `PREVIEW_TAILSCALE_TAG`.
The node joins as ephemeral and pre-authorized.
`tailnet-join.sh` selects the configured client ID for the exact token issuer and passes the token to `tailscale up` as a file.
The join refuses a missing or unknown issuer before `tailscale up`.
The manifest contains no Tailscale key or token value.

The deployment’s tailnet policy lets members’ devices alone reach the preview tag on port 443, and the tag
reaches nothing but DNS. `preview-proxy.ts` answers only a member's own device, which `tailscale
serve` names in `Tailscale-User-Login`, and refuses every other request 403 `MEMBER_DEVICE_ONLY`,
since the dev sign-in takes any login. Tailscale documents both halves of that header
([Tailscale Serve, "Identity headers"](https://tailscale.com/kb/1312/serve)): Serve removes the
header from an incoming request, so a client cannot send its own, and does not fill it for
traffic from a tagged device. A machine a member signed in as themselves, untagged, is that
member's own device and passes. Serve also fills the header for a user a share brings in; the
policy grants such users (`autogroup:shared`) no reach to the preview tag.

The copy reaches the harness by `kubectl port-forward` to local port 8766, past the proxy: the
server answers only its own `Host`, `127.0.0.1:8766`, so any other local port is answered 421
`HOST_MISMATCH`. The operator needs permission to port-forward in the configured namespace.
On a worker's context, check with
`kubectl auth can-i create pods --subresource=portforward -n "$PREVIEW_NAMESPACE"`.

## What you need

- A kubeconfig whose current context is the MultiKueue manager and whose other contexts are the build workers.
  Use the cluster names, locations and project from the installation you operate.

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

The wrapper writes a fresh ownership token on each Job and records the token, name, namespace, manager context, and Kubernetes UID in a private file keyed by a separate run ID.
Save the Job name and `run-id` printed by `serve` for cleanup.
The run ID stays off the Kubernetes Job.
Automatic build cleanup uses its own run ID.
Run `finish` from the same local account, manager context, and state directory as the launch.
Records live in `$XDG_STATE_HOME/legion/dispatch-preview`, or `$HOME/.local/state/legion/dispatch-preview` when `XDG_STATE_HOME` is unset.
Each deletion carries the recorded UID so Kubernetes refuses to delete a replacement with the same name.
`finish` returns after the API accepts the deletion, removes the local record, and leaves dependent cleanup to Kubernetes.
Jobs created without a matching local record, including Jobs from earlier wrapper versions, remain subject to their existing lifetime and cleanup limits.

The copy and any agent reach the harness through that port-forward, never through the tailnet
address, which answers members' own devices alone. A member opens
`https://<name>/auth/_dev/signin?login=<your email>&next=/issues/<issue key>` on their own device.

A new commit needs a fresh build and serving Job.
Run the copy once per serving Job. The loader refuses an issue key that already exists in the preview.

## Offline checks

Run `bazel test //packages/dispatch:preview_wrapper_test`, or run `python3 -B packages/dispatch/e2e/preview/preview_wrapper_test.py` from the repository root with PyYAML and `jq` installed.
The checks use the wrapper and both Job templates with local stand-ins for `kubectl` and `tailscale`.
