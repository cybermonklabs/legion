FROM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build

ARG TARGETARCH
RUN if [ "$TARGETARCH" != amd64 ]; then echo 'The Lean releases require linux/amd64.' >&2; exit 1; fi \
    && apk add --no-cache git

WORKDIR /src
ENV GOPROXY=https://proxy.golang.org|direct
COPY scripts/go-third-party-notices.sh /usr/local/bin/
COPY tools/pinned/go-licenses/go.mod tools/pinned/go-licenses/go.sum /usr/local/tools/pinned/go-licenses/
RUN go-third-party-notices.sh --install
COPY packages/envoy/go.mod packages/envoy/go.sum ./
COPY dispatch/internal/go.mod dispatch/internal/go.sum /dispatch/internal/
RUN go mod download
COPY packages/envoy ./
COPY dispatch /dispatch/

ARG LEGION_COMMIT=
RUN if [ -n "$LEGION_COMMIT" ] && ! printf '%s' "$LEGION_COMMIT" | grep -Eqx '[0-9a-f]{40}'; then \
      echo 'LEGION_COMMIT must be a full lowercase commit SHA or empty.' >&2; exit 1; \
    fi \
    && mkdir -p /out \
    && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=${LEGION_COMMIT}" \
      -o /out/event-jobs ./cmd/event-jobs \
    && CGO_ENABLED=0 go-third-party-notices.sh /out/THIRD_PARTY_NOTICES ./cmd/event-jobs

FROM scratch AS lean-archives
ADD --checksum=sha256:10eae74a681e6349d2ac039cbee698002a3c8582449f9b6c405b7770f6e038b3 https://github.com/theorem-labs/lean4/releases/download/v4.36-machcsl-r24/lean-v4.36-machcsl-r24-linux.tar.zst /v4.36-machcsl-r24.tar.zst
ADD --checksum=sha256:3d8c498d00b68f7e2453d2fe004d9e420d72f8282a26f50bb1d9d1169d592308 https://github.com/theorem-labs/lean4/releases/download/v4.36-machcsl-r26/lean-v4.36-machcsl-r26-linux.tar.zst /v4.36-machcsl-r26.tar.zst

FROM docker.io/library/debian:trixie-slim@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git libgmp10 libstdc++6 tar zstd \
    && rm -rf /var/lib/apt/lists/*
RUN --mount=type=bind,from=lean-archives,target=/archives set -eu; \
    for release in v4.36-machcsl-r24 v4.36-machcsl-r26; do \
      dir="/opt/lean/$release"; \
      mkdir -p "$dir"; \
      tar --zstd -xf "/archives/$release.tar.zst" -C "$dir" --strip-components=1 --no-same-owner; \
      test -x "$dir/bin/lean"; \
      test -x "$dir/bin/lake"; \
    done
COPY --from=build /out/event-jobs /usr/local/bin/event-jobs
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
COPY packages/envoy/cmd/event-jobs/leanreader/Reader.lean /opt/merge-proofs/Reader.lean

ARG LEGION_COMMIT=
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion \
      org.opencontainers.image.revision=${LEGION_COMMIT}

USER 65534:65534
ENTRYPOINT ["/usr/local/bin/event-jobs"]
