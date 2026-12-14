# Legion worker image: every Legion agent process under `runtime: kubernetes` runs from this image.
# Build context: the repo root. Built by .github/workflows/worker-image.yaml on the GitHub-hosted runner
# (called from release.yaml beside its publish job, build only, then attested by a second call after
# publish; from ci.yaml's worker-image job in a merge group whose change touches a file it builds
# from, which builds and probes it and pushes nothing; or dispatched on a branch, which pushes its
# sha- tag). Never build it on a workstation — no `docker build`, `docker buildx`, or
# `docker compose build`; the CI runner is not a workstation.
# The final runtime-stage assertion rejects Chrome payloads, archives and downloaded caches after
# every COPY, setup and tool probe, before BuildKit can publish an image.
#
# --retry alone can miss a connection reset. --retry-all-errors includes resets.
# Go can fail on a checksum database lookup even for a pinned install.
# npm keeps its default fetch retries, which can miss a drop while reading a tarball.
#
# Contents: pinned Bun; the Go `legion` (packages/daemon) compiled from this checkout at go.work's
# Go version, static, at /opt/legion/bin/legion (one binary: worker-shim, launcher, workspace-init,
# gh, git-credential, probe-image and the daemon's own commands), the first PATH entry and the
# ENTRYPOINT name, with the `agent-secrets` client, `legion-carry` (tools/moves) and the `gh` that
# runs `legion gh` beside it; the
# pinned OMP fork build, the linux-x64 archive of the release .omp-pin names, at /opt/omp, laid out
# as mise's github backend lays out a tmux host's install of that pin (bin/omp; the tools stage);
# @sjawhar/pi-envoy and @sjawhar/pi-legion packed from this checkout's packages/pi-envoy and
# packages/pi-legion at /opt/legion/pi-envoy and /opt/legion/pi-legion, the two roots a pod names as
# Oh My Pi's explicit extensions with discovery on, linked into no profile (a plugin both linked and
# explicit loads twice; the pod lane's probe refuses an image whose pi-envoy does), and
# @bopstack/pi-codegraph (installed at /opt/omp-plugins from the committed lockfile, with the
# patch in packages/daemon/docker/omp-plugins/patches, whose scope that package.json states), the
# one plugin linked into the isolated OMP profile `legion`, where discovery loads it — backed by
# the CodeGraph CLI (@colbymchenry/codegraph, installed from the committed lockfile at
# packages/daemon/docker/codegraph) at /opt/codegraph/bin; @sjawhar/claude-envoy built from this
# checkout's packages/claude-envoy at /opt/legion/claude-envoy, the plugin root a phase worker
# on the `claude` backend loads (its dist/envoy-channel.js is that worker's one MCP server,
# legion/roles/<role>/ its role plugins), which the plugin stage
# builds from source; the pin of Claude Code and nothing else of it — packages/daemon/docker/claude-code's
# package.json and package-lock.json, which pin @anthropic-ai/claude-code exactly with the npm
# integrity of every tarball, at /opt/legion/claude-code. The image carries no Claude Code: its
# license reserves every right and grants no redistribution, and this image is public, so a pod
# whose role runs on the `claude` backend installs that pinned release from npm at every launch,
# verified against the lockfile's integrity and the pinned version, and fails the launch if it
# cannot (claudeCodeBlock, packages/daemon/internal/runtime/sandbox/plugins.go) — the pin is in
# every image, whatever a deployment's worker_backends names; jj; mise at /usr/local/bin/mise, which
# resolves the Oh My Pi pin for the scripts a role runs that name it (the runtime stage says which);
# git at /usr/bin/git (>= 2.42, from the debian:trixie-slim runtime base — jj's
# git backend requires it); GNU tar at /usr/bin/tar in place of trixie's, which writes outside the
# extraction folder through a link an earlier archive left (CVE-2025-45582): the tar stage builds
# it statically on musl from Ubuntu's fixed tar source, with gnulib's openat2 — patched by this
# repository to retry the kernel's EAGAIN on a concurrent rename — so it refuses that traversal
# and works where openat2 answers ENOSYS, as a gVisor without openat2 does, and dpkg-divert keeps
# a later install of Debian's tar package off that path; gh; trixie's socat,
# which carries a connection over `kubectl exec` to a
# loopback port inside the pod, trixie's xz-utils, bzip2, pigz and zstd, which a repository's
# binary-scan tests and farm-shipping script call, trixie's unzip, which model-gateway/apply_test.sh
# of example-org/deployment calls, trixie's busybox, which that repository's broker tests run their
# scripts under, trixie's tmux, which the skill-scenario rig's panes and the tmux runtime's tests
# need, trixie's patch, GNU patch, which packages/envoy/scripts/forced-order.sh and approve-check.sh
# apply their patches with, and WebKit's host libraries, the Debian 13 list Playwright names for its
# WebKit, so a role runs the Dispatch browser suite's WebKit projects (the runtime-base stage says
# why for each);
# what the capability check
# (packages/daemon/internal/capabilities, which `legion probe-image` runs) requires of the image: the Go
# toolchain at go.work's version (go and gofmt, /opt/go) with trixie's gcc and libc6-dev, the C
# compiler and headers Go's cgo and race detector need (cgo stays off by default), gopls,
# typescript-language-server with TypeScript's tsc and tsserver, pyright with its pyright-langserver,
# trixie's python3 with PyYAML (python3-yaml), curl, wget, jq, openssh-client (ssh-keygen),
# util-linux (flock), postgresql-client-18 (psql), redis-tools (redis-cli), sqlite3,
# netcat-openbsd (nc) and bind9-dnsutils (dig); and chromium, the launcher Oh My Pi finds on PATH:
# /usr/local/bin/chromium links to /opt/chromium-launcher/bin/chromium. The image holds only that
# launcher, its pin and shared libraries, not a browser. The first real browser call downloads
# the pinned Chrome for Testing into the pod's shared cache; --version downloads nothing;
# agent-browser at /opt/agent-browser, /usr/local/bin/agent-browser being a link to its wrapper:
# the browser driver compound-engineering's ce-dogfood skill runs, which launches that chromium,
# with the skill files its `skills` command serves;
# the PostgreSQL 18 server with pgvector and pg_textsearch 1.5.1, and /usr/local/bin/legion-testpg
# for the pod's own test database on a pod-lifetime emptyDir, or on a pod-lifetime disk of its own
# where runtime.kubernetes.test_postgres_disk sizes one (the runtime-base stage says why);
# and a generic toolchain for the
# repositories the workers work, specific to none of them: uv and uvx, Node LTS with npm and
# corepack's pnpm and yarn, the AWS CLI v2, the Google Cloud SDK at /opt/google-cloud-sdk with its
# gcloud and bq, azure-cli at /opt/azure-cli with its az, kubectl and mikefarah's yq —
# each of these on PATH at /usr/local/bin or /usr/bin; the warm Go module cache of the daemon,
# Envoy and tools modules go.work binds, at /home/legion/go/pkg/mod/cache/download, which
# /opt/go/go.env names first in
# GOPROXY, and which carries no version list, so a version query falls through to the public
# proxy (the go-modules stage and the toolchain stage say why);
# USER=legion, the runtime user's name, in the image's environment (the runtime stage's ENV says
# who reads it);
# and the license of every third-party piece of
# all that at /usr/share/doc/legion/THIRD_PARTY_NOTICES (the notices stage; its Debian list comes from
# the image's own dpkg database).
# Seven runtime-user RUNs gate the publish, followed by the root-only browser absence assertion. The
# first, right after GNU tar's COPY and before the probe layer, holds /usr/bin/tar: it and the `tar`
# on PATH are the tar stage's binary, by path and by SHA-256, and dpkg-divert names the diversion;
# then tar-check.sh's tar commands and its two jail cases pass with openat2 answering and with it
# answering ENOSYS (openat2-enosys, a seccomp filter the tar stage compiles), and tar-options.sh's
# fixed option-compatibility cases pass under ENOSYS. It prints the marker of the
# tar-control stage, which runs the same checks on Debian's tar in the same build and shows that
# they can fail, and whose bind mount is what makes BuildKit build that stage; the tar stage itself
# runs GNU tar's test suite, the same checks and tar-stress.sh (2000 runs of extrac31's two-archive
# case while 2 processes rename files) on the binary before the runtime stage copies it.
# The second checks every binary runs on the base, proves jj accepts the image's git with a
# network-free `jj git clone` of a scratch repository, and links the CodeGraph plugin into the
# profile, which extracts Oh My Pi's natives from its binary; the third runs every toolchain
# command, the language servers', Python's and the browser launcher's version included; the fourth prints and
# checks the marker of the webkit-check stage, which, as the runtime user, downloads the WebKit
# build of the Playwright packages/dispatch locks into a scratch directory and launches it once,
# headless, through Playwright's own host validation, so a Playwright whose WebKit needs a library
# the image lacks fails the build. That download is checked against no hash, so it runs in a stage
# of its own and only its one-line marker reaches the runtime stage, whose bind mount of it is what
# makes BuildKit build that stage. The fifth prints and checks the marker of the build-only
# codegraph-text-check stage, which tests the installed plugin's text against the CodeGraph CLI the
# image ships. A plugin bump that drops the patch or a CLI bump that adds or changes advice fails
# the build. Only its marker reaches the runtime stage, whose bind mount makes BuildKit build it.
# The sixth carries a branch's edits across a file split and a rename with the image's own
# `legion-carry` from PATH, checking its merge parents and every path's bytes. The last
# runs `legion version` and `legion probe-image`, which makes five launch probes: the pi.agents
# probe, the contract probe and the plugin load probe (the two the daemon's boot run also makes),
# the session-storage probe and the Claude lane. With them it holds the Legion plugin to the daemon
# API contract and proves it loads with the Envoy plugin, holds the claude-envoy root the same way
# — its built channel server, each role's generated plugins and the daemon API contract its manifest
# declares — and holds Claude Code's pin to one a pod can install and verify. It then checks every
# image-site capability against this image and prints the results before the OK line the daemon's
# probe Sandbox reads.
# A broken image never publishes.
#
# The `legion` profile carries no model route, and neither does Legion: an operator's pod supplies it
# (runtime.kubernetes.pod, docs/kubernetes.md). In a pod, the Go `legion` starts Oh My Pi on Legion's
# pod baseline (packages/daemon/internal/podsafety: the worker shim, and `legion probe-image`, each
# with --pod-safety), which names no model, provider or route.

# Pins not derived from daemon code. The OMP fork pin is deliberately NOT an ARG: it is the one line of
# the repository's .omp-pin, its only home, which the tools stage copies; ARG OMP_SHA256 below is the
# digest of that release's archive, and it moves with the pin.
ARG BUN_VERSION=1.4.4
ARG MISE_VERSION=v2026.8.12
# SHA-256 of the tools stage's linux-x64 archive (the image builds linux/amd64 only; `install-jj`'s
# mise step reads this pair from here too). Take the hash from the output of
# `gpg --decrypt SHASUMS256.asc` — never by grepping the `.asc` file itself: a forged line added
# outside its signed block does not stop `gpg --verify` from reporting a good signature, but
# `gpg --decrypt`'s stdout is exactly the signed text, nothing else. Take the hash only once that
# command reports a good signature from release key 24853EC9F655CE80B48E6C3A8B81C9D17413A06D
# (published at https://mise.jdx.dev/gpg-key.pub, and at keys.openpgp.org by the same fingerprint).
ARG MISE_SHA256=0c782233b97745fd3ed317ba3acbfd7d256e6268470373757f0cc48d57bb87e6
# sjawhar/jj#3 gives jj 0.46 a gix-pack that maps each pack, index and multi-pack-index in 8 MiB
# chunks and keeps the chunks reads mark within 512 MiB (JJ_PACK_MAPPED_LIMIT sets another
# budget): under gVisor a whole mapping counts as the pod's memory once one page of it is read.
# sjawhar/jj#4 keeps, in a merge of two commits with several merge bases, what both sides hold
# (jj-vcs/jj#6369). sjawhar/jj#5 makes a `jj git import` that brings in many conflicted merges of
# many commits take 0.6 to 1.2 s, where 0.46.0-sami.20261120-120102 takes 15 to 27 s and the
# builds with #4 alone, 0.46.0-sami.20261125-112159 and 20261125-125342, take about an hour.
# Only the fork's tests hold #5's change: no Legion test bounds the import's time.
# sjawhar/jj#6 keeps the fork's own CI green. sjawhar/jj#7, #8 and #9 make a checkout create each
# new file once, with its mode, and read and write files across the process's available CPUs with
# a bound on the bytes in flight (keeping each worker's directory opens and empty-parent clean-ups
# symlink-safe and bounded, serializing paths a file system may alias beyond ASCII case and
# preserving AccessDenied skips), so a checkout of a large tree under gVisor takes a fifth to a
# half of the time 0.46.0-sami.20261127-111037 takes, depending on the node's machine family and
# disk.
# jj fetches a tree, blob or symlink a partial clone lacks through the configured git and the
# repository's promisor remotes, where that git may use the remote's transport, batching a
# checkout's or merge's known missing inputs.
# sjawhar/jj#15 makes `jj git push` show, when git succeeds or fails only on rejected refs, the
# lines of git's standard error from its first error-looking line on, which it dropped: the lines
# the pre-push hook prints last (packages/daemon/docker/githooks/pre-push and its step,
# prepush-check) are such lines.
# A later pin must retain these fixes, or one jj command on a large pack fills an issue pod again,
# a role's merge silently reverts work, a fresh workspace's import
# takes about an hour, a large tree's checkout takes two to five times as long again, a checkout
# or merge in a partial clone stops again on an object the clone lacks, or a push hides the lines
# the hook printed last.
ARG JJ_TOOL=github:sjawhar/jj@0.46.0-sami.20261209-063922
ARG GH_TOOL=gh@2.98.0
# github/gh-stack, the `gh stack` extension (GitHub's stacked pull requests), at the release this
# pin names, as a `github:<owner>/<repo>@<version>` pin the tools stage reads as it reads .omp-pin.
# The image installs it at /opt/legion/gh-extensions/gh-stack, and the shim links it into gh's
# extension directory under each role's data home (podsafety.EnsureGhExtensions), where gh reads
# extensions and nowhere else; ARG GH_STACK_SHA256 below holds its binary's digest.
ARG GH_STACK_TOOL=github:github/gh-stack@0.3.0
# The SHA-256 of the release archive the tools stage fetches for each of its three tools, which it
# checks before it unpacks anything, as the toolchain stage does its downloads: the linux-x64
# archive of the Oh My Pi release .omp-pin names (omp-v<version>-linux-x64.tar.gz), the x86_64
# musl archive of the jj release ARG JJ_TOOL names (jj-v<version>-x86_64-unknown-linux-musl.tar.gz,
# whose jj binary is the one the `jj` row of .github/ci-tools.yaml pins), and the linux amd64
# archive of the gh release ARG GH_TOOL names (gh_<version>_linux_amd64.tar.gz of cli/cli). A pin
# and its digest move in one commit: a bump of .omp-pin, ARG JJ_TOOL or ARG GH_TOOL that leaves its
# digest fails the tools stage's sha256sum check in that change's own merge-group worker-image build.
# Oh My Pi's was read at its 18.18.6-sami.20261212-072304 pin, jj's at its
# 0.46.0-sami.20261209-063922 pin and gh's at 2.98.0, each as the `digest` GitHub's API gives
# the release asset (`gh api repos/<owner>/<repo>/releases/tags/<tag> --jq '.assets[]'`), and
# each equals the sha256 of the archive downloaded from the address the tools stage reads.
# gh's is also its line in the release's gh_<version>_checksums.txt, and `gh attestation verify
# <archive> --repo cli/cli` verified that archive against cli/cli's
# deployment.yml workflow. Oh My Pi's archive verifies the same way against the fork's
# sami-build.yml workflow at refs/heads/release-candidate (`gh attestation verify <archive> --repo
# cybermonklabs/oh-my-pi`). The jj archive verifies against the fork's sami-build.yml workflow
# at refs/heads/sami (`gh attestation verify <archive> --repo sjawhar/jj --source-digest
# c3e850bd1a43e06b73f9117ab4041de5d3b81b46 --source-ref refs/heads/sami
# --signer-workflow sjawhar/jj/.github/workflows/sami-build.yml`). A bump repeats those reads.
ARG OMP_SHA256=9cdff773930a040180504985595fe1e27c2cf15148ccb0dca45e6b6e0b720ff8
ARG JJ_SHA256=2ebea8b4c827ce6c302e034baa7c5a6666d6ac7f3dcab8759f3e9cf5cd120a2f
ARG GH_SHA256=3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de
# The SHA-256 of the linux-amd64 binary of the gh-stack release ARG GH_STACK_TOOL names (the release
# ships bare binaries, `linux-amd64`, no archive). Read on 2026-11-22 as the `digest` GitHub's API
# gives that release asset, equal to the sha256 of the binary downloaded from the address the tools
# stage reads, and `gh attestation verify linux-amd64 --repo github/gh-stack` verified that binary
# against github/gh-stack's release.yml workflow at refs/tags/v0.3.0. A bump repeats those reads
# and moves this digest in the same commit, or the tools stage's check fails the build.
ARG GH_STACK_SHA256=957e822cfa7e435cd84a297cd96c419b58e51e3ac58be249762c24bd9e45099b
# bazelisk, on PATH as `bazel` and `bazelisk`, and the Bazel it runs for the version .bazelversion
# pins, from /opt/bazelisk with no download (the bazel stage). They are the `bazelisk` and `bazel`
# rows of .github/ci-tools.yaml, which .github/actions/setup-bazel installs on a runner:
# .github/scripts/check-ci-tools.sh holds each row's version and digest equal to the ARG of the
# same tool here, and the bazel row's version to .bazelversion, so a bump moves the four together.
# Each digest is the SHA-256 of the release binary whole, as the rows' are.
ARG BAZELISK_VERSION=1.31.0
ARG BAZELISK_SHA256=37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1
ARG BAZEL_VERSION=8.9.0
ARG BAZEL_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
# The pin of the shared public leak check: the tag of the repository a deployment names in its
# leak check setting (legion.yaml's leak_check, or LEGION_LEAK_CHECK_REPOSITORY), whose leak-check
# directory holds it. The image carries the pin alone. The pod's launcher names this tag to the
# daemon, which, under that setting, reads the check at it and pushes it to the launcher, and the
# launcher installs it under the issue's scratch before any role's agent starts
# (packages/daemon/internal/leakguard's
# Source and InstallServed). The pin is the newest
# `leak-check-v<n>` tag at the time it is written, never a number a spec fixed, read with
# `gh api --paginate repos/example-org/deployment/git/matching-refs/tags/leak-check-v`; a bump
# reads that list again. The runtime stage exports it as
# LEGION_LEAK_CHECK_TAG, which
# is where the launcher and each role's shim read it. Go holds the same tag once more:
# ReadsProvenCheckTag in packages/daemon/internal/ghroute/reads.go, the check `legion gh`'s list
# of reads was proven against, and TestGhReadsAreProvenAgainstThePinnedCheck holds the two equal,
# so a bump moves both, by the steps that constant's comment gives.
ARG LEAK_CHECK_TAG=leak-check-v47
# go.work's `go` line: the Go stage builds in workspace mode, and the golang image's GOTOOLCHAIN=local
# fails the build if go.work moves past this. The toolchain stage ships the same release to the workers
# (/opt/go), checked against GO_SHA256: the SHA-256 https://go.dev/dl/ publishes for
# go${GO_VERSION}.linux-amd64.tar.gz (its ?mode=json&include=all listing), which a version bump reads
# from there again.
ARG GO_VERSION=1.27.3
ARG GO_SHA256=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ARG GOPLS_VERSION=0.23.0
ARG UV_VERSION=0.13.5
ARG UV_SHA256=f68d291c75783122dad58ab77def0e13f3233f358731db5d6d7e8715603b928f
# Node 24 LTS.
ARG NODE_VERSION=24.22.1
ARG NODE_SHA256=6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6
# The Chrome for Testing pin that the chromium launcher installs on first real use, never during the
# image build: the version and SHA-256 of chrome-linux64.zip from Google's public Chrome for Testing
# archive. This release carries the Chrome Root Store revision that distrusts the compromised emSign
# root. packages/daemon/docker/chromium/chromium says how the launcher installs and runs it.
ARG CHROMIUM_VERSION=158.0.8127.107
ARG CHROMIUM_SHA256=6cd5523dce2a8fe69e1578f36602afcee2ddda3d89ca8030abe25d60929353f7
ARG AWS_CLI_VERSION=2.38.4
# AWS publishes no SHA-256 for the CLI, only a PGP signature. This pin is the SHA-256 of the zip whose
# `.sig` gpg verified as a good signature from the AWS CLI Team key
# FB5DB77FD5C118B80511ADA8A6310ACC4672475C. A version bump repeats that check before taking its hash.
ARG AWS_CLI_SHA256=10ab32a95b27138d7cc1c1ac4ebb4d3acab60cd0a0df2fc37c4e2c440ed40bce
# kubectl, pinned to the minor version of the API server of the production cluster the Legion workers
# run on (v1.35.7 when this pin was set): Kubernetes' version skew policy supports kubectl one minor
# version either side of its server, so a bump follows that server's minor. A deployment whose cluster
# runs another minor layers its own kubectl on this image (docs/kubernetes.md, "Per-deployment
# toolchains layer on top"). The pin is the SHA-256 Kubernetes publishes beside the binary
# (https://dl.k8s.io/release/v<version>/bin/linux/amd64/kubectl.sha256), taken only once the binary's
# keyless Sigstore signature (kubectl.sig and kubectl.cert, beside it) verifies for the release identity
# krel-staging@k8s-releng-prod.iam.gserviceaccount.com issued by https://accounts.google.com. A version
# bump repeats both checks.
ARG KUBECTL_VERSION=1.35.9
ARG KUBECTL_SHA256=3cfeaf80be482b435b0aa214aff6e0b2c312ee23c0ff20810c75517b6004c6eb
# mikefarah's yq, the YAML processor: model-gateway/apply_test.sh of example-org/deployment, and
# the `apply` program it tests, call the bare name `yq` on PATH. A package runner does reach yq —
# `go run github.com/mikefarah/yq/v4@v4.54.1` works with this image's Go — but it could supply that
# bare name only through a file called `yq` on the role's own PATH, which
# the shared issue prompt (packages/daemon/internal/prompts/roles/pod.md) forbids, and `go run` costs seconds per call: one passing
# run of that test calls yq 228 times (counted 2026-11-06 at deployment main ec59a17a; the count
# moves with that repository). Debian's `yq` is a different program — kislyuk's Python
# wrapper over jq, 3.4.3 in trixie, whose command language is another one — so this is a pinned
# fetch, and an apt package must never take its place. The pin is the SHA-256 of yq_linux_amd64 as
# the release's own signed `checksums` file gives it: field 19 of that file's yq_linux_amd64 row,
# because line 18 of the `checksums_hashes_order` published beside it reads SHA-256. That file was
# taken only once its signature verified. The command, run on 2026-11-05, was
# `go run github.com/sigstore/cosign/v2/cmd/cosign@v2.6.0 verify-blob --bundle checksums.bundle
# --certificate-identity 'https://github.com/mikefarah/yq/.github/workflows/release.yml@refs/tags/v4.54.1'
# --certificate-oidc-issuer https://token.actions.githubusercontent.com checksums`, and it printed
# `Verified OK`; that identity is a release workflow of that repository at the v4.54.1 tag. A
# version bump repeats that check.
ARG YQ_VERSION=4.54.1
ARG YQ_SHA256=8e34fc298390875de416e6a4afcb8cabeceb25d9aa8506c1a2f9353cf702ea5f
# The Google Cloud SDK, whose gcloud and bq the toolchain stage puts on PATH for every deployment
# (gsutil stays in the archive and is not linked): the versioned release archive
# google-cloud-cli-${GCLOUD_VERSION}-linux-x86_64.tar.gz of dl.google.com's rapid channel. 594.0.0
# is the newest release on 2026-11-18, read from that channel's components-2.json. Google publishes
# no SHA-256 for a versioned archive and no signature for any archive: its install page
# (https://cloud.google.com/sdk/docs/install) and its versioned-archives page
# (https://cloud.google.com/sdk/docs/downloads-versioned-archives) give a SHA-256 only for each
# platform's unversioned latest archive. So this pin is the SHA-256 of the versioned archive as it
# was downloaded on 2026-11-18. That day the unversioned latest archive was 594.0.0 too, matched the
# SHA-256 the page published for it (8cf5b2d7987e7aac008264fecda7c083423227ecfb26878707bd20c6219d7dab),
# and unpacked to the same files as the versioned one. A version bump repeats that comparison before
# it takes a hash.
ARG GCLOUD_VERSION=594.0.0
ARG GCLOUD_SHA256=1f7233537c26bba94a3ea3f9085a60396745eaf44b21b8454fc6fdd15bb6fcde
# The CPython uv installs for azure-cli in the toolchain stage: the newest 3.13 release that uv
# 0.13.5 (ARG UV_VERSION) offers, read with `uv python list --all-versions --only-downloads` on
# 2026-11-18. uv checks the CPython it downloads against the SHA-256 it carries for that release.
# azure-cli's own version is no ARG: it lives in packages/daemon/docker/azure-cli/requirements.in,
# its one home, and in the hashed lock beside it, requirements.txt.
ARG AZURE_CLI_PYTHON_VERSION=3.13.17
# agent-browser (github.com/vercel-labs/agent-browser), the browser driver compound-engineering's
# ce-dogfood skill runs when the session's host offers no built-in browser that covers its test
# matrix; it launches the image's chromium. The agent-browser RUN of the toolchain stage fetches
# two files of the release this pin names and checks each before it installs anything. The binary
# is the release's own linux-x64 asset: AGENT_BROWSER_SHA256 is the `digest` GitHub's API gives
# it (`gh api repos/vercel-labs/agent-browser/releases/tags/v<version> --jq '.assets[]'`), equal
# to the sha256 of the file downloaded from the address the stage reads and of bin/agent-browser
# in npm's @agent-browser/cli-linux-x64-gnu at the same version. The release carries no GitHub
# attestation: the attestations API answers 404 for that digest. The skill files the binary's
# `skills` command serves, which `agent-browser skills get core` (the first step of ce-dogfood's
# driver) reads, and the LICENSE and axe-core license files of the release ship only in the npm
# package agent-browser, so the stage also fetches that package's registry tarball, and lays the
# two out as the package's own bin/<binary> layout does, where the binary finds those files. An
# npm install would not: its bin/agent-browser.js launcher runs the platform package's copy of the
# binary, which finds no skill files beside it, once it fails to copy that binary into the
# root-owned tree. AGENT_BROWSER_PACKAGE_SHA512 is the registry's own digest of the tarball, the
# hex form of its sha512 `dist.integrity` (`npm view agent-browser@<version> dist.integrity`),
# which is also the subject of the package's SLSA provenance: vercel-labs/agent-browser's
# release.yml run at the commit the tag v<version> names. Read on 2026-12-07 for 0.45.0, the
# newest release, whose tag names f0a98351, the commit the provenance of both npm packages names.
# A bump reads both digests again and moves the three lines in one commit.
ARG AGENT_BROWSER_VERSION=0.45.0
ARG AGENT_BROWSER_SHA256=5eff2baaabb337ec728e4571ccfb228ad1fb6babce529fcaf7a6062fcdec6087
ARG AGENT_BROWSER_PACKAGE_SHA512=97376d6d1c13b612f2ff6172c58056a6223bae0e821a88e8563ca6d543f9f615b07536031923b5dd7c3342212f61a227bc3b2d1e6342e54056eeb5e9eaf31730
# The language servers Oh My Pi's LSP tools start for TypeScript and Python install from the
# committed lockfile at packages/daemon/docker/language-servers (COPY'd into the toolchain stage),
# with scripts off (`npm ci --ignore-scripts`): a reproducible install off that lockfile, no ARG
# pin to keep in step with it. The pin rule itself — TypeScript is the repository's own major
# because typescript-language-server wraps tsserver, which TypeScript 7 no longer ships (its npm
# package's bin is tsc alone) — lives in that package.json's description.
# apt packages carry no version pin (hadolint DL3008, ignored at each `apt-get install`): Debian's
# archive serves only a suite's current version of a package, so a pinned version stops resolving at
# the suite's next update. The base image's suite is the pin.
# The PostgreSQL server and pgvector come from apt.postgresql.org, not trixie: trixie's own archive
# stops at PostgreSQL 17, and the pod's cluster has to be the major the deployment's databases and CI
# run, 18 (packages/daemon/internal/testpg/testdb/testdb.go). That suite is no pin either, and a version pin
# is no answer there: read on 2026-10-30, the trixie-pgdg index carries the last three point releases
# of a major and no more (postgresql-18 at 18.6, 18.4 and 18.3; postgresql-17 at 17.11, 17.10 and
# 17.9, with 17.0 through 17.8 gone), so `postgresql-18=18.6-1.pgdg13+2` would stop resolving at the
# next point release. What is pinned is the repository's signing key: the runtime-base and
# textsearch-build stages fetch its armored export from
# https://www.postgresql.org/media/keys/ACCC4CF8.asc — RSA-4096 key
# B97B 0AFC AA1A 47F0 44F2 44A0 7FCC 7D46 ACCC 4CF8, uid "PostgreSQL Debian Repository" — and check
# it against this SHA-256 before apt reads one index signed by it, so a rotated or re-exported key
# fails the build and gets read by a person instead of being trusted.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
# GNU tar, which the tar stage builds for the image's /usr/bin/tar: Ubuntu's tar source package at
# the version that Ubuntu 26.04's security pocket, resolute-security, holds, and the SHA-256 of each
# of the package's two files, tar_<upstream version>.orig.tar.xz and tar_<version>.debian.tar.xz.
# The stage fetches each file from the archive's pool (archive.ubuntu.com). When that fails, it
# fetches the file from the second address, Ubuntu's snapshot service at UBUNTU_SNAPSHOT below,
# and when that fails too, from the third, Launchpad's +sourcefiles address, which serves every
# version Ubuntu published, a superseded one too, where the archive's pool drops it. The note on
# ARG UBUNTU_SNAPSHOT below says why they come in that order. It checks each file against its
# SHA-256 here, whichever address served it, before anything reads it. The three lines move
# together, in one commit that also moves ARG UBUNTU_SNAPSHOT below, pasting the three that
# scripts/e2e/tar-pin.sh prints, which it reads through the archive's signed Sources index: its
# proof in e2e.yaml's nightly fails and prints them once resolute-security holds a newer tar, and
# `gh workflow run e2e.yaml --repo cybermonklabs/legion --ref main -f script=tar-pin` prints them
# at any time. A commit that moves one of the three lines without the other two fails the tar
# stage's `sha256sum --check --strict`.
ARG TAR_VERSION=1.35+dfsg-4ubuntu0.5
ARG TAR_ORIG_SHA256=9ae57e981c1e73c0eebc2b26c9b0c4497fe310ef1d516ea430efb5470b71f7a8
ARG TAR_DEBIAN_SHA256=bf4a58f9465c635b2534ce5a1c28ac81c3e0fa41c214778abe8f83a7798d04c4
# UBUNTU_SNAPSHOT is a Snapshot ID of Ubuntu's snapshot service (https://snapshot.ubuntu.com): a
# UTC time in the form YYYYMMDDTHHMMSSZ. The address
# https://snapshot.ubuntu.com/ubuntu/<ID>/pool/main/t/tar/<file> serves the archive's pool as it
# was at that time, so it keeps serving TAR_VERSION's two files after the archive's own pool drops
# a superseded version. The tar stage fetches them from the archive's pool (archive.ubuntu.com)
# first, then here, then from Launchpad. The archive's pool comes first because it serves the
# pinned files from Ubuntu's pool directly, with no redirect, while Launchpad's +sourcefiles
# addresses send the download to launchpadlibrarian.net, which can hold a transfer past curl's
# 60 s --max-time with no bytes sent. fetch() moves to the next address only when an address's
# ladder gives up, and five 60 s attempts with the 10, 20, 40 and 80 s waits between them take
# about 450 s, so a slow first address costs every build that long for each file before the next
# address is tried. Once resolute-security supersedes TAR_VERSION, the archive's pool keeps a file
# only while a published version of tar still uses it, so it drops at least TAR_VERSION's own
# debian.tar.xz and answers 404 for it, which the RUN's `permanent` pattern gives up on
# at once, and this address serves it. At this ID the pool held both files of TAR_VERSION: the
# SHA-256s above are what it serves. When the three tar lines move, this line moves in the same
# commit, to a time after resolute-security published the new version, such as the time of that
# commit. An ID older than the new version makes only the snapshot address fail: the archive's
# pool, asked before it, serves the version resolute-security holds, and Launchpad, asked after
# it, serves that version too. The name is UBUNTU_SNAPSHOT, not TAR_..., because
# scripts/e2e/tar-pin.sh tells a person to paste its three lines over the `ARG TAR_` lines
# (scripts/e2e/lib/tar-pin-verdict.sh), and a fourth `ARG TAR_` line would be pasted over.
ARG UBUNTU_SNAPSHOT=20261213T000000Z
# musl's release archive, read only for the COPYRIGHT that the notices stage ships for the musl
# linked statically into tar and for jj's musl build. The version is the upstream part of Alpine's
# musl-dev version in the tar stage. If Alpine serves another upstream version, the stage fails
# and prints both versions. The SHA-256 of musl-<MUSL_VERSION>.tar.gz from
# https://musl.libc.org/releases/ is taken only after its detached signature,
# musl-<MUSL_VERSION>.tar.gz.asc, verifies against musl's release key
# 836489290BB6B70F99FFDA0556BCDB593020450F (uid "musl libc <musl@libc.org>", published at
# https://musl.libc.org/musl.pub). A bump repeats that signature check and moves both lines in one
# commit. The tar stage fetches the archive from Alpine's distfiles: first the edge folder, then the
# folder of the stage's own Alpine branch, the first two fields of /etc/alpine-release. The edge
# folder drops a musl version once edge's musl moves on, while the branch's own folder keeps the
# version the stage's apk installs. When both fail, it fetches it from musl.libc.org, which is
# asked last because it keeps dropping connections from GitHub's runners.
# The stage checks the archive against MUSL_SHA256 whichever host served it.
ARG MUSL_VERSION=1.2.6
ARG MUSL_SHA256=d585fd3b613c66151fc3249e8ed44f77020cb5e6c1e635a616d3f9f82460512a
# The CodeGraph CLI is pinned here, and the dev box follows it: the worker image is the source of its
# version. The Oh My Pi tool that wraps it is pinned to the version the devbox runs
# (`omp/plugins/package.json`). Each one installs from a committed lockfile
# in the plugin-deps stage: the tool, @bopstack/pi-codegraph, from packages/daemon/docker/omp-plugins,
# and the CLI, @colbymchenry/codegraph, from packages/daemon/docker/codegraph. Bun applies the
# patch in packages/daemon/docker/omp-plugins/patches to the tool; that directory's package.json
# states what it changes. Each package.json pins its one package, and each bun.lock pins everything Bun installs
# beside it. As for the language servers, there is no ARG pin to keep in step with them. A CLI
# ARG would be a second place to name the version, since the committed lockfile already names
# it. The notices stage reads the CLI's version out of that package.json, the way
# it reads the language servers' versions out of theirs.

