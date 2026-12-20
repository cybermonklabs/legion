# The merge bot's runner, envoy-merge-bot-runner (packages/envoy/cmd/merge-bot-runner), an image of
# its own. Build context is the repo root, as for docker/Dockerfile.
#
# One runner runs on a host of each architecture and tests a staging push of the merge bot with
# Bazel on the executor service its operator's file names (packages/envoy/README.md, "Merge bot
# runner"). The executor runs the build and test actions; the runner's own host runs what a test
# leg of .github/workflows/ci.yaml runs beside them, from the run's checkout, so the image holds
# those programs:
#   bazel         bazelisk, which the runner finds on PATH and which runs the Bazel the
#                 checkout's .bazelversion names;
#   git, bash     the checkout and the repository's scripts the runner runs
#                 (.github/scripts/edited-migrations-base.sh, graph-checks.sh, leg-evidence.sh,
#                 leg-failed-targets.sh);
#   python3       with PyYAML, for .github/scripts/ci-targets/targets.py and the graph checks;
#   jq            for leg-evidence.sh, leg-failed-targets.sh and bazel/test-inventory.sh;
#   go, gofmt     leg-evidence.sh's `go tool test2json` and the graph checks' `go list`
#                 (.github/scripts/go_build_tags.py), as CI's legs run the Go of packages/envoy/go.mod;
#   bun           the browser row reader, packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts;
#   gcc           with libc6-dev: Bazel configures rules_cc's C toolchain from the client's host,
#                 as CI's runners and the worker image hold one
#                 (.github/docker/browser.Dockerfile says the same of its container jobs).
#
# A Dockerfile of its own rather than a stage of docker/Dockerfile, as merge-window.Dockerfile is:
# the runner compiles its command's packages alone, and .github/scripts/check-image-trigger-paths.sh
# reads every COPY and bind mount of a Dockerfile whatever stage a build stops at. Each COPY and
# bind mount below names a file the image builds from, and the image target that builds this file
# in CI (//packages/envoy:merge_bot_runner_image) holds each of them in its data, so a change to
# any of them runs it.

# Go version must match go.mod. The build stage compiles the runner with this Go, and the runtime
# stage ships the same toolchain at /opt/go: the row's digest is its pin, and check-ci-images.sh's
# rule 7 holds the Go of the row it names to worker.Dockerfile's ARG GO_VERSION.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS go

FROM go AS build

WORKDIR /src

# As docker/Dockerfile's build stage: a `|` falls through to the next source after any error, and
# go.sum holds each module's hash either way.
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include.
RUN apk add --no-cache git

# go-licenses (built from tools/pinned/go-licenses, whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses) in a layer of its own,
# before any source.
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install

# The packages the runner compiles, and nothing else of the module. They are what
# `go list -deps -f '{{if .Module}}{{if .Module.Main}}{{.ImportPath}}{{end}}{{end}}'
# ./cmd/merge-bot-runner` lists of this module, read in packages/envoy with GOWORK=off, GOOS=linux,
# CGO_ENABLED=0 and GOARCH amd64 and arm64 alike, which give the same list. A package the runner
# starts to use is missing here until that command is read again, and the build says so.
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cievidence ./cievidence
COPY packages/envoy/cipheraddr ./cipheraddr
COPY packages/envoy/cmd/merge-bot-runner ./cmd/merge-bot-runner
COPY packages/envoy/consumernames ./consumernames
COPY packages/envoy/httpoutage ./httpoutage
COPY packages/envoy/internal/buildversion ./internal/buildversion
COPY packages/envoy/internal/bus ./internal/bus
COPY packages/envoy/internal/cipher/githubname ./internal/cipher/githubname
COPY packages/envoy/internal/cipher/oauthwire ./internal/cipher/oauthwire
COPY packages/envoy/internal/cipher/proof ./internal/cipher/proof
COPY packages/envoy/internal/cipher/record ./internal/cipher/record
COPY packages/envoy/internal/cipherclient ./internal/cipherclient
COPY packages/envoy/internal/clock ./internal/clock
COPY packages/envoy/internal/contracts ./internal/contracts
COPY packages/envoy/internal/ctxlock ./internal/ctxlock
COPY packages/envoy/internal/dispatch/mergebot/runner ./internal/dispatch/mergebot/runner
COPY packages/envoy/internal/dispatch/mergewindow/conflicts ./internal/dispatch/mergewindow/conflicts
COPY packages/envoy/internal/dpopproof ./internal/dpopproof
COPY packages/envoy/internal/fold ./internal/fold
COPY packages/envoy/internal/googleidentity ./internal/googleidentity
COPY packages/envoy/internal/id ./internal/id
COPY packages/envoy/internal/logging ./internal/logging
COPY packages/envoy/internal/nettimeout ./internal/nettimeout
COPY packages/envoy/internal/oauthrefusal ./internal/oauthrefusal
COPY packages/envoy/internal/oidc ./internal/oidc
COPY packages/envoy/internal/redact ./internal/redact
COPY packages/envoy/internal/redirects ./internal/redirects
COPY packages/envoy/internal/serverwait ./internal/serverwait
COPY packages/envoy/legiontasks ./legiontasks
COPY packages/envoy/listenerwire ./listenerwire
COPY packages/envoy/natsconn ./natsconn
COPY packages/envoy/natscred ./natscred
COPY packages/envoy/natsgrant ./natsgrant
COPY packages/envoy/natsurl ./natsurl
COPY packages/envoy/natsversion ./natsversion
COPY packages/envoy/programfile ./programfile
COPY packages/envoy/tlsalert ./tlsalert
COPY packages/envoy/topology ./topology

