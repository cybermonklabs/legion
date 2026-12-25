# A preview of Dispatch with copied production issues

Run Dispatch at a specific commit and inspect the conversation tree, Spec view and Verification
view with copies of production issues.

Submit both Jobs to the MultiKueue manager in the `builds` namespace. The Jobs run on build workers.
The copy runs from a dev box.

- **Build** (`build-job.yaml`, `build.sh`): checks out the commit, installs the Bun, Go and
  Tailscale releases it pins, runs `bun install`, builds the contracts, the dashboard and the
  server, and writes a compressed tar archive to the configured bucket. It creates each object
  only once (`ifGenerationMatch=0`). The receipt names the commit, object, generation and SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`, `tailnet-join.sh`): restores the receipt's exact
  object generation from the same configured bucket. It checks the SHA-256 before extraction.
  It starts PostgreSQL on loopback, the browser suite's harness with dev sign-in at
  `127.0.0.1:8766` (`preview-instance.ts`), and a Tailscale node with `tag:dispatch-preview`.
  The node serves the harness through `preview-proxy.ts`. `PREVIEW-READY` prints the URL.
  The serving pod runs for up to six hours. Deleting the Job stops the pod and removes its data.
- **Copy** (`preview-copy.ts`, from a dev box): reads production with `dispatch api` and writes
  into the harness itself, reached by `kubectl port-forward`, through the browser suite's client
  (`e2e/api.ts`), as the people and sessions who wrote each item.

## The copy scope

`scope.json` lists the two approved issues and the project they come from. One copy runs against a
fresh serving Job. The copy reads the production records at the time of the run and stores the
copies only in the serving pod's PostgreSQL database.

The copy preserves each issue's key, spec, available Verification document and check results.
It also copies asks, comments, messages and their replies or resolutions. It includes a parent
only when the scope names that parent. It skips children, other documents, files, images and
deleted items. A comment whose quoted text no longer exists keeps no anchor. The final log line
counts copied and excluded items for each issue.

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

The deployment's admission policy requires the configured Kubernetes ServiceAccount for a serving
Job. The policy restricts who can create that Job and which audience its projected token can name.
`tailnet-join.sh` matches the token's issuer exactly to one of the two configured worker issuers.
An unknown issuer stops the join. Tailscale verifies the token for the matching workload identity
and authorizes an ephemeral node with `tag:dispatch-preview`. The manifest contains no Tailscale
key or token value.

The tailnet policy lets members' devices alone reach `tag:dispatch-preview`, on 443, and the tag
reaches nothing but DNS. `preview-proxy.ts` answers only a member's own device, which `tailscale
serve` names in `Tailscale-User-Login`, and refuses every other request 403 `MEMBER_DEVICE_ONLY`,
since the dev sign-in takes any login. Tailscale documents both halves of that header
([Tailscale Serve, "Identity headers"](https://tailscale.com/kb/1312/serve)): Serve removes the
header from an incoming request, so a client cannot send its own, and does not fill it for
traffic from a tagged device. A machine a member signed in as themselves, untagged, is that
member's own device and passes. Serve also fills the header for a user a share brings in; the
policy grants such users (`autogroup:shared`) no reach to `tag:dispatch-preview`.

The copy uses `kubectl port-forward` to reach the harness on local port 8766, without the proxy.
The harness accepts `Host: 127.0.0.1:8766`. It refuses other hosts with `421 HOST_MISMATCH`.
The deployment grants port-forward access to approved accounts. On a worker context, check access
with `kubectl auth can-i create pods --subresource=portforward -n builds`.

## What you need

- For `build`, `serve` and `finish`, set `KUBECONFIG` to the kubeconfig for this deployment. Its
  current context must be the MultiKueue manager. Include the contexts for both build workers.
  Use the deployment's normal kubeconfig setup.
- For `build` and `serve`, set `OMP_SESSION_ID` to the session that owns the Jobs.
  `DISPATCH_SESSION_ID` and `PI_SESSION_ID` are accepted fallbacks. The launcher uses `jq` to
  render the manifests and read the receipt.
- For `build` and `serve`, set `PREVIEW_ARCHIVE_BUCKET` to the bucket name in the deployment's
  build storage grants, without `gs://` or a path. Use the same bucket for both commands.
  Either worker must be able to read the archive. Do not take the bucket name from the receipt.
- For `serve`, set `PREVIEW_HOSTNAME` to the deployment's chosen Tailscale node name, not its
  full DNS name.
- For `serve`, set `PREVIEW_SERVICE_ACCOUNT` to the admitted ServiceAccount name in `builds`,
  without the namespace. Set `PREVIEW_TAILSCALE_AUDIENCE` to the exact projected-token audience
  from the serving Job's admission policy and the matching Tailscale workload identity.
- For `serve`, take each issuer and client ID from the same Tailscale workload identity. Use the
  deployment's trust configuration for the exact issuer URL and its infrastructure stack output
  for the client ID. Set these pairs:
  - `PREVIEW_DISPATCH_ISSUER` and `PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH`
  - `PREVIEW_CENTRAL_ISSUER` and `PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL`

  These values describe the configured identities. Do not copy or print the token to get them.
- For `copy`, use a signed-in `dispatch` and install Bun.

## Run it

```bash
KUBECONFIG="$manager_kubeconfig" OMP_SESSION_ID="$session_id" \
  PREVIEW_ARCHIVE_BUCKET="$archive_bucket" ./serve.sh build "$commit" build.json
KUBECONFIG="$manager_kubeconfig" OMP_SESSION_ID="$session_id" \
  PREVIEW_ARCHIVE_BUCKET="$archive_bucket" PREVIEW_HOSTNAME="$node_name" \
  PREVIEW_SERVICE_ACCOUNT="$service_account" PREVIEW_TAILSCALE_AUDIENCE="$audience" \
  PREVIEW_DISPATCH_ISSUER="$dispatch_issuer" PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH="$dispatch_client_id" \
  PREVIEW_CENTRAL_ISSUER="$central_issuer" PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL="$central_client_id" \
  ./serve.sh serve build.json
# PREVIEW-POD names the pod and its worker context. PREVIEW-READY names the serving Job and URL.
KUBECONFIG="$manager_kubeconfig" kubectl --context "$ctx" -n builds port-forward "pod/$pod" 8766:8766 &
./serve.sh copy http://127.0.0.1:8766/
KUBECONFIG="$manager_kubeconfig" ./serve.sh finish "$job"
```

The copy and any agent reach the harness through that port-forward, never through the tailnet
address, which answers members' own devices alone. A member opens
`https://<name>/auth/_dev/signin?login=<your-email>&next=/issues/<issue-key>` on their own device.

A new commit needs a new build and a new serving Job. A copy goes into a fresh serving Job once:
the copy refuses a key the preview already holds.