# ------------------------------------------------------------------------------------------------
# bun: the pinned Bun image alone. The two plugin stages build on it, and the runtime stage copies
# its bun from here rather than from a plugin stage, so that layer reads the Bun pin alone: no
# change to a lockfile or to the plugins' source reruns it, and BuildKit runs no plugin stage to
# find that out.
# ghcr.io/cybermonklabs/legion/ci, the copy of oven/bun:1.4.4-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4 AS bun

# ------------------------------------------------------------------------------------------------
# plugin-deps: the workspace install, the playwright-core packages/dispatch locks, the Oh My Pi
# plugins' frozen install and the CodeGraph CLI's frozen install: everything of the plugins' build
# that reads dependency files and no application source. The runtime stage copies the CodeGraph
# CLI and the Oh My Pi plugins from here. The webkit-check stage binds playwright-core from
# here, and codegraph-text-check binds the installed plugin and CLI. A change to the plugins'
# source or to skills/ reruns none of those layers. BuildKit keys a layer copied from another
# stage on that stage's own steps first, and reads the copied files only after it has run that
# whole stage. When those files came from the plugin stage, which copies the source, every such
# layer waited for the workspace install and the packs before BuildKit could reuse it.
FROM bun AS plugin-deps
WORKDIR /repo
# jq: the same version, contract number and omp.extensions rewrites release.yaml's pi_envoy_build and pi_legion_build jobs run.
# Both fetches of this RUN retry: five attempts, the fifth starting 150 s after the first, each
# attempt under a bound of its own. 120 s bounds an apt index read everywhere in this file, a few
# megabytes from the Debian mirror, and a package set gets 300 s — except runtime-base's set,
# whose own RUN says why it gets 600 s. `rm -rf` fetches nothing and stays bare.
# Each `apt-get update` in this file also carries `-o APT::Update::Error-Mode=any`, which makes a
# failed index read fail the command instead of warning and exiting 0: without it the retry has
# nothing to retry. Each retried `apt-get` also carries `-o Debug::pkgAcquire::Worker=1`, which
# prints on stderr one line for each URI that fails, holding that URI and its status together.
# Only these lines can show a refusal: a signed source's
# Release file answered 404 and one answered 503 after an InRelease 404 print the same `E:`
# line, and where apt falls back from one URI to another, the `E:` line can name the 404 it fell
# back from while the URI that ended the attempt answered 503. So an apt attempt is an answer no
# retry changes only when those lines show that every URI that failed answered 401, 403, 404 or
# 410 and it holds at least one `E:` line, each one that a refused answer prints; an attempt with
# no per-URI line never is (.github/scripts/ci-retry.sh's apt piece says why).
# THE INLINE retry(), the same text in every network RUN of this file and of
# packages/envoy/docker/Dockerfile, packages/envoy/infra/host/heldportwrapper/Dockerfile,
# .github/docker/browser.Dockerfile and .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
# (.github/scripts/ci-retry.test.sh extracts each copy and
# drives it): five attempts of the command under `timeout -k 5 <bound>`, the fifth starting 150 s
# after the first, so a transient fault is retried at the floor of at least five attempts, the last
# at least 120 s after the first, and a
# persistent one fails the RUN after the fifth. Each attempt gets TERM at its bound, measured from
# its own start, and KILL five seconds later if TERM did not end the command, the grace
# .github/scripts/ci-retry.sh's retry_fetch gives, so a command that ignores TERM still ends its
# attempt and the next one starts; a ladder's worst case is 5 x (<bound> + 5) + 150 s. The Debian
# stages' GNU timeout exits 137 when its KILL fires. The Alpine stages' BusyBox timeout (1.37.0 in
# both Alpine bases here; its coreutils/timeout.c reads `-k`) execs the command in its own
# process, so the command's death by KILL reads 137 too. retry() counts any non-zero status as a
# failed attempt. Each attempt's standard error goes to a file and
# is copied out when the attempt ends; where a line of it matches the RUN's `permanent` pattern,
# an answer no retry changes, that attempt is the last, unless the attempt exited 124, 137 or
# 143 (timeout's status at the bound, and a command that KILL or TERM ended), another line of it
# holds a mark of a transient fault, the pattern retry() greps with `!`, the same text as
# .github/scripts/ci-retry.sh's `transient`, one of its per-URI failure lines names a reason
# other than a 401, 403, 404 or 410, the same text as retry_fetch's `refused`, one of its `E:`
# lines is not one that a refused answer prints, or it holds a per-URI failure line and no `E:`
# line that a refused answer prints (the same text as retry_fetch's `refused_errors`; its
# header's apt piece says why). That attempt prints `retry: <what>: attempt <i> of 5 failed with
# an answer no retry changes (exit <s>)` and returns that status. Each RUN's
# `permanent` holds one piece for each tool its retried commands run, each piece that tool's text
# in the default pattern of .github/scripts/ci-retry.sh's retry_fetch, whose header names the
# stderr each rests on: apt's per-URI debug line of a `URI Failure` with
# `FailReason: HttpError404`, Bun's `error: GET
# <url> - 404` and its integrity and frozen-lockfile lines, curl -f's `curl: (22) The requested
# URL returned error: 404`, go's `404 Not Found`, `410 Gone`, `unknown revision <version>` after
# `invalid version:` or `reading <path>/go.mod at revision <version>:` (a version that does not
# exist, which go names after the proxy's 404 sends it to `direct`) and checksum mismatch, npm's
# `code E404` and `code EINTEGRITY`, apk's `HTTP 404: Not Found` after `WARNING: fetching <url>`
# or `ERROR: <package>-<version>`, uv's `HTTP status client error (404 Not Found)` and its
# `Because <package> was not found in the package registry`, Playwright's
# `Download failed: server returned code 404`, corepack's `Server answered with HTTP 404` and the
# Google Cloud SDK's `DEBUG: <url> "GET <path>/components-2.json HTTP/1.1" 404 <size>`, which its
# install.sh writes under CLOUDSDK_CORE_VERBOSITY=debug (the gcloud RUN of the toolchain stage).
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 jq \
    && rm -rf /var/lib/apt/lists/*
COPY package.json bun.lock ./
COPY patches patches
COPY packages/contracts/package.json packages/contracts/package.json
COPY packages/cipher-client/package.json packages/cipher-client/package.json
COPY packages/envoy-client/package.json packages/envoy-client/package.json
COPY packages/pi-envoy/package.json packages/pi-envoy/package.json
COPY packages/pi-legion/package.json packages/pi-legion/package.json
COPY packages/pi-shared/package.json packages/pi-shared/package.json
COPY packages/claude-envoy/package.json packages/claude-envoy/package.json
COPY packages/proof-editor/package.json packages/proof-editor/package.json
# proof-sdk-upstream is file:./proof-sdk-<commit>.tgz, a dependency of that manifest rather than a
# registry fetch: the upstream editor sources, which the install below reads from the context.
# The glob, not the file name the pinned commit is in, so raising that pin edits nothing here.
COPY packages/proof-editor/proof-sdk-*.tgz packages/proof-editor/
# What the glob costs, and the line that pays it. BuildKit builds every COPY source with
# AllowWildcard and AllowEmptyWildcard (buildkit v0.26.1
# frontend/dockerfile/dockerfile2llb/convert.go's dispatchCopy), and a wildcard matching nothing
# copies nothing and returns no error (solver/llbsolver/file/backend.go's docopy), where a COPY of
# an exact name the context does not hold fails at the cache key with `not found`. So the context
# is held to exactly one tarball here: without this the build would reach `bun install` and spend
# five attempts and 150 s of sleeps on a `file:` dependency no attempt can resolve. The tree's own
# count is tests/one-upstream-tarball.test.ts; this is the context's, which a .dockerignore can
# break where the tree is right. An unmatched pattern is left in `$1` by the shell, so it is
# dropped before the count is taken and a context with no tarball is reported as the none it is.
RUN set -- packages/proof-editor/proof-sdk-*.tgz; [ -e "$1" ] || set --; \
    { [ "$#" -eq 1 ] && [ -f "$1" ]; } \
    || { echo "the build context holds $# entries matching packages/proof-editor/proof-sdk-*.tgz, want one regular file" >&2; exit 1; }
COPY packages/dispatch/package.json packages/dispatch/package.json
COPY packages/dispatch/e2e/package.json packages/dispatch/e2e/package.json
COPY packages/test-fixtures/package.json packages/test-fixtures/package.json
COPY packages/envoy/internal/dispatch/pmdoc/gen/package.json packages/envoy/internal/dispatch/pmdoc/gen/package.json
COPY docs/site/package.json docs/site/package.json
# --ignore-scripts skips the lifecycle script of every package installed here, so the install
# fetches what bun.lock pins and nothing else. better-sqlite3 is the reason for it:
# packages/proof-editor reaches that package through proof-sdk, and under Bun its install script
# ends in `bunx node-gyp@latest` compiling it from source (oven-sh/bun#4290). That fetches
# node-gyp's newest release from npm and then the Node headers from nodejs.org, two downloads no pin
# or digest holds, so the image build passed or failed on them: worker-image run 44089746339 failed
# there once, and passed on its next attempt. Nothing of that build reaches the image, since no
# later stage copies /repo/node_modules, and nothing in this stage runs esbuild, the one other
# package here with an install script (Bun's bundler builds the plugins). Bun still applies the
# patches the root package.json names. packages/envoy/docker/Dockerfile installs the same
# workspace with the same flag.
# The workspace install is the largest fetch in this file: every dependency the root lockfile pins,
# tens of megabytes of tarballs from the npm registry, so an attempt gets 450 s. The longest
# install in the worker-image / build jobs of the seven days to 2026-12-07 took 354.5 s and
# printed no registry warning (job 144415399322), a slow download that a bound must not cut.
# One cut attempt at the workspace install and one at the plugins' install, with their first
# waits, cost at most (450 + 5) + 10 + (60 + 5) + 10 = 540 s, each cut with its five-second kill
# grace. The longest build with no cache in those seven days took 729 s (job 143203236313), and
# the job's other steps took at most 349 s (job 142372557631).
# In all, 540 + 729 + 349 = 1,618 s, under the job's 30 minutes, 1,800 s.
# The two frozen installs below are small, and each says what its own bound is.
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 450 "bun install" bun install --frozen-lockfile --ignore-scripts
# The playwright-core of the Playwright packages/dispatch locks, copied to /out/playwright-core:
# the webkit-check stage launches this Playwright's WebKit. The install above uses Bun's isolated
# linker, so playwright-core is not hoisted at /repo/node_modules, and
# packages/daemon/docker/resolve-playwright-core.mjs finds it from packages/dispatch with Node's
# module resolution (its header says how), so the check follows the version that package locks.
# The RUN prints that version and the directory it found, and fetches nothing.
RUN --mount=type=bind,source=packages/daemon/docker/resolve-playwright-core.mjs,target=/tmp/resolve-playwright-core.mjs \
    set -eu; \
    core="$(bun /tmp/resolve-playwright-core.mjs /repo/packages/dispatch/package.json)"; \
    mkdir -p /out; cp -a "$core" /out/playwright-core; \
    echo "playwright-core: $(jq -r .version /out/playwright-core/package.json) from $core"
# The Oh My Pi plugins the runtime stage links into the `legion` profile (its step 3), installed with
# `bun install --frozen-lockfile` from the committed lockfile at packages/daemon/docker/omp-plugins, a
# project of its own (no root workspace), into its own prefix, /opt/omp-plugins, which the runtime
# stage copies whole. The tree is the lockfile's whatever the registry has published since, and a
# package.json the lockfile does not match fails the install instead of resolving afresh; lifecycle
# scripts stay off, as for the language servers. Bun still applies the patch in patches/, so no
# session is told to build, sync or repair the index (package.json states what else the patch
# changes). Only the launcher's warm-up builds and updates it. This follows the workspace install
# because every frozen Bun install in this file comes after the root workspace manifests
# (.github/scripts/check-bun-workspace-manifests.sh).
WORKDIR /opt/omp-plugins
COPY packages/daemon/docker/omp-plugins/package.json packages/daemon/docker/omp-plugins/bun.lock ./
COPY packages/daemon/docker/omp-plugins/patches patches
# The install retries on a 60 s bound. Its longest install with no registry warning, in the
# worker-image / build jobs of the seven days to 2026-12-07, took 8.2 s (job 144404640219).
# Its two longest, 360.6 s each, were Bun waiting on the registry, which printed
# `registry requests failed, retrying` at 360.4 s and then finished at once
# (jobs 144415399322 and 143686996269). A cut at 60 s puts a new attempt in place of that wait:
# in job 143681420883 the attempt after a cut finished in 0.7 s.
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 60 "bun install (omp plugins)" bun install --frozen-lockfile --ignore-scripts
# CodeGraph CLI (@colbymchenry/codegraph), installed the same way, from the committed lockfile at
# packages/daemon/docker/codegraph, a project of its own. `bin.codegraph` in the main npm package
# is a thin `#!/usr/bin/env node` launcher shim that locates and execs the per-platform
# optionalDependency (`@colbymchenry/codegraph-linux-x64`) — but this stage's base image has no
# system `node` (only bun's own fallback shim, which the final runtime stage does not copy over),
# so the shim itself cannot start. The platform package's own `bin/codegraph` is a `#!/bin/sh`
# wrapper that execs a *bundled* Node 24 runtime sitting beside it — fully self-contained, no
# system node required anywhere — so this copies that platform package alone, as `/opt/codegraph`
# in the runtime stage. The lockfile pins that bundle too, which the unlocked global install this
# replaced resolved afresh at every build. The install is in plugin-deps, which copies no
# application source, so a source change to the plugins the plugin stage packs never invalidates
# its layer. The bundled Node's
# version goes to /out/codegraph-node-version, for the notices stage to fetch that release's
# LICENSE.
WORKDIR /opt/codegraph-cli
COPY packages/daemon/docker/codegraph/package.json packages/daemon/docker/codegraph/bun.lock ./
# The install retries on a 370 s bound. Its two packages carry a bundled Node runtime, and its
# longest install in the worker-image / build jobs of the seven days to 2026-12-07 took 288.2 s
# and printed no registry warning (job 143725202614), a working download that a cut would throw
# away. The copy out of node_modules and the two version reads touch no network and stay bare.
RUN permanent='^error: GET [^ ]+ - (401|403|404|410)$|^error: Integrity check failed for tarball: |^error: lockfile had changes, but lockfile is frozen$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && mkdir -p /out \
    && retry 370 "bun install (codegraph cli)" bun install --frozen-lockfile --ignore-scripts \
    && cp -a node_modules/@colbymchenry/codegraph-linux-x64 /out/codegraph \
    && /out/codegraph/bin/codegraph --version \
    && /out/codegraph/node --version > /out/codegraph-node-version

# ------------------------------------------------------------------------------------------------
# plugin: the two packed plugins and claude-envoy, built on plugin-deps from this checkout's source.
FROM plugin-deps AS plugin
WORKDIR /repo
COPY packages/contracts packages/contracts
COPY packages/cipher-client packages/cipher-client
COPY packages/envoy-client packages/envoy-client
COPY packages/pi-shared packages/pi-shared
COPY packages/pi-envoy packages/pi-envoy
COPY packages/pi-legion packages/pi-legion
COPY skills skills
COPY scripts/pi-plugin-prepack.sh scripts/pi-plugin-prepack.sh
COPY scripts/third-party-notices.ts scripts/third-party-notices.ts
COPY scripts/bundled-dependencies.ts scripts/bundled-dependencies.ts
# The contract number pi-legion's manifest declares, which its committed manifest does not:
# scripts/daemon-contract.sh counts it from packages/contracts' fixtures, as release.yaml's
# pi_legion_build does, and reads no history, which this context has not got (.dockerignore
# leaves out .git).
COPY scripts/daemon-contract.sh scripts/daemon-contract.sh

# Each plugin ships from this checkout with the steps release.yaml's pi_envoy_build and
# pi_legion_build jobs run before `bun pm pack`: the release version set (PI_ENVOY_VERSION and
# PI_LEGION_VERSION, the pair a release resolved for this commit and links into `legion`; empty
# outside a release, which keeps the manifest's own version), pi-legion's contract number written,
# and the manifest pointed at the one packed bundle (the prepack refuses to pack with the source
# manifest). So an image built from a commit carries that commit's plugin code, labelled with the
# version its release links into `legion`, never a registry's build. Each tarball is unpacked into
# a directory: `omp plugin install` links a directory and rejects a tarball path (ENOTDIR).
ARG PI_ENVOY_VERSION
WORKDIR /repo/packages/pi-envoy
RUN jq --arg v "$PI_ENVOY_VERSION" '(if $v != "" then .version = $v else . end) | .omp.extensions = ["dist/envoy.js"]' package.json > tmp.json \
    && mv tmp.json package.json \
    && rm -f ./*.tgz && bun pm pack \
    && mkdir -p /out/pi-envoy \
    && tar xzf ./*.tgz -C /out/pi-envoy --strip-components=1
WORKDIR /repo/packages/pi-legion
ARG PI_LEGION_VERSION
RUN contract="$(bash /repo/scripts/daemon-contract.sh)" \
    && jq --arg v "$PI_LEGION_VERSION" --argjson c "$contract" '(if $v != "" then .version = $v else . end) | .legion.daemonApiVersion = $c | .omp.extensions = ["dist/legion.js"]' package.json > tmp.json \
    && mv tmp.json package.json \
    && rm -f ./*.tgz && bun pm pack \
    && mkdir -p /out/pi-legion \
    && tar xzf ./*.tgz -C /out/pi-legion --strip-components=1

# claude-envoy is built from this checkout's source rather than installed from npm: the image
# runs the tree it was built from, as it does for the rest of the repository. Nothing here packs
# it, unlike the two plugins above, so the prepack that resolves its skills/ links for a pack
# never runs.
# That tree's dist/ and legion/ are no input here: nothing commits them, and the release that
# publishes the plugin builds them in its own build job.
# `scripts/build.ts --out` writes /out/claude-envoy from the source instead: the plugin's own files
# with its skills symlinks resolved, since the image carries no repository root for them to point
# into, and a fresh dist/ and legion/. It refuses any Bun but the one .bun-version pins, which the
# bun stage's image carries (ARG BUN_VERSION; .github/scripts/check-bun-version.sh holds the ARG,
# the pin and that base's row in .github/ci-images.yaml equal).
# The copy drops group and other write, which a checkout's umask may have left, since the runtime
# stage's final step refuses a plugin file anyone but root can write.
COPY .bun-version /repo/.bun-version
# The build reports bun.lock as the read behind each community skill it copies into a role's plugin
# (buildLegionPlugin), since the lockfile decides which release the install put in node_modules.
# plugin-deps put the same file at /repo/bun.lock and installed from it, but this stage copies it
# itself: .github/scripts/check-image-build-inputs.sh counts a file a build reports reading as in
# place only where a COPY of the build's own stage, above its step, puts it there.
COPY bun.lock /repo/bun.lock
COPY packages/claude-envoy /repo/packages/claude-envoy
WORKDIR /repo/packages/claude-envoy
RUN set -eu; \
    bun scripts/build.ts --out /out/claude-envoy; \
    chmod -R go-w /out/claude-envoy; \
    test -f /out/claude-envoy/dist/envoy-channel.js; \
    for role in architect planner implementer tester reviewer merger; do \
      for plugin in legion superpowers compound-engineering; do \
        test -f "/out/claude-envoy/legion/roles/$role/$plugin/.claude-plugin/plugin.json"; \
      done; \
    done

# ------------------------------------------------------------------------------------------------
# tools: mise, and the pinned OMP fork build, jj and gh. mise is checked against MISE_SHA256 before
# anything extracts or runs it, the same shape the toolchain stage below uses for uv, Node and the AWS
# CLI; .github/actions/install-jj reads the same pair for the CI runner's own mise. The image carries
# this mise for the scripts a role runs (the runtime stage says which), and the build runs nothing of
# it past `mise --version`.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS tools
ARG MISE_VERSION
ARG MISE_SHA256
ARG JJ_TOOL
ARG GH_TOOL
ARG GH_STACK_TOOL
# Both fetches retry on this file's apt bounds, 120 s for the index read and 300 s for the set,
# and the index read carries this file's error-mode option.
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 ca-certificates curl \
    && rm -rf /var/lib/apt/lists/*
# The one fetch here goes through the file's inline retry(), as the RUN after this one fetches:
# curl -f makes one request an attempt, with no --retry of its own, and an HTTP error fails that
# attempt. 5 attempts, with waits of 10, 20, 40 and 80 s between them, each bounded by `timeout`
# at 130 s, curl's own 120-second --max-time, for a release archive of a few tens of megabytes,
# and 10 s more: TERM there, and KILL five seconds later if TERM did not end curl. A 401, 403,
# 404 or 410 ends the attempts at once, an answer no retry changes; every other
# failure, a 5xx, a 408, a 429, a drop or a timeout, is tried again. curl -f writes no error body,
# so none reaches the file the checksum then reads. The checksum, the
# unpack and the install are local and stay bare. `mise --version` asks https://mise.jdx.dev/VERSION
# for a newer release unless its environment names CI: mise's show_latest (src/cli/version.rs at
# v2026.8.12) returns before that read when ci_info's is_ci() is true, and ci_info 0.14.15 reads any
# CI, CONTINUOUS_INTEGRATION, BUILD_NUMBER or RUN_ID variable as CI. So CI=true keeps the version
# print local and the RUN fetches nothing past the curl.
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    t=/tmp/mise; mkdir -p "$t"; \
    u="https://github.com/jdx/mise/releases/download/${MISE_VERSION}/mise-${MISE_VERSION}-linux-x64.tar.gz"; \
    retry 130 "mise download from $u" curl -fsSL --max-time 120 -o "$t/mise.tar.gz" "$u"; \
    printf '%s  %s\n' "$MISE_SHA256" "$t/mise.tar.gz" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/mise.tar.gz" -C "$t" --no-same-owner; \
    install -m 0755 "$t/mise/bin/mise" /usr/local/bin/mise; \
    CI=true mise --version; \
    rm -rf "$t"
COPY .omp-pin /omp-pin
# The Oh My Pi build, jj and gh are each one archive of the release its pin names, and gh-stack one
# binary of its release, fetched from the address GitHub serves a release asset at,
# https://github.com/<owner>/<repo>/releases/download/<tag>/<name>, and checked against its ARG
# *_SHA256 before it is unpacked or installed. That address makes no GitHub API call.
# Until 2026-11-21 mise resolved the three through the API (the release by its tag, cli/cli's release
# list, the artifact attestations) with the run's GITHUB_TOKEN, whose hourly budget of 15,000 calls
# every job of this repository's CI shares. That day the budget ran out before its hour reset at
# 17:24:15Z (mise: `github rate limit: 0/15000 (core)`), mise skipped the install it could not
# resolve, and `mise x <pin> -- omp --version` failed every pull request's build in that hour with
# `"omp" couldn't exec process: No such file or directory` (runs 44928923080, 44929049036 and
# 44929265240). The pins are `github:<owner>/<repo>@<version>` (.omp-pin, ARG JJ_TOOL, ARG
# GH_STACK_TOOL) and `gh@<version>` (ARG GH_TOOL), each release's tag is `v` and that version, as the notices stage
# reads them too. Each part of a pin — owner, repository, version — is one or more of
# [A-Za-z0-9._-] and holds no `..`, so no part can be a path of its own or climb out of the one
# it stands in; a pin of any other shape fails here by its name rather than fetch an address it
# does not name. /opt/omp is the Oh My Pi archive with its one top-level directory stripped, as mise strips
# it: bin/omp. Each fetch refuses by the tool's name and the address it read: a digest ARG that is
# no 64-hex sha256, a download curl did not complete (a 404, a truncated body), or an archive
# whose sha256 is not the pinned one, so the log says which of the four failed and why, though
# BuildKit marks every line of this RUN. The four digests are declared here, after the layers
# above, so a bump of one rebuilds this layer alone. gh-stack is installed as gh lays out an
# extension it installs, a directory gh-stack holding the executable gh-stack, and must print the
# version its pin names.
# Each download retries, as every fetch of this file does (go-base's `apk add` among them): five
# attempts of 300 s each.
# gh-stack's binary goes through the same `fetch` and the same bound.
ARG OMP_SHA256
ARG JJ_SHA256
ARG GH_SHA256
ARG GH_STACK_SHA256
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    omp_pin="$(cat /omp-pin)"; \
    part() { case "$1" in "" | *[!A-Za-z0-9._-]* | *..*) return 1 ;; esac; }; \
    pinned() { \
      rest=${2#github:}; owner=${rest%%/*}; after=${rest#*/}; repo=${after%@*}; version=${after##*@}; \
      [ "$rest" != "$2" ] && [ "$after" != "$rest" ] && [ "$version" != "$after" ] && \
        part "$owner" && part "$repo" && part "$version" || \
        { echo "tools: $1 is '$2', which is no github:<owner>/<repo>@<version> pin of [A-Za-z0-9._-] parts without '..'" >&2; exit 1; }; \
    }; \
    pinned .omp-pin "$omp_pin"; \
    pinned "ARG JJ_TOOL" "$JJ_TOOL"; \
    pinned "ARG GH_STACK_TOOL" "$GH_STACK_TOOL"; \
    part "${GH_TOOL#gh@}" && [ "${GH_TOOL#gh@}" != "$GH_TOOL" ] || { echo "tools: ARG GH_TOOL is '$GH_TOOL', which is no gh@<version> pin of [A-Za-z0-9._-] without '..'" >&2; exit 1; }; \
    omp_repo="${omp_pin#github:}"; omp_repo="${omp_repo%@*}"; omp_tag="v${omp_pin##*@}"; \
    jj_repo="${JJ_TOOL#github:}"; jj_repo="${jj_repo%@*}"; jj_tag="v${JJ_TOOL##*@}"; \
    gh_version="${GH_TOOL#gh@}"; \
    stack_repo="${GH_STACK_TOOL#github:}"; stack_repo="${stack_repo%@*}"; stack_version="${GH_STACK_TOOL##*@}"; \
    fetch() { \
      tool=$1; arg=$2; want=$3; url=$4; file=$5; \
      printf '%s\n' "$want" | grep -Eqx '[0-9a-f]{64}' || { echo "tools: $tool: ARG $arg is '$want', which is no 64-hex sha256, so the archive at $url is not fetched" >&2; exit 1; }; \
      retry 300 "$tool download from $url" curl -fsSL -o "$file" "$url" || { echo "tools: $tool: the archive did not download from $url (exit $?)" >&2; exit 1; }; \
      got=$(sha256sum "$file"); got=${got%% *}; \
      [ "$got" = "$want" ] || { echo "tools: $tool: the archive from $url has sha256 $got, and ARG $arg pins $want" >&2; exit 1; }; \
      echo "tools: $tool: $url, sha256 $got"; \
    }; \
    asset() { printf 'https://github.com/%s/releases/download/%s/%s' "$1" "$2" "$3"; }; \
    t=/tmp/tools; mkdir -p "$t" /opt/omp /opt/tools; \
    fetch omp OMP_SHA256 "$OMP_SHA256" "$(asset "$omp_repo" "$omp_tag" "omp-${omp_tag}-linux-x64.tar.gz")" "$t/omp.tar.gz"; \
    fetch jj JJ_SHA256 "$JJ_SHA256" "$(asset "$jj_repo" "$jj_tag" "jj-${jj_tag}-x86_64-unknown-linux-musl.tar.gz")" "$t/jj.tar.gz"; \
    fetch gh GH_SHA256 "$GH_SHA256" "$(asset cli/cli "v${gh_version}" "gh_${gh_version}_linux_amd64.tar.gz")" "$t/gh.tar.gz"; \
    fetch gh-stack GH_STACK_SHA256 "$GH_STACK_SHA256" "$(asset "$stack_repo" "v${stack_version}" linux-amd64)" "$t/gh-stack"; \
    tar -xzf "$t/omp.tar.gz" -C /opt/omp --strip-components=1 --no-same-owner; \
    tar -xzf "$t/jj.tar.gz" -C "$t" --no-same-owner ./jj; \
    tar -xzf "$t/gh.tar.gz" -C "$t" --no-same-owner "gh_${gh_version}_linux_amd64/bin/gh"; \
    install -m 0755 "$t/jj" /opt/tools/jj; \
    install -m 0755 "$t/gh_${gh_version}_linux_amd64/bin/gh" /opt/tools/gh; \
    install -D -m 0755 "$t/gh-stack" /opt/tools/gh-extensions/gh-stack/gh-stack; \
    rm -rf "$t"; \
    /opt/omp/bin/omp --version; /opt/tools/jj --version; /opt/tools/gh --version; \
    stack="$(/opt/tools/gh-extensions/gh-stack/gh-stack --version)"; echo "tools: gh-stack: $stack"; \
    [ "$stack" = "gh stack version ${stack_version}" ] || { echo "tools: gh-stack: the binary says '$stack', and ARG GH_STACK_TOOL pins ${stack_version}" >&2; exit 1; }