# /out/go-notices: the licenses of what merge-bot-runner compiles in, the Go standard library and
# runtime among them; the tools stage assembles the image's notices from it. Fails the build when
# a license cannot be determined.
RUN mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o /out/merge-bot-runner ./cmd/merge-bot-runner \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/go-notices ./cmd/merge-bot-runner

# The pinned tools the runner's steps run, bazelisk, bun and jq: each the row of
# .github/ci-tools.yaml for the architecture this stage builds on, fetched by
# .github/scripts/fetch-ci-tool.sh, as every script outside .github/actions fetches a row's tool.
# Its helper, .github/scripts/ci-tools.sh, reads the row's primary source, then its second source
# where the primary serves no bytes, and refuses bytes whose sha256 is not the row's digest. This
# file names no version and no digest of its own, so the image installs what CI's legs install,
# and a row's bump is the image's at its next build. Each fetch prints the row it read and the
# source that served it. Then the image's /usr/share/doc/legion/THIRD_PARTY_NOTICES: the Go
# modules the runner compiles in, and each prebuilt tool's license file at its pinned release,
# fetched as worker.Dockerfile's notices stage fetches them.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS tools

# curl fetches; python3 with PyYAML is how ci-tools.sh reads a row.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl python3 python3-yaml \
    && rm -rf /var/lib/apt/lists/*

# The four files bound at their repository paths under /repo, where fetch-ci-tool.sh finds its
# helper beside it and the helper the manifest above it. /in/versions keeps each tool's version as
# its row names it, for the license fetches below: the x86_64 rows', which the -aarch64 rows and
# bun-linux-aarch64 carry too (.github/scripts/check-ci-tools.sh holds an -aarch64 row's version
# to its base row's, and every bun row's to .bun-version). The bun and jq the fetches installed
# answer those versions, or the build fails.
RUN --mount=type=bind,source=.github/scripts/fetch-ci-tool.sh,target=/repo/.github/scripts/fetch-ci-tool.sh \
    --mount=type=bind,source=.github/scripts/ci-tools.sh,target=/repo/.github/scripts/ci-tools.sh \
    --mount=type=bind,source=.github/ci-tools.yaml,target=/repo/.github/ci-tools.yaml \
    --mount=type=bind,source=.bazelversion,target=/repo/.bazelversion \
    set -eu; \
    for tool in bazelisk bun jq; do bash /repo/.github/scripts/fetch-ci-tool.sh "$tool" "/out/bin/$tool"; done; \
    # The Bazel the checkout's .bazelversion pins, where bazelisk finds it without a download:
    # its row's binary under its own digest, with the metadata file bazelisk reads for the version
    # (setup-bazel's layout). The runner passes that home and digest to every Bazel command
    # (BAZELISK_HOME, BAZELISK_VERIFY_SHA256), so a download it would make after all is refused.
    bazel_row=bazel; case "$(uname -m)" in aarch64 | arm64) bazel_row=bazel-aarch64 ;; esac; \
    bazel_version=$(bash -c '. /repo/.github/scripts/ci-tools.sh && ci_tools_field "$1" version' _ "$bazel_row"); \
    bazel_digest=$(bash -c '. /repo/.github/scripts/ci-tools.sh && ci_tools_digest "$1"' _ "$bazel_row"); \
    pinned=$(tr -d '[:space:]' < /repo/.bazelversion); \
    [ "$bazel_version" = "$pinned" ] || { echo "tools: .bazelversion pins $pinned and the $bazel_row row is $bazel_version" >&2; exit 1; }; \
    machine=$(uname -m); case "$machine" in aarch64) machine=arm64 ;; esac; \
    mkdir -p "/out/bazelisk/downloads/sha256/$bazel_digest/bin" /out/bazelisk/downloads/metadata/bazelbuild; \
    bash /repo/.github/scripts/fetch-ci-tool.sh bazel "/out/bazelisk/downloads/sha256/$bazel_digest/bin/bazel"; \
    printf '%s' "$bazel_digest" > "/out/bazelisk/downloads/metadata/bazelbuild/bazel-$bazel_version-linux-$machine"; \
    version() { bash -c '. /repo/.github/scripts/ci-tools.sh && ci_tools_field "$1" version' _ "$1"; }; \
    bazelisk=$(version bazelisk); bun=$(version bun-linux-x64); jq=$(version jq); bazel=$bazel_version; \
    for pinned in "$bazelisk" "$bun" "$jq" "$bazel"; do \
      case "$pinned" in "" | *[!A-Za-z0-9._-]* | *..*) echo "tools: a row's version is '$pinned', which is no version of [A-Za-z0-9._-] without '..'" >&2; exit 1 ;; esac; \
    done; \
    installed=$(/out/bin/bun --version); [ "$installed" = "$bun" ] || { echo "tools: bun says $installed, and its row pins $bun" >&2; exit 1; }; \
    installed=$(/out/bin/jq --version); [ "$installed" = "jq-$jq" ] || { echo "tools: jq says $installed, and its row pins $jq" >&2; exit 1; }; \
    mkdir -p /in; \
    printf 'bazelisk=%s\nbun=%s\njq=%s\nbazel=%s\nbazel_digest=%s\n' "$bazelisk" "$bun" "$jq" "$bazel" "$bazel_digest" > /in/versions

# The license fetches depend only on the versions, so they come before the build stage's notices,
# in a layer a source change reuses. Go's version is the first line of the toolchain's own VERSION.
COPY --from=go /usr/local/go/VERSION /in/go-VERSION
RUN set -eu; \
    . /in/versions; \
    go_tag=$(sed -n 1p /in/go-VERSION); \
    case "$go_tag" in go[0-9]*) ;; *) echo "tools: /usr/local/go/VERSION of the go stage starts '$go_tag', which is no go<version> tag" >&2; exit 1 ;; esac; \
    gh_raw_url() { printf 'https://raw.githubusercontent.com/%s/%s/%s' "$1" "$2" "$3"; }; \
    fetch() { curl --retry 1 --retry-all-errors -fsSL "$(gh_raw_url "$1" "$2" "$3")" -o "/in/$4"; }; \
    fetch golang/go "$go_tag" LICENSE go-LICENSE; \
    fetch bazelbuild/bazelisk "v${bazelisk}" LICENSE bazelisk-LICENSE; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "$(gh_raw_url bazelbuild/bazelisk "v${bazelisk}" go.mod)"; \
    printf 'bazelisk links Go modules whose license texts its binary does not carry. They are the modules listed in\nhttps://github.com/bazelbuild/bazelisk/blob/v%s/go.mod, the module file of the release this image installs; the\nlicense of each is published with its source and shown on pkg.go.dev.\n' "$bazelisk" > /in/bazelisk-modules; \
    fetch oven-sh/bun "bun-v${bun}" LICENSE.md bun-LICENSE.md; \
    fetch jqlang/jq "jq-${jq}" COPYING jq-COPYING; \
    fetch bazelbuild/bazel "${bazel}" LICENSE bazel-LICENSE; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "https://github.com/bazelbuild/bazel/tree/${bazel}/third_party"; \
    printf 'Bazel embeds third-party software whose license texts its binary does not carry. Each is in\nhttps://github.com/bazelbuild/bazel/tree/%s/third_party, the third_party directory of the release this image\nseeds, with its license beside its source.\n' "$bazel" > /in/bazel-third-party; \
    curl --retry 1 --retry-all-errors -fsSIo /dev/null "https://github.com/jqlang/jq/tree/jq-${jq}/modules"; \
    printf 'jq links Oniguruma, the regular expression library its release binaries build from the modules/oniguruma\nsubmodule of https://github.com/jqlang/jq/tree/jq-%s/modules. Its license is the COPYING of\nhttps://github.com/kkos/oniguruma at the commit that submodule names.\n' "$jq" > /in/jq-oniguruma; \
    printf '%s\n' "$go_tag" > /in/go-tag

COPY scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY --from=build /out/go-notices /in/go-notices
RUN set -eu; \
    . /in/versions; \
    go_tag=$(cat /in/go-tag); \
    assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion merge bot runner image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/merge-bot-runner" /in/go-notices \
      "Go ${go_tag#go}, /opt/go (go and gofmt at /usr/local/bin): LICENSE of github.com/golang/go at ${go_tag}" /in/go-LICENSE \
      "bazelisk v${bazelisk}, /usr/local/bin/bazelisk (and /usr/local/bin/bazel, a link to it): LICENSE of github.com/bazelbuild/bazelisk at v${bazelisk}" /in/bazelisk-LICENSE \
      "bazelisk: the Go modules it links" /in/bazelisk-modules \
      "Bun ${bun}, /usr/local/bin/bun: LICENSE.md of github.com/oven-sh/bun at bun-v${bun}" /in/bun-LICENSE.md \
      "jq ${jq}, /usr/local/bin/jq: COPYING of github.com/jqlang/jq at jq-${jq}" /in/jq-COPYING \
      "jq: the Oniguruma it links" /in/jq-oniguruma \
      "Bazel ${bazel}, /opt/bazelisk/downloads/sha256/${bazel_digest}/bin/bazel, the Bazel bazelisk runs: LICENSE of github.com/bazelbuild/bazel at ${bazel}" /in/bazel-LICENSE \
      "Bazel: the third-party software it embeds" /in/bazel-third-party

# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

# The runner's user and group, 10001. Its passwd home, /var/lib/merge-bot-runner/home, is one the
# image does not make, and the runner's children do not use it: the runner gives each command it
# runs a HOME of its own on the volume (<workdir>/<arch>/home). The pod mounts the runner's volume
# at /var/lib/merge-bot-runner (its checkout, Bazel's output base and its runs,
# MERGE_BOT_RUNNER_WORKDIR), mounts an emptyDir at /tmp, and keeps the root filesystem read-only.
# The directory below is the mount point, the user's alone where no volume is mounted.
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git python3 python3-yaml gcc libc6-dev \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 10001 merge-bot-runner \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /var/lib/merge-bot-runner/home --shell /usr/sbin/nologin merge-bot-runner \
    && install -d -o 10001 -g 10001 -m 0700 /var/lib/merge-bot-runner

# The Go toolchain of the go stage, root's like every program here; go finds its GOROOT, /opt/go,
# by resolving the /usr/local/bin/go link (cmd/go's findGOROOT), so the image sets no GOROOT.
# bazelisk is on PATH as `bazel` and `bazelisk`, as in the worker image.
COPY --from=go /usr/local/go /opt/go
COPY --from=tools /out/bin/ /usr/local/bin/

# Each program the runner's steps run answers from PATH on this base, and `bazel` is bazelisk, or
# the build fails here: the Go copied from the Alpine image among them, whose test2json runs with a
# build cache of its own that the step removes. bazelisk is not run, since with no Bazel in its
# cache it would download one; its fetch held it to its row's digest.
RUN set -eu; \
    ln -s bazelisk /usr/local/bin/bazel; \
    ln -s /opt/go/bin/go /opt/go/bin/gofmt /usr/local/bin/; \
    bazel=$(command -v bazel); echo "bazel: $bazel -> $(readlink -f "$bazel")"; \
    test "$bazel" = /usr/local/bin/bazel; test "$(readlink -f "$bazel")" = /usr/local/bin/bazelisk; \
    scratch=$(mktemp -d); \
    GOCACHE="$scratch/cache" GOENV=off go version; \
    goroot=$(GOCACHE="$scratch/cache" GOENV=off go env GOROOT); echo "GOROOT: $goroot"; test "$goroot" = /opt/go; \
    GOCACHE="$scratch/cache" GOENV=off GOTOOLCHAIN=local go tool test2json < /dev/null; \
    rm -rf "$scratch"; \
    echo "bun $(bun --version)"; jq --version; git --version; bash --version | sed -n 1p; \
    python3 -c 'import sys, yaml; print("python3", sys.version.split()[0], "PyYAML", yaml.__version__)'; \
    gcc --version | sed -n 1p

# The bazelisk home the runner's commands read: the pinned Bazel alone, owned by the runner's user
# so bazelisk writes its own files beside it. The runner reads the one digest under it, holds any
# download bazelisk would still make to that digest (BAZELISK_VERIFY_SHA256 of every command of a
# run), and refuses to start when these bytes are not it.
COPY --from=tools --chown=10001:10001 /out/bazelisk /opt/bazelisk
ENV BAZELISK_HOME=/opt/bazelisk
RUN set -eu; \
    digest=$(ls /opt/bazelisk/downloads/sha256); \
    echo "$digest  /opt/bazelisk/downloads/sha256/$digest/bin/bazel" | sha256sum -c -; \
    echo "bazel: the pinned $(cat /opt/bazelisk/downloads/metadata/bazelbuild/bazel-*-linux-*) under $BAZELISK_HOME"

COPY --from=build /out/merge-bot-runner /usr/local/bin/merge-bot-runner
COPY --from=tools /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES

# The legion commit the image is built from, as the Envoy image's label: the release passes its
# github.sha; a pull request's build passes none.
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

USER 10001:10001

# 8790, the runner's private API (MERGE_BOT_RUNNER_LISTEN's default), and 8791, its public archive
# listener.
EXPOSE 8790 8791

ENTRYPOINT ["/usr/local/bin/merge-bot-runner"]
