# A preview of Dispatch with copied production issues

The preview runs Dispatch at a selected Legion commit with copies of operator-approved issues.
Two Jobs on the MultiKueue manager in the `builds` namespace run the preview.
The operator copies issues from a dev box.

- **Build** (`build-job.yaml`, `build.sh`) checks out the commit, installs the pinned Bun, Go and Tailscale releases, and builds the contracts, dashboard and server.
  It uploads one compressed archive to the configured bucket and object prefix with `ifGenerationMatch=0`, so an upload can only create an object.
  It prints a receipt with the commit, object, generation and SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`, `tailnet-join.sh`) requires a receipt for the configured bucket.
  It downloads the exact generation and checks the SHA-256 before unpacking the archive.
  It starts Postgres on loopback, the browser suite's harness with its dev sign-in on `127.0.0.1:8766`, and a Tailscale node that serves it through `preview-proxy.ts`.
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
The last line of the run counts what it copied and what it skipped per issue.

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

The live prototype uses `builds/dispatch-preview-serve`.
The installation's `cluster-grants/dispatchpreviewserve.go` admits that ServiceAccount on Jobs named `dispatch-preview-serve-<suffix>` created by a Legion worker or a dev box account, with a projected token of audience `theorem.dev/tailnet/dispatch-preview-serve`.
The Job templates carry the installation's scheduling and accounting metadata.
Each worker's Tailscale identity in `root/dispatchpreviewtailnet.go` trusts that account and audience and lets the pod join as an ephemeral, pre-authorized node with `tag:dispatch-preview`.
`tailnet-join.sh` selects the configured client ID for the exact token issuer and passes the token to `tailscale up` as a file.
The join refuses a missing or unknown issuer before `tailscale up`.

The tailnet policy lets members' devices alone reach `tag:dispatch-preview`, on 443, and the tag
reaches nothing but DNS. `preview-proxy.ts` answers only a member's own device, which `tailscale
serve` names in `Tailscale-User-Login`, and refuses every other request 403 `MEMBER_DEVICE_ONLY`,
since the dev sign-in takes any login. Tailscale documents both halves of that header
([Tailscale Serve, "Identity headers"](https://tailscale.com/kb/1312/serve)): Serve removes the
header from an incoming request, so a client cannot send its own, and does not fill it for
traffic from a tagged device. A machine a member signed in as themselves, untagged, is that
member's own device and passes. Serve also fills the header for a user a share brings in; the
policy grants such users (`autogroup:shared`) no reach to `tag:dispatch-preview`.

The copy reaches the harness by `kubectl port-forward` to local port 8766, past the proxy: the
server answers only its own `Host`, `127.0.0.1:8766`, so any other local port is answered 421
`HOST_MISMATCH`. Port-forward in `builds` is granted to the dev boxes' identity (agent-infra
`cluster-grants/boxaccess.go`, `declareBoxBuildAccess`, Role `builds/port-forward`; check it with
`kubectl auth can-i create pods --subresource=portforward -n builds`) and to the accounts
`team-port-forward` binds, the company's staff dev boxes and the access-box group.

## What you need

- A kubeconfig whose current context is the MultiKueue manager and whose other contexts are the build workers.
  Use the cluster names, locations and project from the installation you operate.

- Set `PREVIEW_COMPUTE_LABEL` to the node selector key and `PREVIEW_STORAGE_CLASS` to the work volume's storage class for both Jobs.
  Supply `PREVIEW_BUILD_CLASS` and `PREVIEW_SERVE_CLASS` as the selector values for the two modes.
  Set `PREVIEW_BUILD_RUNTIME` to the build sandbox's runtime class.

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

Replace the example values with the values from the installation.
Build a commit that includes these preview scripts, since the build runs the selected commit's `build.sh` and the serving Job uses the scripts from that archive.

```bash
export PREVIEW_COMPUTE_LABEL=scheduling.example/class
export PREVIEW_STORAGE_CLASS=example-work
export PREVIEW_BUILD_CLASS=example-build
export PREVIEW_SERVE_CLASS=example-serve
export PREVIEW_BUILD_RUNTIME=example-sandbox
export PREVIEW_BUCKET=example-preview-bucket
export PREVIEW_ARCHIVE_PREFIX=previews/dispatch
export PREVIEW_SERVICE_ACCOUNT=example-preview-server
export PREVIEW_TAILNET_TOKEN_AUDIENCE=https://identity.example/preview
export PREVIEW_TAILSCALE_CLIENT_IDS='{"https://worker-a.issuer.example":"example-client-a","https://worker-b.issuer.example":"example-client-b"}'
./serve.sh build <commit> build.json
./serve.sh serve build.json
# The PREVIEW-POD line names the pod and its worker's context.
kubectl --context <ctx> -n builds port-forward pod/<pod> 8766:8766 &
./serve.sh copy http://127.0.0.1:8766/ /path/to/approved-scope.json
./serve.sh finish <job>
```

The copy and any agent reach the harness through that port-forward, never through the tailnet
address, which answers members' own devices alone. A member opens
`https://<name>/auth/_dev/signin?login=<your email>&next=/issues/<issue key>` on their own device.

A new commit needs a fresh build and serving Job.
Run the copy once per serving Job. The loader refuses an issue key that already exists in the preview.