# ------------------------------------------------------------------------------------------------
# bazel: bazelisk and the Bazel .bazelversion pins, each fetched from the release asset its
# .github/ci-tools.yaml row names as its primary and checked against its ARG *_SHA256 before it is
# installed. /out/bazelisk is bazelisk's home laid out as bazelisk v1.31.0 reads it (core/core.go,
# downloadBazelIfNecessary), as .github/actions/setup-bazel lays out a runner's:
# downloads/metadata/bazelbuild/bazel-<version>-linux-x86_64 holds the release's sha256, and
# downloads/sha256/<sha256>/bin/bazel is the binary, so bazelisk runs it and downloads nothing.
# /out/bazeliskrc names that home to bazelisk (BAZELISK_HOME): the runtime stage puts it at the
# runtime user's ~/.bazeliskrc, which bazelisk reads after its environment and a workspace's
# .bazeliskrc. bazelisk's default home is under XDG_CACHE_HOME, which in a pod is on the issue
# volume, where no image layer reaches. A stage of its own, on the tools stage's curl, so a Bazel
# bump rebuilds no layer of the tools stage.
FROM tools AS bazel
ARG BAZELISK_VERSION
ARG BAZELISK_SHA256
ARG BAZEL_VERSION
ARG BAZEL_SHA256
RUN set -eu; \
    t=/tmp/bazel; mkdir -p "$t"; \
    curl --retry 1 --retry-all-errors -fsSL --max-time 300 -o "$t/bazelisk" \
      "https://github.com/bazelbuild/bazelisk/releases/download/v${BAZELISK_VERSION}/bazelisk-linux-amd64"; \
    curl --retry 1 --retry-all-errors -fsSL --max-time 300 -o "$t/bazel" \
      "https://github.com/bazelbuild/bazel/releases/download/${BAZEL_VERSION}/bazel-${BAZEL_VERSION}-linux-x86_64"; \
    printf '%s  %s\n' "$BAZELISK_SHA256" "$t/bazelisk" "$BAZEL_SHA256" "$t/bazel" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    home=/out/bazelisk; \
    install -D -m 0755 "$t/bazelisk" /out/bin/bazelisk; \
    install -D -m 0755 "$t/bazel" "$home/downloads/sha256/${BAZEL_SHA256}/bin/bazel"; \
    install -d -m 0755 "$home/downloads/metadata/bazelbuild"; \
    printf '%s' "$BAZEL_SHA256" > "$home/downloads/metadata/bazelbuild/bazel-${BAZEL_VERSION}-linux-x86_64"; \
    printf 'BAZELISK_HOME=/opt/bazelisk\n' > /out/bazeliskrc; \
    rm -rf "$t"

# ------------------------------------------------------------------------------------------------
# go-base: what the Go stages below share, the golang image, its GOPROXY and git.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS go-base
WORKDIR /src

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct
# `direct` is git: Go clones the module's own repository, so a stage without git has a fallback
# that cannot run. This base is golang's alpine image, which carries none, and the fallback had
# never been taken here until the gopls stage's install met a proxy error on 2026-11-11 and failed the
# whole image build with `unable to resolve git version: failed to execute git version: exec:
# "git": executable file not found in $PATH` (cybermonklabs/legion#3536, run 43047193527), where
# the same layer had built from the proxy an hour earlier. git is installed here rather than at
# the layer that met it, because every `go` command of this stage reads that same GOPROXY.
# Workers use the runtime base's own git (/usr/bin/git, above); no runtime layer copies this git.
# The package carries no version pin, for the reason the apt packages above carry none (DL3008,
# the ARG block): Alpine's repository serves only its branch's current version of a package, so a
# pinned version stops resolving at the next update. The base image's digest is the pin.
# The fetch retries on the file's canonical loop, five attempts, the fifth starting 150 s after the
# first; this base's busybox carries the `timeout` the loop runs, its `-k` too. 420 s an
# attempt is this file's two apt bounds together, 120 s for an index read and 300 s for a package
# set, because under `--no-cache` this one call is both: each attempt reads Alpine's index from
# its CDN again and then fetches git's packages, so a retry also retries the index read.
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 420 "apk add" apk add --no-cache git

# ------------------------------------------------------------------------------------------------
# go-licenses (pinned in go-third-party-notices.sh), for the go-notices stage, and gopls, for the
# runtime stage, each in a stage of its own: neither reads this checkout's source or module files,
# so neither a source change nor a dependency bump rebuilds them, and the two build beside each
# other and beside go-modules, where one stage built them one after the other before the download.
FROM go-base AS go-licenses
COPY scripts/go-third-party-notices.sh /usr/local/bin/
# go-licenses comes down and is built in one act (`go install …@v2.0.1`, inside the script), with no
# download to separate out, so the retry wraps the script: 600 s an attempt, one module tree
# fetched from the proxy and compiled.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 600 "go-licenses install" go-third-party-notices.sh --install

# `go install pkg@version` builds the module at that tag with its own go.mod, whatever this
# checkout's go.work says, so the binary changes only with GOPLS_VERSION (or GO_VERSION), never
# with a commit.
FROM go-base AS gopls
ARG GOPLS_VERSION
# gopls downloads and builds in one act too, so the retry wraps it on the same 600 s bound; `env`
# carries the two variables, since the retry runs its argument list as a command. `mkdir` is local.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    mkdir -p /out; \
    retry 600 "gopls install" env CGO_ENABLED=0 GOBIN=/out go install "golang.org/x/tools/gopls@v${GOPLS_VERSION}"

# ------------------------------------------------------------------------------------------------
# go-modules: the module files and their download, in a stage that copies no source, so a commit
# rebuilds neither. GOMODCACHE is /gomodcache here, and the go-licenses and gopls stages keep Go's
# default, so the modules of those two tools stay out of this cache. The runtime stage ships
# /gomodcache/cache/download to the workers as their warm module cache, and the build stages below
# build on this stage, so one download serves the build and the workers: a second download for either
# would read the same 380 MiB from proxy.golang.org again on every build that reruns this layer,
# and this image's change (sjawhar/legion#2512) counts every such read.
FROM go-base AS go-modules
ENV GOMODCACHE=/gomodcache
COPY go.work go.work.sum ./
COPY packages/daemon/go.mod packages/daemon/go.sum packages/daemon/
COPY packages/envoy/go.mod packages/envoy/go.sum packages/envoy/
# why: .github/ci-notes/ci-job-worker-image.md#why-the-worker-image-reads-the-tools-module
COPY tools/go.mod tools/go.sum tools/
# go.work also uses packages/envoy/infra, which no stage of this image copies or compiles
# (.dockerignore leaves it out of the context): the stage drops it from its go.work, since a go
# command refuses a work file whose module it cannot read. tools stays in it, so the download
# below fetches the modules legion-carry links with the daemon's and Envoy's. The three still
# build with the versions the four-module workspace resolves: the test job's
# .github/scripts/check-go-work-sum.sh fails when go work sync would change any module's go.mod,
# so each go.mod holds that resolution.
RUN go work edit -dropuse=./packages/envoy/infra
# The download writes an `@v/list` file for each module. That file names the versions this cache
# holds, and no other. A file proxy answers a list request from it with no error, and a `|` in
# GOPROXY falls through to the next source on an error alone, so proxy.golang.org would never be
# asked. In every repository a role opens, `go get X@latest`, `go get -u`, `go list -m -u all`,
# `go list -m -versions` and a `go mod tidy` that adds an import of a cached module would then
# stop at the versions this build pinned, and nothing would tell the role. The RUN therefore
# deletes every list file and every `@latest` file from the cache it ships. A version query gets
# a 404 from the file proxy and falls through to the public proxy, while the `.info`, `.mod` and
# `.zip` of a pinned version still come from the cache. The final stage's toolchain step refuses
# an image that ships one of these files again.
# The root go.work.sum and the three modules' go.sum files hold every checksum this download needs.
# The test job's .github/scripts/check-go-work-sum.sh checks that they stay complete. The download
# asks sum.golang.org for nothing and writes no sumdb directory into the cache. On a branch that
# the check has not yet run on, a missing checksum can make the download fetch into that directory
# tiles and lookups that differ with the hour they are read, so the RUN still deletes it: the
# cache it ships is then the same bytes for the same module files, and the runtime stage's layer of
# it, with every layer after it, is reused. A pod's go reads this cache only through GOPROXY's file
# proxy, and a go asks a proxy for the checksum database at <proxy>/sumdb/<name>/supported, which
# this cache has never held. A go whose own GOMODCACHE is the image's (`docker run`, with no pod's
# GOMODCACHE) would read a sumdb directory there as its checksum cache, and with none it fetches
# from sum.golang.org the checksums it lacks, as it does for any module not in the cache.
# The download is this image's whole module cache, 380 MiB of zips from the proxy, so an attempt
# gets 900 s — the longest bound in the file. The `find` and the `rm` that trim the cache are local
# and bare, and so is every build below, which reads this cache and fetches nothing.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 900 "go mod download" go mod download \
    && find /gomodcache/cache/download \( -path '*/@v/list' -o -name '@latest' \) -delete \
    && rm -rf /gomodcache/cache/download/sumdb

# ------------------------------------------------------------------------------------------------
# go-source: this checkout's daemon and Envoy modules and the carry command's tools source on
# go-modules, which the go and go-notices stages build from, beside each other. No tools registry,
# documentation or other tools command enters the build.
FROM go-modules AS go-source
COPY packages/daemon packages/daemon
COPY packages/envoy packages/envoy
COPY tools/moves/cmd tools/moves/cmd
COPY tools/moves/internal tools/moves/internal
WORKDIR /src/packages/daemon

# ------------------------------------------------------------------------------------------------
# go-notices: the licenses of the Go modules `legion`, `agent-secrets` and `legion-carry` compile
# in, with the build's CGO_ENABLED (which decides them, with the GOARCH the go stage builds for);
# fails the build when one's license cannot be determined. Each binary's notices are read in the
# directory the go stage builds it in, `legion` in packages/daemon, `agent-secrets` in
# packages/envoy and `legion-carry` in tools, all three under the root go.work this image copies,
# so each list names the module versions its binary links (github.com/gorilla/websocket among them
# at the version that go.work's replace holds, the one the pinned ygo fork requires).
# go-licenses comes built from the go-licenses stage, at the path go-third-party-notices.sh
# installs it to, so the script finds it and builds it no second time. A stage of its own, so the
# compile waits for neither the tool nor this step.
FROM go-source AS go-notices
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY --from=go-licenses /root/.cache/legion /root/.cache/legion
RUN mkdir -p /out \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion ./cmd/legion \
    && (cd /src/packages/envoy \
      && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-agent-secrets ./cmd/cipher) \
    && (cd /src/tools \
      && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices-legion-carry ./moves/cmd/legion-carry)

# ------------------------------------------------------------------------------------------------
# go: the Go coordinator's `legion`, built as the repository builds it — `go build ./cmd/legion` in
# packages/daemon under go.work, whose other modules (packages/envoy and tools) contribute their
# go.mod and go.sum to dependency selection, and packages/envoy its listenfd package to
# `legion start` — static, so it runs on any
# base. LEGION_REVISION is the commit the workflow builds; it is linked in so `legion version` names
# it, and the build refuses without it. LEGION_CONTRACT_ORDER is that commit's contract entries in
# main's merge order, the stamp worker-image.yaml reads with scripts/daemon-contract-order.sh from
# the history this context leaves out; it is linked in as api.contractOrder, from which the daemon
# numbers each entry by its rank, and the build refuses without it too: an unstamped `legion`
# numbers its entries by id instead, and the stamp of a commit of no entry is `v1:`, never an empty
# value. The same stage builds agent-secrets in packages/envoy and legion-carry in tools, both
# static, under the same go.work.
FROM go-source AS go
# Declared here, after the dependency layers, so a new commit re-runs only the compile.
ARG LEGION_REVISION
ARG LEGION_CONTRACT_ORDER
ARG PI_LEGION_VERSION
ARG PI_ENVOY_VERSION
RUN test -n "$LEGION_REVISION" \
    && test -n "$LEGION_CONTRACT_ORDER" \
    && ldflags="-X main.revision=${LEGION_REVISION} -X github.com/sjawhar/legion/daemon/internal/api.contractOrder=${LEGION_CONTRACT_ORDER}" \
    && if [ -n "$PI_LEGION_VERSION" ] && [ -n "$PI_ENVOY_VERSION" ]; then ldflags="$ldflags -X main.piLegionVersion=${PI_LEGION_VERSION} -X main.piEnvoyVersion=${PI_ENVOY_VERSION}"; fi \
    && CGO_ENABLED=0 go build -ldflags "$ldflags" -o /out/legion ./cmd/legion \
    && CGO_ENABLED=0 go -C /src/packages/envoy build -o /out/agent-secrets ./cmd/cipher \
    && CGO_ENABLED=0 go -C /src/tools build -o /out/legion-carry ./moves/cmd/legion-carry

# ------------------------------------------------------------------------------------------------
# toolchain: what a worker needs to work a repository that is not Legion's, specific to none: uv (which
# installs each project's own Python from its `.python-version` or `requires-python`; the image's own
# python3 is trixie's, installed by the runtime-base stage for Oh My Pi's Python eval), Node with npm and
# corepack, the AWS CLI v2, the Google Cloud SDK's gcloud and bq, azure-cli's az, kubectl, mikefarah's
# yq, a chromium launcher and its first-use download pin (not a browser), agent-browser (which
# drives that launcher), the Go toolchain at go.work's version (the release the go stage builds
# `legion` with, so a worker builds the daemon as CI does), and the TypeScript and Python language
# servers Oh My Pi's LSP tools start. Every download is checked against its pinned SHA-256 before it
# is unpacked or installed (azure-cli's wheels against the hashes of their lock, the CPython they
# run on against the SHA-256 uv carries for it, and agent-browser's npm package against the sha512
# its registry gives). uv, uvx, kubectl and yq are single binaries, copied to /usr/local/bin as gh
# and jj are; Node, Go, the AWS CLI, the Google Cloud SDK,
# azure-cli and agent-browser keep their own trees under /opt, and /out/bin holds the
# symlinks into them that the runtime stage copies to /usr/local/bin (the AWS installer's `--bin-dir`
# writes its two). The pnpm, pnpx, yarn and yarnpkg links are the ones `corepack enable` would write
# beside node, which the runtime user cannot: each runs the version a project's `packageManager`
# names, or else the default this corepack ships (COREPACK_DEFAULT_TO_LATEST=0, the runtime stage's
# ENV), fetched on first use into the user's own corepack cache. The language servers install from
# packages/daemon/docker/language-servers's committed lockfile (COPY'd below) with
# `npm ci --ignore-scripts`, into their own prefix, /opt/language-servers, so they land in
# /opt/language-servers/node_modules with their launchers in node_modules/.bin, linked from
# /out/bin as node's are; each launcher is a `#!/usr/bin/env node` script, which finds the image's
# node on PATH as npm's own does. typescript-language-server ships no TypeScript: it resolves
# `typescript` by Node's module resolution from its own directory, which reaches the TypeScript
# installed beside it under /opt/language-servers/node_modules, so a worker's tsserver is the
# version that package.json pins unless the repository's own node_modules holds one, which the
# server prefers. go finds its GOROOT, /opt/go, by resolving the /usr/local/bin/go
# symlink (cmd/go's findGOROOT tries the executable's own path, then its symlink target), so the image
# sets no GOROOT; the toolchain step below checks it. Right after unpacking Go, the RUN appends
# `CGO_ENABLED=0` to /opt/go/go.env, the file Go reads for a distributor's defaults: the runtime-base
# stage installs gcc for the race detector, and stock Go turns cgo on whenever it finds a C compiler on PATH,
# so without the line gcc's presence alone would flip the default of every build in a pod. The final
# stage's `ENV CGO_ENABLED=0` sets the same value for every process that inherits the image's
# environment; this line holds where that environment is scrubbed — Oh My Pi's Python eval kernel
# starts with an allowlisted environment that drops CGO_ENABLED, and a test may build with go under an
# environment it constructs. It is only a default: a role's `CGO_ENABLED=1` overrides it, as the final
# stage's ENV comment says.
# The same RUN points /opt/go/go.env's GOPROXY at the warm module cache the runtime stage copies,
# before the public proxy:
# `file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct`.
# A `|` between entries makes a go command fall through to the next source after any error. A
# module the image's cache does not hold therefore still comes from proxy.golang.org, and an image
# whose cache was deleted still builds. A version query falls through for the same reason: the
# go-modules stage deletes every `@v/list` and `@latest` file from the cache, so the file proxy answers
# `go get X@latest` or `go list -m -versions` with a 404 and proxy.golang.org answers with the
# releases it has (that stage says more). The line replaces the GOPROXY line stock go.env carries,
# and the RUN fails if that line is absent. go.env is the place for it, not an `ENV` of the final
# stage. Two facts decide that. First, a pod tells every role `GOMODCACHE=/legion/go/mod`, the
# issue volume (roleEnvironment, packages/daemon/internal/runtime/sandbox/manifest.go). That
# volume is empty in a fresh pod and dies with it (docs/kubernetes.md, "The disk dies with its
# pod"), so the image's cache reaches a role as a proxy and not as its GOMODCACHE. Second, a
# variable the final stage's ENV sets is one `runtime.kubernetes.pod.env` may not set
# (sandbox/operatorpod.go ImageEnv). A go.env default leaves GOPROXY to an operator, a role or a
# command that names its own. The process environment outranks go.env, so each of those wins.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS toolchain
ARG UV_VERSION
ARG UV_SHA256
ARG NODE_VERSION
ARG NODE_SHA256
ARG AWS_CLI_VERSION
ARG AWS_CLI_SHA256
ARG KUBECTL_VERSION
ARG KUBECTL_SHA256
ARG YQ_VERSION
ARG YQ_SHA256
ARG GO_VERSION
ARG GO_SHA256
# Both fetches retry on this file's apt bounds, 120 s for the index read and 300 s for the set,
# and the index read carries this file's error-mode option.
# hadolint ignore=DL3008
RUN permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 ca-certificates curl unzip xz-utils \
    && rm -rf /var/lib/apt/lists/*
COPY packages/daemon/docker/language-servers/package.json packages/daemon/docker/language-servers/package-lock.json /opt/language-servers/
# The seven fetches of this RUN all take the wrapper, so one RUN reads one way. Each bound is what
# that download is: 120 s for a single binary or a small archive (uv, kubectl, yq), 300 s for the
# large ones (Node, the AWS CLI and Go, tens to hundreds of megabytes each) and 300 s for
# the language servers' `npm ci`, a lockfile's worth of npm tarballs. Everything else here — the
# checksum check, the unpacking, the links, the go.env edits and the AWS installer — is local and
# stays bare. Each download's URL is set once and both fetched and named from that one variable, so
# a fetch that exhausts its attempts names the URL it failed on, and the name cannot drift from
# what the line fetches.
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^npm (ERR!|error) code (E401|E403|E404|E410|EINTEGRITY)$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    t=/tmp/toolchain; mkdir -p "$t" /out/bin /opt/node; \
    u="https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-x86_64-unknown-linux-gnu.tar.gz"; \
    retry 120 "uv download from $u" curl -fsSLo "$t/uv.tar.gz" "$u"; \
    u="https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-x64.tar.xz"; \
    retry 300 "node download from $u" curl -fsSLo "$t/node.tar.xz" "$u"; \
    u="https://awscli.amazonaws.com/awscli-exe-linux-x86_64-${AWS_CLI_VERSION}.zip"; \
    retry 300 "aws cli download from $u" curl -fsSLo "$t/awscli.zip" "$u"; \
    u="https://go.dev/dl/go${GO_VERSION}.linux-amd64.tar.gz"; \
    retry 300 "go download from $u" curl -fsSLo "$t/go.tar.gz" "$u"; \
    u="https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/amd64/kubectl"; \
    retry 120 "kubectl download from $u" curl -fsSLo "$t/kubectl" "$u"; \
    u="https://github.com/mikefarah/yq/releases/download/v${YQ_VERSION}/yq_linux_amd64"; \
    retry 120 "yq download from $u" curl -fsSLo "$t/yq" "$u"; \
    printf '%s  %s\n' "$UV_SHA256" "$t/uv.tar.gz" "$NODE_SHA256" "$t/node.tar.xz" \
      "$AWS_CLI_SHA256" "$t/awscli.zip" "$GO_SHA256" "$t/go.tar.gz" \
      "$KUBECTL_SHA256" "$t/kubectl" "$YQ_SHA256" "$t/yq" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/uv.tar.gz" -C /out/bin --strip-components=1 --no-same-owner \
      uv-x86_64-unknown-linux-gnu/uv uv-x86_64-unknown-linux-gnu/uvx; \
    install -m 0755 "$t/kubectl" /out/bin/kubectl; \
    install -m 0755 "$t/yq" /out/bin/yq; \
    tar -xJf "$t/node.tar.xz" -C /opt/node --strip-components=1 --no-same-owner; \
    for tool in node npm npx corepack; do ln -s "/opt/node/bin/$tool" "/out/bin/$tool"; done; \
    for shim in pnpm pnpx yarn yarnpkg; do \
      ln -s "/opt/node/lib/node_modules/corepack/dist/$shim.js" "/out/bin/$shim"; \
    done; \
    (cd /opt/language-servers && PATH="/opt/node/bin:$PATH" retry 300 "npm ci (language servers)" npm ci --ignore-scripts --omit=dev --no-audit --no-fund); \
    for tool in typescript-language-server tsc tsserver pyright pyright-langserver; do \
      ln -s "/opt/language-servers/node_modules/.bin/$tool" "/out/bin/$tool"; \
    done; \
    tar -xzf "$t/go.tar.gz" -C /opt --no-same-owner; \
    printf 'CGO_ENABLED=0\n' >> /opt/go/go.env; \
    goproxy='GOPROXY=file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'; \
    sed -i "s#^GOPROXY=.*#$goproxy#" /opt/go/go.env; \
    grep -qxF "$goproxy" /opt/go/go.env; \
    for tool in go gofmt; do ln -s "/opt/go/bin/$tool" "/out/bin/$tool"; done; \
    unzip -q "$t/awscli.zip" -d "$t"; \
    "$t/aws/install" --install-dir /opt/aws-cli --bin-dir /out/bin; \
    mkdir -p /out/licenses; \
    cp "$t/aws/THIRD_PARTY_LICENSES" /out/licenses/aws-cli-THIRD_PARTY_LICENSES; \
    rm -rf "$t"
# The Google Cloud SDK, in a RUN of its own after the one above, which makes /out/bin and
# /out/licenses, so a bump of its pin rebuilds this layer and azure-cli's two layers below it and no
# other. The archive is checked against GCLOUD_SHA256 (the ARG block says where that hash comes
# from) before it is unpacked into /opt/google-cloud-sdk, and CLOUDSDK_CONFIG keeps the build's own
# gcloud configuration in the scratch directory the RUN removes. install.sh lists the channel's
# components, which reads the component list from dl.google.com, the archive's host.
# `--usage-reporting false` and the
# installation property component_manager/disable_update_check stop the SDK reporting usage and
# looking for a newer release. The installation property core/custom_ca_certs_file points gcloud
# and bq at Debian's root bundle. As the SDK ships, both trust the CA files it bundles, which hold
# the compromised emSign and AAA roots: measured on 2026-11-18 in an INFRA issue pod, gcloud 589.0.0
# and bq 2.1.40 accepted the emSign chain. With the property at Debian's bundle both refuse the two
# chains. The two properties
# are defaults: a role's own gcloud configuration or
# CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE still overrides them, as a role's AWS_CA_BUNDLE does the
# image's.
# /opt is read-only in a pod, so the SDK cannot write the bytecode Python would otherwise compile at
# every run, and the RUN compiles it here with the SDK's bundled Python. Measured in an INFRA issue
# pod (2 vCPU under gVisor) on 2026-11-18, with `gcloud compute regions list` against example.com,
# that cut the CPU of one gcloud call from 5.0-7.1 s with no bytecode to 3.5 s with every module
# but the generated API clients compiled, and to 2.7-2.9 s with them too; a bq call went from
# 11.2-16.8 s to 6.4-7.2 s. The generated API clients (lib/googlecloudsdk/generated_clients) hold
# 144 MB of the 260 MB of bytecode a whole compile writes, for 212 APIs in 427 versions, of which a
# gcloud command imports the one it calls, so the compile leaves them out, except compute v1
# (5.8 MB): with every other module compiled, it makes a role's `gcloud compute` call about 0.6 s
# to 0.8 s faster (2.7-2.9 s against 3.5 s, the measurement above). The RUN's own `gcloud config
# set` calls run as root before the compile and write the bytecode of what they import, which holds
# generated_clients/apis/apis_map.py too. What the RUN compiles, about 124 MB, sits beside the
# SDK's 428 MB (both read from a scratch install of 594.0.0). compileall's -x leaves out the trees
# that hold the Python 2 sources the archive still carries, which Python 3 cannot compile: the
# python2/ trees, lib's third_party/yaml tree (its constructor.py and resolver.py are Python 2) and
# bq's third_party/gflags. bq's own third_party/yaml is PyYAML for Python 3, which bq imports on
# every command, so it is compiled. Any other file that fails to compile fails the build, so a
# version bump that adds one fails here and is read by a person. The installer's
# .install/.backup goes too. gcloud and bq are linked from /out/bin and gsutil is not; the SDK's
# LICENSE and its bundled CPython's LICENSE.txt go to the notices stage.
# The two fetches of this RUN retry. The archive, 94,824,123 bytes from dl.google.com, takes 300 s
# an attempt, this file's bound for a large archive (Node, the AWS CLI and Go above); it
# came down cold in 1.0 to 1.4 s in an issue pod (2 vCPU under gVisor, 2026-11-19), and this whole
# RUN took 38.0 s in the worker-image build of cybermonklabs/legion#4377 (job 135176358267), the
# compile most of it. install.sh's one read is the channel's component list,
# https://dl.google.com/dl/cloudsdk/channels/rapid/components-2.json, 227,309 bytes, the SDK's own
# index, so it takes this file's 120 s for an index read: it ran in 2.7 to 3.6 s in that pod, and
# through a proxy refusing every host it exited 1, so the retry has a failure to retry. The two
# `gcloud config set --installation` calls write the installation's properties and read nothing
# from the network: through that proxy, with a fresh configuration directory, each exited 0 having
# asked it for nothing. They stay bare, as do the checksum, the unpack and the compile.
# The RUN's `permanent` holds curl's piece, for the archive, and the SDK's, for its component
# list. install.sh's `ERROR:` line is the same for a 404 as for a 504, so the RUN runs it under
# CLOUDSDK_CORE_VERBOSITY=debug, which sets the SDK's verbosity for that one command and writes no
# configuration. The SDK's urllib3 logs the response's status and numeric size without headers or
# bodies (CLOUDSDK_CORE_LOG_HTTP would log both, and stays unset).
# Measured on 2026-12-06 with a checksum-verified fresh 594.0.0 archive and the CI flags below,
# with no installation properties or snapshot override, through a TLS stand-in for dl.google.com:443.
# For a 404 it made four requests, each logged as
# `DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 404 40`,
# and exited 1, so the outer retry stops there. For a 504 it made one request, logged `... 504 40`,
# and exited 1, so the outer retry goes on. Neither capture holds the body marker or credentials
# (.github/scripts/testdata/permanent-answers/gcloud-install-*).
ARG GCLOUD_VERSION
ARG GCLOUD_SHA256
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^DEBUG: https://dl\.google\.com:443 "GET /dl/cloudsdk/channels/rapid/components-2\.json HTTP/1\.1" (401|403|404|410) [0-9]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    t=/tmp/gcloud; mkdir -p "$t"; export CLOUDSDK_CONFIG="$t/config"; \
    u="https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-${GCLOUD_VERSION}-linux-x86_64.tar.gz"; \
    retry 300 "google cloud sdk download from $u" curl -fsSLo "$t/sdk.tar.gz" "$u"; \
    printf '%s  %s\n' "$GCLOUD_SHA256" "$t/sdk.tar.gz" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/sdk.tar.gz" -C /opt --no-same-owner; \
    retry 120 "google cloud sdk install.sh" env CLOUDSDK_CORE_VERBOSITY=debug /opt/google-cloud-sdk/install.sh --quiet --usage-reporting false --path-update false --command-completion false; \
    /opt/google-cloud-sdk/bin/gcloud config set --installation component_manager/disable_update_check true; \
    /opt/google-cloud-sdk/bin/gcloud config set --installation core/custom_ca_certs_file /etc/ssl/certs/ca-certificates.crt; \
    sdkpython=/opt/google-cloud-sdk/platform/bundledpythonunix/bin/python3; \
    "$sdkpython" -m compileall -q -j0 -x '/python2/|/lib/third_party/yaml/|/third_party/gflags/|/generated_clients/' \
      /opt/google-cloud-sdk/lib /opt/google-cloud-sdk/platform/bq; \
    "$sdkpython" -m compileall -q -j0 /opt/google-cloud-sdk/lib/googlecloudsdk/generated_clients/apis/compute/v1; \
    rm -rf /opt/google-cloud-sdk/.install/.backup "$t"; \
    ln -s /opt/google-cloud-sdk/bin/gcloud /opt/google-cloud-sdk/bin/bq /out/bin/; \
    cp /opt/google-cloud-sdk/LICENSE /out/licenses/google-cloud-sdk-LICENSE; \
    cp /opt/google-cloud-sdk/platform/bundledpythonunix/lib/python3.*/LICENSE.txt /out/licenses/google-cloud-sdk-python-LICENSE.txt
