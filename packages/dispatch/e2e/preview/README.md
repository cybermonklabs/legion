# A preview of Dispatch with copied production issues

One Dispatch at one commit of this repository, with copies of production issues, on the tailnet.
It is where the conversation-tree prototypes of INFRA-6968 (Threads with proposed nodes, the Spec
view and the Verification view) are judged on real issues, before any of them is built.

Two Jobs on the MultiKueue manager, in the namespace `builds`, and one program run from a dev box make it:

- **Build** (`build-job.yaml`, `build.sh`): checks out the commit, installs the Bun, Go and
  Tailscale releases it pins, runs `bun install`, builds the contracts, the dashboard and the
  server as `.github/workflows/dispatch-browser.yaml` builds them, and stores the whole tree as one
  zstd tar in the build bucket, created once (`ifGenerationMatch=0`). It prints the archive's
  receipt: commit, object, generation, SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`, `tailnet-join.sh`): in the same image, it restores
  one archive by its generation, checks its SHA-256, and builds and installs nothing. It starts a
  Postgres on loopback, the browser suite's harness with its dev sign-in on `127.0.0.1:8766`
  (`preview-instance.ts`), and a Tailscale node, `tag:dispatch-preview`, that serves it at
  `https://dispatch-preview-infra-6968.<tailnet>/` through `preview-proxy.ts`. The pod runs until
  its Job is deleted, or for 6 hours. Its data dies with it.
- **Copy** (`preview-copy.ts`, from a dev box): reads production with `dispatch api` and writes
  into the harness itself, reached by `kubectl port-forward`, through the browser suite's client
  (`e2e/api.ts`), as the people and sessions who wrote each item.

## Disposable command-worker preview

Before sealing the disposable seed, run
`bash build-canary-seed.sh finalize <runtime> <source-checkout> <expected-head>`
with `finalize_canary_seed.py` and `command_worker_canary.py` beside the script.
Use a private, finished tree named `runtime` and a separate Legion checkout at
the full commit pinned by the reviewed workflow. Keep the runtime unchanged
from finalization through sealing. Finalization checks the staged source,
executable files, links and existing package overlay, then creates
`.preview/contents.sha256`. It does not build or archive the runtime. Run the
sealer only if finalization succeeds.

The disposable preview seeds synthetic issues from its image. It does not use the shared
serving Job or the copy tool. The image build installs `serve-seeded.sh`,
`dispatch-native-exec.sh` and `provision-private-tls.sh` as executables under
`/opt/s7a` and copies its verified `build-inputs.json` there. The server
entrypoint is `/opt/s7a/serve-seeded.sh`. The worker runs
`/work/runtime/packages/envoy/dispatch-e2e agent` directly.
Run both from the image digest as user and group `1000`, with a read-only root
filesystem. The image must have a passwd entry for user `1000` so `initdb` can
run. Only the server needs a fresh writable mount at `/run/s7a-preview`.

The server requires the original `PREVIEW_DEADLINE` in UTC (the same absolute
expiry for any replacement), the receipt's `COMMIT` and `ARCHIVE_SHA256`,
`PREVIEW_SERVICE=dispatch-preview.<namespace>`, and `PREVIEW_POD_IP` from the pod.
Supply `DISPATCH_AGENT_LISTEN_ADDR=0.0.0.0:8767`, the tested projected-token
`DISPATCH_AGENT_OIDC_ISSUER`, its dedicated HTTPS `DISPATCH_AGENT_OIDC_AUDIENCE`,
and `DISPATCH_AGENT_NAMESPACE` and `DISPATCH_AGENT_SERVICE_ACCOUNT`.

Run `/opt/s7a/provision-private-tls.sh <hostname> /etc/s7a-tls-volume` as user
and group `1000` with the original `PREVIEW_DEADLINE`. Only this init container
mounts the fresh writable volume root. It creates a mode-`0700` directory named
`private` with the public CA, leaf certificate and leaf key. Mount just the
`private` subpath read-only at `/etc/s7a-private` in the server. Set
`DISPATCH_AGENT_TLS_CERT_FILE` to `/etc/s7a-private/tls.crt`,
`DISPATCH_AGENT_TLS_KEY_FILE` to `/etc/s7a-private/tls.key`, and
`S7A_PRIVATE_TLS_CA_FILE` to `/etc/s7a-private/ca.crt` to verify the chain
from this init container. Mount the scoped worker chat key read-only in the
server separately and set `DISPATCH_AGENT_CHAT_TOKEN_FILE` to its path.
The synthetic seed and sign-in checks do not need a live model provider.

The image needs the approved archive's harness, Bun, compiled Dispatch and web
assets at their installed paths. It must also provide PostgreSQL 18, `vector` and
the PostgreSQL 18 build of `pg_textsearch`, including its extension SQL. The seeded
archive builder does not install `pg_textsearch`; the reviewed image build must
supply it before serving this schema. The launcher installs nothing.

