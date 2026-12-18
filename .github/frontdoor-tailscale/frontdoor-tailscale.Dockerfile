# The image of the Dispatch front door's tailscale container, which production runs
# (packages/envoy/infra/README.md, "The front door"): upstream tailscale/tailscale v1.104.7 with
# its tailscaled rebuilt from the same source plus serve-disable-compression.patch, and nothing
# else changed. .github/workflows/frontdoor-tailscale-image.yaml builds it and, on main, pushes
# ghcr.io/cybermonklabs/legion/frontdoor-tailscale.
#
# Why the patch: Tailscale Serve's HTTP proxy (ipn/ipnlocal/serve.go, reverseProxy.getTransport)
# leaves Go's transparent decompression on. For a client that sends no Accept-Encoding, the proxy
# asks the backend for gzip, decodes the answer and keeps the gzip representation's ETag on the
# identity bytes, so a strong validator names two representations and a conditional read gets the
# wrong 304 or 200. The patch sets DisableCompression on both of the proxy's transports, so the
# client's own Accept-Encoding reaches the backend and its answer passes through unchanged.
# servetest/serve_test.go reads the representations through that proxy; it fails against the
# unpatched source, and this build runs it against the patched one before it builds tailscaled.
#
# Rebuild it at each Tailscale upgrade until a Tailscale release carries the fix: move the last
# FROM (and its .github/ci-images.yaml row), the servetest module's tailscale.com requirement,
# GOTOOLCHAIN and the stamps below together.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS build

# The go directive of tailscale.com v1.104.7's go.mod; the golang image sets GOTOOLCHAIN=local,
# and the go command checks the toolchain it downloads against the Go checksum database.
ENV GOTOOLCHAIN=go1.27.4 CGO_ENABLED=0

# The golang image's busybox has no patch applet.
# hadolint ignore=DL3018
RUN apk add --no-cache patch

WORKDIR /src/servetest
COPY servetest/go.mod servetest/go.sum ./
RUN go mod download tailscale.com \
 && cp -R "$(go env GOMODCACHE)/tailscale.com@v1.104.7" /src/tailscale \
 && chmod -R u+w /src/tailscale
COPY serve-disable-compression.patch /src/
RUN patch -d /src/tailscale -p1 < /src/serve-disable-compression.patch

COPY servetest/serve_test.go ./
RUN go mod edit -replace tailscale.com=../tailscale \
 && go test -count=1 ./...

# The flags and stamps of upstream's own build of v1.104.7 (build_docker.sh), so tailscaled reports
# the version the image's tailscale CLI and containerboot report and the CLI warns of no mismatch.
RUN go -C /src/tailscale build -trimpath -tags ts_kube,ts_package_container \
      -ldflags "-X tailscale.com/version.longStamp=1.104.7-tcbc74fe48 -X tailscale.com/version.shortStamp=1.104.7 -X tailscale.com/version.gitCommitStamp=cbc74fe48ef1b1649f69a4d9a602319427e25102" \
      -o /out/tailscaled ./cmd/tailscaled

# docker.io/tailscale/tailscale:v1.104.7's index.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4
COPY --from=build /out/tailscaled /usr/local/bin/tailscaled