# azure-cli, in a RUN of its own after the SDK's. Its tree is self-contained, as /opt/node, /opt/go
# and /opt/aws-cli are: a virtual environment, /opt/azure-cli/env, on the CPython uv installs under
# /opt/azure-cli/python (ARG AZURE_CLI_PYTHON_VERSION), rather than on Debian's /usr/bin/python3,
# because LINUX's worker-lean and linux-host images are Ubuntu, and a venv on this stage's python3
# would not run there when they copy /opt/azure-cli whole. The install takes wheels alone from the
# hashed lock,
# packages/daemon/docker/azure-cli/requirements.txt, with --require-hashes and --no-deps, so every
# byte it installs is one the lock names and nothing the lock leaves out comes in (requirements.in
# beside it holds azure-cli's pin and the command that writes the lock). --compile-bytecode, because
# /opt is read-only in a pod and Python could not write the bytecode at run time: measured with uv
# 0.13.5 in an INFRA issue pod on 2026-11-18, it cut an `az rest` call from about 2.0 s of CPU to
# 1.0 s. The lock is 150 distributions; the environment is 657 MB, 305 MB of it bytecode, and the
# Python 98 MB. uv writes `.lock` (mode 0666), `.temp` and `.gitignore` into its install directory,
# which the RUN deletes, and a cpython-3.13-linux-x86_64-gnu link beside the versioned tree, which
# stays; the environment's python links to the versioned tree, and the wheel's `az` entry script
# gets the absolute shebang #!/opt/azure-cli/env/bin/python, so the tree runs at /opt/azure-cli and
# nowhere else. `chmod -R a+rX,go-w` leaves it readable by the runtime user and writable by root
# alone. /usr/local/bin/az, through /out/bin, is a link to /opt/azure-cli/bin/az,
# packages/daemon/docker/azure-cli/az: the wrapper that sets azure-cli's CA-bundle and telemetry
# defaults, and says why they are set there. The wrapper is copied after the install, by a COPY
# that makes it root's and mode 0755 itself, so an edit of it rebuilds that one layer and
# reinstalls none of the 150 wheels. The LICENSE.txt of the wheel and the one of the CPython go to
# the notices stage, each read from the python3.<minor> directory the RUN derives from ARG
# AZURE_CLI_PYTHON_VERSION, so a bump of its minor reads the new directory.
# The two fetches of this RUN retry. `uv venv` downloads the CPython, 35,356,674 bytes from
# releases.astral.sh, falling back to github.com, so it takes this file's 120 s for a small archive
# (uv, kubectl and yq above): it came down and made the environment in 3.9 s cold in an issue pod
# (2 vCPU under gVisor, 2026-11-19), and through a proxy refusing every host it exited 2.
# `--clear` is what lets it run again: a second `uv venv` over an environment an earlier attempt
# made exits 2 (`A virtual environment already exists`) where --clear replaces it, and the first
# attempt meets no directory, so the flag changes nothing there. `uv pip install` reads pypi.org's
# index and downloads the lock's 150 wheels from files.pythonhosted.org (through that proxy it
# exited 2), then installs and compiles them in the same act, with no download to separate out, so
# the retry wraps the whole command, as it does the go stage's `go install`s: 300 s an attempt,
# about 2.4 times the 126.8 s it took cold in that pod. This whole RUN took 45.8 s in the
# worker-image build of cybermonklabs/legion#4377 (job 135176358267). The `rm`, the `chmod`, the
# link and the two copies are local and stay bare.
ARG AZURE_CLI_PYTHON_VERSION
RUN --mount=type=bind,source=packages/daemon/docker/azure-cli/requirements.txt,target=/tmp/azure-cli/requirements.txt \
    permanent='^  cause: (HTTP status client error \((401|403|404|410) [^)]*\) for url \(|Because [^ ]+ was not found in the package registry)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    py="python${AZURE_CLI_PYTHON_VERSION%.*}"; \
    scratch="$(mktemp -d)"; export HOME="$scratch" UV_CACHE_DIR="$scratch/uv-cache"; \
    retry 120 "cpython ${AZURE_CLI_PYTHON_VERSION} download" env UV_PYTHON_INSTALL_DIR=/opt/azure-cli/python \
      /out/bin/uv venv --clear --python "cpython-${AZURE_CLI_PYTHON_VERSION}-linux-x86_64-gnu" /opt/azure-cli/env; \
    retry 300 "azure-cli wheels" /out/bin/uv pip install --python /opt/azure-cli/env/bin/python --require-hashes \
      --only-binary :all: --no-deps --compile-bytecode --no-cache -r /tmp/azure-cli/requirements.txt; \
    rm -rf /opt/azure-cli/python/.lock /opt/azure-cli/python/.temp /opt/azure-cli/python/.gitignore "$scratch"; \
    chmod -R a+rX,go-w /opt/azure-cli; \
    ln -s /opt/azure-cli/bin/az /out/bin/az; \
    cp /opt/azure-cli/env/lib/"$py"/site-packages/azure_cli-*.dist-info/licenses/LICENSE.txt /out/licenses/azure-cli-LICENSE.txt; \
    cp /opt/azure-cli/python/cpython-"${AZURE_CLI_PYTHON_VERSION}"-linux-x86_64-gnu/lib/"$py"/LICENSE.txt /out/licenses/azure-cli-python-LICENSE.txt
COPY --chmod=0755 packages/daemon/docker/azure-cli/az /opt/azure-cli/bin/az
# agent-browser, in a RUN of its own after azure-cli's, so a bump of its pin rebuilds this layer and
# the wrapper's and no other of this stage. It fetches the release's linux-x64 binary and the
# registry tarball of the npm package agent-browser, and checks them against AGENT_BROWSER_SHA256
# and AGENT_BROWSER_PACKAGE_SHA512 (the ARG block says where each comes from) before it installs
# either. /opt/agent-browser takes that package's own bin/<binary> layout: the binary at
# bin/agent-browser-linux-x64, and the package's skill-data/ and skills/ beside bin/, in the
# directory the binary reads them from, its own directory's parent (find_package_root,
# cli/src/skills.rs of the pinned release), with the package's LICENSE. The rest of the package,
# its bin/agent-browser.js launcher and the scripts that launcher and npm's install run, stays
# out: the image runs the binary itself. The RUN fails unless the core guide, the skill
# `agent-browser skills get core` prints, is there. /usr/local/bin/agent-browser, through
# /out/bin, is a link to /opt/agent-browser/bin/agent-browser,
# packages/daemon/docker/agent-browser/agent-browser: the wrapper that sets the system-CA
# default, documents its scope and caller opt-outs, and changes no browser argument.
# It is copied after the install, root's and mode 0755, as az's is. The two axe-core
# license files the package ships go to the notices stage.
ARG AGENT_BROWSER_VERSION
ARG AGENT_BROWSER_SHA256
ARG AGENT_BROWSER_PACKAGE_SHA512
RUN set -eu; \
    t=/tmp/agent-browser; mkdir -p "$t" /opt/agent-browser/bin; \
    curl --retry 1 --retry-all-errors -fsSLo "$t/agent-browser" \
      "https://github.com/vercel-labs/agent-browser/releases/download/v${AGENT_BROWSER_VERSION}/agent-browser-linux-x64"; \
    curl --retry 1 --retry-all-errors -fsSLo "$t/package.tgz" \
      "https://registry.npmjs.org/agent-browser/-/agent-browser-${AGENT_BROWSER_VERSION}.tgz"; \
    printf '%s  %s\n' "$AGENT_BROWSER_SHA256" "$t/agent-browser" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    printf '%s  %s\n' "$AGENT_BROWSER_PACKAGE_SHA512" "$t/package.tgz" > "$t/SHA512SUMS"; \
    sha512sum --check --strict "$t/SHA512SUMS"; \
    a11y=package/cli/src/native/a11y; \
    tar -xzf "$t/package.tgz" -C "$t" --no-same-owner package/LICENSE package/skill-data package/skills \
      "$a11y/LICENSE-axe-core.txt" "$a11y/LICENSE-axe-core-THIRD-PARTY.txt"; \
    install -m 0755 "$t/agent-browser" /opt/agent-browser/bin/agent-browser-linux-x64; \
    mv "$t/package/LICENSE" "$t/package/skill-data" "$t/package/skills" /opt/agent-browser/; \
    test -s /opt/agent-browser/skill-data/core/SKILL.md; \
    chmod -R a+rX,go-w /opt/agent-browser; \
    ln -s /opt/agent-browser/bin/agent-browser /out/bin/agent-browser; \
    cp "$t/$a11y/LICENSE-axe-core.txt" /out/licenses/agent-browser-LICENSE-axe-core.txt; \
    cp "$t/$a11y/LICENSE-axe-core-THIRD-PARTY.txt" /out/licenses/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt; \
    rm -rf "$t"
COPY --chmod=0755 packages/daemon/docker/agent-browser/agent-browser /opt/agent-browser/bin/agent-browser
#
# The browser launcher and its pin, not a browser. Nothing in this stage fetches Chrome.
# A pin bump changes this small layer alone; the runtime's version probes read the pin without
# downloading or loading Chrome. The launcher's first real launch installs the verified archive
# into the pod's shared cache (packages/daemon/docker/chromium/chromium).
ARG CHROMIUM_VERSION
ARG CHROMIUM_SHA256
RUN mkdir -p /opt/chromium-launcher/bin \
    && printf 'CHROMIUM_VERSION=%s\nCHROMIUM_SHA256=%s\n' "$CHROMIUM_VERSION" "$CHROMIUM_SHA256" > /opt/chromium-launcher/pin \
    && chmod 0444 /opt/chromium-launcher/pin \
    && ln -s /opt/chromium-launcher/bin/chromium /out/bin/chromium
COPY --chmod=0755 packages/daemon/docker/chromium/chromium packages/daemon/docker/chromium/chromium-install /opt/chromium-launcher/bin/

# ------------------------------------------------------------------------------------------------
# textsearch-build: build against trixie-pgdg like the runtime server. A separate stage keeps
# the headers, build tools and source out of runtime-base and its Debian package notices.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS textsearch-build
ARG PGDG_KEY_SHA256
# timescale/pg_textsearch v1.5.1: the commit its annotated tag points to, and the default_version
# production's Cloud SQL offers.
# .github/docker/browser.Dockerfile and .github/pgvector-textsearch/pgvector-textsearch.Dockerfile
# hold this commit as a literal. Update all three together when the version changes.
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e
# Check the key and keep non-PostgreSQL packages on Debian, as in runtime-base below.
# postgresql-server-dev-18 needs libpq-dev >= 18, which only PGDG provides in this stage.
# Index reads, package sets and the signing key use runtime-base's 120 s, 300 s and 60 s bounds.
# The checksum remains outside the retry, before any index signed by that key is read.
# hadolint ignore=DL3008
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && install -d -m 0755 /etc/apt/keyrings \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 ca-certificates curl \
    && retry 60 "pgdg key" curl -fsSL -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && printf '%s  %s\n' "$PGDG_KEY_SHA256" /etc/apt/keyrings/pgdg.asc > /tmp/pgdg-key.sha256 \
    && sha256sum --check --strict /tmp/pgdg-key.sha256 \
    && rm -f /tmp/pgdg-key.sha256 \
    && echo 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list \
    && printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
      'Package: postgresql* libpq5 libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 build-essential postgresql-server-dev-18 git \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /src/pg_textsearch
# v1.5.1. Fetch the commit, not a movable tag, and skip PGXS's LLVM bitcode.
# The pinned shallow fetch produced a 2364 KiB pack in 0.75 s in a gVisor pod.
# Each attempt gets 60 s. Checkout and compilation stay outside the retry.
RUN permanent='^fatal: repository [^ ]+ not found$|^fatal: unable to access [^ ]+: The requested URL returned error: (401|403|404|410)$|^fatal: (Authentication failed for|could not read (Username|Password) for) |^fatal: remote error: upload-pack: not our ref [0-9a-f]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && git init \
    && retry 60 "pg_textsearch source" git fetch --depth 1 https://github.com/timescale/pg_textsearch.git "$PG_TEXTSEARCH_COMMIT" \
    && git checkout --detach FETCH_HEAD \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install DESTDIR=/install

# ------------------------------------------------------------------------------------------------
# tar: GNU tar for the runtime stage's /usr/bin/tar, built statically on musl from Ubuntu's tar
# source package (ARG TAR_VERSION; the note above the ARGs says where its pins come from and how
# they move). trixie's tar, 1.35+dfsg-3.1, follows a link that one archive extracted and writes
# outside the extraction folder when a second archive is extracted into it (CVE-2025-45582), and
# carries no fix for it. Ubuntu's fix opens each folder of a member's path with
# openat2(RESOLVE_BENEATH). Built on a C library that has an openat2 wrapper, as Ubuntu's own build
# on glibc 2.43 is, that tar calls the wrapper, and so fails every extraction of a nested member
# where openat2 answers ENOSYS, as a gVisor without openat2 does. musl has no wrapper, so this
# build compiles gnulib's openat2, whose fallback does the walk itself when the call answers
# ENOSYS, and ac_cv_func_openat2=no keeps it so whatever a later musl holds: the build checks
# config.h and the binary's symbols, not the setting alone. A patch of this repository makes
# gnulib's openat2 retry the kernel's EAGAIN (at most 16 calls in all) when a concurrent rename
# or mount anywhere on the system races a lookup of ".." under RESOLVE_BENEATH or RESOLVE_IN_ROOT,
# so an unrelated rename does not fail an extraction. One static binary also runs on any C
# library, so an image of another base can copy it from this image's digest. What the static build
# lacks against Debian's tar: SELinux contexts (`--selinux` says "SELinux support is not
# available", and no caller in this repository passes it), message catalogues (--disable-nls;
# trixie-slim holds no tar catalogue either), and name lookups through an NSS module other than
# files (the image's nsswitch.conf names files alone for passwd and group). ACLs and xattrs stay.
# As root, the stage installs Alpine's toolchain. The packages carry no version pin, as the go-base
# stage's git carries none (DL3018): Alpine's repository serves only its branch's current version,
# the base image's digest is the pin, and the next RUN prints `apk info -v`, the versions this build
# ran with. lzip and zstd are there so that the suite's compress tests of those two programs run,
# and acl and attr (setfacl, setfattr) so that its ACL and user-xattr tests do. The same RUN makes
# the user 1000, who runs the rest of the stage, since GNU tar's suite refuses root, as debian/rules
# says, and /out, which that user owns. The next RUN writes to /out/licenses the licence texts of
# the two libraries the binary links statically, each named with the version apk prints, for the
# notices stage: libacl's COPYING.LGPL from Alpine's acl-doc, and musl's COPYRIGHT from musl's own
# release of that version, since Alpine's musl ships none.
# Every curl attempt gives up after 15 seconds on a host that accepts no connection or finishes no
# TLS handshake, and after 60 on one that stalls. curl makes that one attempt alone, with no
# --retry of its own: each address's attempts are the file's canonical loop, so one mechanism
# retries each download, and fetch() tries the next address once the loop gives an address up,
# at its fifth failed attempt or at the first answer no retry changes (a 401, 403, 404 or 410).
# A file's three addresses take at most 3 x (5 x (65 + 5) + 150) = 1500 s where each keeps
# failing, within the 4675 s ladder of the go stage's `go mod download` that sizes
# worker-image.yaml's build step; the stage's three files, 4500 s, pass that step's 29 minutes,
# whose limit then stops the build, as it stops any sustained outage
# (.github/ci-budgets.md#the-budgets-note).
# The build RUN binds only apply-patches.sh and the patches, so the tar checks stay out of its
# cache key. The suite writes about 10 GiB (sparse05 alone more than 8 GiB), so /tmp/tar-build
# must not stay in a layer.
# Configure uses the options and flags from debian/rules and each hardening flag Ubuntu 26.04's
# dpkg-buildflags enables on amd64, at Ubuntu's fortify level 3 (through fortify-headers).
# Omit a flag only if the toolchain rejects it. debian/rules' future=+lfs adds no flag on amd64,
# where 64-bit off_t is built in. The build uses -static-pie for PIE and also adds
# -Wl,-z,now, dpkg's bindnow feature, which Ubuntu does not enable by default. The other
# dpkg-buildflags defaults (-g, LTO, frame pointers, -ffile-prefix-map, -Wdate-time,
# -Wl,-Bsymbolic-functions and -Werror=implicit-function-declaration) are not hardening features
# and are not taken. Configure also takes --disable-nls and ac_cv_func_openat2=no.
# /out/tar.sha256 names /usr/bin/tar, so `sha256sum --check` in the runtime gate checks the
# image's own file. autoreconf, configure, make and the suite write their output to files;
# the RUN prints only the last lines of a failed step and the failed tests' part of
# tests/testsuite.log, so the log holds the series with each header, the flags, the suite's
# result and every check.
# The stage runs tar-stress.sh on the binary it built: extrac31's two-archive case 2000 times while
# 2 processes rename files, on the builder's kernel, which must answer openat2 (as for
# tar-check.sh's kernel run). It fails the build on any "Resource temporarily unavailable", any
# member not refused, or a change to the victim folder, and exits 3 if openat2 does not answer, or
# if every run passed but no rename ran or a renamer stopped early or wrote no count. The number of
# runs is the one at which the worker image's tar before patch 0004-openat2-eagain-retry.patch
# showed the race: in the stage's Alpine image on a GitHub-hosted runner, it printed "Resource
# temporarily unavailable" 55 times in 2000 runs with 2 renamers, in about 9 seconds.
# A file a RUN binds is in the cache key of that RUN and the layers after it in its stage, not
# of any layer before it. A change to openat2-enosys.c, tar-check.sh or tar-stress.sh leaves the
# build's key unchanged. Because this stage never binds tar-options.sh, a change to that script
# leaves every key of this stage unchanged. A builder that keeps this stage's layers reuses them.
# worker-image.yaml's cache uses mode=min, which exports only the final image's layers, so any
# CI step that needs this stage's /out and reruns (the tar-control RUN, the runtime stage's tar
# gate or its COPY of /out/tar) rebuilds this whole stage, its test suite included.
# The stage's three fetching RUNs retry on the file's canonical loop, five attempts, the fifth
# starting 150 s after the first; the base's busybox carries the `timeout` the loop runs, its `-k`
# too. The `apk add` takes 420 s an attempt, as go-base's does and for its reason: under
# `--no-cache` each attempt reads Alpine's index again and then fetches the packages. Each of the
# three downloads, musl's release and Ubuntu's two source files, tries its addresses in turn,
# each through the loop at 65 s an attempt, curl's own 60-second --max-time and 5 s more, and the
# bytes are checked against their pinned digests after it, whichever address served them.
# ghcr.io/cybermonklabs/legion/ci, the copy of alpine:3.24.4 (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS tar
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 420 "apk add" apk add --no-cache acl acl-dev acl-doc acl-static attr autoconf automake \
      binutils bison build-base ca-certificates coreutils curl diffutils file findutils fortify-headers \
      gettext-dev linux-headers lzip patch xz zstd \
    && adduser -D -u 1000 builder \
    && install -d -m 0755 -o 1000 -g 1000 /out /out/licenses /src
ARG MUSL_VERSION
ARG MUSL_SHA256
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    apk info -v > /tmp/apk-info; \
    echo "tar: the builder's packages (apk info -v):"; sed 's/^/    /' /tmp/apk-info; \
    musl="$(sed -n 's/^musl-dev-\([0-9][^ ]*\)$/\1/p' /tmp/apk-info)"; \
    acl="$(sed -n 's/^acl-static-\([0-9][^ ]*\)$/\1/p' /tmp/apk-info)"; \
    : "${musl:?apk info -v prints no musl-dev line}"; : "${acl:?apk info -v prints no acl-static line}"; \
    [ "${musl%-r*}" = "$MUSL_VERSION" ] || { echo "tar: Alpine's musl-dev upstream version is ${musl%-r*}, but ARG MUSL_VERSION pins $MUSL_VERSION" >&2; exit 1; }; \
    branch="$(cut -d. -f1-2 /etc/alpine-release)"; \
    bad() { echo "tar: the first two fields of /etc/alpine-release are '$branch', which is no <digits>.<digits> Alpine branch, so no address is fetched" >&2; exit 1; }; \
    case "$branch" in [0-9]*.[0-9]*) ;; *) bad ;; esac; \
    case "$branch" in *[!0-9.]*) bad ;; esac; \
    scratch="$(mktemp -d)"; \
    fetch() { \
      dest=$1; name=$2; shift 2; \
      for url in "$@"; do \
        rc=0; retry 65 "$name from $url" curl -fsSL --connect-timeout 15 --max-time 60 -o "$dest" "$url" || rc=$?; \
        if [ "$rc" -eq 0 ]; then echo "tar: $name from $url"; return 0; fi; \
        rm -f "$dest"; echo "tar: $name did not download from $url (exit $rc)" >&2; \
      done; \
      return 1; \
    }; \
    fetch "$scratch/musl.tar.gz" "musl-${MUSL_VERSION}.tar.gz" \
      "https://distfiles.alpinelinux.org/distfiles/edge/musl-${MUSL_VERSION}.tar.gz" \
      "https://distfiles.alpinelinux.org/distfiles/v${branch}/musl-${MUSL_VERSION}.tar.gz" \
      "https://musl.libc.org/releases/musl-${MUSL_VERSION}.tar.gz" \
      || { echo "tar: musl's release did not download from any of its addresses" >&2; exit 1; }; \
    printf '%s  %s\n' "$MUSL_SHA256" "$scratch/musl.tar.gz" > "$scratch/SHA256SUMS"; \
    sha256sum --check --strict "$scratch/SHA256SUMS"; \
    tar -xzf "$scratch/musl.tar.gz" -C "$scratch" "musl-${MUSL_VERSION}/COPYRIGHT"; \
    cp "$scratch/musl-${MUSL_VERSION}/COPYRIGHT" "/out/licenses/musl-${musl}-COPYRIGHT"; \
    cp /usr/share/doc/acl/COPYING.LGPL "/out/licenses/libacl-${acl}-COPYING.LGPL"; \
    rm -rf "$scratch" /tmp/apk-info; \
    for file in /out/licenses/*; do test -s "$file"; echo "tar: $file, $(wc -c < "$file") bytes"; done
USER 1000:1000
ARG TAR_VERSION
ARG TAR_ORIG_SHA256
ARG TAR_DEBIAN_SHA256
ARG UBUNTU_SNAPSHOT
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    bad() { echo "tar: ARG TAR_VERSION is '$TAR_VERSION', which is no <upstream>-<revision> version of [A-Za-z0-9.+~-] without an epoch, so no address is fetched" >&2; exit 1; }; \
    case "$TAR_VERSION" in [0-9]*-*) ;; *) bad ;; esac; \
    case "$TAR_VERSION" in *[!A-Za-z0-9.+~-]* | *-) bad ;; esac; \
    case "$UBUNTU_SNAPSHOT" in \
      [0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z) ;; \
      *) echo "tar: ARG UBUNTU_SNAPSHOT is '$UBUNTU_SNAPSHOT', which is no Snapshot ID of 8 digits, T, 6 digits and Z, so no address is fetched" >&2; exit 1 ;; \
    esac; \
    orig="tar_${TAR_VERSION%-*}.orig.tar.xz"; debian="tar_${TAR_VERSION}.debian.tar.xz"; \
    fetch() { \
      dest=$1; name=$2; shift 2; \
      for url in "$@"; do \
        rc=0; retry 65 "$name from $url" curl -fsSL --connect-timeout 15 --max-time 60 -o "$dest" "$url" || rc=$?; \
        if [ "$rc" -eq 0 ]; then echo "tar: $name from $url"; return 0; fi; \
        rm -f "$dest"; echo "tar: $name did not download from $url (exit $rc)" >&2; \
      done; \
      return 1; \
    }; \
    for file in "$orig" "$debian"; do \
      fetch "/src/$file" "$file" \
        "https://archive.ubuntu.com/ubuntu/pool/main/t/tar/${file}" \
        "https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}/pool/main/t/tar/${file}" \
        "https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/${TAR_VERSION}/${file}" \
        || { echo "tar: $file did not download from any of its addresses" >&2; exit 1; }; \
    done; \
    printf '%s  %s\n' "$TAR_ORIG_SHA256" "/src/$orig" "$TAR_DEBIAN_SHA256" "/src/$debian" > /src/SHA256SUMS; \
    sha256sum --check --strict /src/SHA256SUMS
RUN --mount=type=bind,source=packages/daemon/docker/tar/apply-patches.sh,target=/tmp/tar/apply-patches.sh \
    --mount=type=bind,source=packages/daemon/docker/tar/patches,target=/tmp/tar/patches \
    set -eu; \
    work=/tmp/tar-build; logs="$work/logs"; mkdir -p "$work/source" "$logs"; \
    failed() { echo "tar: $1 failed; the last 100 lines of its output:" >&2; tail -n 100 "$logs/$2" >&2; exit 1; }; \
    xz -dc "/src/tar_${TAR_VERSION%-*}.orig.tar.xz" > "$work/orig.tar"; \
    xz -dc "/src/tar_${TAR_VERSION}.debian.tar.xz" > "$work/debian.tar"; \
    tar -xf "$work/orig.tar" -C "$work/source"; \
    set -- "$work"/source/*; \
    [ "$#" -eq 1 ] || { echo "tar: the upstream tarball holds $# top-level entries, not one folder" >&2; exit 1; }; \
    src=$1; \
    tar -xf "$work/debian.tar" -C "$src"; \
    changelog="$(sed -n 1p "$src/debian/changelog")"; echo "tar: debian/changelog: $changelog"; \
    case "$changelog" in "tar ($TAR_VERSION) "*) ;; *) echo "tar: the first line of debian/changelog does not name ARG TAR_VERSION, $TAR_VERSION" >&2; exit 1 ;; esac; \
    sh /tmp/tar/apply-patches.sh "$src" /tmp/tar/patches; \
    env -C "$src" AUTOPOINT=true autoreconf -f -i > "$logs/autoreconf" 2>&1 || failed 'autoreconf -f -i' autoreconf; \
    cflags='-O2 -Wall -Wno-analyzer-null-argument -fstack-protector-strong -fstack-clash-protection -Wformat -Werror=format-security -fcf-protection'; \
    cppflags='-D_FORTIFY_SOURCE=3'; ldflags='-static-pie -Wl,-z,relro -Wl,-z,now'; \
    echo "tar: configure with CFLAGS='$cflags' CPPFLAGS='$cppflags' LDFLAGS='$ldflags'"; \
    echo "tar: the flags of debian/rules: DEB_CFLAGS_MAINT_APPEND -Wall -Wno-analyzer-null-argument;" \
      "DEB_BUILD_MAINT_OPTIONS future=+lfs, which adds no flag on a 64-bit architecture (dpkg's lfs is built in there)." \
      "The hardening features Ubuntu 26.04's dpkg-buildflags enables on amd64: stackprotectorstrong -fstack-protector-strong," \
      "stackclash -fstack-clash-protection, fortify -D_FORTIFY_SOURCE=3 (Ubuntu's level), format -Wformat -Werror=format-security," \
      "relro -Wl,-z,relro, branch -fcf-protection, pie (built into the compiler; here -static-pie)." \
      "-Wl,-z,now is dpkg's bindnow feature, which Ubuntu does not enable by default, added beyond them."; \
    env -C "$src" ./configure --prefix=/usr RSH=/usr/bin/rsh --libexecdir=/usr/sbin --enable-backup-scripts \
      --with-lzma=xz --disable-silent-rules --disable-nls ac_cv_func_openat2=no \
      CFLAGS="$cflags" CPPFLAGS="$cppflags" LDFLAGS="$ldflags" > "$logs/configure" 2>&1 || failed configure configure; \
    grep -E 'HAVE_OPENAT2|USE_ACL|HAVE_SYS_XATTR_H|ENABLE_NLS' "$src/config.h" || true; \
    grep -qxF '/* #undef HAVE_OPENAT2 */' "$src/config.h" || { echo "tar: config.h defines HAVE_OPENAT2, so tar would call the C library's openat2 and not gnulib's" >&2; exit 1; }; \
    make -C "$src" -j"$(nproc)" > "$logs/make" 2>&1 || failed make make; \
    nm "$src/src/tar" > "$logs/nm"; \
    grep -E ' T openat2$' "$logs/nm" || { echo "tar: nm src/tar lists no ' T openat2', so gnulib's openat2 is not in the binary" >&2; exit 1; }; \
    echo "tar: the suite, as $(id -un) with $(nproc) jobs"; df -h /; \
    if make -C "$src" check TESTSUITEFLAGS=-j"$(nproc)" > "$logs/check" 2>&1; then check=0; else check=$?; fi; \
    df -h /; \
    grep -E '^(ERROR|[0-9]+ tests|All [0-9]+|[0-9]+ failed)' "$logs/check" || true; \
    grep -E ': skipped \(' "$src/tests/testsuite.log" || true; \
    if [ "$check" -ne 0 ]; then \
      echo "tar: make check exited $check; the last 100 lines of its output:" >&2; tail -n 100 "$logs/check" >&2; \
      if [ -f "$src/tests/testsuite.log" ]; then \
        sed -n '/^## Summary of the failures\. ##$/,$p' "$src/tests/testsuite.log" > "$logs/failures"; \
        echo "tar: the failed tests' part of tests/testsuite.log:" >&2; head -n 3000 "$logs/failures" >&2; \
      fi; \
      exit 1; \
    fi; \
    strip -o /out/tar "$src/src/tar"; \
    info="$(file /out/tar)"; echo "$info"; \
    case "$info" in *"statically linked"* | *"static-pie linked"*) ;; *) echo "tar: file does not call /out/tar a static binary" >&2; exit 1 ;; esac; \
    digest="$(sha256sum /out/tar)"; printf '%s  /usr/bin/tar\n' "${digest%% *}" > /out/tar.sha256; \
    echo "tar: /out/tar.sha256: $(cat /out/tar.sha256)"; \
    cp "$src/COPYING" "/out/licenses/tar-${TAR_VERSION}-COPYING"; test -s "/out/licenses/tar-${TAR_VERSION}-COPYING"; \
    rm -rf "$work"
RUN --mount=type=bind,source=packages/daemon/docker/tar/openat2-enosys.c,target=/tmp/tar/openat2-enosys.c \
    gcc -static -O2 -Wall -Wextra -Werror -o /out/openat2-enosys /tmp/tar/openat2-enosys.c
RUN --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-stress.sh,target=/tmp/tar/tar-stress.sh \
    set -eu; \
    export OPENAT2_ENOSYS=/out/openat2-enosys; \
    sh /tmp/tar/tar-check.sh --imports /out/tar; \
    sh /tmp/tar/tar-check.sh /out/tar kernel tar-stage-kernel; \
    sh /tmp/tar/tar-stress.sh /out/tar 2000 2 tar-stage-stress; \
    /out/openat2-enosys run sh /tmp/tar/tar-check.sh /out/tar enosys tar-stage-enosys

