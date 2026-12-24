<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# The image of single-node.compose.yml's one-shot `buckets` service: `envoy-infra`, built from this
# checkout. The Envoy image carries envoy-infra only from the release that added it, and the
# compose file's ENVOY_IMAGE_TAG may name an older one, so this builds it. Build context is the
# repository root, read through buckets.Dockerfile.dockerignore beside this file, which admits the
# two Go modules of packages/envoy (their module files and every Go source but tests) and nothing
# else:
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# The image of single-node.compose.yml's one-shot `buckets` service: `envoy-infra`, which the
# published envoy image does not carry, built from this checkout. Build context is the repository
# root, read through buckets.Dockerfile.dockerignore beside this file, which admits the two Go
# modules of packages/envoy (their module files and every Go source but tests) and nothing else:
=======
# The image of single-node.compose.yml's one-shot `topology` service: `envoy-infra`, which the
# published envoy image does not carry, built from this checkout. Build context is the repository
# root, read through buckets.Dockerfile.dockerignore beside this file, which admits the two Go
# modules of packages/envoy (their module files and every Go source but tests) and nothing else:
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
#
#   docker build -f packages/envoy/deploy/compose/buckets.Dockerfile -t envoy-buckets:local .

# Go version must match packages/envoy/infra/go.mod. The listener image builds on the same image
# (packages/envoy/docker/Dockerfile).
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct

# The command builds in module mode: the context holds no go.work, so packages/envoy/infra/go.mod's
# replace of github.com/sjawhar/envoy with ../ binds the envoy module beside it, where the envoy-infra
# release builds in the repository's root go.work (.github/workflows/release-envoy-infra.yaml). The
# whole of both modules' Go sources is copied, not the packages the command imports today, so a new
# import of the command finds its Go sources here. Only those: the ignore file passes Go sources and
# module files alone, so a package of either module the command imports that reads a file through
# //go:embed (none does today) breaks this build, and no CI job builds this image to say so. The two
# caches stay on the builder, so an `up` after a source change rebuilds only what changed.
WORKDIR /src/packages/envoy/infra
COPY packages/envoy /src/packages/envoy
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -buildvcs=false -o /out/envoy-infra ./cmd/envoy-infra

# The listener image's runtime (packages/envoy/docker/Dockerfile).
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

COPY --from=build /out/envoy-infra /usr/local/bin/envoy-infra

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
# nobody: the command needs no privilege; it reaches only the NATS server.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
# nobody: `create --break-glass` makes its missing buckets over NATS and needs no privilege of the
# container's.
=======
# nobody: `topology apply --no-credential` makes the missing stores over NATS and needs no privilege
# of the container's.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
USER 65534:65534

ENTRYPOINT ["envoy-infra"]
