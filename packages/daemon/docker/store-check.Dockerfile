FROM docker.io/library/golang:1.27.5-alpine@sha256:8a75a689dd0c842764e6df05ff6d8a06fd2c2824f3668352f747bef28e6b39fa AS build
WORKDIR /src
ENV GOPROXY=https://proxy.golang.org|direct
# hadolint ignore=DL3018
RUN apk add --no-cache git
COPY scripts/go-third-party-notices.sh scripts/assemble-third-party-notices.sh /usr/local/bin/
COPY go.mod go.sum /usr/local/
RUN go-third-party-notices.sh --install
COPY go.mod go.sum ./
# Only packages/envoy/infra links Pulumi's modules, and this image holds no program built from it.
# hadolint ignore=SC2046
RUN go mod download $(awk '$1 != "//" && $2 ~ /^v[0-9]/ && $1 !~ /^github\.com\/pulumi\// { print $1 }' go.mod)
COPY dispatch dispatch
COPY internal internal
COPY packages/daemon packages/daemon
COPY packages/envoy packages/envoy
WORKDIR /src/packages/daemon
RUN mkdir -p /out \
    && CGO_ENABLED=0 GOPROXY=off go build -trimpath -o /out/legion-store-check ./cmd/legion-store-check \
    && CGO_ENABLED=0 go-third-party-notices.sh /tmp/go-notices ./cmd/legion-store-check \
    && assemble-third-party-notices.sh /out/THIRD_PARTY_NOTICES \
      "Third-party software in the Legion store check image. Legion is Apache License 2.0. Debian package terms are in /usr/share/doc/<package>/copyright." \
      "Go modules compiled into /usr/local/bin/legion-store-check" /tmp/go-notices

FROM docker.io/library/postgres:18@sha256:979bccfde35445db618c65107d27d08c6c21339d8dc3ad4c830c6633947be0e4
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
ENV PATH=/usr/lib/postgresql/18/bin:/usr/bin:/bin
RUN pg_restore --version
COPY --from=build /out/legion-store-check /usr/local/bin/legion-store-check
COPY --from=build /out/THIRD_PARTY_NOTICES /usr/share/doc/legion/THIRD_PARTY_NOTICES
USER 65534:65534
ENTRYPOINT ["/usr/local/bin/legion-store-check"]