# ------------------------------------------------------------------------------------------------
# runtime-base: debian:trixie-slim for its git (2.47; jj 0.46's git backend needs >= 2.42 — bookworm
# and bookworm-backports stop at 2.39.5). The dynamically linked binaries copied in below were built
# or fetched on bookworm; trixie's newer glibc runs them, and the probe RUN below proves it.
# No later layer may install a package: the image's Debian packages are the base's own and those this
# stage's one apt RUN adds, and the debian-packages stage lists them from this stage's dpkg database,
# so a package installed in a later layer would be missing from the notices file. ENV, USER and
# WORKDIR belong in the final stage, not here:
# TestImageEnvIsWhatTheWorkerImageSets (packages/daemon/internal/runtime/sandbox/operatorpod_test.go)
# reads the last stage's ENV only.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS runtime-base
# git: jj's git backend and the workers' own git use. ca-certificates: GitHub, Dispatch, model APIs.
# python3, curl, wget, jq, openssh-client (for ssh-keygen), util-linux (for flock and setsid),
# postgresql-client-18 (for psql), redis-tools (for redis-cli), sqlite3, netcat-openbsd (for nc) and
# bind9-dnsutils (for dig): what the capability check's eval-python and toolchain rows look for
# (packages/daemon/internal/capabilities/image.go) — the last five join flock in the toolchain row —
# trixie's since the suite is the apt pin (the note above the ARGs).
# The browser libraries are installed directly, not through Debian's chromium package: no stage
# may contain a browser binary, even in a lower image layer. The list is deb.deps in the pinned
# Chrome for Testing 158.0.8127.107 archive, read 2026-12-07: libcurl4t64 satisfies its curl alternative,
# libgtk-4-1 its GTK alternative, and trixie's t64 packages supply the renamed libraries.
# Recommends stay out; fonts-liberation and xdg-utils are explicit entries of deb.deps.
# Oh My Pi keeps its --no-sandbox --disable-setuid-sandbox launch; the chromium launcher adds no
# flags. The browser capability runs only the launcher's --version, not Chrome's dynamic loader.
# jq and ssh-keygen are real binaries, not the harness's: the
# harness bash's jq builtin reaches only the bash tool, while a worker's subprocesses (`bun test`, a
# script, a subagent's shell) need /usr/bin/jq. openssh-client is the one apt route to ssh-keygen and
# also brings ssh, scp, sftp, ssh-agent and ssh-add, which reach no host that curl, wget, git, python3
# and socat on this line could not already reach (git's ssh transport is what they make runnable; a
# pod's git speaks https with its role's App token through gh): what a pod may reach is set by the
# capability table's withheld `network` row
# (packages/daemon/internal/capabilities/capabilities.go: the pod is the
# boundary, except a workload a role starts where its deployment's cluster admits it and the
# Service fronting it, docs/kubernetes.md "Running a workload in the cluster from a role"), a
# declaration the report renders, not a network control this repository ships. The
# package's two set-id files lose their bits in the RUN below: /usr/lib/openssh/ssh-keysign, setuid
# root for host-based authentication, which nothing here uses, and /usr/bin/ssh-agent, setgid _ssh by
# its postinst. A pod would ignore both anyway (allowPrivilegeEscalation false and every capability
# dropped, packages/daemon/internal/runtime/sandbox/manifest.go), and the final step refuses an image
# where any file under /usr/lib/openssh or /usr/bin/ssh-agent carries one, so a rebuild of this layer
# (a new trixie-slim digest, a package update) cannot bring a bit back unnoticed.
# socat: a pipe that carries a connection over `kubectl exec` to a port the pod listens on at 127.0.0.1
# (a dev server an agent runs), which under gVisor `kubectl port-forward` cannot reach. python3 or
# bash's /dev/tcp over the same exec works too; a listener on 0.0.0.0 is also reachable on the pod IP
# inside the cluster, unless the deployment's NetworkPolicy denies that ingress.
# util-linux (flock): the install Legion renders for an installing launch serialises on the issue's
# shared bun install cache with /usr/bin/flock (installBlock,
# packages/daemon/internal/runtime/sandbox/plugins.go), so a pod whose image lacks it
# fails every installing launch. The entry buys nothing today — Debian's priority:required set
# already brings util-linux into the base — and buys a build failure instead of a fleet-wide launch
# failure the day a base drops it. Do not delete it as redundant.
# procps (pgrep, pkill, ps) and util-linux (setsid): the push step, /opt/legion/githooks/prepush-check,
# runs its work in a session of its own with setsid, reads that session's id with ps, and ends
# every process left in the session with pkill -s, waiting with pgrep -s between its SIGTERM and
# its SIGKILL, so no check outlives the step's bound. procps
# comes into the image today only as a dependency of other packages (ucf's, which postgresql-common
# needs, and dconf-service's), so it is named for util-linux's reason: a build failure, not a push
# step that leaves its processes behind, the day those dependencies change.
# The WebKit list, the four gstreamer1.0- packages and every lib package on the line but libc6-dev:
# the 56 packages Playwright's own `install-deps` names for WebKit on Debian 13 (its `debian13-x64`
# table in playwright-core/lib/coreBundle.js, at the Playwright version packages/dispatch locks,
# 1.64.1), every one in trixie's main (read against its Packages index on 2026-11-18), so a role
# runs the Dispatch browser suite's WebKit projects as the runtime user, which cannot run
# `install-deps`. All 56 are named, not only the ones the image lacked, so the line states WebKit's
# whole list and leans on no other package's dependencies. The `tools` group `install-deps` adds
# for every browser (xvfb and fonts) is left out: it holds no library WebKit links or loads, and
# Playwright's launch validation does not read it. The webkit-check stage fails the build when a
# Playwright bump needs a library this list lacks.
# postgresql-client-18 (psql): `bun run e2e`, the Dispatch browser suite this deployment's
# instructions require before a reader-facing Dispatch change merges, reaches psql through
# packages/dispatch/e2e/psql.ts, which seed.ts calls for every spec's database reset; and the local
# stack `bun run dispatch:local` (packages/dispatch/e2e/local-instance.ts) refuses to start without
# psql on PATH — so a role whose image lacks psql cannot run the suite its own change owes. The
# Debian psql is a Perl wrapper around the versioned client; perl-base is already in the image, so
# the wrapper resolves.
# postgresql-18 and postgresql-18-pgvector (the server and the vector extension): the pod's own test
# database, which /usr/local/bin/legion-testpg starts under LEGION_TESTPG_DIR
# (/var/run/legion/roles/testpg, the emptyDir the daemon mounts there, or a disk of its own where
# runtime.kubernetes.test_postgres_disk sizes one) and LEGION_TEST_PG_DSN names.
# Without a server in the image, a role that needs Postgres either unpacks debs onto the issue volume
# for twenty minutes or points its test at the deployment's sessions database, whose login drops
# databases on the instance the whole fleet's sessions live in. 18 is the major the deployment's
# databases and CI run (packages/daemon/internal/testpg/testdb/testdb.go), so both come from
# apt.postgresql.org: trixie serves 17 alone, and a cluster of another major is a different planner,
# a different catalog and a different dump format from the one a test meets everywhere else. The ARG
# note above says what is pinned there and why a version pin is not. The source list and the key go
# in the same RUN, since this stage's single apt RUN is the only one the image allows (the paragraph
# at the top of the stage says why): it installs ca-certificates and curl first, writes the key and
# the list, updates again and then installs the whole set. The client is postgresql-client-18, named
# by its major: the unversioned postgresql-client follows apt.postgresql.org's newest major, which
# became 19 on 2026-11-19, and pulled postgresql-client-19 beside the server's 18.
# legion-testpg puts vector and pg_textsearch in template1, so every database a test makes
# from it already has both extensions. The RUN below deletes the cluster
# `pg_createcluster` makes from the package's postinst (/var/lib/postgresql, /etc/postgresql): no pod
# runs it, since a pod's cluster is initdb's under LEGION_TESTPG_DIR, under the runtime user. The
# server programs stay off PATH — postgresql-common wraps the client programs alone — so
# legion-testpg names initdb, pg_ctl and postgres by path.
# redis-tools (redis-cli): no repository of the project speaks Redis today. It is carried anyway,
# at about a megabyte, because a second image roll costs more than a megabyte.
# sqlite3: a repository's own SQLite fixture or database has no other way to open from a shell, and
# Oh My Pi's own profile databases under ~/.omp/profiles/legion are SQLite too. A role's session is
# not one of them: it is results.jsonl, state.json and title under XDG_STATE_HOME, and the session
# store these pods otherwise use is Postgres.
# netcat-openbsd (nc): a reachability check otherwise has to be written as an inline Python loop.
# `nc` is not a file of the package: it ships /usr/bin/nc.openbsd, and the `nc` name comes from the
# alternatives system, whose script runs as root during this build — so the checks below ask for
# `nc`, never `nc.openbsd`.
# bind9-dnsutils (dig): a role whose connection to a service name fails cannot otherwise tell "the
# name does not resolve" from "the packets are dropped". The package is named rather than the
# virtual `dnsutils`, which trixie has no candidate for: apt resolves it to this single provider
# today, and a second provider the day one appears would fail the build on a name that was never
# the package.
# unzip: model-gateway/apply_test.sh of example-org/deployment calls `unzip`, and no package
# runner in the image reaches it. A role cannot install it in the pod either: its /usr/local/bin and
# /opt are read-only, and apt-get cannot take dpkg's lock.
# patch: GNU patch. packages/envoy/scripts/forced-order.sh applies its nats-server hooks with
# `patch --batch --forward --fuzz=0 --no-backup-if-mismatch`, and approve-check.sh makes its two
# control builds with `patch -s -p1`; each refuses to run when `command -v patch` finds nothing, and
# the base carries none. No package runner in the image reaches GNU patch, and a role cannot install
# it in the pod: its /usr/local/bin and /opt are read-only, and apt-get cannot take dpkg's lock. The
# final step holds it to /usr/bin/patch and the first line of its --version to GNU's.
# xz-utils, bzip2, pigz and zstd: a repository the workers work reads a tar member through
# `bzip2 -dc`, `xz --format=xz -dc` or `xz --format=lzma -dc` in its binary-scan tests, and in an
# issue pod without them 26 of those tests fail and 76 pass, while its CI passes them all. The same
# tests read a zstd member with `zstd -dc`, and in an issue pod without it 50 of their subtests fail
# with `No such file or directory: 'zstd'`. Its farm-shipping script stops with `no pigz` when
# `command -v pigz` finds nothing, and compresses and reads its tarball with pigz, so in a pod
# without pigz its 12 submit-label tests stop there. No package runner in the image reaches any of
# the four commands: pigz's PyPI package is a Python binding with no command, and npm has none;
# PyPI's `zstandard` is likewise a Python binding with no command. The image carries libzstd1, the
# library, but not the `zstd` command. A role cannot install them in the pod either: its
# /usr/local/bin and /opt are read-only, and apt-get cannot take dpkg's lock. busybox, below,
# installs no applet links, so it puts no `xz` or `bzip2` on PATH. xz-utils ships /usr/bin/xz and
# unxz; `lzma` and `unlzma` are not files of the package: its postinst installs them through the
# alternatives system (`update-alternatives --install /usr/bin/lzma lzma /usr/bin/xz 20 …`), which
# runs as root during this build, as nc's does. pigz ships pigz and unpigz. zstd ships /usr/bin/zstd
# with its unzstd and zstdcat links. The toolchain step prints each one's version.
# busybox: example-org/deployment's broker/ tests run scripts under `busybox sh`, and without it
# the suite fails with "busybox is not on PATH". trixie's package (busybox 1:1.37.0-6+b9, read
# 2026-11-18; the toolchain step prints its version) installs /usr/bin/busybox alone, with no applet
# links, so `wget` and `sh` stay GNU wget and dash. Its `wget` and `ssl_client` applets do no
# certificate validation (its own help says "TLS certificate validation not implemented"), so a
# busybox applet must never become the `wget` on PATH: a role's `wget` would then fetch over https
# with no certificate check, and the `wget` the capability check's `toolchain` row asks for
# (packages/daemon/internal/capabilities/image.go) is GNU wget. busybox stays out of that
# `toolchain` capability row: that
# row is the floor every deployment's image is held to, and LINUX's `worker-lean` image copies
# /usr/local/bin from this one, not /usr/bin.
# tmux: the skill-scenario rig's panes (packages/pi-legion/scripts/skill-scenarios/rig.sh) and the
# tmux runtime's tests (packages/daemon/internal/runtime/tmux, whose real-tmux tests skip where
# tmux is absent) need it, and without it in the image a role rebuilds it after every pod
# replacement. trixie's package is tmux 3.5a-3 (read 2026-11-18); the toolchain step prints its
# version.
# gcc and libc6-dev: the C compiler and the libc headers and startup files Go's cgo builds with. Go
# refuses -race without cgo, so these are what lets a role run the race detector — the
# `go test -race …` of CI's envoy-go-race lane — as `CGO_ENABLED=1 go test -race …`, with no CC or
# linker override; gcc joins go in the toolchain row. libc6-dev is named rather than left to gcc
# because it is only a Recommends of gcc-14, and Recommends stay out here as everywhere. cgo stays off
# by default all the same (the final stage's `ENV CGO_ENABLED=0` and the toolchain stage's go.env line
# say how).
# python3-yaml: Debian's PyYAML for the image's python3, so `python3 -c "import yaml"` answers in a
# pod. Six of this repository's own gates run python3 with `import yaml`:
# .github/scripts/check-action-pins.sh, check-bun-version.sh, check-ci-images.sh,
# check-image-trigger-paths.sh, check-release-credentials.sh, and check-workflow-files.sh through
# ci_workflow_rules.py. A Legion role runs those gates on its own change before it returns the
# work. apt is the one install route here. This stage's apt RUN is the only one the image allows
# (the paragraph at the top of the stage says why), and trixie marks its python3 externally
# managed (PEP 668), which refuses a pip install into it.
# /opt/legion and /opt/legion/bin are created here, root-owned, before any COPY into them: a COPY
# creates a missing parent with its own --chown, so a runtime-user copy into /opt/legion would
# otherwise leave the runtime user free to rename bin/ and plant its own `legion`. The final step
# refuses an image where either is not root's.
# /var/run/legion/{gh,private,state,agent-secrets} are the empty, root-owned mount points an issue
# pod's role-init binds each role's own directories back at (packages/daemon/internal/launcher,
# roleinit_linux.go): inside a role's namespaces the role is the runtime user, which can create
# nothing under the root-owned /var/run, so the image makes them. The controller's pod mounts its
# volumes over the same paths, as it always has. The final step refuses an image where any is not
# root's or is not empty.
# /etc/apt/preferences.d/pgdg holds apt.postgresql.org to the PostgreSQL packages. That suite
# rebuilds packages trixie also carries, and without a pin its versions would win on candidate
# order for anything the two archives share, so a server upgrade could quietly pull a different
# libssl or ca-certificates into the fleet's image. Everything from that origin is priority 100,
# below the 500 a Debian suite gets, and `postgresql*` and libpq5 are 600: the server, the client,
# postgresql-common and the pgvector extension come from pgdg, libpq5 with them because 18's client
# needs a newer one than trixie ships, and every other package stays Debian's.
# The RUN also deletes /etc/ssl/private/ssl-cert-snakeoil.key and its certificate. postgresql-common
# depends on ssl-cert, whose postinst generates that self-signed pair at install time; this image is
# public, so it must carry no private key, and nothing here serves TLS from one — the pod's cluster
# listens on loopback with ssl off. The `find … -xtype l -delete` clears the hash link the
# certificate left behind in the trust directory, which would otherwise dangle.
ARG PGDG_KEY_SHA256
# The four fetches of this RUN retry. The index reads take this file's 120 s; the first install is
# ca-certificates and curl, the 300 s package set; the key is 4 KB of armored text and takes 60 s;
# and the second install is this image's whole Debian set — PostgreSQL 18 with pgvector, gcc, the
# host libraries of Chrome for Testing and of WebKit and the rest — which is why it alone takes
# 600 s. With busybox, tmux and the WebKit list it was 442 MB of archives, 1662 MB installed, and
# this whole RUN took 168.5 s in the worker-image build of cybermonklabs/legion#2918 (job
# 135217448205), the second install about 150 s of it, so the bound is four times the attempt
# measured. The set then held Debian's chromium package, which it holds no more, so those figures
# are above what the set downloads now. Everything else here, the
# checksum of the key included, is local and stays bare. Both index reads carry this file's
# error-mode option.
# hadolint ignore=DL3008
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && install -d -m 0755 /etc/apt/keyrings \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 ca-certificates curl \
    && retry 60 "pgdg key" curl -fsSL -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && printf '%s  %s\n' "$PGDG_KEY_SHA256" /etc/apt/keyrings/pgdg.asc > /tmp/pgdg-key.sha256 \
    && sha256sum --check --strict /tmp/pgdg-key.sha256 \
    && rm -f /tmp/pgdg-key.sha256 \
    && echo 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list \
    && printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
      'Package: postgresql* libpq5' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg \
    && retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1 \
    && retry 600 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 bind9-dnsutils busybox bzip2 ca-certificates curl fonts-liberation gcc \
      git gstreamer1.0-libav gstreamer1.0-plugins-bad gstreamer1.0-plugins-base gstreamer1.0-plugins-good jq \
      libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libatomic1 libavif16 libc6-dev libcairo2 \
      libcups2t64 libcurl4t64 libdbus-1-3 libdrm2 libexpat1 \
      libegl1 libenchant-2-2 libepoxy0 libevdev2 libevent-2.1-7t64 libfontconfig1 libfreetype6 libgbm1 \
      libgdk-pixbuf-2.0-0 libgles2 libglib2.0-0t64 libglx0 libgstreamer-gl1.0-0 \
      libgstreamer-plugins-base1.0-0 libgstreamer1.0-0 libgtk-4-1 libgudev-1.0-0 libharfbuzz-icu0 \
      libharfbuzz0b libhyphen0 libicu76 libjpeg62-turbo liblcms2-2 libmanette-0.2-0 libnotify4 libnspr4 libnss3 libopengl0 \
      libopenjp2-7 libopus0 libpango-1.0-0 libpng16-16t64 libproxy1v5 libsecret-1-0 libsoup-3.0-0 libudev1 libvulkan1 \
      libwayland-client0 libwayland-egl1 libwayland-server0 libwebp7 libwebpdemux2 libwoff1 libx11-6 libxcb1 \
      libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxml2 libxrandr2 libxslt1.1 netcat-openbsd openssh-client patch pigz \
      postgresql-18 postgresql-18-pgvector postgresql-client-18 procps python3 python3-yaml redis-tools socat sqlite3 \
      tmux unzip util-linux wget xdg-utils xz-utils zstd \
    && rm -rf /var/lib/apt/lists/* /var/lib/postgresql /etc/postgresql \
      /etc/ssl/private/ssl-cert-snakeoil.key /etc/ssl/certs/ssl-cert-snakeoil.pem \
    && find /etc/ssl/certs -xtype l -delete \
    && chmod u-s /usr/lib/openssh/ssh-keysign \
    && chmod g-s /usr/bin/ssh-agent \
    && groupadd --gid 1000 legion \
    && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash legion \
    && install -d -m 0755 -o root -g root /opt/legion /opt/legion/bin /opt/legion/githooks \
    && install -d -m 0755 -o root -g root /var/run/legion /var/run/legion/gh /var/run/legion/private \
      /var/run/legion/state /var/run/legion/agent-secrets

# ------------------------------------------------------------------------------------------------
# debian-packages (build only): trixie's own dpkg-query over runtime-base's own database, one
# installed package per line. ${Package}, not ${binary:Package}, which prints name:amd64 for a
# Multi-Arch: same package, a name with no /usr/share/doc directory. dpkg-query writes to a file
# first so its failure fails the RUN (this RUN does not set pipefail); only `installed` rows are
# kept, and LC_ALL=C sort -u makes the order locale-independent. An empty list fails the build in
# the assemble script's own empty-file check.
FROM runtime-base AS debian-packages
RUN dpkg-query -W -f '${db:Status-Status} ${Package}\n' > /tmp/dpkg-packages \
    && sed -n 's/^installed //p' /tmp/dpkg-packages | LC_ALL=C sort -u > /debian-packages

# ------------------------------------------------------------------------------------------------
# notices: /out/THIRD_PARTY_NOTICES, the image's /usr/share/doc/legion/THIRD_PARTY_NOTICES — the
# license of every third-party piece the image ships. Its first section names the Debian packages,
# listed by the debian-packages stage from runtime-base's dpkg database, whose terms are in
# /usr/share/doc/<package>/copyright; the npm packages installed unmodified have their own
# license files beside them. The patched CodeGraph plugin keeps its MIT license at
# /opt/omp-plugins/node_modules/@bopstack/pi-codegraph/LICENSE; the patch is in
# /opt/omp-plugins/patches. What this checkout builds carries notices generated from what the build
# included (the go-notices stage's, the packed plugin's); a prebuilt tool carries the license files
# its distribution ships (Node's LICENSE, the AWS CLI's THIRD_PARTY_LICENSES, the Google Cloud SDK's
# LICENSE, the LICENSE.txt of the CPython it bundles, those of azure-cli's wheel and the CPython
# uv installs for it, and the LICENSE and two axe-core license files of agent-browser's npm
# package) and those its source repository holds at
# the pinned release, fetched here. jj, uv, mise and agent-browser link Rust crates whose license
# texts none of their releases ships, so their sections name the Cargo.lock that lists those
# crates (agent-browser's is cli/Cargo.lock). agent-browser also embeds axe-core, whose two license
# files the npm package ships from beside the copy it embeds (cli/src/native/a11y); React
# DevTools' installHook.js, which it vendors from facebook/react and whose section is the
# copyright and MIT license that head that file at the pinned release (the fetch RUN below keeps
# that head alone, and fails unless the head ends at the close of the file's first comment and
# names the MIT license); and a static build of its packages/dashboard web app, whose section
# names the pnpm-lock.yaml that lists the app's npm packages.
# Chrome is downloaded only by a running pod, never shipped in this image, so its archive's
# ABOUT and runtime chrome://credits page are not image third-party notices.
# gopls, which the gopls stage
# compiles, links Go modules the same way, and its section names the go.mod that lists them rather
# than a go-licenses report like `legion`'s, because go-licenses (go-third-party-notices.sh's
# v2.0.1, under Go 1.27.1) finds no license for one of them, github.com/segmentio/asm, and would fail
# the build. kubectl's section names the go.mod of the Kubernetes release its binary is built from,
# the same way. The k8s.io modules that go.mod replaces with ./staging/src, kubectl itself among them,
# are that release's own source, each with its license file under staging/src/k8s.io at the release's
# tag; the repository keeps the license text of every other module it links under LICENSES/vendor
# there. yq's, gh-stack's and bazelisk's sections name their own go.mod the same way. Bazel's names
# the lockfile of the Java libraries its release links (maven_install.json at its tag), its
# third_party tree, and the JDK license texts its binary carries. The language servers' own LICENSE files come
# from their installed trees in the toolchain stage; TypeScript's ThirdPartyNoticeText.txt and the
# typeshed LICENSE pyright bundles come with them. azure-cli's Python distributions carry their own
# license files in their *.dist-info directories under /opt/azure-cli/env, where a wheel ships one,
# and each one's METADATA there names its license; the section on them lists them, name and
# version, from the lock, packages/daemon/docker/azure-cli/requirements.txt. The libraries the
# Google Cloud SDK vendors under lib/third_party, platform/bq/third_party and
# platform/gsutil/third_party carry
# the license files its archive ships beside them, which for five of them in 594.0.0 is none (attr,
# cattr and pyparsing under lib/third_party, cachetools and pyglib under platform/bq/third_party,
# read 2026-11-18). /usr/bin/tar, which the tar stage builds from Ubuntu's tar source package, has
# three sections next after the Debian list: GNU tar's COPYING, after a paragraph that says where
# its source is (the source package at Launchpad, its two files by name and SHA-256, and the patches
# and this Dockerfile at the commit the image's org.opencontainers.image.revision label names);
# libacl's licence; and musl's, which also stands for /usr/local/bin/jj, the jj release's x86_64
# musl build, whose own sections name no musl. The tar stage's /out/licenses holds the three texts,
# each named with its version, which the assembly reads back out of the names. A missing or empty
# file fails the build. The fetches depend only on the pins they read, so they come first, in a
# layer a source change reuses; the assembly reads the other stages' outputs after them.
FROM tools AS notices
ARG BUN_VERSION
ARG MISE_VERSION
ARG JJ_TOOL
ARG GH_TOOL
ARG GH_STACK_TOOL
ARG UV_VERSION
ARG AWS_CLI_VERSION
ARG KUBECTL_VERSION
ARG YQ_VERSION
ARG AGENT_BROWSER_VERSION
ARG GO_VERSION
ARG GOPLS_VERSION
ARG BAZELISK_VERSION
ARG BAZEL_VERSION
COPY --from=plugin-deps /out/codegraph-node-version /in/codegraph-node-version
COPY packages/daemon/docker/language-servers/package.json /in/language-servers/package.json
COPY packages/daemon/docker/codegraph/package.json /in/codegraph/package.json
# The thirty-two reads below (twenty LICENSE/NOTICE fetches, twelve HEAD checks) are independent
# of each other and left sequential rather than backgrounded: this whole RUN is the cached layer
# the stage comment above describes (a source change, not a pin bump, reuses it, so it rebuilds
# rarely), and running unauthenticated GitHub raw-content requests in parallel risks tripping its
# secondary rate limit for a build-time saving that doesn't matter on a layer this cold.
# Each fetch() and head_check() call uses curl through the file's inline retry().
# For those calls, curl -f makes one request per attempt, without curl's own --retry.
# Five attempts use waits of 10, 20, 40 and 80 s; each is bounded by timeout at 70 s:
# curl's 60-second --max-time for a small LICENSE file or HEAD response, plus 10 s.
# timeout sends TERM there, and KILL five seconds later if TERM did not end curl.
# A 401, 403, 404 or 410 ends that ladder immediately. Other failures, including 5xx,
# 408, 429, a dropped connection or a timeout, are retried. curl -f writes no error
# body, and a failed fetch removes its partial file, so none reaches a notices file.
# The three direct Bazel HEAD checks below use curl's own short retry instead;
# they are outside this inline retry contract.
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    omp_pin="$(cat /omp-pin)"; omp_repo="${omp_pin#github:}"; omp_repo="${omp_repo%@*}"; \
    omp_tag="v${omp_pin##*@}"; \
    jj_repo="${JJ_TOOL#github:}"; jj_repo="${jj_repo%@*}"; jj_tag="v${JJ_TOOL##*@}"; \
    gh_tag="v${GH_TOOL#gh@}"; \
    stack_repo="${GH_STACK_TOOL#github:}"; stack_repo="${stack_repo%@*}"; stack_tag="v${GH_STACK_TOOL##*@}"; \
    codegraph_node_tag="$(cat /in/codegraph-node-version)"; \
    pin() { sed -n "s|^ *\"$2\": \"\([^\"]*\)\".*|\1|p" "/in/$1/package.json"; }; \
    typescript_version=$(pin language-servers typescript); tsls_version=$(pin language-servers typescript-language-server); pyright_version=$(pin language-servers pyright); \
    codegraph_version=$(pin codegraph @colbymchenry/codegraph); \
    : "${typescript_version:?typescript pin not read from /in/language-servers/package.json}"; : "${tsls_version:?typescript-language-server pin not read from /in/language-servers/package.json}"; : "${pyright_version:?pyright pin not read from /in/language-servers/package.json}"; : "${codegraph_version:?@colbymchenry/codegraph pin not read from /in/codegraph/package.json}"; \
    printf 'omp_repo=%s\nomp_tag=%s\njj_repo=%s\njj_tag=%s\ngh_tag=%s\nstack_repo=%s\nstack_tag=%s\ncodegraph_node_tag=%s\ncodegraph_version=%s\ntypescript_version=%s\ntsls_version=%s\npyright_version=%s\n' \
      "$omp_repo" "$omp_tag" "$jj_repo" "$jj_tag" "$gh_tag" "$stack_repo" "$stack_tag" "$codegraph_node_tag" "$codegraph_version" \
      "$typescript_version" "$tsls_version" "$pyright_version" > /in/tags.env; \
    gh_raw_url() { printf 'https://raw.githubusercontent.com/%s/%s/%s' "$1" "$2" "$3"; }; \
    fetch() { u="$(gh_raw_url "$1" "$2" "$3")"; retry 70 "notices: $4 from $u" curl -fsSL --max-time 60 -o "/in/$4" "$u" || { s=$?; rm -f "/in/$4"; return "$s"; }; }; \
    head_check() { u="$(gh_raw_url "$1" "$2" "$3")"; retry 70 "notices: HEAD $u" curl -fsSL -I --max-time 60 -o /dev/null "$u"; }; \
    fetch oven-sh/bun "bun-v${BUN_VERSION}" LICENSE.md bun-LICENSE.md; \
    fetch "$omp_repo" "$omp_tag" LICENSE omp-LICENSE; \
    fetch "$omp_repo" "$omp_tag" packages/coding-agent/THIRD-PARTY-NOTICES.txt omp-coding-agent-THIRD-PARTY-NOTICES.txt; \
    fetch "$omp_repo" "$omp_tag" packages/natives/THIRD-PARTY-NOTICES.txt omp-natives-THIRD-PARTY-NOTICES.txt; \
    fetch "$jj_repo" "$jj_tag" LICENSE jj-LICENSE; \
    fetch cli/cli "$gh_tag" LICENSE gh-LICENSE; \
    fetch "$stack_repo" "$stack_tag" LICENSE gh-stack-LICENSE; \
    fetch jdx/mise "${MISE_VERSION}" LICENSE mise-LICENSE; \
    fetch astral-sh/uv "$UV_VERSION" LICENSE-APACHE uv-LICENSE-APACHE; \
    fetch astral-sh/uv "$UV_VERSION" LICENSE-MIT uv-LICENSE-MIT; \
    fetch aws/aws-cli "$AWS_CLI_VERSION" LICENSE.txt aws-cli-LICENSE.txt; \
    fetch kubernetes/kubernetes "v${KUBECTL_VERSION}" LICENSE kubectl-LICENSE; \
    fetch mikefarah/yq "v${YQ_VERSION}" LICENSE yq-LICENSE; \
    fetch colbymchenry/codegraph "v${codegraph_version}" LICENSE codegraph-LICENSE; \
    fetch nodejs/node "$codegraph_node_tag" LICENSE codegraph-node-LICENSE; \
    fetch golang/go "go${GO_VERSION}" LICENSE go-LICENSE; \
    fetch golang/tools "gopls/v${GOPLS_VERSION}" LICENSE gopls-LICENSE; \
    fetch vercel-labs/agent-browser "v${AGENT_BROWSER_VERSION}" cli/src/native/react/installHook.js agent-browser-installHook.js; \
    sed -n '1,/^ \*\/$/p' /in/agent-browser-installHook.js > /in/agent-browser-react-devtools-LICENSE; \
    grep -qx ' \*/' /in/agent-browser-react-devtools-LICENSE; grep -q 'MIT license' /in/agent-browser-react-devtools-LICENSE; \
    rm /in/agent-browser-installHook.js; \
    fetch bazelbuild/bazelisk "v${BAZELISK_VERSION}" LICENSE bazelisk-LICENSE; \
    fetch bazelbuild/bazel "${BAZEL_VERSION}" LICENSE bazel-LICENSE; \
    crates() { \
      lock="${5:-Cargo.lock}"; \
      head_check "$1" "$2" "$lock"; \
      printf '%s links Rust crates whose license texts its release does not ship. They are the packages listed in\nhttps://github.com/%s/blob/%s/%s, the lockfile of the release this image installs; the\nlicense of each is published with it on crates.io.\n' "$3" "$1" "$2" "$lock" > "/in/$4"; \
    }; \
    crates "$jj_repo" "$jj_tag" jj jj-crates; \
    crates astral-sh/uv "$UV_VERSION" uv uv-crates; \
    crates jdx/mise "${MISE_VERSION}" mise mise-crates; \
    crates vercel-labs/agent-browser "v${AGENT_BROWSER_VERSION}" agent-browser agent-browser-crates cli/Cargo.lock; \
    head_check vercel-labs/agent-browser "v${AGENT_BROWSER_VERSION}" pnpm-lock.yaml; \
    printf 'agent-browser embeds a static build of its packages/dashboard web app. The npm packages it is built from are the\ndependencies listed under the packages/dashboard importer of\nhttps://github.com/vercel-labs/agent-browser/blob/v%s/pnpm-lock.yaml, the lockfile of the release this image\ninstalls, and the packages that lockfile resolves them to; the license of each is published with it on npmjs.com.\n' "$AGENT_BROWSER_VERSION" > /in/agent-browser-dashboard-npm; \
    head_check golang/tools "gopls/v${GOPLS_VERSION}" gopls/go.mod; \
    printf 'gopls links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/golang/tools/blob/gopls/v%s/gopls/go.mod, the module file of the release this image builds; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$GOPLS_VERSION" > /in/gopls-modules; \
    head_check kubernetes/kubernetes "v${KUBECTL_VERSION}" go.mod; \
    printf 'kubectl links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/kubernetes/kubernetes/blob/v%s/go.mod, the module file of the release this image installs.\nThe k8s.io modules that file replaces with ./staging/src (kubectl itself, client-go, apimachinery, cli-runtime\nand component-base among them) are source of the Kubernetes release itself, each with its license file under\nhttps://github.com/kubernetes/kubernetes/tree/v%s/staging/src/k8s.io; the license of every other module is in\nhttps://github.com/kubernetes/kubernetes/tree/v%s/LICENSES/vendor.\n' "$KUBECTL_VERSION" "$KUBECTL_VERSION" "$KUBECTL_VERSION" > /in/kubectl-modules; \
    head_check mikefarah/yq "v${YQ_VERSION}" go.mod; \
    printf 'yq links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/mikefarah/yq/blob/v%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$YQ_VERSION" > /in/yq-modules; \
    head_check "$stack_repo" "$stack_tag" go.mod; \
    printf 'gh-stack links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/%s/blob/%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$stack_repo" "$stack_tag" > /in/gh-stack-modules; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "$(gh_raw_url bazelbuild/bazelisk "v${BAZELISK_VERSION}" go.mod)"; \
    printf 'bazelisk links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/bazelbuild/bazelisk/blob/v%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$BAZELISK_VERSION" > /in/bazelisk-modules; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "$(gh_raw_url bazelbuild/bazel "${BAZEL_VERSION}" maven_install.json)"; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "$(gh_raw_url bazelbuild/bazel "${BAZEL_VERSION}" third_party/BUILD)"; \
    printf 'Bazel bundles a JDK and libraries whose license texts its binary does not all carry. Those of the JDK are in the\nbinary, under embedded_tools/jdk/legal of the zip archive appended to it. The Java libraries its server links are\nthe artifacts listed in https://github.com/bazelbuild/bazel/blob/%s/maven_install.json, the lockfile of the\nrelease this image installs, each with its license published beside it in its Maven repository; the sources it\nvendors are under https://github.com/bazelbuild/bazel/tree/%s/third_party, with the license files kept there.\n' "$BAZEL_VERSION" "$BAZEL_VERSION" > /in/bazel-libraries
