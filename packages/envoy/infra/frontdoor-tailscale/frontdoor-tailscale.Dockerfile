FROM ghcr.io/cybermonklabs/legion/ci@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4 AS upstream

FROM ghcr.io/cybermonklabs/legion/ci@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf AS build

ARG TAILSCALE_GO_SHA256=366968d5a7a240585533149572b8becc9bac8d9e6ff2712a4865a21c16b9f814
ENV PATH=/opt/tailscale-go/bin:$PATH GOTOOLCHAIN=local CGO_ENABLED=0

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

RUN go -C /src/tailscale build -trimpath -tags ts_kube,ts_package_container \
      -ldflags "-X tailscale.com/version.longStamp=1.104.7-tcbc74fe48 -X tailscale.com/version.shortStamp=1.104.7 -X tailscale.com/version.gitCommitStamp=cbc74fe48ef1b1649f69a4d9a602319427e25102" \
      -o /out/tailscaled ./cmd/tailscaled

COPY servetest/serve_test.go ./
RUN SERVETEST_TAILSCALED=/out/tailscaled go test -count=1 ./...

COPY --from=upstream /usr/local/bin/tailscaled /upstream/tailscaled
RUN /upstream/tailscaled --version > /tmp/upstream-version \
 && /out/tailscaled --version > /tmp/patched-version \
 && cat /tmp/patched-version \
 && diff /tmp/upstream-version /tmp/patched-version

FROM ghcr.io/cybermonklabs/legion/ci@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
COPY --from=build /out/tailscaled /usr/local/bin/tailscaled