Run `bash seeded-runtime-smoke.sh deadline`, then `bash seeded-runtime-smoke.sh receipt`
and `bash seeded-runtime-smoke.sh serve` inside the disposable image with the same
user, mounts and inputs. The first two runs refuse before restore. The last reads
the seed through the Service host name at the pod address, then stops the launcher
and checks that its listeners and database socket are gone. This does not test routing
from another pod or authenticate a projected worker token; run those checks separately
with the stage's admitted network and issuer.

## The copy scope

`scope.json` names the issues and the projects they may come from: INFRA-1196 and INFRA-1253, of
INFRA.

The owner confirmed these two keys (through his proxy, 2026-12-19 08:10Z, on
dispatch://INFRA-6968/ask/fe622056-65a4-46b5-a9c9-39267f6af295), as INFRA-6968 R8 asks, and asked
that the preview come back on once the change to who can reach it lands. What R8 asks recorded
with that confirmation:

- **Source cut:** production as each copy reads it, by plain GETs at the copy's own time; the
  copy's log names when it started and ended (the run of the pull request: 07:14:18Z to
  07:17:45Z, 2026-12-19). A later copy is a new cut, recorded by its own run.
- **Represented examples:** INFRA-1253 for Threads with proposed nodes and the Spec view;
  INFRA-1196 for the Verification view at full size, and for Threads and the Spec view as well.
- **Copy limits:** these two issues and nothing else; one copy into each fresh serving Job; the
  categories below and no other; no deleted, author-only or credential-shaped write; the data
  lives only in the serving pod's Postgres.

For each, the copy holds the issue at its own key, its spec and its Verification document at
their newest text, its asks with their answers and resolutions, its comments with their replies,
anchors and resolutions, its messages, the results recorded on its checks, and its parent where
the scope copies the parent too. It leaves out the children, every other document, the files and
images, the comments and asks on those other documents, and every deleted item. A comment whose
quote the newest text no longer holds (production shows it orphaned) is kept without its anchor.
The last line of a run counts what it copied and what it left out, per issue.

This is the smallest scope on which all three views can be judged:

- **INFRA-1253** is the issue the plan's own test names ("a preview at `main` serves a copy of
  INFRA-1253 with S3.2r's proposals"). Its spec was argued out with the owner in its asks and
  comments, so Threads can show proposed requirements under the words that produced them, and the
  Spec view can group them by the node that produced them.
- **INFRA-1196** is the page S3.7's speed checks name, and the largest real Verification
  document: 110 checks with 434 results, all recorded by INFRA-1196 itself. The Verification view
  is judged on it, at full size.

INFRA-1098 (INFRA-1253's parent) and INFRA-6968 add no shape a view needs that these two lack.
Children, plans and the other documents serve no view of the three. INFRA-1253's Verification
document is not copied: its checks serve `r-node-store`, a requirement INFRA-1098's spec no longer
holds, and Dispatch refuses a new version with that pointer (the run lists it as refused); copying
INFRA-1098 does not change that. Requirement and check nodes are not in production yet; once S3.2
is released, the copy also takes each node with its parent and state (S3.5p, step 2).

## What never reaches the copy

- **Another project's issue.** `preview-copy.ts` refuses a scope that names an issue outside
  `public_projects`, before it reads anything of it, and its production reader refuses a read of
  any issue outside those projects. `e2e/__tests__/preview-copy.test.ts` holds the control: a scope naming
  `VLX-2` exits 2 with no production read and no preview write.
- **An author-only item** (visibility `author`), counted as left out.
- **A write that holds a credential's shape** anywhere in its body or its actor (the shapes
  `packages/envoy/infra/scripts/operator-token-minters.sh` refuses, Dispatch's own `dsp_` token
  among them, with Tailscale keys and private keys), counted as left out.
- **A production credential.** The copy reads production with the caller's own `dispatch api`;
  the preview takes writes over its dev sign-in and the harness's test bearer `e2e-token`, a value
  of this public repository. The pod holds no production credential.

## Who reaches it

The serving Job runs as the ServiceAccount `builds/dispatch-preview-serve`, which
theorem-labs/agent-infra's `cluster-grants/dispatchpreviewserve.go` admits only on a Job named
`dispatch-preview-serve-<suffix>` that a Legion worker's account or a box account creates, with one
projected token of audience `theorem.dev/tailnet/dispatch-preview-serve`. `tailnet-join.sh` reads
the token's issuer, takes the client id of that build worker's Tailscale identity, and runs
`tailscale up` with the token as a file. Each identity (`root/dispatchpreviewtailnet.go`) trusts
that account's token of that audience alone and mints `tag:dispatch-preview` alone, an ephemeral,
pre-authorized node. No Tailscale key is minted, and none is in the Job. Code in the pod can
exchange its token again for a key of the same tag, whose node reaches as little.