# GCLOUD_VERSION, AZURE_CLI_PYTHON_VERSION, the three tar pins, azure-cli's lock and the tar
# stage's licences come in after the fetches, which read none of them; the assembly RUN below is
# what reads them. BuildKit puts every ARG declared before a RUN into that RUN's environment, and
# so into its cache key, and a COPY before a RUN changes the layer it runs on, so above the
# fetches a gcloud, CPython or tar bump or a new lock would rerun the thirty-two reads.
ARG GCLOUD_VERSION
ARG AZURE_CLI_PYTHON_VERSION
ARG TAR_VERSION
ARG TAR_ORIG_SHA256
ARG TAR_DEBIAN_SHA256
COPY packages/daemon/docker/azure-cli/requirements.in packages/daemon/docker/azure-cli/requirements.txt /in/azure-cli/
COPY scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY --from=debian-packages /debian-packages /in/debian-packages
COPY --from=textsearch-build /src/pg_textsearch/LICENSE /in/pg_textsearch-LICENSE
COPY --from=go-notices /out/go-notices-legion /in/go-notices-legion
COPY --from=go-notices /out/go-notices-agent-secrets /in/go-notices-agent-secrets
COPY --from=go-notices /out/go-notices-legion-carry /in/go-notices-legion-carry
COPY --from=plugin /out/pi-envoy/dist/THIRD_PARTY_NOTICES /in/pi-envoy-notices
COPY --from=plugin /out/pi-legion/dist/THIRD_PARTY_NOTICES /in/pi-legion-notices
COPY --from=plugin /out/claude-envoy/dist/THIRD_PARTY_NOTICES /in/claude-envoy-notices
COPY --from=tar /out/licenses/ /in/tar-licenses/
COPY --from=toolchain /opt/node/LICENSE /in/node-LICENSE
COPY --from=toolchain /out/licenses/aws-cli-THIRD_PARTY_LICENSES /in/aws-cli-THIRD_PARTY_LICENSES
COPY --from=toolchain /out/licenses/google-cloud-sdk-LICENSE /in/google-cloud-sdk-LICENSE
COPY --from=toolchain /out/licenses/google-cloud-sdk-python-LICENSE.txt /in/google-cloud-sdk-python-LICENSE.txt
COPY --from=toolchain /out/licenses/azure-cli-LICENSE.txt /in/azure-cli-LICENSE.txt
COPY --from=toolchain /out/licenses/azure-cli-python-LICENSE.txt /in/azure-cli-python-LICENSE.txt
COPY --from=toolchain /opt/agent-browser/LICENSE /in/agent-browser-LICENSE
COPY --from=toolchain /out/licenses/agent-browser-LICENSE-axe-core.txt /in/agent-browser-LICENSE-axe-core.txt
COPY --from=toolchain /out/licenses/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt /in/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript/LICENSE.txt /in/typescript-LICENSE.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript/ThirdPartyNoticeText.txt /in/typescript-ThirdPartyNoticeText.txt
COPY --from=toolchain /opt/language-servers/node_modules/typescript-language-server/LICENSE /in/typescript-language-server-LICENSE
COPY --from=toolchain /opt/language-servers/node_modules/pyright/LICENSE.txt /in/pyright-LICENSE.txt
COPY --from=toolchain /opt/language-servers/node_modules/pyright/dist/typeshed-fallback/LICENSE /in/pyright-typeshed-LICENSE
RUN set -eu; mkdir -p /out; . /in/tags.env; \
    azure_cli_version=$(sed -n 's/^azure-cli==//p' /in/azure-cli/requirements.in); \
    : "${azure_cli_version:?azure-cli pin not read from /in/azure-cli/requirements.in}"; \
    distributions="$(sed -n 's/^\([A-Za-z0-9._-]*==[^ ]*\).*/\1/p' /in/azure-cli/requirements.txt)"; \
    : "${distributions:?no name==version pin read from /in/azure-cli/requirements.txt}"; \
    printf 'azure-cli installs these Python distributions under /opt/azure-cli/env, each from its wheel, with the\nlicense file that wheel ships, where it ships one, and the METADATA that names its license, both in its\n*.dist-info directory under /opt/azure-cli/env/lib/%s/site-packages:\n%s\n' "python${AZURE_CLI_PYTHON_VERSION%.*}" "$distributions" > /in/azure-cli-distributions; \
    set -- /in/tar-licenses/musl-*-COPYRIGHT; \
    [ "$#" -eq 1 ] || { echo "notices: /in/tar-licenses holds $# musl licences, not one" >&2; exit 1; }; \
    musl_license=$1; musl_version=${1##*/musl-}; musl_version=${musl_version%-COPYRIGHT}; \
    set -- /in/tar-licenses/libacl-*-COPYING.LGPL; \
    [ "$#" -eq 1 ] || { echo "notices: /in/tar-licenses holds $# libacl licences, not one" >&2; exit 1; }; \
    acl_license=$1; acl_version=${1##*/libacl-}; acl_version=${acl_version%-COPYING.LGPL}; \
    printf '/usr/bin/tar is GNU tar, which this image builds from the Ubuntu tar source package %s\n(https://launchpad.net/ubuntu/+source/tar/%s) and these two files of it, each checked against its SHA-256:\n\n  tar_%s.orig.tar.xz  %s\n  tar_%s.debian.tar.xz  %s\n\nLaunchpad serves each at https://launchpad.net/ubuntu/+archive/primary/+sourcefiles/tar/%s/<file>. The build\napplies the patches that debian/patches/series of that source lists, in its order, then the patches under\npackages/daemon/docker/tar/patches, and builds tar as the tar stage of packages/daemon/docker/worker.Dockerfile\nsays, linked statically with musl and libacl, whose sections follow this one. The patches and that Dockerfile\nare in https://github.com/cybermonklabs/legion at the commit that the org.opencontainers.image.revision label of\nthis image names. GNU tar is under the GNU General Public License, version 3 or later; the COPYING of that\nsource follows.\n\n' \
      "$TAR_VERSION" "$TAR_VERSION" "${TAR_VERSION%-*}" "$TAR_ORIG_SHA256" "$TAR_VERSION" "$TAR_DEBIAN_SHA256" "$TAR_VERSION" > /in/tar-source; \
    cat "/in/tar-licenses/tar-${TAR_VERSION}-COPYING" >> /in/tar-source; \
    assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs, listed in the first section below, carry their terms in /usr/share/doc/<package>/copyright. /usr/bin/tar is not the binary of the Debian package tar, which that list still names: it is GNU tar, which this image builds from Ubuntu's tar source package and links statically with musl and libacl. Its section and theirs, next after that list, give their licenses and where that source is. The image ships only a chromium launcher and a download pin, not Chrome: a running pod fetches Chrome for Testing on first browser use. The downloaded browser's ABOUT and chrome://credits page stay with that runtime installation, not in these image notices. The CodeGraph plugin is patched (the patch is in /opt/omp-plugins/patches) and keeps its MIT license at /opt/omp-plugins/node_modules/@bopstack/pi-codegraph/LICENSE. npm packages installed unmodified carry their own license files beside them: the plugin's dependencies under /opt/omp-plugins/node_modules, the CodeGraph CLI's dependencies under /opt/codegraph/lib/node_modules, and the language servers under /opt/language-servers/node_modules (their sections below). azure-cli's Python distributions carry their own license files in their *.dist-info directories under /opt/azure-cli/env, where a wheel ships one (azure-cli's sections below)." \
      "Debian packages installed in the image, one per line, each with its terms in /usr/share/doc/<package>/copyright" /in/debian-packages \
      "GNU tar ${TAR_VERSION}, /usr/bin/tar, in place of the binary of the Debian package tar: where its source is, then the COPYING of that source" /in/tar-source \
      "libacl ${acl_version%-r*}, linked statically into /usr/bin/tar: the COPYING.LGPL of Alpine's acl-doc ${acl_version}" "$acl_license" \
      "musl ${musl_version%-r*}, linked statically into /usr/bin/tar (Alpine's musl-dev ${musl_version}), and the musl of /usr/local/bin/jj, the jj release's x86_64 musl build: COPYRIGHT of musl's ${musl_version%-r*} release, https://musl.libc.org/releases/musl-${musl_version%-r*}.tar.gz (the tar stage checks the archive against ARG MUSL_SHA256)" "$musl_license" \
      "pg_textsearch for PostgreSQL 18: upstream LICENSE from the source built in textsearch-build" /in/pg_textsearch-LICENSE \
      "Go modules compiled into /opt/legion/bin/legion" /in/go-notices-legion \
      "Go modules compiled into /opt/legion/bin/agent-secrets" /in/go-notices-agent-secrets \
      "Go modules compiled into /opt/legion/bin/legion-carry" /in/go-notices-legion-carry \
      "npm packages inlined into the pi-envoy plugin, /opt/legion/pi-envoy (also its dist/THIRD_PARTY_NOTICES)" /in/pi-envoy-notices \
      "npm packages inlined into the pi-legion plugin, /opt/legion/pi-legion (also its dist/THIRD_PARTY_NOTICES)" /in/pi-legion-notices \
      "npm packages inlined into the claude-envoy plugin, /opt/legion/claude-envoy (also its dist/THIRD_PARTY_NOTICES)" /in/claude-envoy-notices \
      "Bun ${BUN_VERSION}, /usr/local/bin/bun: LICENSE.md of github.com/oven-sh/bun at bun-v${BUN_VERSION}" /in/bun-LICENSE.md \
      "Oh My Pi, /opt/omp and the native module it extracted into /home/legion/.omp/natives: LICENSE of github.com/${omp_repo} at ${omp_tag}" /in/omp-LICENSE \
      "Oh My Pi, /opt/omp: packages/coding-agent/THIRD-PARTY-NOTICES.txt of github.com/${omp_repo} at ${omp_tag}" /in/omp-coding-agent-THIRD-PARTY-NOTICES.txt \
      "Oh My Pi's native module, embedded in /opt/omp/bin/omp and extracted into /home/legion/.omp/natives: packages/natives/THIRD-PARTY-NOTICES.txt of github.com/${omp_repo} at ${omp_tag}" /in/omp-natives-THIRD-PARTY-NOTICES.txt \
      "jj, /usr/local/bin/jj: LICENSE of github.com/${jj_repo} at ${jj_tag}" /in/jj-LICENSE \
      "jj: the Rust crates it links" /in/jj-crates \
      "GitHub CLI, /usr/local/bin/gh: LICENSE of github.com/cli/cli at ${gh_tag}" /in/gh-LICENSE \
      "gh-stack, the gh stack extension, /opt/legion/gh-extensions/gh-stack: LICENSE of github.com/${stack_repo} at ${stack_tag}" /in/gh-stack-LICENSE \
      "gh-stack: the Go modules it links" /in/gh-stack-modules \
      "mise ${MISE_VERSION}, /usr/local/bin/mise: LICENSE of github.com/jdx/mise at ${MISE_VERSION}" /in/mise-LICENSE \
      "mise: the Rust crates it links" /in/mise-crates \
      "uv and uvx, /usr/local/bin/uv and uvx: LICENSE-APACHE of github.com/astral-sh/uv at ${UV_VERSION} (uv is offered under Apache-2.0 or MIT)" /in/uv-LICENSE-APACHE \
      "uv: LICENSE-MIT of github.com/astral-sh/uv at ${UV_VERSION}" /in/uv-LICENSE-MIT \
      "uv: the Rust crates it links" /in/uv-crates \
      "Node.js, /opt/node (with npm and corepack): the LICENSE its release archive ships" /in/node-LICENSE \
      "Node.js ${codegraph_node_tag}, /opt/codegraph/node (the runtime the CodeGraph CLI bundles): LICENSE of github.com/nodejs/node at ${codegraph_node_tag}" /in/codegraph-node-LICENSE \
      "AWS CLI v2, /opt/aws-cli: LICENSE.txt of github.com/aws/aws-cli at ${AWS_CLI_VERSION}" /in/aws-cli-LICENSE.txt \
      "AWS CLI v2: the THIRD_PARTY_LICENSES its installer archive ships" /in/aws-cli-THIRD_PARTY_LICENSES \
      "Google Cloud SDK ${GCLOUD_VERSION}, /opt/google-cloud-sdk (gcloud and bq at /usr/local/bin): the LICENSE its release archive ships; the libraries it vendors under /opt/google-cloud-sdk/lib/third_party, platform/bq/third_party and platform/gsutil/third_party carry the license files the archive ships beside them" /in/google-cloud-sdk-LICENSE \
      "Google Cloud SDK: the LICENSE.txt of the CPython it bundles, /opt/google-cloud-sdk/platform/bundledpythonunix" /in/google-cloud-sdk-python-LICENSE.txt \
      "azure-cli ${azure_cli_version}, /opt/azure-cli (az at /usr/local/bin): the LICENSE.txt its wheel ships" /in/azure-cli-LICENSE.txt \
      "azure-cli: the LICENSE.txt of CPython ${AZURE_CLI_PYTHON_VERSION}, /opt/azure-cli/python, which uv installs" /in/azure-cli-python-LICENSE.txt \
      "azure-cli: the Python distributions it installs" /in/azure-cli-distributions \
      "kubectl v${KUBECTL_VERSION}, /usr/local/bin/kubectl: LICENSE of github.com/kubernetes/kubernetes at v${KUBECTL_VERSION}" /in/kubectl-LICENSE \
      "kubectl: the Go modules it links" /in/kubectl-modules \
      "yq v${YQ_VERSION}, /usr/local/bin/yq: LICENSE of github.com/mikefarah/yq at v${YQ_VERSION}" /in/yq-LICENSE \
      "yq: the Go modules it links" /in/yq-modules \
      "agent-browser v${AGENT_BROWSER_VERSION}, /opt/agent-browser (/usr/local/bin/agent-browser): the LICENSE its npm package ships" /in/agent-browser-LICENSE \
      "agent-browser: the Rust crates it links" /in/agent-browser-crates \
      "agent-browser: the axe-core it embeds, the LICENSE-axe-core.txt its npm package ships (cli/src/native/a11y of github.com/vercel-labs/agent-browser at v${AGENT_BROWSER_VERSION})" /in/agent-browser-LICENSE-axe-core.txt \
      "agent-browser: axe-core's LICENSE-axe-core-THIRD-PARTY.txt, which its npm package ships beside that file" /in/agent-browser-LICENSE-axe-core-THIRD-PARTY.txt \
      "agent-browser: the React DevTools installHook.js it embeds, vendored from github.com/facebook/react: the copyright and MIT license that head cli/src/native/react/installHook.js of github.com/vercel-labs/agent-browser at v${AGENT_BROWSER_VERSION}" /in/agent-browser-react-devtools-LICENSE \
      "agent-browser: the npm packages of the dashboard it embeds" /in/agent-browser-dashboard-npm \
      "CodeGraph CLI, /opt/codegraph: LICENSE of github.com/colbymchenry/codegraph at v${codegraph_version}" /in/codegraph-LICENSE \
      "Go ${GO_VERSION}, /opt/go (go and gofmt at /usr/local/bin): LICENSE of github.com/golang/go at go${GO_VERSION}" /in/go-LICENSE \
      "gopls v${GOPLS_VERSION}, /usr/local/bin/gopls: LICENSE of github.com/golang/tools at gopls/v${GOPLS_VERSION}" /in/gopls-LICENSE \
      "gopls: the Go modules it links" /in/gopls-modules \
      "bazelisk v${BAZELISK_VERSION}, /usr/local/bin/bazelisk (and /usr/local/bin/bazel, a link to it): LICENSE of github.com/bazelbuild/bazelisk at v${BAZELISK_VERSION}" /in/bazelisk-LICENSE \
      "bazelisk: the Go modules it links" /in/bazelisk-modules \
      "Bazel ${BAZEL_VERSION}, /opt/bazelisk (the binary bazelisk runs as bazel): LICENSE of github.com/bazelbuild/bazel at ${BAZEL_VERSION}" /in/bazel-LICENSE \
      "Bazel: the JDK and the libraries it bundles" /in/bazel-libraries \
      "TypeScript ${typescript_version}, /opt/language-servers/node_modules/typescript (tsc and tsserver at /usr/local/bin): the LICENSE.txt its npm package ships" /in/typescript-LICENSE.txt \
      "TypeScript: the ThirdPartyNoticeText.txt its npm package ships" /in/typescript-ThirdPartyNoticeText.txt \
      "typescript-language-server ${tsls_version}, /opt/language-servers/node_modules/typescript-language-server (/usr/local/bin/typescript-language-server): the LICENSE its npm package ships" /in/typescript-language-server-LICENSE \
      "pyright ${pyright_version}, /opt/language-servers/node_modules/pyright (pyright and pyright-langserver at /usr/local/bin): the LICENSE.txt its npm package ships" /in/pyright-LICENSE.txt \
      "pyright: the LICENSE of the typeshed stubs it bundles, /opt/language-servers/node_modules/pyright/dist/typeshed-fallback" /in/pyright-typeshed-LICENSE

# ------------------------------------------------------------------------------------------------
# webkit-check (build only): the launch check of Playwright's WebKit build. It downloads the
# WebKit build of the Playwright packages/dispatch locks (about 100 MB, from Playwright's CDN) and
# launches it once, headless, through Playwright's own host validation
# (packages/daemon/docker/webkit-launch.mjs), so a change that moves packages/dispatch to a
# Playwright whose WebKit needs a library the runtime-base apt line lacks fails this build in its
# merge group: ci.yaml's worker-image job runs on bun.lock and packages/dispatch/package.json, and
# gates ci-ok.
# It runs as the runtime user, as a role does. It is a stage of its own because Playwright 1.64.1
# checks that download against no hash, so nothing it writes may reach the image: in the runtime
# stage that user owns /home/legion, and a file the download wrote outside the scratch directory
# would ship. Only the marker crosses: /out/webkit-check, the launch script's one line
# (`webkit: Playwright <version> launched WebKit <version>`), in a directory root makes for the
# runtime user before the switch; the RUN prints the line too. It reads Node from the toolchain
# stage's /opt/node and playwright-core from the plugin-deps stage's /out/playwright-core, both by bind
# mount, and HOME, TMPDIR and PLAYWRIGHT_BROWSERS_PATH point into a scratch directory the step
# removes, so the browser is downloaded there. BuildKit reads a bind mount's source by content, so
# the stage reruns only when runtime-base or its packages, the Node pin, the locked Playwright or
# webkit-launch.mjs changes — never for a change to the plugins, the skills, the toolchain step or
# `legion`. BuildKit builds only the stages the target stage reaches, and the runtime stage's bind
# mount of this /out is what reaches this one: that mount is what makes BuildKit build the stage at
# all, so the gate stays as long as the mount does.
FROM runtime-base AS webkit-check
RUN install -d -m 0755 -o 1000 -g 1000 /out
USER 1000:1000
# The download is this stage's one fetch, and it retries: WebKit 2370's build for Debian 13,
# webkit-debian-13.zip, 101,343,399 bytes from Playwright's two hosts, cdn.playwright.dev and
# playwright.download.prss.microsoft.com, takes 300 s an attempt, this file's bound for a large
# archive and the one the download-retry job gives `bunx playwright install chromium`. It came down
# and unpacked in 20.9 s cold in an issue pod (2 vCPU under gVisor, 2026-11-19), and this whole RUN
# took 9.8 s in the worker-image build of cybermonklabs/legion#4377 (job 135176358267). Through a
# proxy refusing every host it exited 1 after Playwright's own five attempts over those two hosts,
# in 9.8 s, so the retry has a failure to retry. The launch reads the download and nothing else,
# and stays bare.
RUN --mount=type=bind,from=plugin-deps,source=/out/playwright-core,target=/tmp/playwright-core \
    --mount=type=bind,from=toolchain,source=/opt/node,target=/opt/node \
    --mount=type=bind,source=packages/daemon/docker/webkit-launch.mjs,target=/tmp/webkit-launch.mjs \
    permanent='^Error: Download failed: server returned code (401|403|404|410) body '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    scratch="$(mktemp -d)"; \
    export HOME="$scratch" TMPDIR="$scratch" PLAYWRIGHT_BROWSERS_PATH="$scratch/browsers"; \
    retry 300 "webkit download" /opt/node/bin/node /tmp/playwright-core/cli.js install webkit; \
    /opt/node/bin/node /tmp/webkit-launch.mjs /tmp/playwright-core > /out/webkit-check; \
    cat /out/webkit-check; \
    rm -rf "$scratch"

# ------------------------------------------------------------------------------------------------
# codegraph-text-check (build only): packages/daemon/docker/omp-plugins/codegraph-text.test.ts
# checks the patched Oh My Pi plugin and the CodeGraph CLI the runtime stage ships. A plugin bump
# that drops the patch or a CLI bump that adds or changes an advice line fails the build. It reads
# both installed trees, the pinned Bun and the two test files through read-only bind mounts. It
# runs on runtime-base for the /usr/bin/git and /bin/sh its scratch fixtures use, and stays root
# to make /out. HOME, TMPDIR and the cache directories point into scratch, which the RUN removes.
# Only the marker crosses: /out/codegraph-text-check names the two versions that passed, and the
# RUN prints it too. The runtime stage's bind mount of /out makes BuildKit build this stage;
# neither the tests nor anything they write ships in the image.
FROM runtime-base AS codegraph-text-check
RUN --mount=type=bind,from=plugin-deps,source=/opt/omp-plugins,target=/opt/omp-plugins \
    --mount=type=bind,from=plugin-deps,source=/out/codegraph,target=/opt/codegraph \
    --mount=type=bind,from=bun,source=/usr/local/bin/bun,target=/usr/local/bin/bun \
    --mount=type=bind,source=packages/daemon/docker/omp-plugins/codegraph-text.test.ts,target=/tmp/codegraph-text/codegraph-text.test.ts \
    --mount=type=bind,source=packages/daemon/docker/omp-plugins/codegraph-text-forbidden.ts,target=/tmp/codegraph-text/codegraph-text-forbidden.ts \
    set -eu; \
    scratch="$(mktemp -d)"; \
    trap 'rm -rf "$scratch"' EXIT; \
    export TMPDIR="$scratch" HOME="$scratch" BUN_INSTALL_CACHE_DIR="$scratch/bun-cache" XDG_CACHE_HOME="$scratch/cache"; \
    plugin=/opt/omp-plugins/node_modules/@bopstack/pi-codegraph; cli=/opt/codegraph; \
    CODEGRAPH_PLUGIN="$plugin" CODEGRAPH_CLI_ROOT="$cli" bun test /tmp/codegraph-text/codegraph-text.test.ts; \
    plugin_version="$(jq -er '.version | strings' "$plugin/package.json")"; \
    cli_version="$(jq -er '.version | strings' "$cli/package.json")"; \
    mkdir -p /out; \
    printf 'codegraph-text: tests passed against @bopstack/pi-codegraph %s and CodeGraph %s\n' "$plugin_version" "$cli_version" > /out/codegraph-text-check; \
    cat /out/codegraph-text-check

# ------------------------------------------------------------------------------------------------
# tar-control (build only): the Debian half of the tar checks' negative control, so that the build
# that passes the runtime stage's tar gate also shows that the gate's checks can fail. Its
# /usr/bin/tar is Debian's: runtime-base installs trixie's tar package, and no later layer installs
# a package; only the runtime stage's own layers divert and replace it. As the runtime user, with
# the tar stage's openat2-enosys and tar-check.sh bound in, the RUN prints `dpkg-query -W tar` and
# `sha256sum /usr/bin/tar`, then runs tar-check.sh on Debian's tar with openat2 answering
# (debian-kernel) and under openat2-enosys (debian-enosys). trixie's tar 1.35+dfsg-3.1 passes the
# tar commands on both paths and writes outside/f in both jail cases, so each run's lines are every
# case `pass` but jail-rel and jail-abs `escaped`, and the marker says `Debian's tar escapes the jail
# case: the control can fail`. A base whose Debian tar refuses the traversal passes every case on
# both paths, and the marker then says `Debian's tar refuses the jail case`, which fails no build:
# the tar-pin proof reports each day that a stock tar passes. Anything else fails the build: a run
# that exits 3 (its probe did not answer as its path needs, so it proves nothing), and any other
# shape. /out holds the two runs' `tar-check:` lines (tar-check) and the marker (marker):
# nothing that differs from one build to the next, so while Debian's tar and tar-check.sh stay the
# same the gate's layer, which binds this /out by content, stays cached. That bind mount is what
# makes BuildKit build this stage at all.
FROM runtime-base AS tar-control
RUN install -d -m 0755 -o 1000 -g 1000 /out
USER 1000:1000
RUN --mount=type=bind,from=tar,source=/out/openat2-enosys,target=/tmp/tar/openat2-enosys \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    set -eu; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/tmp/tar/openat2-enosys; \
    package="$(dpkg-query -W tar)"; echo "tar-control: dpkg-query -W tar: $package"; \
    debian_sha="$(sha256sum /usr/bin/tar)"; echo "tar-control: sha256sum /usr/bin/tar: $debian_sha"; \
    if sh /tmp/tar/tar-check.sh /usr/bin/tar kernel debian-kernel > "$scratch/debian-kernel" 2>&1; then kernel=0; else kernel=$?; fi; \
    cat "$scratch/debian-kernel"; \
    if /tmp/tar/openat2-enosys run sh /tmp/tar/tar-check.sh /usr/bin/tar enosys debian-enosys > "$scratch/debian-enosys" 2>&1; then enosys=0; else enosys=$?; fi; \
    cat "$scratch/debian-enosys"; \
    for status in "$kernel" "$enosys"; do \
      [ "$status" != 3 ] || { echo "tar-control: a tar-check.sh run exited 3: its probe did not answer as its path needs, so the control proves nothing" >&2; exit 1; }; \
    done; \
    sed -n '/^tar-check: /p' "$scratch/debian-kernel" "$scratch/debian-enosys" > /out/tar-check; \
    shape() { \
      for name in create extract create-gzip extract-gzip create-nested list-nested tree-plain tree-gzip; do printf 'tar-check: %s %s pass\n' "$1" "$name"; done; \
      printf 'tar-check: %s jail-rel %s\ntar-check: %s jail-abs %s\ntar-check: %s %s\n' "$1" "$2" "$1" "$2" "$1" "$3"; \
    }; \
    result() { \
      got="$(sed -n "/^tar-check: $1 /p" /out/tar-check)"; \
      if [ "$2" = 1 ] && [ "$got" = "$(shape "$1" escaped FAIL)" ]; then echo escapes; \
      elif [ "$2" = 0 ] && [ "$got" = "$(shape "$1" pass PASS)" ]; then echo refuses; \
      else echo other; fi; \
    }; \
    kernel="$(result debian-kernel "$kernel")"; enosys="$(result debian-enosys "$enosys")"; \
    case "$kernel $enosys" in \
      "escapes escapes") echo "Debian's tar escapes the jail case: the control can fail" > /out/marker ;; \
      "refuses refuses") echo "Debian's tar refuses the jail case" > /out/marker ;; \
      *) echo "tar-control: Debian's tar gave neither expected shape (debian-kernel: $kernel, debian-enosys: $enosys); its runs are above" >&2; exit 1 ;; \
    esac; \
    echo "tar-control: $(cat /out/marker)"; \
    rm -rf "$scratch"

# ------------------------------------------------------------------------------------------------
# runtime: the final stage, the image itself, on runtime-base.
FROM runtime-base AS runtime
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
# initdb copies this sample into each cluster, including the browser harness's own cluster
# (DISPATCH_E2E_PG_BIN). Copy only the installed extension files from the build stage. The sample
# turns pg_textsearch's segment compression off for the reason
# .github/pgvector-textsearch/pgvector-textsearch.Dockerfile gives: 1.5.1 cannot read a compressed
# posting block near a segment's end.
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
RUN set -eu; \
    sharedir=$(/usr/lib/postgresql/18/bin/pg_config --sharedir); \
    printf "\nshared_preload_libraries = 'pg_textsearch'\npg_textsearch.compress_segments = off\n" \
      >> "$sharedir/postgresql.conf.sample"

# The rest of this stage copies the toolchain first. A layer is reused only while every layer before it is,
# so this stage copies in the order its inputs change, least often first (main commits in the 30
# days to 2026-11-22): the toolchain pins and gopls (at most two each), GNU tar and the tar gate
# (tar's pins and patches move only with an Ubuntu fix, the gate's checks with tar-options.sh's
# cases), Bun, jj, gh and mise, the CodeGraph tool's lockfiles (two), Oh My Pi
# (.omp-pin: nine), legion-testpg (nine), the probe layer, the module cache (go.work's module
# files: 40), the toolchain step, the Claude Code pin, the WebKit and CodeGraph text markers, the
# notices, then the plugins (their source: 40 of 180 main commits on 2026-11-21 and 22)
# and `legion`, which changes on every commit. A toolchain pin bump reruns the probe layer
# and its natives, which an Oh My Pi bump reruns anyway; an Oh My Pi, module or plugin change reruns
# none of the toolchain. It lands outside HOME, in /opt and /usr/local/bin, so no volume a pod
# mounts under HOME shadows it, and /usr/local/bin is on the image PATH and on every pod's
# (imagePath, packages/daemon/internal/runtime/sandbox/names.go). /opt/go is the Go toolchain,
# /opt/language-servers carries the language servers (node_modules), /opt/google-cloud-sdk is the
# Google Cloud SDK, /opt/azure-cli is azure-cli with the CPython it runs on, /opt/agent-browser is
# agent-browser with its wrapper and the skill files it serves, /opt/chromium-launcher holds only
# the browser launcher and its pin, and /out/bin holds every launcher's link; gopls comes from the gopls
# stage, which reads no source, so its binary — and this layer — changes only with a pin.
COPY --from=toolchain /opt/node /opt/node
COPY --from=toolchain /opt/language-servers /opt/language-servers
COPY --from=toolchain /opt/go /opt/go
COPY --from=toolchain /opt/aws-cli /opt/aws-cli
COPY --from=toolchain /opt/google-cloud-sdk /opt/google-cloud-sdk
COPY --from=toolchain /opt/azure-cli /opt/azure-cli
COPY --from=toolchain /opt/agent-browser /opt/agent-browser
COPY --from=toolchain /out/bin/ /usr/local/bin/
COPY --from=toolchain /opt/chromium-launcher /opt/chromium-launcher
COPY --from=gopls /out/gopls /usr/local/bin/gopls
# GNU tar, the tar stage's static build, replaces trixie's at /usr/bin/tar, after the toolchain
# because its inputs change about as seldom: its pins and patches move with an Ubuntu fix, and its
# bytes otherwise only with the Alpine packages the tar stage builds it with. First, as root,
# dpkg-divert records /usr/bin/tar as diverted to /usr/libexec/tar.debian, a path on no PATH, so a
# later install or upgrade of Debian's tar package writes its binary there and never over this
# one; --no-rename leaves trixie's binary in place for the COPY to overwrite, so no copy of Debian's
# tar stays in the image. /bin is a link to /usr/bin in trixie, so the one diversion holds /bin/tar
# too. The COPY takes the binary and nothing else of the tar stage, root's and mode 0755 like every
# other program on the image's PATH: openat2-enosys and the tar checks reach this stage only through
# the tar gate's bind mounts below.
RUN dpkg-divert --local --no-rename --divert /usr/libexec/tar.debian --add /usr/bin/tar
COPY --from=tar --chmod=0755 /out/tar /usr/bin/tar
# This gate checks `command -v tar` on the base's PATH because the image's ENV PATH is not set
# here yet. The final step checks the image's own PATH. The diversion keeps a later install of
# Debian's tar package from replacing /usr/bin/tar. The gate sits right after the COPY because
# everything it needs is already in place (the binary, the diversion, and runtime-base's gzip,
# xz, bzip2, zstd and sha256sum), and this is the first layer of this stage to bind either check.
# It reruns when a layer above it or either check changes. A build that changes a later layer
# (the module cache, the toolchain step, the plugins) leaves it cached and does not rebuild the
# tar stage. BuildKit reads the bind mounts by content, so a rerun of the tar stages that gives
# the same files leaves it cached too. A rerun needs the tar stage's /out, which
# worker-image.yaml's cache (mode=min, the final image's layers alone) does not hold.
# In CI that means building the whole tar stage again, its test suite included.
USER 1000:1000
RUN --mount=type=bind,from=tar,source=/out,target=/tmp/tar/out \
    --mount=type=bind,from=tar-control,source=/out,target=/tmp/tar/control \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-check.sh,target=/tmp/tar/tar-check.sh \
    --mount=type=bind,source=packages/daemon/docker/tar/tar-options.sh,target=/tmp/tar/tar-options.sh \
    set -eu; \
    scratch="$(mktemp -d)"; export TMPDIR="$scratch" OPENAT2_ENOSYS=/tmp/tar/out/openat2-enosys; \
    resolved="$(readlink -f /usr/bin/tar)"; echo "tar: readlink -f /usr/bin/tar: $resolved"; test "$resolved" = /usr/bin/tar; \
    found="$(command -v tar)"; echo "tar: command -v tar: $found"; test "$found" = /usr/bin/tar; \
    image="$(sha256sum /usr/bin/tar)"; echo "tar: sha256sum /usr/bin/tar: $image"; \
    sha256sum --check --strict /tmp/tar/out/tar.sha256; \
    diversion="$(dpkg-divert --list /usr/bin/tar)"; echo "tar: dpkg-divert --list /usr/bin/tar: $diversion"; \
    test "$diversion" = 'local diversion of /usr/bin/tar to /usr/libexec/tar.debian'; \
    sh /tmp/tar/tar-check.sh /usr/bin/tar kernel image-kernel; \
    /tmp/tar/out/openat2-enosys run sh /tmp/tar/tar-check.sh /usr/bin/tar enosys image-enosys; \
    /tmp/tar/out/openat2-enosys run sh /tmp/tar/tar-options.sh /usr/bin/tar; \
    cat /tmp/tar/control/tar-check; \
    marker="$(cat /tmp/tar/control/marker)"; echo "tar-control: $marker"; \
    rm -rf "$scratch"
