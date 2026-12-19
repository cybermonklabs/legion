# A preview of Dispatch with copied production issues

One Dispatch at one commit of this repository, with copies of production issues, on the tailnet.
It is where the conversation-tree prototypes of INFRA-6968 (Threads with proposed nodes, the Spec
view and the Verification view) are judged on real issues, before any of them is built.

Three Jobs make it, each on the MultiKueue manager in the namespace `builds`:

- **Build** (`build-job.yaml`, `build.sh`): checks out the commit, installs the Bun, Go and
  Tailscale releases it pins, runs `bun install`, builds the contracts, the dashboard and the
  server as `.github/workflows/dispatch-browser.yaml` builds them, and stores the whole tree as one
  zstd tar in the build bucket, created once (`ifGenerationMatch=0`). It prints the archive's
  receipt: commit, object, generation, SHA-256.
- **Serve** (`serve-job.yaml`, `serve-pod.sh`): in the same image, it restores one archive by its
  generation, checks its SHA-256, and builds and installs nothing. It starts a Postgres on
  loopback, the browser suite's harness with its dev sign-in on `127.0.0.1:8766`
  (`preview-instance.ts`), and a Tailscale node that serves it at
  `https://dispatch-preview-infra-6968.<tailnet>/` through `preview-proxy.ts`. The pod runs until
  its Job is deleted, or for 6 hours. Its data dies with it.
- **Copy** (`preview-copy.ts`, from a dev box): reads production with `dispatch api` and writes
  into the preview through its tailnet address, as the people and sessions who wrote each item.

## The copy scope

`scope.json` names the issues and the projects they may come from: INFRA-1196 and INFRA-1253, of
INFRA.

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
- **A text holding a credential's shape** (a Tailscale, GitHub, OpenAI or Anthropic key, an AWS
  key id, a Slack token, a private key), counted as left out.
- **A production credential.** The copy reads production with the caller's own `dispatch api`;
  the preview takes writes over its dev sign-in and the harness's test bearer `e2e-token`, a value
  of this public repository. The pod holds no production credential.

The Tailscale key that lets the pod's node join is one-use, pre-authorized and ephemeral, lasts an
hour at most, and is revoked by `serve.sh` once the node has joined. The node carries
`tag:ghost-wispr`, the tag the tailnet policy lets members and dev boxes reach on port 443; a tag
of the preview's own needs a change of the tailnet policy in theorem-labs/agent-infra's `root/`.

## What you need

- A kubeconfig whose current context is the manager and whose other contexts are the build
  workers. On a dev box (`skill://running-heavy-jobs`, "The names"):

  ```bash
  export KUBECONFIG=$(mktemp -d)/config
  for c in "theorem-us-central1 us-central1" "dispatch us-west1" "theorem-multikueue us-central1"; do
    set -- $c; gcloud container clusters get-credentials "$1" --location "$2" --project theorem-agent-infra
  done
  ```

- `OMP_SESSION_ID`, the session the Jobs report to.
- `TAILSCALE_API_KEY` for `serve`, a key that may create tagged auth keys.
- `dispatch` signed in, and `bun`, for `copy`.

## Run it

```bash
./serve.sh build <commit> build.json                        # about 10 minutes
secrets TAILSCALE_API_KEY -- ./serve.sh serve build.json    # PREVIEW-READY job=<job> https://<name>/
./serve.sh copy https://<name>/                              # PREVIEW-COPIED <counts>
./serve.sh finish <job>
```

Open `https://<name>/auth/_dev/signin?login=<your email>&next=/issues/INFRA-1253` on the tailnet.
The dev sign-in takes any login, so the preview is for tailnet members only, as its address is.

A new commit needs a new build and a new serving Job. A copy goes into a fresh serving Job once:
the copy refuses a key the preview already holds.

## The first run

On 2026-12-19, from a dev box, at commit `a204058a` (the later commits of the pull request format
files and change no behaviour):

- Build Job `dispatch-preview-build-87ljl`: created 06:55:46Z, receipt at 07:04:05Z, archive
  729,583,004 bytes, SHA-256 `4d1bc4e0…76f5`, generation 1797663845932675.
- Clean restore: serving Job `dispatch-preview-v5945` restored the archive by its generation and
  SHA-256 at 07:05:21Z and served at 07:05:29Z, with no install and no build.
- Copy of INFRA-1196 and INFRA-1253 into a fresh serving Job: see the pull request's Verification.
