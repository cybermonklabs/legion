# The nats-hub image, the NATS server built for the clustered hub: nats-server built from a release
# commit of the knives-managed fork sjawhar/nats-server, laid out as the official
# nats:2.15.4-alpine image: the binary at /usr/local/bin/nats-server, the official image's
# nats-server.conf and docker-entrypoint.sh (nats-io/nats-docker, 2.15.x/alpine3.25) byte for
# byte, and its entrypoint, command, ports and NATS_SERVER, so the hub's chart and the tests that
# start testnats.HubImage can run it as they run the official image. The release carries
# interest-retention fixes on top of v2.15.4.
#
# Both repositories are fetched by commit and held to it: a commit id names its whole tree, so the
# check after each fetch is the build's integrity check. NATS_COMMIT is the fork's release cut
# release/v2.15/2026-12-21.1, the commit that the nats-server replace in packages/envoy/go.mod,
# packages/daemon/go.mod and packages/envoy/infra/go.mod names. A later cut moves all four
# together, and rule 14 of .github/scripts/check-ci-images.sh refuses a tree where they disagree.
ARG NATS_COMMIT=9e6ca93e0c1fda645ad6b505e5068b42be14bd2c
ARG NATS_VERSION=2.15.4
ARG NATS_DOCKER_COMMIT=b7a60907baa4d135fa6a620f207f1c056361c26e

# golang:1.27.3-alpine, the golang row of .github/ci-images.yaml (rule 7 of check-ci-images.sh
# ties it to worker.Dockerfile's ARG GO_VERSION). The build below uses the Go that the source's
# go.mod names on its toolchain line instead, as upstream's release build does.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build
ARG NATS_COMMIT
ARG NATS_VERSION
ARG NATS_DOCKER_COMMIT
# hadolint ignore=DL3018
RUN apk add --no-cache git
WORKDIR /src
RUN git init -q . \
 && git fetch -q --depth 1 https://github.com/sjawhar/nats-server "${NATS_COMMIT}" \
 && git -c advice.detachedHead=false checkout -q FETCH_HEAD \
 && test "$(git rev-parse HEAD)" = "${NATS_COMMIT}"
WORKDIR /nats-docker
RUN git init -q . \
 && git fetch -q --depth 1 https://github.com/nats-io/nats-docker "${NATS_DOCKER_COMMIT}" \
 && git -c advice.detachedHead=false checkout -q FETCH_HEAD \
 && test "$(git rev-parse HEAD)" = "${NATS_DOCKER_COMMIT}"
WORKDIR /src
# As upstream's release build (.goreleaser.yml): the Go of go.mod's toolchain line, which
# GOTOOLCHAIN=auto fetches and checks against the Go checksum database; no cgo; -trimpath; the
# version and short commit stamped in, so /varz and the monitoring page name what runs. The build
# fails when the binary's Go or version is not the one asked for.
RUN want=$(sed -n 's/^toolchain //p' go.mod) \
 && test -n "${want}" \
 && short=$(git rev-parse --short=7 HEAD) \
 && CGO_ENABLED=0 GOTOOLCHAIN=auto go build -trimpath \
      -ldflags "-w -X github.com/nats-io/nats-server/v2/server.gitCommit=${short} -X github.com/nats-io/nats-server/v2/server.serverVersion=v${NATS_VERSION}" \
      -o /out/nats-server . \
 && test "$(GOTOOLCHAIN=auto go version /out/nats-server | cut -d' ' -f2)" = "${want}" \
 && test "$(/out/nats-server --version)" = "nats-server: v${NATS_VERSION}"

# alpine:3.24.4, the alpine row of .github/ci-images.yaml. The official 2.15.4 image is on
# alpine 3.25.1; the server is a static binary, and the image keeps busybox and a shell for the
# hub's probes.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
ARG NATS_COMMIT
ARG NATS_VERSION
ENV NATS_SERVER=${NATS_VERSION}
LABEL org.opencontainers.image.title="NATS Server" \
      org.opencontainers.image.source="https://github.com/sjawhar/nats-server" \
      org.opencontainers.image.revision="${NATS_COMMIT}" \
      org.opencontainers.image.version="${NATS_VERSION}" \
      org.opencontainers.image.licenses="Apache-2.0"
# hadolint ignore=DL3018
RUN apk add --no-cache ca-certificates tzdata
COPY --from=build /out/nats-server /usr/local/bin/nats-server
# The Apache License asks that a copy go with every copy of the work; this image is public.
COPY --from=build /src/LICENSE /usr/share/doc/nats-server/copyright
COPY --from=build /nats-docker/2.15.x/alpine3.25/nats-server.conf /etc/nats/nats-server.conf
COPY --from=build /nats-docker/2.15.x/alpine3.25/docker-entrypoint.sh /usr/local/bin/
EXPOSE 4222 8222 6222
ENTRYPOINT ["docker-entrypoint.sh"]
CMD ["nats-server", "--config", "/etc/nats/nats-server.conf"]