USER root
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
RUN ln -s bun /usr/local/bin/bunx
COPY --from=tools /opt/tools/jj /usr/local/bin/jj
COPY --from=tools /opt/tools/gh /usr/local/bin/gh
# gh's extensions, root's like the rest of /opt/legion, so no role changes the copy its siblings
# run: gh-stack, the `gh stack` extension ARG GH_STACK_TOOL pins. gh reads an extension only from
# its own data directory, which in a pod is under the issue's scratch, so the shim links each one
# there before Oh My Pi starts (podsafety.EnsureGhExtensions, from podsafety.GhExtensionsDir).
COPY --from=tools /opt/tools/gh-extensions /opt/legion/gh-extensions
# mise, the binary the tools stage installed and checked against MISE_SHA256, so there is no pin of
# its own here, for the two scripts a role runs that resolve the Oh My Pi pin with `mise where` and
# `mise x`: scripts/e2e/lib/install-plugin-profile.sh and the skill-scenario rig
# (packages/pi-legion/scripts/skill-scenarios/rig.sh). The image does not seed mise's store: the rig
# installs the pin into the role's own MISE_DATA_DIR at its first run, which downloads it from
# GitHub (mise reads MISE_GITHUB_TOKEN when it is set).
COPY --from=tools /usr/local/bin/mise /usr/local/bin/mise
# bazelisk as `bazel` and `bazelisk`, and the bazelisk home that holds the Bazel .bazelversion pins
# (the bazel stage), root's like every other program here, so no role changes the Bazel its siblings
# run. ~/.bazeliskrc names that home to bazelisk; a Bazel at another version is not in it, and
# bazelisk cannot download one there, so a role that needs one sets BAZELISK_HOME to a directory
# of its own under $TMPDIR.
COPY --from=bazel /out/bin/bazelisk /usr/local/bin/bazelisk
RUN ln -s bazelisk /usr/local/bin/bazel
COPY --from=bazel /out/bazelisk /opt/bazelisk
COPY --from=bazel /out/bazeliskrc /home/legion/.bazeliskrc
COPY --from=plugin-deps /out/codegraph /opt/codegraph
# The Oh My Pi plugins' frozen install (the plugin-deps stage's), root's like the plugins below, so no
# role can change the CodeGraph plugin code the profile's link (step 3 below) resolves to.
COPY --from=plugin-deps /opt/omp-plugins /opt/omp-plugins
COPY --from=tools /opt/omp /opt/omp
# legion-testpg: root-owned and mode 0555, like every other program on the image's PATH, so a role
# cannot rewrite the script the roles container's launcher runs.
COPY --chmod=555 packages/daemon/docker/legion-testpg /usr/local/bin/legion-testpg
# /var/run/legion/testpg.log is the mount point an issue pod's role-init binds the pod's test
# server log at, read-only (packages/daemon/internal/launcher, roleinit_linux.go; legion-testpg
# says what the server logs there): inside a role's namespaces the role is the runtime user, which
# can create nothing under the root-owned /var/run, so the image makes the file, as it makes the
# role mount points beside it. It is empty, root's and mode 0444: a role of a pod that serves no
# test database reads an empty file there. The final step refuses an image where it is anything
# else.
RUN install -m 0444 -o root -g root /dev/null /var/run/legion/testpg.log
# /etc/gitconfig holds the four pack settings of every git in an issue pod or a repository cache
# (packWindowConfig, packages/daemon/internal/workspace/config.go): pack data mapped 32 MiB at a
# time up to 256 MiB, and 64 MiB each of pack-objects' window memory and of cached delta bases.
# git's defaults map 1 GiB windows, and gVisor counts every window a process touched whole as the
# pod's memory. This file is for provisioning's git in the init container: its runner removes the
# role environment's GIT_CONFIG pairs, which carry the same four to every role's git, and the
# shared clone's own configuration, which provisioning writes them into, does not hold them yet
# when that git first clones it. A Dockerfile cannot read the Go list, so the values are written
# out here, and the final step fails the build when the file holds any others.
RUN /usr/bin/git config --system core.packedGitWindowSize 32m \
    && /usr/bin/git config --system core.packedGitLimit 256m \
    && /usr/bin/git config --system pack.windowMemory 64m \
    && /usr/bin/git config --system core.deltaBaseCacheLimit 64m
# The image installs no Debian chromium package. The chromium link copied from toolchain runs
# the first-use downloader, not a browser in this image; there is no Debian or latest fallback.
RUN rm -f /opt/codegraph/node \
    && ln -s /opt/node/bin/node /opt/codegraph/node
# OMP_PROFILE=legion: the isolated profile the CodeGraph plugin is linked into (plugins resolve to
# /home/legion/.omp/profiles/legion/plugins/node_modules); the Envoy and Legion plugins stay unlinked,
# named by path (step 3 below). LEGION_OMP_PATH: how `legion probe-image`
# — and a daemon pointed at this image — names the OMP executable without mise. HOME is explicit
# because OMP's DirResolver derives the profile root from it. USER=legion: the runtime user is uid
# 1000, `legion` (created in runtime-base), and a process that reads USER finds it there (the
# skill-scenario rig's scripts run under `set -u`); as image ENV, a deployment's
# runtime.kubernetes.pod.env may not set it (sandbox/operatorpod.go ImageEnv). DO_NOT_TRACK=1:
# CodeGraph's telemetry
# and update-check opt-out (ranked above CODEGRAPH_TELEMETRY, above stored config, above
# default-on) — every worker's own `codegraph` call, and the warm-up the tmux daemon runs outside
# this image, must never phone home for an automatic, non-opt-in tool. CODEGRAPH_NO_WAL_DEFER=1:
# CodeGraph keeps SQLite's own checkpoint interval during `sync` and an `index` over an existing
# index, where it would turn the interval off and fold the write-ahead log through a background
# valve. Measured on CodeGraph 1.6.4 in a Job of an issue pod's shape: a `sync` of
# 500 changed files of cybermonklabs/legion grew `.codegraph/codegraph.db-wal` to 1,190 MiB without
# it and to 165 MiB with it, and took 254 s with it against 137 s without; on 1.5.0 the log passed
# 1 GiB in 9 s, and in an issue pod on 2026-11-26 it passed 15 GB and filled the disk. The warm-up
# sets it for its own builds too (internal/workspace's codegraphEnvironment). No
# PUPPETEER_EXECUTABLE_PATH:
# Oh My Pi picks its browser by that variable first, else the first of google-chrome-stable,
# google-chrome, chromium, chromium-browser and chrome on PATH (then /usr/bin/chromium and its
# neighbours), and downloads its own Chrome for Testing only with none of those. The image's
# chromium launcher is found on PATH and installs our exact pin on first use, not OMP's default.
# The capability check runs the same resolution with --version, which downloads nothing
# (`browser`, image.go). The variable stays the operator's: every variable this ENV sets
# is one runtime.kubernetes.pod.env is refused (sandbox/operatorpod.go ImageEnv), and an operator
# pod naming another browser is exactly what the probe should check, not refuse.
ENV OMP_PROFILE=legion \
    LEGION_OMP_PATH=/opt/omp/bin/omp \
    HOME=/home/legion \
    USER=legion \
    DO_NOT_TRACK=1 \
    CODEGRAPH_NO_WAL_DEFER=1 \
    PATH=/opt/legion/bin:/opt/omp/bin:/opt/codegraph/bin:/usr/local/bin:/usr/bin:/bin
# Numeric uid:gid (user `legion`, created above) so Kubernetes `runAsNonRoot` can verify it from the
# image alone.
USER 1000:1000
WORKDIR /home/legion
# 1. Every copied binary runs on this base (they were built or fetched on bookworm; trixie's glibc is
#    newer, so they do — proven here, not assumed), and git is new enough for jj.
#    mise answers --version with MISE_CACHE_DIR and MISE_DATA_DIR in the step's scratch directory:
#    the call writes its version check's cache and a migrations marker into those two, which under
#    HOME this layer would keep.
# 2. jj's git backend must accept the git on this image: `jj git clone` of a scratch bare repository
#    runs jj's `git fetch --porcelain` subprocess exactly as `legion workspace-init` does in the init
#    container, with no network. A git older than 2.42 fails it (`Git does not recognize required
#    option: porcelain`), which is how bookworm's 2.39.5 shipped in an image that passed every probe:
#    `legion probe-image` never runs jj, and the daemon host's own git is newer.
# 3. Link the CodeGraph plugin's frozen install, /opt/omp-plugins/node_modules/@bopstack/pi-codegraph,
#    into the legion profile: `omp plugin link` symlinks that directory into the profile's
#    plugins/node_modules and records it enabled in omp-plugins.lock.json, resolving nothing from a
#    registry (an npm spec given to `omp plugin install` runs `bun install` in the profile with no
#    lockfile, which is how a dependency published moments before a build once failed it). Link it
#    and nothing else: /opt/legion/pi-envoy and /opt/legion/pi-legion are the two roots a
#    pod names as Oh My Pi's explicit extensions (--extension, discovery on;
#    packages/daemon/internal/runtime/sandbox/manifest.go agentArgv), and must never be linked into
#    the profile too. Oh My Pi loads an installed plugin and an explicit one by their own paths, so a
#    plugin that is both loads twice — its factory runs twice in every role. The pod lane's probe in
#    the final step refuses an image whose pi-envoy loads twice (the Envoy interface counts its
#    publishers); a re-linked pi-legion alone it cannot see, since that plugin's load marker is one
#    object the second load overwrites — so the two links come and go together, here. Loading both
#    from the profile instead, as a pane does, would stop the image probe certifying the two roots by
#    path (bootgate.go's pod lane reads the explicit root's manifest for the contract and holds
#    pi-envoy to its root): explicit roots and an unlinked profile are one decision. This is OMP's
#    first run in the image, so the CodeGraph link also extracts OMP's native module from the
#    binary (no network) into /home/legion/.omp/natives/<version>-<digest prefix>/ (the version and
#    the first 12 hexadecimal digits of the embedded addons' digest; getNativesDir in
#    @oh-my-pi/pi-natives native/natives-dir.js names .omp/natives, since the build sets none of
#    PI_NATIVES_DIR, OMP_DOWNLOAD_ROOT, XDG_CACHE_HOME and OMP_CONFIG_ROOT) — the build's success is
#    the check. From 18.11.0 OMP writes only the variant the CPU selects, so this is the build runner's
#    (ubuntu-24.04, AVX2), 125 MiB; this layer ships it, so a pod whose node selects the same
#    variant extracts nothing, while a node that selects the other has each role write that one into
#    its own home overlay's upper layer, on the pod's role-homes volume, at its first OMP run: one
#    copy for each role of an issue pod. The probes in the final step never wait on it.
# Any failure fails the build: a broken image never publishes. The pinned omp must list
# --session-id in its help, which the fork's 18.18.6 builds do from 18.18.6-sami.20261117-074351
# on: a pin older than that, such as 18.18.6-sami.20261117-013345, fails here. Nothing of Legion's
# passes the flag yet; the check is a floor on the pin and does not prove the session leases that
# OMP_SESSION_EXCLUSIVE relies on, which come with 18.18.6-sami.20261118-101239.
# Its `mise --version` runs on empty cache and data directories, and CI=true keeps it local, for
# the reason the tools stage's own `mise --version` gives: without it, mise asks mise.jdx.dev for a
# newer release.
RUN set -eu; \
    bun --version; omp --version; omp --help | grep -q -e '--session-id'; jj --version; gh --version; git --version; codegraph --version; \
    scratch="$(mktemp -d)"; \
    MISE_CACHE_DIR="$scratch/mise-cache" MISE_DATA_DIR="$scratch/mise-data" CI=true mise --version; \
    git init --quiet --bare "$scratch/origin.git"; \
    jj git clone "$scratch/origin.git" "$scratch/clone"; \
    rm -rf "$scratch"; \
    omp plugin link /opt/omp-plugins/node_modules/@bopstack/pi-codegraph; \
    rm -rf /home/legion/.omp/profiles/legion/logs
# The warm Go module cache: the download cache the go-modules stage filled from go.work's module files
# (its zips, .mod and .info files and their hashes). It lands at the module cache a go with no
# GOMODCACHE in its environment reads, /home/legion/go/pkg/mod: HOME is /home/legion, and GOPATH is
# its default, $HOME/go. The extracted module trees stay out of the image. go extracts what a build
# needs from these zips, and a role's GOMODCACHE is the issue volume anyway (the toolchain stage's
# go.env paragraph), so the image carries the one form both uses read: 380 MiB of download cache,
# 419 module zips with their .mod, .info and hash files, rather than the 2.2 GiB of the whole
# module cache, which is that download cache and the extracted trees together.
# --chown makes the cache the runtime user's. Its files are mode 0644 in mode 0755 directories,
# which is what lets a role add a module the cache does not hold. The read-only 0444 files and 0555
# directories of a module cache are in the extracted trees, which this is not. The COPY comes after
# the probe layer, which reads no module, and before the toolchain step, which checks the cache, in
# the order the toolchain's comment gives.
COPY --from=go-modules --chown=1000:1000 /gomodcache/cache/download /home/legion/go/pkg/mod/cache/download
# Corepack resolves a project with no `packageManager` to the pnpm and yarn it ships as defaults,
# never to npm's newest release, so every place the image runs (a pod, `docker run`, the check below)
# gets one version until the Node pin moves. It is image ENV, not a pod variable, for that reason.
# AWS_CA_BUNDLE makes the AWS CLI use Debian's current system roots. Its vendored bundle has no
# trust path for example.com's current chain after the compromised AAA root is removed, while the
# system bundle trusts that chain and holds neither the emSign nor the AAA root.
# CGO_ENABLED=0 keeps cgo off by default now that gcc is on PATH (the apt line above says why gcc is
# there), for every process that inherits the image's environment: the bash tool, subagents, and go
# test's test binaries. The toolchain stage's go.env line alone would not reach two of them: a go/build
# reader such as go/types' source importer (packages/daemon/internal/supervise/table_test.go) reads only
# the process environment, never go.env, so this ENV is what makes its cgo setting match the go
# command's; and a toolchain Go switches to for GOTOOLCHAIN or a go.mod `toolchain` line has its own
# go.env, which lacks the line. A role opts in per command, `CGO_ENABLED=1 go test -race …`;
# `go env -w CGO_ENABLED=1` does not override it, since Go ranks the environment above its go env file;
# and as image ENV a deployment's runtime.kubernetes.pod.env may not set it (sandbox/operatorpod.go
# ImageEnv).
ENV AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt COREPACK_DEFAULT_TO_LATEST=0 CGO_ENABLED=0
# The toolchain step: every toolchain command runs as the runtime user from the image PATH, the
# corepack shims fetching their shipped default pnpm and yarn, with TMPDIR, COREPACK_HOME,
# XDG_CONFIG_HOME, CLOUDSDK_CONFIG and AZURE_CONFIG_DIR in a scratch directory the step removes, so
# the layer keeps nothing (go, gofmt and
# gopls write Go telemetry counters under the user config directory on every run, local mode being
# Go's default; XDG_CONFIG_HOME is where they look for it). The image's own Python is checked here,
# python3 --version, and so is the PyYAML the gates import, `python3 -c 'import yaml'`;
# uv still installs each project's own at run time. `go version` alone would pass
# with a GOROOT go cannot find, and every `go build` would then fail, so the step requires GOROOT to
# resolve to /opt/go through the /usr/local/bin/go symlink. gcc answers --version and is checked beside
# go, whose cgo (and so whose race detector) needs it. The step then reads cgo's default with
# CGO_ENABLED removed from the environment (XDG_CONFIG_HOME in scratch, so no `go env -w` file is
# read), where only /opt/go/go.env's line holds it at 0, so the build fails if that line, the default
# a scrubbed environment depends on, is ever lost. It reads GOPROXY the same way, with GOPROXY
# removed from the environment, and requires the line the toolchain stage wrote into the same
# go.env: the warm module cache reaches a role through that line alone. It then requires the cache
# to carry no `@v/list` and no `@latest` file. One of those files would answer every version query
# of every repository a role opens with the versions this image pinned, and the fall-through to
# proxy.golang.org happens on an error alone (the go-modules stage says more). It then holds the cache
# itself to the runtime user and to a writable download directory. A role that cannot write there
# cannot add a module the cache does not hold. The step prints how many modules the cache carries.
# gofmt takes no --version; formatting a
# line from stdin is its check. pyright-langserver takes none either (it opens its LSP connection
# first and refuses without --stdio), so `pyright --version`, the same package's CLI, answers for it.
# Being its own layer above `legion`, it reruns only when the toolchain or a layer before it changes,
# so a commit that only rebuilds `legion` fetches nothing from a registry. pnpx is `pnpm dlx`, which
# takes no --version; its --help, whose first line names the pnpm version, is the check. `kubectl
# version --client` reports the client alone: it reads no kubeconfig and contacts no API server. socat
# answers -V, not --version, with its compiled-in features after the version line; the step prints
# that line alone. ssh-keygen takes no --version (its -V is the certificate-validity option), so it
# generates a throwaway ed25519 key in the scratch directory, which -l fingerprints and the step
# removes. flock answers --version; it is on this line because an installing launch's rendered
# install serialises on the issue's shared bun install cache with it.
# psql, redis-cli and sqlite3 answer --version, psql's being the Debian Perl wrapper, which resolves
# because perl-base is in the image; nc takes no --version, its -h printing usage and exiting 0, and
# it is checked under `nc`, the name the alternatives system installs, never nc.openbsd; and dig -v
# prints its version on stdout, measured in a pod of this image (`dig -v 2>/dev/null` prints
# `DiG 9.20.30-1~deb13u1-Debian`, `dig -v 2>&1 >/dev/null` prints nothing), so the step takes it as
# it comes. `unzip -v` prints its banner and exits 0, while yq is checked with `--version`, not
# `-v`, which is mikefarah's verbose flag: it emits `level=DEBUG` lines and reads stdin rather than
# printing a version. Read from trixie's sources: `xz --version` prints `xz (XZ Utils) 5.8.1` and
# `liblzma 5.8.1` on stdout and exits 0; pigz 2.8's `--version` is `puts(VERSION); exit(0)`, so it
# prints `pigz 2.8` on stdout and exits 0; zstd 1.5.7's `--version`, in programs/zstdcli.c, is
# `printVersion(); CLEAN_RETURN(0);`, so it exits 0 after printing on stdout, through DISPLAYOUT,
# `*** Zstandard CLI (64-bit) v1.5.7, by Yann Collet ***`; and bzip2 1.0.8's `--version` is
# `{ license(); exit(0); }`, where license() writes its version line and the license text to
# stderr, so the step keeps stderr in a scratch file and prints its first line alone, as it does
# busybox's --help below. A pipe would hide bzip2's exit status, because this RUN does not set
# pipefail. When bzip2 fails, the step prints that file to stderr before it stops: dash writes a
# missing command's `not found` line to the redirected stderr, where the build log would not show
# it.
# tmux answers -V. busybox takes no --version: its --help, whose first line names the version
# (`BusyBox v1.37.0 (Debian 1:1.37.0-6+b9) multi-call binary.`, measured on trixie's package),
# exits 0, so the step prints that line alone, as it does pnpx's. `gcloud --version`, `bq version`
# and `az version` print their versions with their configuration in the scratch directory
# (CLOUDSDK_CONFIG, AZURE_CONFIG_DIR), so nothing lands in the runtime user's home; `az version`
# fetches the newest versions to compare on every call (packages/daemon/docker/azure-cli/az says
# when azure-cli does). The step then reads the SDK's two installation properties back through
# gcloud, from a configuration directory that sets neither, so each value it requires — Debian's
# root bundle for core/custom_ca_certs_file, `true` for component_manager/disable_update_check —
# answers from the installation the toolchain stage configured. gcloud stores a property as the
# text `config set` was given and `config get-value` prints that text back, so the step compares
# the `true` the toolchain stage set (measured with SDK 594.0.0: `true` prints `true`, `True`
# prints `True`).
# agent-browser answers --version, and `agent-browser skills path core`, run through the wrapper on
# PATH as a role runs it, must print /opt/agent-browser/skill-data/core: the core guide
# ce-dogfood's driver loads with `agent-browser skills get core` before its first browser command,
# which the binary finds in its own directory's parent, so an image whose binary no longer finds
# the skill files fails here. Neither command starts agent-browser's daemon or a browser: the
# pinned release's cli/src/main.rs answers both before it reaches a daemon.
# The PostgreSQL sample config must preload pg_textsearch: initdb copies it into every cluster that
# names no preload of its own, the browser harness's own included (DISPATCH_E2E_PG_BIN in an issue
# pod), and legion-testpg below passes the preload on its command line, so its run would pass
# without the sample's line.
# legion-testpg runs here for real, not as a version print: it initdbs a cluster in the scratch
# directory as the runtime user and starts it. As the DSN's non-superuser, it makes a database
# from template1, checks both extensions and the preload setting, and repeats pg_textsearch's
# CREATE EXTENSION IF NOT EXISTS as a migration would. It stops the server with `legion-testpg
# stop`, a fast shutdown it waits for before later steps use or remove the data directory.
# It then makes the server's log mode 000, as a role that remounts its view of the bound log
# read-write can, and runs `ensure` again over the stopped cluster: the restart must put the log
# back to mode 600 and serve the DSN, where a start that wrote the log as it found it would fail at
# its first write, and that server is stopped the same way. An issue pod's launcher runs the same
# command, so a build whose server package, extension or script no longer works fails here rather
# than at every role's start in every pod. The DSN is the one this image's own launcher serves to
# every role of an issue pod: a loopback host, no password, and legion_test for both the login and
# the database — the non-superuser role `ensure` creates, not the cluster's own superuser, and the
# database `ensure` creates with that role as its owner. Right after the first `ensure` the step
# sets session_replication_role to replica as that login: only the SET grant `ensure` gives it
# lets a non-superuser do that, so a script without the grant fails the build here. In the
# database it makes from template1 it checks that the login may name a TOAST table: only the
# USAGE grant on pg_toast that `ensure` gives template1 lets it, so a script without that grant
# fails the build here too.
# The corepack shims are the fetches of this step that retry: each of pnpm, yarn, yarnpkg and pnpx
# pulls the version this corepack ships from the npm registry the first time it runs, a package of
# a few megabytes, so each retries at 120 s an attempt. `gcloud --version` and `bq version` read
# the image: through a proxy refusing every host, each exited 0 having asked it for nothing (SDK
# 594.0.0 in an issue pod, 2026-11-19), and `gcloud config get-value` reads the installation's
# properties. `az version` does reach the network, azcliprod.blob.core.windows.net, for the newest
# versions, and stays bare all the same: azure-cli bounds that read at 10 s itself, catches every
# error of it and exits 0 without it (get_latest_version_from_ame_storage in azure-cli 2.93.0's
# azure/cli/core/util.py; through that proxy it exited 0 in 2.4 s), so a retry around it would wait
# for a failure that never comes, as one around `mise x` would. Every other command here reads the
# image.
RUN permanent='^Error: Server answered with HTTP (401|403|404|410) when performing the request to '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    scratch="$(mktemp -d)"; \
    export TMPDIR="$scratch" COREPACK_HOME="$scratch/corepack" XDG_CONFIG_HOME="$scratch/config" \
      CLOUDSDK_CONFIG="$scratch/gcloud" AZURE_CONFIG_DIR="$scratch/azure"; \
    uv --version; uvx --version; node --version; npm --version; npx --version; corepack --version; \
    aws --version; kubectl version --client; yq --version; \
    gcloud --version; bq version; az version; \
    test "$(gcloud config get-value core/custom_ca_certs_file 2>/dev/null)" = /etc/ssl/certs/ca-certificates.crt; \
    test "$(gcloud config get-value component_manager/disable_update_check 2>/dev/null)" = true; \
    for shim in pnpm yarn yarnpkg; do retry 120 "corepack $shim" "$shim" --version; done; \
    retry 120 "corepack pnpx" pnpx --help > "$scratch/pnpx-help"; sed -n 1p "$scratch/pnpx-help"; \
    go version; goroot="$(go env GOROOT)"; echo "GOROOT: $goroot"; test "$goroot" = /opt/go; gcc --version; \
    test "$(env -u CGO_ENABLED go env CGO_ENABLED)" = 0; \
    test "$(env -u GOPROXY go env GOPROXY)" = 'file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'; \
    modcache=/home/legion/go/pkg/mod/cache/download; \
    test -z "$(find "$modcache" \( -path '*/@v/list' -o -name '@latest' \) -print -quit)"; \
    test "$(stat -c '%U' "$modcache")" = legion; test -w "$modcache"; \
    printf 'go module cache: %s modules\n' "$(find "$modcache" -name '*.zip' | wc -l)"; \
    printf 'package main\n' | gofmt; gopls version; \
    typescript-language-server --version; tsc --version; pyright --version; \
    python3 --version; python3 -c 'import yaml'; curl --version; wget --version; jq --version; chromium --version; \
    test ! -e /usr/bin/chromium; \
    agent-browser --version; ab_core="$(agent-browser skills path core)"; echo "agent-browser skills path core: $ab_core"; \
    test "$ab_core" = /opt/agent-browser/skill-data/core; \
    socat -V > "$scratch/socat-V"; sed -n '/^socat version/p' "$scratch/socat-V"; \
    tmux -V; busybox --help > "$scratch/busybox-help"; sed -n 1p "$scratch/busybox-help"; \
    ssh-keygen -q -t ed25519 -N '' -f "$scratch/probe-key"; ssh-keygen -l -f "$scratch/probe-key.pub"; \
    flock --version; \
    psql --version; redis-cli --version; sqlite3 --version; nc -h; dig -v; unzip -v; \
    xz --version; pigz --version; zstd --version; bzip2 --version 2> "$scratch/bzip2-version" || { cat "$scratch/bzip2-version" >&2; exit 1; }; sed -n 1p "$scratch/bzip2-version"; \
    grep -Fx "shared_preload_libraries = 'pg_textsearch'" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    grep -Fx "pg_textsearch.compress_segments = off" "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/postgresql.conf.sample"; \
    legion-testpg check; \
    probe_dsn='postgres://legion_test@127.0.0.1:5433/legion_test?sslmode=disable'; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    psql -X -q "$probe_dsn" -c 'set session_replication_role = replica'; \
    psql -X -q "$probe_dsn" -c 'create database probe'; \
    probe_db_dsn='postgres://legion_test@127.0.0.1:5433/probe?sslmode=disable'; \
    psql -X -tAq "$probe_db_dsn" -c "select extname from pg_extension where extname = 'vector'" | grep -qx vector; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show shared_preload_libraries')" = pg_textsearch; \
    test "$(psql -X -tAq "$probe_db_dsn" -c 'show pg_textsearch.compress_segments')" = off; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select extversion from pg_extension where extname = 'pg_textsearch'")" = 1.5.1; \
    psql -X -q -v ON_ERROR_STOP=1 "$probe_db_dsn" -c 'create extension if not exists pg_textsearch'; \
    test "$(psql -X -tAq "$probe_db_dsn" -c "select has_schema_privilege('pg_toast', 'USAGE')")" = t; \
    psql -X -q "$probe_dsn" -c 'drop database probe with (force)'; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    chmod 000 "$scratch/testpg/server.log"; \
    LEGION_TESTPG_DIR="$scratch/testpg" LEGION_TEST_PG_DSN="$probe_dsn" legion-testpg ensure; \
    test "$(stat -c %a "$scratch/testpg/server.log")" = 600; \
    test "$(psql -X -tAq "$probe_dsn" -c 'select 1')" = 1; \
    LEGION_TESTPG_DIR="$scratch/testpg" legion-testpg stop; \
    rm -rf "$scratch"
# Claude Code's pin, packages/daemon/docker/claude-code's package.json and package-lock.json, at
# /opt/legion/claude-code (claudeCodePin, packages/daemon/internal/runtime/sandbox/names.go):
# root's, under the root-owned /opt/legion the final step checks, and all of Claude Code this
# image carries. A Claude role's start script copies both into its generation's directory on the
# issue's volume and runs `npm ci --ignore-scripts --omit=dev` from them there, then holds the
# installed binary's --version to this package.json's pin (claudeCodeBlock,
# packages/daemon/internal/runtime/sandbox/plugins.go). After the toolchain step, so a pin bump
# reruns no layer above it.
COPY packages/daemon/docker/claude-code/package.json packages/daemon/docker/claude-code/package-lock.json /opt/legion/claude-code/
# The webkit-check stage's marker, bound from that stage's /out: the RUN prints the launch line it
# holds and fails unless the line starts `webkit: Playwright `. This mount is what makes BuildKit
# build that stage at all, so it is the WebKit gate; the RUN writes nothing into the image. It
# follows the toolchain step and the Claude Code pin, whose inputs change less often than the
# Playwright packages/dispatch locks, and BuildKit reads the mount by content, so a rerun of that
# stage that prints the same line leaves this layer and every one after it cached.
RUN --mount=type=bind,from=webkit-check,source=/out,target=/tmp/webkit-check \
    set -eu; \
    cat /tmp/webkit-check/webkit-check; \
    case "$(cat /tmp/webkit-check/webkit-check)" in \
      "webkit: Playwright "*) ;; \
      *) echo "the webkit-check stage's marker does not start with 'webkit: Playwright '" >&2; exit 1 ;; \
    esac
