# Fix timestamps in the image configuration. The install also fixes generated file times.
ARG SOURCE_DATE_EPOCH=0
ARG BAZEL_VERSION=8.9.0
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1d22548f177f4ff38e0c15baa3c2c46c6c2060ba2d1bc573bb4720b407548f1d AS bun
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS go-sdk
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS rootfs

# The Bun base has a CA bundle. Use it to reach the signed Debian snapshot without
# bootstrapping packages from a moving apt mirror.
COPY --from=bun /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
COPY --from=go-sdk /usr/local/go /usr/local/go

ARG TARGETARCH
ARG DEBIAN_SNAPSHOT=20261222T000000Z
ARG SOURCE_DATE_EPOCH
ARG BAZEL_VERSION
ARG ZIG_VERSION=0.15.2

# The snapshot pins apt's whole dependency graph, not just the requested packages.
# The Zig digests follow hermetic_cc_toolchain 4.3.0's toolchain/private/zig_sdk.bzl.
# Bazel checks those digests again when it reads the Zig archive from --distdir.
SHELL ["/bin/bash", "-o", "pipefail", "-c"]
# hadolint ignore=DL3008
RUN --mount=type=bind,source=ci-tools.yaml,target=/tmp/ci-tools.yaml \
    --mount=type=bind,source=scripts/ci-tools.sh,target=/tmp/ci-tools.sh \
    set -eu; \
    printf '%s\n' \
      "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian/${DEBIAN_SNAPSHOT}/ trixie main" \
      "deb [check-valid-until=no] https://snapshot.debian.org/archive/debian-security/${DEBIAN_SNAPSHOT}/ trixie-security main" \
      > /etc/apt/sources.list.d/legion-snapshot.list; \
    rm /etc/apt/sources.list.d/debian.sources; \
    printf '%s\n' 'Acquire::https::CaInfo "/etc/ssl/certs/ca-certificates.crt";' \
      > /etc/apt/apt.conf.d/90legion-ca; \
    apt-get -o Acquire::Retries=3 -o APT::Update::Error-Mode=any update; \
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      ca-certificates curl file git jq openssh-client python3 python3-yaml unzip xz-utils zip; \
    rm -rf /var/lib/apt/lists/* /var/log/apt/* /var/log/dpkg.log /var/cache/ldconfig/aux-cache; \
    CI_TOOLS_MANIFEST=/tmp/ci-tools.yaml; \
    source /tmp/ci-tools.sh; \
    case "$TARGETARCH" in \
      amd64) machine=x86_64; bazel_arch=x86_64; \
        zig_sha=02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239; \
        bazel_version=$(ci_tools_field bazel version); \
        bazel_sha=$(ci_tools_digest bazel) ;; \
      arm64) machine=aarch64; bazel_arch=arm64; \
        zig_sha=958ed7d1e00d0ea76590d27666efbf7a932281b3d7ba0c6b01b0ff26498f667f; \
        bazel_version=$(ci_tools_field bazel-aarch64 version); \
        bazel_sha=$(ci_tools_digest bazel-aarch64) ;; \
      *) echo "No tool pins for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    [ "$(uname -m)" = "$machine" ]; \
    if [ "$BAZEL_VERSION" != "$bazel_version" ]; then \
      echo "ARG BAZEL_VERSION=$BAZEL_VERSION differs from the Bazel row's version $bazel_version" >&2; \
      exit 1; \
    fi; \
    downloads=/opt/legion/bazelisk/downloads; \
    bazel_bin="$downloads/sha256/$bazel_sha/bin/bazel"; \
    distfiles=/opt/legion/distfiles; \
    install -d "$distfiles" "${bazel_bin%/*}" "$downloads/metadata/bazelbuild"; \
    fetch() { \
      curl -fsSL --retry 3 --max-time 90 "$1" -o "$2"; \
      printf '%s  %s\n' "$3" "$2" | sha256sum --check --strict; \
    }; \
    case "$TARGETARCH" in \
      amd64) ci_tools_fetch bazelisk /usr/local/bin/bazel; ci_tools_fetch bazel "$bazel_bin" ;; \
      arm64) ci_tools_fetch bazelisk-aarch64 /usr/local/bin/bazel; ci_tools_fetch bazel-aarch64 "$bazel_bin" ;; \
    esac; \
    fetch "https://ziglang.org/download/${ZIG_VERSION}/zig-${machine}-linux-${ZIG_VERSION}.tar.xz" \
      "$distfiles/zig-${machine}-linux-${ZIG_VERSION}.tar.xz" "$zig_sha"; \
    chmod 0755 /usr/local/bin/bazel "$bazel_bin"; \
    printf '%s' "$bazel_sha" > "$downloads/metadata/bazelbuild/bazel-${bazel_version}-linux-${bazel_arch}"; \
    groupadd --gid 1001 runner; \
    useradd --uid 1001 --gid 1001 --create-home --shell /bin/bash --no-log-init runner; \
    chage -d 0 runner; \
    printf '%s\n' 'common --distdir=/opt/legion/distfiles' > /home/runner/.bazelrc; \
    find /etc /home /opt /run /usr /var -xdev \
      \( -path /etc/hosts -o -path /etc/hostname -o -path /etc/resolv.conf \) -prune -o \
      -newermt "@${SOURCE_DATE_EPOCH}" -exec touch -h -d "@${SOURCE_DATE_EPOCH}" {} +

# Export only the normalized filesystem, not the earlier package-install layers.
FROM scratch
ARG BAZEL_VERSION
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
LABEL org.opencontainers.image.description="Legion's Linux Bazel runner"
COPY --from=rootfs / /

ENV BAZELISK_HOME=/opt/legion/bazelisk \
    USE_BAZEL_FALLBACK_VERSION=${BAZEL_VERSION} \
    PATH=/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    HOME=/home/runner
WORKDIR /home/runner
USER 1001:1001
RUN --network=none bazel --version && git --version && go version && bun --version
CMD ["/bin/bash"]
