# The image of the Dispatch front door's tailscale container, which production runs
# (packages/envoy/infra/README.md, "The front door"): upstream tailscale/tailscale v1.104.7 with
# its tailscaled rebuilt from the same source plus serve-disable-compression.patch, with upstream's
# Go toolchain, build tags and version stamps, and nothing else changed.
# .github/workflows/frontdoor-tailscale-image.yaml builds it and, on main, pushes
# ghcr.io/cybermonklabs/legion/frontdoor-tailscale.
#
# Why the patch: Tailscale Serve's HTTP proxy (ipn/ipnlocal/serve.go, reverseProxy.getTransport)
# leaves Go's transparent decompression on. For a client that sends no Accept-Encoding, the proxy
# asks the backend for gzip, decodes the answer and keeps the gzip representation's ETag on the
# identity bytes, so a strong validator names two representations and a conditional read gets the
# wrong 304 or 200. The patch sets DisableCompression on both of the proxy's transports, so the
# client's own Accept-Encoding reaches the backend and its answer passes through unchanged.
# servetest/serve_test.go reads the representations through that proxy; it fails against the
# unpatched tailscaled.
#
# Rebuild it at each Tailscale upgrade until a Tailscale release carries the fix: move both FROMs
# of upstream's image (and its .github/ci-images.yaml row), the servetest module's tailscale.com
# requirement, the Tailscale Go archive and its ARG to the new go.toolchain.rev, and the stamps
# below together.

# docker.io/tailscale/tailscale:v1.104.7's index: the tailscaled whose version the patched one
# must report.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4 AS upstream

# Alpine, not the golang image: the build runs Tailscale's Go alone, and the golang row moves with
# every Go bump of the repository (check-ci-images.sh, rule 7), which would push a new image for an
# unchanged tailscaled.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS build

# Upstream builds tailscaled with Tailscale's own Go (build_docker.sh runs tool/go), at the
# revision tailscale.com v1.104.7's go.toolchain.rev names. The sum is the one GitHub lists for the
# release's linux-amd64 archive, the one platform the workflow builds. GOTOOLCHAIN=local keeps the
# go command on that toolchain.
ARG TAILSCALE_GO_SHA256=366968d5a7a240585533149572b8becc9bac8d9e6ff2712a4865a21c16b9f814
ENV PATH=/opt/tailscale-go/bin:$PATH GOTOOLCHAIN=local CGO_ENABLED=0

# The build stage's apk packages carry no version pin: Alpine's archive serves only a branch's
# current version, so a pinned one stops resolving at its next update. The base digest is the pin,
# and neither package reaches the final image.
# hadolint ignore=DL3018
RUN apk add --no-cache curl patch

RUN curl -fsSL --retry 3 -o /tmp/tailscale-go.tar.gz https://github.com/tailscale/go/releases/download/build-1635316a95598e9fe1bff7267604daa94aa1c8ec/linux-amd64.tar.gz \
 && echo "$TAILSCALE_GO_SHA256  /tmp/tailscale-go.tar.gz" | sha256sum -c - \
 && tar -xzf /tmp/tailscale-go.tar.gz -C /opt \
 && mv /opt/go /opt/tailscale-go \
 && rm /tmp/tailscale-go.tar.gz \
 && go version

WORKDIR /src/servetest
COPY servetest/go.mod servetest/go.sum ./
RUN go mod download tailscale.com \
 && cp -R "$(go list -m -f '{{.Dir}}' tailscale.com)" /src/tailscale \
 && chmod -R u+w /src/tailscale
COPY serve-disable-compression.patch /src/
RUN patch -d /src/tailscale -p1 < /src/serve-disable-compression.patch

# The flags and stamps of upstream's own build of v1.104.7 (build_docker.sh), so tailscaled reports
# the version the image's tailscale CLI and containerboot report and the CLI warns of no mismatch.
RUN go -C /src/tailscale build -trimpath -tags ts_kube,ts_package_container \
      -ldflags "-X tailscale.com/version.longStamp=1.104.7-tcbc74fe48 -X tailscale.com/version.shortStamp=1.104.7 -X tailscale.com/version.gitCommitStamp=cbc74fe48ef1b1649f69a4d9a602319427e25102" \
      -o /out/tailscaled ./cmd/tailscaled

COPY servetest/serve_test.go ./
RUN SERVETEST_TAILSCALED=/out/tailscaled go test -count=1 ./...

# The build fails unless the patched tailscaled reports upstream's whole version: the release, the
# commit and the Go release and tailscale/go revision it was built with.
COPY --from=upstream /usr/local/bin/tailscaled /upstream/tailscaled
RUN /upstream/tailscaled --version > /tmp/upstream-version \
 && /out/tailscaled --version > /tmp/patched-version \
 && cat /tmp/patched-version \
 && diff /tmp/upstream-version /tmp/patched-version

# docker.io/tailscale/tailscale:v1.104.7's index.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
COPY --from=build /out/tailscaled /usr/local/bin/tailscaled
