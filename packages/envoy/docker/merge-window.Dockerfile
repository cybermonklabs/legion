FROM scratch AS go-licenses-modules

FROM docker.io/library/golang:1.27.3-alpine@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

WORKDIR /src

ARG GOPROXY=https://proxy.golang.org|direct
ARG GOSUMDB

RUN case "$GOPROXY" in *direct*) apk add --no-cache git ;; esac

COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN --mount=type=bind,from=go-licenses-modules,target=/go-licenses-modules \
    GOPROXY="file:///go-licenses-modules,$GOPROXY" go-third-party-notices.sh --install

COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY packages/envoy/cmd/merge-window/*.go ./cmd/merge-window/
COPY packages/envoy/internal/dispatch/mergewindow/conflicts/*.go ./internal/dispatch/mergewindow/conflicts/
COPY packages/envoy/internal/logging/*.go ./internal/logging/
COPY packages/envoy/commitid/*.go ./commitid/
COPY packages/envoy/internal/contracts/*.go ./internal/contracts/
COPY packages/envoy/checknames/*.go ./checknames/
COPY packages/envoy/cievidence/*.go ./cievidence/
COPY packages/envoy/internal/id/*.go ./internal/id/
COPY packages/envoy/internal/prtext/*.go ./internal/prtext/
COPY packages/envoy/listenerwire/*.go ./listenerwire/
COPY packages/envoy/listenerwire/native/*.go ./listenerwire/native/
COPY packages/envoy/httpoutage/*.go ./httpoutage/

RUN mkdir -p /out \
    && CGO_ENABLED=0 GOOS=linux GOARCH=$(go env GOARCH) go build -trimpath -o /out/envoy-merge-window ./cmd/merge-window \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/merge-window \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion merge window worker image, with the license of each piece. Legion's own code is under the Apache License 2.0. The Debian packages the image installs carry their terms in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/envoy-merge-window" /tmp/go-notices

FROM docker.io/library/debian:trixie-slim@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git && rm -rf /var/lib/apt/lists/* \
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

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.revision=${LEGION_COMMIT}

USER 10001:10001

EXPOSE 8780

ENTRYPOINT ["/usr/local/bin/envoy-merge-window"]
