# The image the envoy-infra live tests run (host/live_test.go, pulumitest.HeldPortImage): the smoke
# image BASE names, with this directory's wrapper as its envoy-listener and the real listener moved
# to /usr/local/libexec/envoy-listener, where the wrapper executes it on the socket the test holds.
# The user, entrypoint, healthcheck and curl stay the smoke image's. Build context is the repository
# root, read through Dockerfile.dockerignore beside this file:
#
#   docker buildx build --load --build-arg BASE=legion-envoy-smoke:local \
#     -t legion-envoy-smoke-heldport:local -f packages/envoy/infra/host/heldportwrapper/Dockerfile .
ARG BASE

FROM ${BASE} AS base

# Go version must match packages/envoy/infra/go.mod. The smoke image builds on the same image, so
# the envoy-smoke job has pulled it already.
# ghcr.io/cybermonklabs/legion/ci, the copy of golang:1.27.3-alpine (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS wrapper

WORKDIR /src/packages/envoy/infra

# A `|` between proxy entries makes a go command fall through to the next source after any error,
# where a `,` falls through only after a 404 or a 410 (Go's module reference, "GOPROXY protocol").
# go.sum holds each module's hash either way, so this is a second path, not a weaker check
# (sjawhar/legion#2512).
ENV GOPROXY=https://proxy.golang.org|direct

# The direct fallback uses Git, which the Alpine Go image does not include. The package carries no
# version pin: Alpine's repository serves only its branch's current version of a package, so a
# pinned version stops resolving at the next update, and the base image's digest is the pin.
# The fetch retries on this file's canonical loop, five attempts, the fifth starting 150 s after
# the first; this base's busybox carries the `timeout` the loop runs, its `-k` too. 420 s an
# attempt, as the go-base stage of packages/daemon/docker/worker.Dockerfile gives its own
# `apk add`: under `--no-cache` each attempt reads Alpine's index from its CDN again and then
# fetches git's packages, so a retry also retries the index read. Both network RUNs of this file
# open with the inline retry() packages/daemon/docker/worker.Dockerfile describes above its first
# copy (THE INLINE retry()): apk's pattern here, go's for the module download below.
# hadolint ignore=DL3018
RUN permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404): '; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 420 "apk add" apk add --no-cache git

# The module builds in module mode, from its go.mod and go.sum and the Envoy module its replace
# names: the root go.work, which binds the two in CI, is outside this context, and `go work sync`
# keeps each module's go.mod at the versions that workspace resolves, so both builds take the same
# ones. Both modules are copied whole, so a new import of the wrapper builds with no edit to this
# file; Dockerfile.dockerignore beside this file leaves out what no build compiles.
COPY packages/envoy /src/packages/envoy
# The build's modules come down first, under the retry: five attempts, the fifth starting 150 s
# after the first, each attempt bounded at 600 s, which is what the two modules' zips cost from the
# proxy. The `go build` that follows reads the cache the download filled and fetches nothing, so it
# stays bare. Both stay in this one layer: the wrapper's sources are already copied in above, so a
# layer of its own would be rebuilt by every source change anyway.
RUN permanent='^go: .*: (404 Not Found|410 Gone)$|^go: .*: (invalid version: |reading [^ ]+ at revision [^ ]+: )unknown revision [^ ]+$|^(go: )?([^ ]+: )?verifying [^ ]+: checksum mismatch$|^SECURITY ERROR$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && retry 600 "go mod download" go mod download \
    && CGO_ENABLED=0 go build -o /out/envoy-listener-heldport ./host/heldportwrapper

FROM ${BASE}

COPY --from=base /usr/local/bin/envoy-listener /usr/local/libexec/envoy-listener
COPY --from=wrapper --chmod=0755 /out/envoy-listener-heldport /usr/local/bin/envoy-listener
