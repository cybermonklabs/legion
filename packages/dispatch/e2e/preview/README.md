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

## Disposable command-worker image inputs

The [split preview recipe](dispatch://INFRA-1196/artifact/preview-recipe-md@v43) defines a separate
seeded image. It does not use the copy workflow described on this page.

`command_worker_canary.py` checks the split recipe's seeded receipt against its reviewed checksum
and selects the exact Cloud Storage object generation. `prepare_build_context` stages only the
checked runtime archive, the reviewed probe and `agentwire-probe` binary, and `build-inputs.json`.
It verifies the archive and its v40 file and link manifests on a kernel-sealed snapshot. The
staging directory is not sealed. Before unpacking or running anything from it, the build must
check the three digests against the independently reviewed inputs, not `build-inputs.json`.
That file records the inputs but grants no authority.

`verify_oci_archive` takes the original reviewed receipt and its checksum, the original runtime
archive, the raw manifest bytes at the receipt's pinned base reference and its selected
`linux/amd64` manifest (as two files), and the independently reviewed probe and client checksums.
It checks that the exported image extends the exact ordered base layers. Export one OCI image,
without an attestation index and with gzip or uncompressed layers. The gate verifies compressed
blob digests, expanded layer digests and archive bounds before it opens the image filesystem.

The filesystem check requires Linux, `umoci` with `raw unpack --rootless`, GNU `tar`, and
`bwrap` (Bubblewrap) with user and mount namespaces. It passes the sealed archive on standard
input in a networkless namespace. `umoci` applies the layers in bounded private
temporary storage; GNU `tar` streams the resulting files back without following links. The
validator compares the installed runtime and overlay, including paths through the base's
merged `/usr` aliases, and both executable proof files to the reviewed inputs. It never executes
an image command. Missing tooling, bad input, or failed materialization stops the gate.

The returned manifest digest identifies the filesystem checked, not a launch result or a
publication receipt. In the existing build workflow, require this check **and** the fixture-user
library checks and actual server and worker launches on that same manifest digest before uploading
the publisher's input. At each handoff, verify the digest of the archive actually consumed.
The protected publisher must require the reviewed workflow, invocation and successful checks
before publishing. It then reads back the registry manifest by that digest and records the full
seeded receipt plus `command_worker_canary`. This module grants no publishing access and emits
no receipt.

Run the archive controls from this directory:

```sh
python3 -B -m unittest -v test_command_worker_canary.CanaryTest
```

With `umoci` and Bubblewrap available, run both the archive and actual filesystem controls:

```sh
python3 -B -m unittest -v test_command_worker_canary
```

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