# The codegraph-text-check stage's marker, bound from that stage's /out: the RUN prints the line
# and fails unless it starts `codegraph-text: `. This mount is what makes BuildKit build that
# stage at all, so it is the CodeGraph text gate; the RUN writes nothing into the image. It
# follows the WebKit marker because its inputs (the plugin and CLI lockfiles, the patch and the
# two test files) change about as often. BuildKit reads the mount by content, so a rerun that
# prints the same line leaves this layer and every one after it cached.
RUN --mount=type=bind,from=codegraph-text-check,source=/out,target=/tmp/codegraph-text-check \
    set -eu; \
    cat /tmp/codegraph-text-check/codegraph-text-check; \
    case "$(cat /tmp/codegraph-text-check/codegraph-text-check)" in \
      "codegraph-text: "*) ;; \
      *) echo "the codegraph-text-check stage's marker does not start with 'codegraph-text: '" >&2; exit 1 ;; \
    esac
# The notices stage's file, after the toolchain step so a notices change never reruns it, and before
# `legion`, which changes on every commit while the notices change only with a dependency, a pin, or
# runtime-base's package set.
COPY --from=notices /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
# The three plugins are root's like the rest of /opt/legion: every role of an issue pod that does not
# install the plugins loads them from here, one container's filesystem, so a role that could write
# them could change the plugin code its siblings load. A launch that installs the plugins loads them
# from the role's state home on the issue volume instead, which every role of the issue can write;
# nothing here covers that copy. The final step refuses an image where anything under them is not
# root's or is writable by anyone else.
COPY --from=plugin /out/pi-envoy /opt/legion/pi-envoy
COPY --from=plugin /out/pi-legion /opt/legion/pi-legion
# claude-envoy, the plugin root a phase worker on the `claude` backend loads: its package root
# beside the two Oh My Pi roots (names.go's claudePluginDir), holding the build of this checkout
# the plugin stage made — `dist/envoy-channel.js`, the worker's one MCP server, and
# `legion/roles/<role>/`, each role's plugins (claudelaunch).
# Every Claude role of an issue pod loads this one copy, so it is root's too.
COPY --from=plugin /out/claude-envoy /opt/legion/claude-envoy
# `legion` goes in after the probe layer and the toolchain: its binary differs on every commit (it
# links the commit), so a new commit rebuilds only the layers from here down, never the probe layer and
# its natives.
COPY --from=go /out/legion /opt/legion/bin/legion
# agent-secrets (packages/envoy/cmd/cipher): the pod's secrets client — the shim
# runs `keygen` before its hello and `renew` after its enrollment, and the agent's tools call it
# from PATH, which /opt/legion/bin leads in the image and in every worker container (the PATH
# mainEnvironment sets in packages/daemon/internal/runtime/sandbox/manifest.go). The daemon's
# Tools.AgentSecrets names this path.
COPY --from=go /out/agent-secrets /opt/legion/bin/agent-secrets
# legion-carry (tools/moves): carries a branch across structural moves with the transforms of
# this image's own commit, so every worker can follow a repository's move maps from PATH.
COPY --from=go /out/legion-carry /opt/legion/bin/legion-carry
# gh in a pod is `legion gh`, first on the image PATH, which runs the real gh at /usr/local/bin/gh
# (LEGION_GH_PATH, which every agent container is told) with GH_CONFIG_DIR at the gh directory of
# the repository the command names, or of its owner where the bundle holds the repository none:
# packages/daemon/docker/gh, the same script a tmux pane's launcher directory holds
# (packages/daemon/internal/runtime/workerbin).
COPY --chmod=0755 packages/daemon/docker/gh /opt/legion/bin/gh
# git in a pod is Legion's wrapper, first on the image PATH. It changes a commit and a push,
# and runs every other command unchanged with the real git at /usr/bin/git, for every role.
# A commit goes to `legion git`, which adds the commit's Omp-Session and Legion-Role
# trailers and then runs the real git. A push runs with `-c core.hooksPath=/opt/legion/githooks`
# in front and every spelling git reads as `--no-verify` taken out, so git's own pre-push hook gets
# the update lines git computed and a role can neither edit that hook nor skip it. The `-c`
# outranks the runtime's core.hooksPath=/dev/null pin, which still holds for every other command
# (mainEnvironment, packages/daemon/internal/runtime/sandbox/manifest.go):
# packages/daemon/docker/git.
COPY --chmod=0755 packages/daemon/docker/git /opt/legion/bin/git
# jj in a pod is Legion's wrapper too, which runs the real jj at /usr/local/bin/jj with the wrapper
# above as jj's git.executable-path on every command line, and again as the line's last layer
# after a push. jj's push is a `git … push --porcelain --no-verify`, so that wrapper is what makes
# the pre-push hook below run for it. Before a `jj git push` or `jj gerrit upload`, aliases and the
# default command expanded as jj expands them, it also checks that the git on PATH is the wrapper
# and refuses a push whose configuration names another git, rather than pushing unchecked. It
# hands a `jj git push` to `legion jj --real /usr/local/bin/jj`, whose push step sets the author of
# a commit the push sends from that commit's Legion-Role trailer, where its rules let it, and which
# then runs the real jj:
# packages/daemon/docker/jj.
COPY --chmod=0755 packages/daemon/docker/jj /opt/legion/bin/jj
# The pre-push hook the git wrapper points git at, in a root-owned directory no role can write:
# it hands git's remote, URL and update lines to `legion leak-check pre-push` and holds no rule of
# its own (packages/daemon/docker/githooks/pre-push, packages/daemon/internal/leakguard). That
# command clears with no check a push that can only write to a path on this machine, and runs the
# leak guard over every other push.
COPY --chmod=0755 packages/daemon/docker/githooks/pre-push /opt/legion/githooks/pre-push
# The push step beside the hook, root's in the same directory: for a push the leak check cleared
# whose destination is on the deployment's trusted list, `legion leak-check pre-push` runs it with
# git's update lines, and it runs each pushed commit's own `bazel/prepush.sh <commit> <ref>`, read
# out of that commit, under one bound of 240 seconds (packages/daemon/docker/githooks/prepush-check).
COPY --chmod=0755 packages/daemon/docker/githooks/prepush-check /opt/legion/githooks/prepush-check
# The push step's work, root's beside it: prepush-check runs it by its path, in a session of its
# own, and it runs each pushed commit's bazel/prepush.sh (packages/daemon/docker/githooks/prepush-work).
COPY --chmod=0755 packages/daemon/docker/githooks/prepush-work /opt/legion/githooks/prepush-work
# The pin of the shared public leak check, re-declared here so the runtime stage can read the
# global ARG above, and exported as a variable of the image: every process the image runs finds
# it. The pod's launcher reads the pin from its own environment and names it to the daemon, and
# each role's `legion worker-shim` reads it from its own before it starts a role's agent
# (packages/daemon/internal/leakguard's TagVariable and Installed). The image is its
# only setter, so a deployment's `runtime.kubernetes.pod.env` may not move it
# (sandbox/operatorpod.go ImageEnv). It goes in after the toolchain and the probe layer, with the
# wrappers above, so a tag bump reruns only these last few layers. The check itself is not in the
# image: it publishes often, and the image build has no credential for the private repository
# that publishes it. The daemon reads it at this tag and pushes it to each pod's launcher.
ARG LEAK_CHECK_TAG
ENV LEGION_LEAK_CHECK_TAG=${LEAK_CHECK_TAG}
ARG GH_STACK_TOOL
# Run the image's own carry from PATH across a split and a rename before the final probe.
# The bind mount ships neither the check script nor its fixture, and the script removes its
# repository, Go build cache and user caches on every exit.
RUN --mount=type=bind,source=packages/daemon/docker/legion-carry-check/check.sh,target=/tmp/legion-carry-check.sh \
    sh /tmp/legion-carry-check.sh
# The final step runs `bazel --version` as a role would, from no workspace, with USE_BAZEL_VERSION
# at ARG BAZEL_VERSION and every proxy at a closed port, so it passes only when bazelisk finds that
# Bazel in its home through ~/.bazeliskrc and downloads nothing.
ARG BAZEL_VERSION
# The final step: /opt/legion, /opt/legion/bin and /opt/legion/githooks are root's with mode 0755,
# so the runtime user can neither rename nor replace what they hold; everything under
# /opt/legion/pi-envoy,
# /opt/legion/pi-legion, /opt/legion/claude-envoy and /opt/legion/gh-extensions is root's and
# writable by no one else, so no role changes the image's copy
# of the plugin code (a launch that installs the plugins loads them instead from the role's state
# home on the issue volume, which every role of the issue can write); the role mount points under
# /var/run/legion are root's, mode 0755 and empty, and the mount point of the pod's test server
# log there, /var/run/legion/testpg.log, is root's, mode 0444 and empty;
# and no file under /usr/lib/openssh or /usr/bin/ssh-agent
# carries a setuid or setgid bit (the apt RUN drops the two openssh-client installs, ssh-keysign's and
# ssh-agent's), so a rebuild of that layer that brings one back fails here.
# /etc/gitconfig holds the four pack settings the runtime stage wrote, at their values: the step
# prints `gitconfig: <key>=<value>` for each, as `git config --system --get` reads it, and fails on
# any other value, a missing key included.
# Then the `legion` on the image PATH is this one, it runs on this base, and it names the
# commit the workflow built. Its `legion version --contracts` is held line by line to
# LEGION_CONTRACT_ORDER, the stamp the go stage linked: `contract` L plus the stamp's count of
# ids, L the greatest number of packages/contracts/fixtures/daemon-api/released-contracts.json
# (bind-mounted from the build context); `order stamped`, for the stamp `v1:` of no entry too;
# and each id of the stamp in its order, the k-th numbered L + k and followed by its slug. A
# `legion` linked with no stamp prints `order id`, so it fails here even where its ids fall in
# the stamp's order. git, jj and gh each resolve to Legion's own wrapper in
# /opt/legion/bin and the step refuses any other path, and behind each one the real binary runs
# and prints its version: /usr/bin/git, /usr/local/bin/jj and /usr/local/bin/gh. The real gh runs
# `gh stack` from a data directory laid out as the shim lays a role's out (a link to
# /opt/legion/gh-extensions/gh-stack under gh/extensions), and it must print the version ARG
# GH_STACK_TOOL pins, so an image whose extension gh cannot find or whose binary is another
# release fails here. So the three
# absolute paths stay as fixed as they were when git and jj were reached by their own names, and
# a pod environment can name all three; what has moved is that a push now passes through the git
# wrapper's hook and a commit through `legion git`. One commit through the PATH's git, in a scratch
# repository under /tmp with a probe identity, LEGION_ROLE=tester and the Oh My Pi session
# image-probe, must carry the lines `Omp-Session: image-probe` and `Legion-Role: tester`. That
# runs the image's own git wrapper with the image's own `legion`, which no pod runs before the
# image rolls out. The pre-push hook and the push step's prepush-check and prepush-work beside it
# are root's, executable, and in the root-owned directory checked above, so no role can edit any
# of them or put another in its place. flock is pinned
# the same way, and for a reason the other gates do not
# cover: the installs Legion renders call it as /usr/bin/flock — the plugin pair's for an
# installing launch (installBlock) and Claude Code's for every Claude launch (claudeCodeBlock), both
# packages/daemon/internal/runtime/sandbox/plugins.go — while the apt line, the toolchain check
# above and the toolchain capability row all ask only that `flock` be on PATH, so a base that kept
# flock and moved it would pass every one of those and fail every such launch. The declaration and
# the use have to agree on the path, and this is where they are held to it. npm is pinned at
# /usr/local/bin/npm for the same reason: claudeCodeBlock calls it by that path, while the
# toolchain check asks only that `npm` be on PATH.
# nc is pinned for the neighbouring reason: it is the one name here the alternatives system
# supplies rather than its own package (netcat-openbsd ships /usr/bin/nc.openbsd), so the
# alternatives link is what the name resolves through and a base that changed it would pass every
# other gate. tar is pinned at /usr/bin/tar because the tar gate reads `command -v tar` before the
# ENV above sets the image PATH: a `tar` that a later PATH entry put first would pass the tar gate
# and fail here. patch is held to /usr/bin/patch, the file trixie's patch package ships, and the
# first line of its --version to `GNU patch `: forced-order.sh of packages/envoy/scripts calls
# `patch` by name with GNU patch's own options (--batch, --forward, --fuzz=0,
# --no-backup-if-mismatch), and no other gate looks for it, the toolchain step and the capability
# rows included, so this is where an image without it fails. The Envoy plugin's `dispatch` shim
# runs its bundled CLI under
# the image's bun and prints its help, so a pi-envoy packed without bin/ or dist/dispatch.js, or an
# image without bun, fails here; that the extension puts bin/ first on an agent's PATH is pi-envoy's
# own test. Then `legion probe-image`, with no LEGION_IMAGE_PROBE_RUN, runs the launch probes of
# the build's run, pi.agents, the session-storage probe and the Claude lane among them, through
# the daemon's own code, loading the plugins the way a Sandbox pod does (--envoy-plugin-root then
# --plugin-root: the two explicit extensions, discovery on, so the profile's CodeGraph plugin and a
# repository's own extensions load beside the two roots; a pi-envoy that loaded twice, a profile
# link beside the explicit root, is refused), holds the Legion plugin to the daemon
# API contract this binary speaks and to the Envoy plugin's interface, and resolves by name every
# task agent and skill Legion's prompts name (shipped in the Legion plugin's agents/, the Envoy
# plugin's dist/skills, and the Legion plugin's own collection of each role's row, which its
# extension makes). It leaves those agents' models unresolved
# (--skip-agent-models): the build has none of the operator's model configuration, which the pod
# brings. --claude-root and --claude-code-pin name the Claude lane's two paths — the image's own,
# which they default to, named here so this line says what it checks: the claude-envoy root's
# built channel server (dist/envoy-channel.js) and every rebuilt role plugin's manifest
# (legion/roles/<role>/<plugin>/.claude-plugin/plugin.json), each a regular file, and that root's manifest held to the
# same daemon API contract the Legion plugin is; and Claude Code's pin at /opt/legion/claude-code,
# which must pin one exact version and lock it and its linux-x64 package with the sha512 integrity
# `npm ci` holds each tarball to — so an image whose Claude worker could not start fails here
# rather than at a pod's first claim. The image carries no Claude Code, and this step fetches none:
# what it proves is that the image is self-consistent, and the fetch itself is proved where it
# happens, by every Claude launch's start script, which fails that launch when the fetch fails or
# does not verify (verifyClaude, packages/daemon/internal/daemon/bootgate.go, says why the probe
# reads the pin rather than installing from it). Then it checks every image-site capability as a
# worker's Oh My Pi would find each:
# `omp setup python --check`; the chromium on PATH (or the browser a PUPPETEER_EXECUTABLE_PATH names)
# with --version; gopls, typescript-language-server and pyright-langserver on PATH; the CodeGraph CLI
# on PATH with its plugin enabled in the profile's lock; and go, gcc, curl, wget, python3, node, bun,
# uv, kubectl, jq, ssh-keygen, flock, psql, redis-cli, sqlite3, nc and dig on PATH with `go version`
# running, and the claude-code row's claude-envoy root and Claude Code pin as the lane held them
# with npm and node on PATH (packages/daemon/internal/capabilities/image.go). It prints the table,
# one `probe-image: capability <name>: <status> (<detail>)` line per row, then
# `probe-image: OK (/opt/omp/bin/omp) session-storage=probed extensions=discovered
# agent-models=skipped capabilities=checked model-fallback=on omp-version=omp/<version>
# omp-session-id=<taken|absent|unread> omp-resume-in-cwd=<taken|absent|unread>
# daemon-api-version=<N>` — both flag marks come from one `omp --help`; `on` is Oh My Pi's
# own default for retry.modelFallback because the build runs under no operator overlay; a probe
# pod reads the operator's value — and a build whose image lacks a capability fails here, the
# probe naming every failure. The daemon's probe Sandbox runs it again at every boot with its own
# contract, on the pod baseline and under the operator's pod, resolving every agent's model, and
# refuses an agent-models=skipped result, before any claim runs on the image
# (packages/daemon/internal/runtime/sandbox/probe.go). That run sets LEGION_IMAGE_PROBE_RUN=boot in
# the probe container's env, which leaves out pi.agents, the session-storage probe and the Claude
# lane, since this step makes them on the same image, and prints session-storage=skipped.
# It needs the natives step 3 extracted, which the cached probe layer above carries. The step leaves no
# residue: Oh My Pi's logs, and the Go telemetry counters the capability check's `go version` writes
# under HOME (the toolchain step's XDG_CONFIG_HOME does not reach a probe that runs as a pod would).
# It keeps one file Oh My Pi writes: `legion probe-image`'s Oh My Pi run creates the legion
# profile's agent/agent.db, which the image must keep while Oh My Pi holds its create race on that
# file (18 failures in 300 starts in a fresh home, 0 in 300 when the file exists). So the step's
# last command fails a build whose image lacks that file or holds it empty.
# Each plugin root's package.json must name the version of this checkout's manifest (bind-mounted
# from the build context, so the image keeps no copy), or the release version a release passes
# (PI_ENVOY_VERSION, PI_LEGION_VERSION): an image whose plugin roots name any other version, or no
# version, fails here.
ARG LEGION_REVISION
ARG LEGION_CONTRACT_ORDER
ARG PI_LEGION_VERSION
ARG PI_ENVOY_VERSION
# Each client plugin's build-commit stamp: the commit this image is built from, written beside the
# bundle of pi-envoy and of claude-envoy, which the plugin names after its NATS connection's name
# (@legion/envoy-client's clientBuild: a plugin this image packs from its checkout carries that
# checkout's manifest version, not a release's), and which legacy-subjects-gate.sh reads from the
# hub's census of connections. Root's and mode 0444, as every plugin file is root's alone (the check
# below). A revision that is no whole commit id writes none. pi-envoy then names its packed
# manifest's version, @sjawhar/pi-envoy@<version>, which the gate judges by that release's tag, not
# by this checkout's commit, so a tag behind the new-form commit shuts it; claude-envoy, which reads
# a version only from a plugin cache's path, names no build, which the gate reads as unknown.
USER root
RUN if printf '%s\n' "$LEGION_REVISION" | grep -Eqx '[0-9a-f]{40}'; then \
      for dir in /opt/legion/pi-envoy/dist /opt/legion/claude-envoy/dist; do \
        printf '%s\n' "$LEGION_REVISION" > "$dir/build-commit" && chmod 0444 "$dir/build-commit"; \
      done; \
    fi
USER 1000:1000
RUN --mount=type=bind,source=packages/pi-envoy/package.json,target=/tmp/source/pi-envoy.json \
    --mount=type=bind,source=packages/pi-legion/package.json,target=/tmp/source/pi-legion.json \
    --mount=type=bind,source=packages/contracts/fixtures/daemon-api/released-contracts.json,target=/tmp/source/released-contracts.json \
    set -eu; \
    for plugin in pi-envoy pi-legion; do \
      case "$plugin" in pi-envoy) want="${PI_ENVOY_VERSION:-}" ;; *) want="${PI_LEGION_VERSION:-}" ;; esac; \
      if [ -n "$want" ]; then source="the release's"; else \
        source="this commit's"; want="$(jq -er '.version | strings' "/tmp/source/$plugin.json")"; \
      fi; \
      have="$(jq -er '.version | strings' "/opt/legion/$plugin/package.json")"; \
      echo "$plugin: /opt/legion/$plugin $have, $source $want"; test "$have" = "$want"; \
    done; \
    for dir in /opt/legion /opt/legion/bin /opt/legion/githooks /var/run/legion /var/run/legion/gh /var/run/legion/private \
      /var/run/legion/state /var/run/legion/agent-secrets; do \
      owner="$(stat -c '%u:%g %a' "$dir")"; echo "$dir: $owner"; test "$owner" = "0:0 755"; \
    done; \
    for dir in /var/run/legion/gh /var/run/legion/private /var/run/legion/state /var/run/legion/agent-secrets; do \
      test -z "$(ls -A "$dir")"; \
    done; \
    testpg_log="$(stat -c '%u:%g %a %s' /var/run/legion/testpg.log)"; echo "/var/run/legion/testpg.log: $testpg_log"; \
    test "$testpg_log" = "0:0 444 0"; \
    for file in /usr/lib/postgresql/18/lib/pg_textsearch.so \
      /usr/share/postgresql/18/extension/pg_textsearch.control /usr/share/postgresql/18/extension/pg_textsearch--*.sql; do \
      owner="$(stat -c '%u:%g %a' "$file")"; echo "$file: $owner"; test "$owner" = "0:0 644"; \
    done; \
    plugins="$(find /opt/legion/pi-envoy /opt/legion/pi-legion /opt/legion/claude-envoy /opt/legion/gh-extensions \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "plugin and gh extension files not root's alone: ${plugins:-none}"; test -z "$plugins"; \
    stat -c '%a %n' /usr/lib/openssh/ssh-keysign /usr/bin/ssh-agent; \
    setid="$(find /usr/lib/openssh /usr/bin/ssh-agent -perm /6000)"; echo "set-id bits: ${setid:-none}"; test -z "$setid"; \
    git="$(command -v git)"; echo "git: $git"; test "$git" = /opt/legion/bin/git; /usr/bin/git --version; \
    for setting in core.packedGitWindowSize=32m core.packedGitLimit=256m pack.windowMemory=64m core.deltaBaseCacheLimit=64m; do \
      key="${setting%%=*}"; value="$(/usr/bin/git config --system --get "$key" || true)"; \
      echo "gitconfig: $key=$value"; test "$key=$value" = "$setting"; \
    done; \
    jj="$(command -v jj)"; echo "jj: $jj"; test "$jj" = /opt/legion/bin/jj; /usr/local/bin/jj --version; \
    hook="$(stat -c '%u:%g %a' /opt/legion/githooks/pre-push)"; echo "pre-push hook: $hook"; \
    test "$hook" = "0:0 755"; test -x /opt/legion/githooks/pre-push; \
    prepush="$(stat -c '%u:%g %a' /opt/legion/githooks/prepush-check)"; echo "prepush-check: $prepush"; \
    test "$prepush" = "0:0 755"; test -x /opt/legion/githooks/prepush-check; \
    prepush_work="$(stat -c '%u:%g %a' /opt/legion/githooks/prepush-work)"; echo "prepush-work: $prepush_work"; \
    test "$prepush_work" = "0:0 755"; test -x /opt/legion/githooks/prepush-work; \
    flock="$(command -v flock)"; echo "flock: $flock"; test "$flock" = /usr/bin/flock; \
    nc="$(command -v nc)"; echo "nc: $nc"; test "$nc" = /usr/bin/nc; \
    tar="$(command -v tar)"; echo "tar: $tar"; test "$tar" = /usr/bin/tar; \
    patch="$(command -v patch)"; patch_version="$(patch --version | sed -n 1p)"; echo "patch: $patch $patch_version"; \
    test "$patch" = /usr/bin/patch; case "$patch_version" in "GNU patch "*) ;; *) exit 1 ;; esac; \
    legion="$(command -v legion)"; echo "legion: $legion"; test "$legion" = /opt/legion/bin/legion; \
    probe="$(mktemp -d)"; git init -q "$probe"; \
    GIT_AUTHOR_NAME='Image probe' GIT_AUTHOR_EMAIL=image-probe@example.invalid \
      GIT_COMMITTER_NAME='Image probe' GIT_COMMITTER_EMAIL=image-probe@example.invalid \
      LEGION_ROLE=tester DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-probe \
      git -C "$probe" commit --allow-empty -q -m probe; \
    message="$(git -C "$probe" log -1 --format=%B)"; printf 'probe commit:\n%s\n' "$message"; \
    printf '%s\n' "$message" | grep -qx 'Omp-Session: image-probe'; \
    printf '%s\n' "$message" | grep -qx 'Legion-Role: tester'; \
    rm -rf "$probe"; \
    gh="$(command -v gh)"; echo "gh: $gh"; test "$gh" = /opt/legion/bin/gh; /usr/local/bin/gh --version; \
    ghdata="$(mktemp -d)"; mkdir -p "$ghdata/gh/extensions"; ln -s /opt/legion/gh-extensions/gh-stack "$ghdata/gh/extensions/gh-stack"; \
    stack="$(XDG_DATA_HOME="$ghdata" XDG_CONFIG_HOME="$ghdata/config" XDG_STATE_HOME="$ghdata/state" XDG_CACHE_HOME="$ghdata/cache" \
      GH_CONFIG_DIR="$ghdata/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_STACK_NO_UPDATE_NOTIFIER=1 GH_TELEMETRY=0 /usr/local/bin/gh stack --version)"; \
    rm -rf "$ghdata"; echo "gh stack: $stack"; test "$stack" = "gh stack version ${GH_STACK_TOOL##*@}"; \
    npm="$(command -v npm)"; echo "npm: $npm"; test "$npm" = /usr/local/bin/npm; \
    bazel="$(command -v bazel)"; echo "bazel: $bazel"; test "$bazel" = /usr/local/bin/bazel; \
    test "$(readlink /usr/local/bin/bazel)" = bazelisk; \
    bazel_files="$(find /usr/local/bin/bazelisk /opt/bazelisk /home/legion/.bazeliskrc \( ! -user 0 -o ! -group 0 -o -perm /022 \) -print)"; \
    echo "bazelisk and Bazel files not root's alone: ${bazel_files:-none}"; test -z "$bazel_files"; \
    bazel_version="$(cd /tmp && USE_BAZEL_VERSION="$BAZEL_VERSION" HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 bazel --version)"; \
    echo "bazel --version: $bazel_version"; test "$bazel_version" = "bazel ${BAZEL_VERSION}"; \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID=image-check HOME=/tmp \
      /opt/legion/pi-envoy/bin/dispatch --help > /tmp/dispatch-help; \
    echo "dispatch: $(sed -n 1p /tmp/dispatch-help)"; grep -q '^Usage: dispatch ' /tmp/dispatch-help; \
    rm /tmp/dispatch-help; \
    agent_secrets="$(command -v agent-secrets)"; test "$agent_secrets" = /opt/legion/bin/agent-secrets; \
    version="$(legion version)"; echo "$version"; \
    expected="legion (devel) commit ${LEGION_REVISION}"; \
    if [ -n "${PI_LEGION_VERSION:-}" ] && [ -n "${PI_ENVOY_VERSION:-}" ]; then \
      expected="$(printf '%s\nplugins @sjawhar/pi-legion %s @sjawhar/pi-envoy %s' "$expected" "$PI_LEGION_VERSION" "$PI_ENVOY_VERSION")"; \
    fi; \
    test "$version" = "$expected"; \
    contracts="$(legion version --contracts)"; echo "$contracts"; \
    last="$(jq -e max /tmp/source/released-contracts.json)"; \
    expected="$(printf '%s\n' "${LEGION_CONTRACT_ORDER:-}" | awk -F, -v l="$last" 'sub(/^v1:/, "") { print "contract", l + NF; print "order stamped"; for (k = 1; k <= NF; k++) print $k, l + k }')"; \
    test "$(printf '%s\n' "$contracts" | awk 'NR > 2 && NF == 3 { print $1, $2; next } 1')" = "$expected"; \
    legion probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy --claude-root /opt/legion/claude-envoy --claude-code-pin /opt/legion/claude-code --skip-agent-models; \
    agent-secrets --help >/dev/null; \
    rm -rf /home/legion/.omp/profiles/legion/logs /home/legion/.config/go; \
    test -s /home/legion/.omp/profiles/legion/agent/agent.db
#
# Last publication gate: inspect the completed filesystem as root, so an unreadable root-owned
# cache cannot hide a browser. Do not run the browser here. The pinned Linux Chrome ELF exports
# ChromeMain (read with readelf --dyn-syms from 158.0.8127.107's verified archive, 2026-12-07).
# Scan ELF contents for that symbol even under a renamed path, not just browser entry points;
# also reject browser resources, Chrome-containing ZIPs and download-cache directories.
# Reads are streamed; unexpected filesystem errors fail closed.
USER root
RUN python3 - <<'PY'
import os
import stat
import zipfile

entries = elf_bytes = elfs = archives = 0
seen = set()
payloads = {
    "chrome_crashpad_handler", "chrome_sandbox", "libwidevinecdm.so",
    "resources.pak", "chrome_100_percent.pak", "chrome_200_percent.pak",
    "icudtl.dat", "v8_context_snapshot.bin",
}
needle = b"ChromeMain\x00"
tail = len(needle) - 1

def refuse(detail):
    raise SystemExit("browser-free image assertion: " + detail)

def walk_error(error):
    refuse(str(error))

for directory, dirs, files in os.walk("/", followlinks=False, onerror=walk_error):
    if directory == "/":
        dirs[:] = [name for name in dirs if name not in {"proc", "sys", "dev"}]
    for name in dirs + files:
        path = os.path.join(directory, name)
        entries += 1
        parts = path.lower().split("/")
        if (path in {"/opt/chromium", "/usr/lib/chromium"}
                or "chrome-linux64" in parts or "widevinecdm" in parts
                or "ms-playwright" in parts or "legion-chrome-for-testing" in parts
                or "/.agent-browser/browsers" in path
                or "/.cache/puppeteer" in path):
            refuse("browser tree or cache at " + path)
    for name in files:
        path = os.path.join(directory, name)
        info = os.lstat(path)
        if not stat.S_ISREG(info.st_mode):
            continue
        if name in payloads:
            refuse("browser payload at " + path)
        if info.st_nlink > 1:
            if (info.st_dev, info.st_ino) in seen:
                continue
            seen.add((info.st_dev, info.st_ino))
        with open(path, "rb") as source:
            magic = source.read(4)
            if magic == b"\x7fELF":
                elfs += 1
                overlap = b""
                while chunk := source.read(1024 * 1024):
                    elf_bytes += len(chunk)
                    if needle in chunk or needle in overlap + chunk[:tail]:
                        refuse("Chrome ELF payload at " + path)
                    overlap = (overlap + chunk[-tail:])[-tail:]
            elif magic == b"PK\x03\x04":
                source.seek(0)
                # Malformed ZIPs in the Go SDK are fixtures, not usable browser archives.
                try:
                    archive = zipfile.ZipFile(source)
                except zipfile.BadZipFile:
                    continue
                archives += 1
                with archive:
                    if any("chrome-linux64/" in item.filename.lower()
                           or "widevinecdm/" in item.filename.lower()
                           for item in archive.filelist):
                        refuse("Chrome archive at " + path)
print(f"browser-free image assertion: OK; {entries} entries, {elfs} ELF files ({elf_bytes} bytes), {archives} ZIP archives; no Chrome payload or downloaded browser cache")
PY
USER 1000:1000
# The Kubernetes runtime sets every container's command explicitly
# (packages/daemon/internal/runtime/sandbox/manifest.go, podkind.go): the init container runs
# `legion workspace-init provision …`, and the main container (`roles` in an issue pod,
# `controller` in the controller's) runs `legion launcher …`, which starts each role's `legion
# worker-shim --connect tcp://<daemon>:<worker_stream_port> --boot-token-file … -- omp --mode rpc …`.
# This ENTRYPOINT therefore only makes `docker run <image> version` and `docker run <image>
# probe-image --plugin-root /opt/legion/pi-legion --envoy-plugin-root /opt/legion/pi-envoy
# --claude-root /opt/legion/claude-envoy --claude-code-pin /opt/legion/claude-code
# --skip-agent-models` work.
ENTRYPOINT ["legion"]