The tailnet policy lets members' devices alone reach `tag:dispatch-preview`, on 443, and the tag
reaches nothing but DNS. `preview-proxy.ts` answers only a member's own device, which `tailscale
serve` names in `Tailscale-User-Login`, and refuses every other request 403 `MEMBER_DEVICE_ONLY`,
since the dev sign-in takes any login. Tailscale documents both halves of that header
([Tailscale Serve, "Identity headers"](https://tailscale.com/kb/1312/serve)): Serve removes the
header from an incoming request, so a client cannot send its own, and does not fill it for
traffic from a tagged device. A machine a member signed in as themselves, untagged, is that
member's own device and passes. Serve also fills the header for a user a share brings in; the
policy grants such users (`autogroup:shared`) no reach to `tag:dispatch-preview`.
`e2e/__tests__/preview-proxy.test.ts` holds the proxy's half, and `e2e/__tests__/preview-serve.test.ts`
holds the Job's account, its token and its join.

The copy reaches the harness by `kubectl port-forward` to local port 8766, past the proxy: the
server answers only its own `Host`, `127.0.0.1:8766`, so any other local port is answered 421
`HOST_MISMATCH`. Port-forward in `builds` is granted to the dev boxes' identity (agent-infra
`cluster-grants/boxaccess.go`, `declareBoxBuildAccess`, Role `builds/port-forward`; check it with
`kubectl auth can-i create pods --subresource=portforward -n builds`) and to the accounts
`team-port-forward` binds, the company's staff dev boxes and the access-box group. They can reach
the copy that way: the same people read these INFRA issues in production.

## What you need

- A kubeconfig whose current context is the manager and whose other contexts are the build
  workers. On a dev box (`skill://running-heavy-jobs`, "The names"):

  ```bash
  export KUBECONFIG=$(mktemp -d)/config
  for c in "theorem-us-central1 us-central1" "dispatch us-west1" "theorem-multikueue us-central1"; do
    set -- $c; gcloud container clusters get-credentials "$1" --location "$2" --project theorem-agent-infra
  done
  ```

- `OMP_SESSION_ID` (else `DISPATCH_SESSION_ID`, else `PI_SESSION_ID`), the session the Jobs
  report to.
- `PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH` and `PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL` for `serve`: the
  client ids of the serving Job's two Tailscale identities, one for each build worker's issuer.
  The `root` job of agent-infra's seed run prints them as the outputs
  `tailnetClientId-dispatch-preview-serve-dispatch-gke` and
  `tailnetClientId-dispatch-preview-serve-central-gke`. A client id is not a credential.
- `dispatch` signed in, and `bun`, for `copy`.

## Run it

```bash
./serve.sh build <commit> build.json                        # about 10 minutes
export PREVIEW_TAILSCALE_CLIENT_ID_DISPATCH=<tailnetClientId-dispatch-preview-serve-dispatch-gke>
export PREVIEW_TAILSCALE_CLIENT_ID_CENTRAL=<tailnetClientId-dispatch-preview-serve-central-gke>
./serve.sh serve build.json                                  # PREVIEW-READY job=<job> https://<name>/
# The PREVIEW-POD line names the pod and its worker's context.
kubectl --context <ctx> -n builds port-forward pod/<pod> 8766:8766 &
./serve.sh copy http://127.0.0.1:8766/                       # PREVIEW-COPIED <counts>
./serve.sh finish <job>
```

The copy and any agent reach the harness through that port-forward, never through the tailnet
address, which answers members' own devices alone. A member opens
`https://<name>/auth/_dev/signin?login=<your email>&next=/issues/INFRA-1253` on their own device.

A new commit needs a new build and a new serving Job. A copy goes into a fresh serving Job once:
the copy refuses a key the preview already holds.

## The first run

On 2026-12-19, from a dev box, at commit `a204058a` (the later commits up to `658a1dcd` change the
copy tool, its scope and this README, and nothing the build or the pod runs; the commit after
them adds the proxy's member check, so the next serve needs a new build):

- Build Job `dispatch-preview-build-87ljl`: created 06:55:46Z, receipt at 07:04:05Z, archive
  729,583,004 bytes, SHA-256 `4d1bc4e0…76f5`, generation 1797663845932675.
- Clean restore: serving Job `dispatch-preview-v5945` restored the archive by its generation and
  SHA-256 at 07:05:21Z and served at 07:05:29Z, with no install and no build.
- Copy of INFRA-1196 and INFRA-1253 into a fresh serving Job: see the pull request's Verification.
