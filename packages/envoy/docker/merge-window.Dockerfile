# The merge window's conflict worker, envoy-merge-window (packages/envoy/cmd/merge-window), an image
# of its own. Build context is the repo root, as for docker/Dockerfile.
#
# A Dockerfile of its own rather than a stage of docker/Dockerfile: the worker compiles the
# standard library, mergewindow/conflicts and internal/logging alone, so it needs none of the
# Envoy image's web stage or other binaries, and .github/scripts/check-image-trigger-paths.sh
# reads every COPY of a Dockerfile whatever stage a build stops at. Each COPY below names a file
# the worker builds from, and the image target that builds this file in CI
# (//packages/envoy:merge_window_image) holds each of them in its data, so a change to any of them
# runs it.

# The modules go-licenses links (tools/pinned/go-licenses), in the form a GOPROXY serves, which the
# go-licenses build below reads before any other source. This file leaves the stage empty, so a
# build that names no context of this name reads them from GOPROXY's sources, as the release's
# build does. The image target names the declared tree (@go_module_proxy_go_licenses, MODULE.bazel)
# and GOPROXY=off, so its build reads no module proxy. What keeps every build off the checksum
# database is go.sum: each go command here runs in readonly mode, and the go.sum of each module it
# builds holds every module it reads, so go checks each against go.sum and asks sum.golang.org
# nothing (a module go.sum lacked would fail the build, not be looked up). The image target also
# passes GOSUMDB=off, so no later go command in its build can ask.
FROM scratch AS go-licenses-modules

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

# As docker/Dockerfile's build stage: a `|` falls through to the next source after any error, and
# go.sum holds each module's hash either way. Build arguments, which the image target sets to off;
# GOSUMDB has no default here, so the release's build keeps Go's.
ARG GOPROXY=https://proxy.golang.org|direct
ARG GOSUMDB

# The direct fallback uses Git, which the Alpine Go image does not include. A build whose GOPROXY
# names no direct source fetches nothing with Git, so it installs none.
RUN case "$GOPROXY" in *direct*) apk add --no-cache git ;; esac

# go-licenses (built from tools/pinned/go-licenses, whose go.mod and go.sum
# go-third-party-notices.sh finds at /usr/local/tools/pinned/go-licenses) in a layer of its own,
# before any source. A `,` after the go-licenses-modules tree falls through to GOPROXY only for a
# file the tree lacks.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN --mount=type=bind,from=go-licenses-modules,target=/go-licenses-modules \
    GOPROXY="file:///go-licenses-modules,$GOPROXY" go-third-party-notices.sh --install

# The packages the worker compiles, and nothing else of the module: the command, the conflict
# method and the log handler, each importing the standard library alone.
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/merge-window ./cmd/merge-window
COPY packages/envoy/internal/dispatch/mergewindow/conflicts ./internal/dispatch/mergewindow/conflicts
COPY packages/envoy/internal/logging ./internal/logging

# /out/THIRD_PARTY_NOTICES: the licenses of what envoy-merge-window compiles in, the Go standard
# library and runtime among them. Fails the build when a license cannot be determined.
RUN mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o /out/envoy-merge-window ./cmd/merge-window \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/merge-window \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion merge window worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-merge-window" /tmp/go-notices

# The conflict method runs `git merge-tree --write-tree` with `--merge-base` (git 2.40) and
# `--strategy-option` (git 2.43), so the worker runs on trixie's git 2.47, where bookworm's 2.39.5,
# the Envoy image's base, has neither. The base is trixie-slim with ca-certificates and git
# installed (.github/debian-trixie-git/debian-trixie-git.Dockerfile, a `built:` row of
# .github/ci-images.yaml), so this stage installs no package and reads no Debian mirror: its
# packages move only with that row's digest. The probe runs both options on a scratch repository
# of two commits, so a git that lacks either fails this build rather than every question the
# worker is asked.
# ghcr.io/cybermonklabs/legion/ci, the debian-trixie-git image (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:fa6cbf442dd04a1a498fd5f9f9b2f2f3e407d399c00689c82baf039ace2128e8

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN probe="$(mktemp -d)" \
    && git init --quiet --bare --template= "$probe" \
    && tree="$(git -C "$probe" mktree </dev/null)" \
    && one="$(git -C "$probe" -c user.name=probe -c user.email=probe@localhost commit-tree "$tree" -m one)" \
    && two="$(git -C "$probe" -c user.name=probe -c user.email=probe@localhost commit-tree "$tree" -p "$one" -m two)" \
    && git -C "$probe" merge-tree --write-tree --merge-base="$one" --strategy-option=find-renames=1% "$one" "$two" >/dev/null \
    && rm -rf "$probe" \
    && groupadd --gid 10001 merge-window \
    && useradd --uid 10001 --gid 10001 --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin merge-window \
    && install -d -o 10001 -g 10001 -m 0700 /var/lib/merge-window

COPY --from=build /out/envoy-merge-window /usr/local/bin/envoy-merge-window
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES

# The legion commit the image is built from, as the Envoy image's label: the release passes its
# github.sha; a pull request's build passes none.
ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

USER 10001:10001

EXPOSE 8780

ENTRYPOINT ["/usr/local/bin/envoy-merge-window"]
