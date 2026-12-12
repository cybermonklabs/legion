# The C and C++ toolchain of every cgo build of this repository: clang, lld and llvm-ar of one
# LLVM release, with clang's resource headers, in /opt/llvm, the image's last layer. Bazel's C
# toolchain (bazel/llvm.bzl), the build stage of packages/envoy/docker/Dockerfile and the host go
# builds of CI (.github/actions/install-llvm) each take /opt/llvm out of the digest
# .github/ci-images.yaml pins, and the first and the last read that layer alone, so none of them
# downloads the 2 GB release archive this image is cut from.
#
# The build needs clang 21.1 or later: v8go's bundled libc++ (packages/envoy's mdengine) refuses
# an older one. The image ships no C++ library or C++ headers: v8go links its own libc++, and the
# C library, its headers and the GCC runtime (crt files, libgcc) are the host's. The release's
# binaries need glibc 2.34 and libstdc++ from GCC 12 or later, which Ubuntu 24.04, Debian 12 and
# every newer release carry. lld also loads libxml2.so.2, which newer hosts carry under another
# name, so the image carries Debian 12's beside it (ld.lld, the wrapper clang runs, says how).
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3 AS extract
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl libxml2 xz-utils && rm -rf /var/lib/apt/lists/*
ARG TARGETARCH
ARG LLVM_VERSION=21.1.8
ARG LLVM_X64_SHA256=b3b7f2801d15d50736acea3c73982994d025b01c2f035b91ae3b49d1b575732b
ARG LLVM_ARM64_SHA256=65ce0b329514e5643407db2d02a5bd34bf33d159055dafa82825c8385bd01993
# Each URL is written out whole, as .github/ci-tools.yaml's no_second_source entries name them.
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) archive=LLVM-21.1.8-Linux-X64; digest="$LLVM_X64_SHA256"; url=https://github.com/llvm/llvm-project/releases/download/llvmorg-21.1.8/LLVM-21.1.8-Linux-X64.tar.xz ;; \
      arm64) archive=LLVM-21.1.8-Linux-ARM64; digest="$LLVM_ARM64_SHA256"; url=https://github.com/llvm/llvm-project/releases/download/llvmorg-21.1.8/LLVM-21.1.8-Linux-ARM64.tar.xz ;; \
      *) echo "The LLVM image is built for amd64 and arm64, not $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fL --retry 3 -o /llvm.tar.xz "$url"; \
    printf '%s  /llvm.tar.xz\n' "$digest" | sha256sum -c -; \
    mkdir -p /opt/llvm; \
    tar -xJf /llvm.tar.xz -C /opt/llvm --strip-components=1 \
      "$archive/bin/clang-21" "$archive/bin/clang" "$archive/bin/clang++" "$archive/bin/clang-cpp" \
      "$archive/bin/lld" "$archive/bin/llvm-ar" "$archive/bin/llvm-ranlib" \
      "$archive/lib/clang/21/include"; \
    rm /llvm.tar.xz; \
    lib="/usr/lib/$(uname -m)-linux-gnu"; \
    mkdir -p /opt/llvm/lib /opt/llvm/share/doc; \
    cp -L "$lib/libxml2.so.2" "$lib/libicuuc.so.72" "$lib/libicudata.so.72" /opt/llvm/lib/; \
    cp -r /usr/share/doc/libxml2 /usr/share/doc/libicu72 /opt/llvm/share/doc/
# The release archive carries no license of its own, so the image carries the release's.
RUN curl -fL --retry 3 -o /opt/llvm/LICENSE.TXT https://raw.githubusercontent.com/llvm/llvm-project/llvmorg-21.1.8/LICENSE.TXT \
    && echo '8d85c1057d742e597985c7d4e6320b015a9139385cff4cbae06ffc0ebe89afee  /opt/llvm/LICENSE.TXT' | sha256sum -c -
COPY --chmod=0755 ld.lld /opt/llvm/bin/ld.lld
RUN /opt/llvm/bin/clang --version | grep -F "clang version $LLVM_VERSION" \
    && /opt/llvm/bin/ld.lld --version \
    && /opt/llvm/bin/llvm-ar --version

# The final stage sits on the same Debian copy as the extract stage, because every image a CI
# job fetches is a copy in the package; /opt/llvm is the one layer it adds.
# ghcr.io/cybermonklabs/legion/ci, the copy of debian:bookworm-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3
COPY --from=extract /opt/llvm /opt/llvm
