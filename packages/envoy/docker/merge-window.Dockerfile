# The merge window's conflict worker, envoy-merge-window (packages/envoy/cmd/merge-window), an image
# of its own. Build context is the repo root, as for docker/Dockerfile.
#
# A Dockerfile of its own rather than a stage of docker/Dockerfile: the worker compiles the
# standard library, mergewindow/conflicts and internal/logging alone, so it needs none of the
# Envoy image's web stage or other binaries, and .github/scripts/check-image-trigger-paths.sh
# reads every COPY of a Dockerfile whatever stage a build stops at. Each COPY below names a file
# the worker builds from, so the job that builds this file on a pull request
# (.github/workflows/ci-job-merge-window-image.yaml) triggers on exactly those files.

# Go version must match go.mod.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

# Module bytes must come from the checksum-bound proxy, with retries at acquisition.
ENV GOPROXY=https://proxy.golang.org

# go-licenses, locked in its own tool module, in a layer before any application source.
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY scripts/go-licenses/go.mod scripts/go-licenses/go.sum /usr/local/bin/go-licenses/
RUN for attempt in 1 2 3; do \
      if go-third-party-notices.sh --download; then break; fi; \
      [ "$attempt" -lt 3 ] || exit 1; \
      sleep "$attempt"; \
    done
RUN --network=none go-third-party-notices.sh --build

# The packages the worker compiles, and nothing else of the module: the command, the conflict
# method and the log handler, each importing the standard library alone.
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/merge-window ./cmd/merge-window
COPY packages/envoy/internal/dispatch/mergewindow/conflicts ./internal/dispatch/mergewindow/conflicts
COPY packages/envoy/internal/logging ./internal/logging

# /out/THIRD_PARTY_NOTICES: the licenses of what envoy-merge-window compiles in, the Go standard
# library and runtime among them. Fails the build when a license cannot be determined.
RUN --network=none mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o /out/envoy-merge-window ./cmd/merge-window \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/merge-window \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion merge window worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-merge-window" /tmp/go-notices

# The conflict method runs `git merge-tree --write-tree` with `--merge-base` (git 2.40) and
# `--strategy-option` (git 2.43), so the worker runs on trixie's git 2.47, where bookworm's 2.39.5,
# the Envoy image's base, has neither. The probe runs both options on a scratch repository of two
# commits, so a git that lacks either fails this build rather than every question the worker is
# asked.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:trixie-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN --mount=type=bind,source=scripts/apt-install-locked.sh,target=/tmp/apt-install-locked.sh \
    --mount=type=bind,source=scripts/apt-lock-lib.sh,target=/tmp/apt-lock-lib.sh \
    --mount=type=bind,source=packages/envoy/docker/apt/merge-window-runtime.amd64.lock,target=/tmp/apt-locks/merge-window-runtime.amd64.lock \
    --mount=type=bind,source=packages/envoy/docker/apt/merge-window-runtime.arm64.lock,target=/tmp/apt-locks/merge-window-runtime.arm64.lock \
    getent ahosts snapshot.debian.org \
    && sh /tmp/apt-install-locked.sh /tmp/apt-locks merge-window-runtime
RUN --network=none --mount=type=bind,source=packages/envoy/docker/netprobe.sh,target=/tmp/netprobe.sh \
    sh /tmp/netprobe.sh snapshot.debian.org 80 \
    && probe="$(mktemp -d)" \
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
