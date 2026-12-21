# The CI tools image: the host programs CI's test legs run that no declared tool of the build graph
# (bazel/tools/defs.bzl) supplies, on Ubuntu 24.04, the system of CI's ubuntu-24.04 and
# ubuntu-24.04-arm runners. The remote executors' default pools run Legion's test actions in it
# (dispatch://INFRA-6469, plan task t-re-worker-image), by digest, on each architecture.
# .github/workflows/ci-tools-image.yaml publishes it from main as an index of linux/amd64 and
# linux/arm64, each leg built on a runner of its own architecture, labelled with the commit it was
# built from and attested, as agent-infra's pin check requires.
#
# What it carries, and why each:
#   - the programs the measurement's image lacked, which failed 12 cacheable targets that pass on
#     CI's runner (the INFRA-6469 document RemoteExec-2026-12-19-final.md): yq, ssh-keygen, gh,
#     file (Bazel's test-setup.sh runs it after every test), and a tmux whose libraries match.
#     The build graph declares tmux (bazel/deb/packages.lock.json's tmux, 3.4-1ubuntu0.3 of
#     noble, run with the system's libc and libtinfo), so this image's system is noble's, whose
#     libtinfo is the one that tmux was built against, and the tmux on PATH is that same package
#     version for the tests that run the first tmux on PATH (stage1-skeleton.sh). gh and yq are
#     the releases packages/daemon/docker/worker.Dockerfile pins (ARG GH_TOOL with GH_SHA256, ARG
#     YQ_VERSION with YQ_SHA256): their amd64 digests are those ARGs. Ubuntu's own yq package is
#     another program (worker.Dockerfile's comment on ARG YQ_VERSION says why), so yq is never an
#     apt package here.
#   - what the measurement's image did carry, so a test that passed there passes here: its apt
#     list (git, zsh, gcc, g++, make, patch, e2fsprogs, libc6-dev, util-linux, procps, iproute2,
#     curl, ca-certificates, python3 with PyYAML, perl, jq, openssl, xz-utils), PostgreSQL's
#     client, which Ubuntu 24.04 ships as 16 as CI's runner does, and Node.js, at
#     worker.Dockerfile's ARG NODE_VERSION, the Node 24 that ci.yaml's setup-node installs, under
#     /opt/node with its programs linked into /usr/local/bin: a remote action's PATH comes from
#     the client, not from this image's ENV, so each program is in a directory that PATH names.
#   - the rest of tools/bazelci/runtimeinputs/runner_tools.txt that Ubuntu's base image lacks and
#     CI's runner has on PATH: binutils, pkg-config, lsb-release, strace, sudo, tree, unzip, wget,
#     busybox and python-is-python3; and the en_US.UTF-8 locale ci.yaml's test legs generate.
# Not here: what the build graph declares (bazel, bun, changie, crane, go, helm, jj, lean and lake,
# pulumi, quint, the PostgreSQL server programs), and what another pool serves (docker, the
# browsers, user namespaces).
#
# Every apt package comes from the dated UBUNTU_SNAPSHOT, whose signed indexes fix each package's
# version and bytes, so a build reads the same packages whenever it runs. The snapshot of the
# `ubuntu` archive holds the arm64 indexes and packages too, so both legs read it; its
# `ubuntu-ports` path answers 401 (read on 2026-12-20). Reading the snapshot takes TLS, which the
# base image cannot verify, so the bootstrap installs ca-certificates from the live archive first,
# and with it openssl and libssl3t64 at the live archive's versions. The snapshot install then puts
# those three back at the snapshot's versions, downgrading where the live one is newer: an apt
# preference ranks the snapshot's origin above any installed version (Pin-Priority 1001), and a
# check fails the build unless each of the three is installed at a version the snapshot serves. So
# the image keeps no package of the live archive. Each download is held to its SHA-256 for the
# architecture BuildKit's TARGETARCH names, and the last step runs every program and fails the
# build if one is missing or answers for another architecture.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55

SHELL ["/bin/bash", "-o", "pipefail", "-c"]

ARG UBUNTU_SNAPSHOT=20261219T000000Z
# The declared tmux's version (bazel/deb/packages.lock.json).
ARG TMUX_VERSION=3.4-1ubuntu0.3
# hadolint ignore=DL3008
RUN set -eu; \
    export DEBIAN_FRONTEND=noninteractive; \
    apt-get -o Acquire::Retries=5 update; \
    apt-get -o Acquire::Retries=5 install -y --no-install-recommends ca-certificates; \
    sources=/etc/apt/sources.list.d/ubuntu.sources; \
    sed -i -E \
      -e "s#^URIs: http://(archive|security)\.ubuntu\.com/ubuntu/?\$#URIs: https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}/#" \
      -e "s#^URIs: http://ports\.ubuntu\.com/ubuntu-ports/?\$#URIs: https://snapshot.ubuntu.com/ubuntu/${UBUNTU_SNAPSHOT}/#" \
      "$sources"; \
    if grep -E '^URIs:' "$sources" | grep -v "^URIs: https://snapshot\.ubuntu\.com/ubuntu/${UBUNTU_SNAPSHOT}/\$"; then \
      echo "a source of $sources still names the live archive" >&2; exit 1; \
    fi; \
    rm -rf /var/lib/apt/lists/*; \
    printf 'Package: *\nPin: origin snapshot.ubuntu.com\nPin-Priority: 1001\n' > /etc/apt/preferences.d/snapshot; \
    apt-get -o Acquire::Retries=5 -o Acquire::Check-Valid-Until=false update; \
    apt-get -o Acquire::Retries=5 install -y --no-install-recommends --allow-downgrades \
      binutils busybox ca-certificates curl e2fsprogs file g++ gcc git iproute2 jq libc6-dev \
      libssl3t64 locales lsb-release make openssh-client openssl patch perl pkg-config \
      postgresql-client procps python-is-python3 python3 python3-yaml strace sudo \
      "tmux=${TMUX_VERSION}" tree unzip util-linux wget xz-utils zsh; \
    for package in ca-certificates openssl libssl3t64; do \
      installed=$(dpkg-query -W -f '${Version}' "$package"); \
      source=$(apt-cache madison "$package" \
        | awk -F' [|] ' -v v="$installed" '$2 == v && $3 ~ /^https:\/\/snapshot\.ubuntu\.com\// { print $3; exit }'); \
      [ -n "$source" ] || { echo "$package $installed is not a version the snapshot serves" >&2; exit 1; }; \
      echo "$package $installed from $source"; \
    done; \
    sed -i 's/^# *en_US.UTF-8 UTF-8$/en_US.UTF-8 UTF-8/' /etc/locale.gen; \
    locale-gen; \
    rm -rf /var/lib/apt/lists/*

ARG GH_VERSION=2.98.0
ARG GH_SHA256=3b8ac6b30336802fc1a858d7c084e11cdf24ac1a761ca90b68022d7d729208de
ARG YQ_VERSION=4.54.1
ARG YQ_SHA256=8e34fc298390875de416e6a4afcb8cabeceb25d9aa8506c1a2f9353cf702ea5f
ARG NODE_VERSION=24.22.1
ARG NODE_SHA256=6c172a9ab6718f7b801fb5a7bd486af2ee5e32758086a04b84fcce2aa77095e6
# The arm64 builds of the same releases, read on 2026-12-20: gh's line for
# gh_${GH_VERSION}_linux_arm64.tar.gz in the release's gh_${GH_VERSION}_checksums.txt; yq's field
# 19 (SHA-256, by checksums_hashes_order) of the yq_linux_arm64 row of the release's `checksums`
# file, the file whose yq_linux_amd64 row gives YQ_SHA256; Node's line for
# node-v${NODE_VERSION}-linux-arm64.tar.xz in the release's SHASUMS256.txt.
# Each gh and yq address is written whole for its architecture, because each is a
# `no_second_source` entry of .github/ci-tools.yaml, which holds the address to this text and its
# digest to the ARG named beside it.
ARG GH_SHA256_ARM64=cf689084f3a3618f7eae4a2420d335d74626d65f5e594b9828d125d69f800d86
ARG YQ_SHA256_ARM64=189088da0c6429ec5178dfaab1a114805f6cab0b61b165ab236efedf1d57a71b
ARG NODE_SHA256_ARM64=dbabf7a1cbf947e6059ffad2c27b80041db97dea1e553b62afdee7f13fca336e
ARG TARGETARCH
RUN set -eu; \
    case "${TARGETARCH}" in \
      amd64) gh_arch=amd64; node_arch=x64; \
        gh_url="https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_amd64.tar.gz"; \
        yq_url="https://github.com/mikefarah/yq/releases/download/v${YQ_VERSION}/yq_linux_amd64"; \
        gh_sha256=${GH_SHA256}; yq_sha256=${YQ_SHA256}; node_sha256=${NODE_SHA256} ;; \
      arm64) gh_arch=arm64; node_arch=arm64; \
        gh_url="https://github.com/cli/cli/releases/download/v${GH_VERSION}/gh_${GH_VERSION}_linux_arm64.tar.gz"; \
        yq_url="https://github.com/mikefarah/yq/releases/download/v${YQ_VERSION}/yq_linux_arm64"; \
        gh_sha256=${GH_SHA256_ARM64}; yq_sha256=${YQ_SHA256_ARM64}; node_sha256=${NODE_SHA256_ARM64} ;; \
      *) echo "this file pins no download for TARGETARCH '${TARGETARCH}'" >&2; exit 1 ;; \
    esac; \
    t=$(mktemp -d); \
    fetch() { curl -fsSL --retry 5 --retry-all-errors --max-time 300 -o "$1" "$2"; }; \
    fetch "$t/gh.tar.gz" "$gh_url"; \
    check_gh() { printf '%s  %s\n' "$1" "$2" | sha256sum --check --strict; }; \
    if check_gh "$(printf '%064d' 0)" "$t/gh.tar.gz" >/dev/null 2>&1; then \
        echo "GitHub CLI checksum accepted the wrong digest" >&2; exit 1; \
    fi; \
    check_gh "$gh_sha256" "$t/gh.tar.gz"; \
    tar -xzf "$t/gh.tar.gz" -C "$t" "gh_${GH_VERSION}_linux_${gh_arch}/bin/gh"; \
    install -D -m 0755 "$t/gh_${GH_VERSION}_linux_${gh_arch}/bin/gh" /usr/local/libexec/gh-real; \
    fetch "$t/yq" "$yq_url"; \
    echo "${yq_sha256}  $t/yq" | sha256sum --check --strict; \
    install -m 0755 "$t/yq" /usr/local/bin/yq; \
    node_archive="node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    fetch "$t/$node_archive" "https://nodejs.org/dist/v${NODE_VERSION}/$node_archive"; \
    echo "${node_sha256}  $t/$node_archive" | sha256sum --check --strict; \
    install -d -m 0755 /opt/node; \
    tar -xJf "$t/$node_archive" -C /opt/node --strip-components=1 --no-same-owner; \
    ln -s /opt/node/bin/* /usr/local/bin/; \
    rm -rf "$t"

ENV LANG=C.UTF-8

COPY --chmod=0755 gh /usr/local/bin/gh
RUN --network=none --mount=type=tmpfs,target=/etc/git-cache \
    --mount=type=bind,source=gh-routing_test.sh,target=/tmp/gh-routing_test.sh \
    bash /tmp/gh-routing_test.sh

# The image's own test: every program this file installs runs, at the version it pins where it
# pins one, for the architecture the build is for. A program a later edit drops from a list above
# fails here, by name, and no image is pushed.
RUN set -eu; \
    case "${TARGETARCH}" in amd64) machine=x86_64 ;; arm64) machine=aarch64 ;; *) exit 1 ;; esac; \
    [ "$(uname -m)" = "$machine" ] || { echo "uname -m is $(uname -m), not $machine" >&2; exit 1; }; \
    for program in ar as cc curl file g++ gcc gh git ip jq ld locale lsb_release make nm node npm \
      openssl patch perl pkg-config psql python python3 readelf shasum ssh ssh-keygen strace sudo \
      tmux tree unzip wget xz yq zsh busybox; do \
      command -v "$program" >/dev/null || { echo "$program is not on PATH" >&2; exit 1; }; \
    done; \
    yq --version | grep -Fx "yq (https://github.com/mikefarah/yq/) version v${YQ_VERSION}"; \
    gh --version | grep -F "gh version ${GH_VERSION} "; \
    [ "$(node --version)" = "v${NODE_VERSION}" ]; \
    npm --version; \
    file --version | sed -n 1p; \
    tmux -V | grep -Fx "tmux ${TMUX_VERSION%%-*}"; \
    [ "$(dpkg-query -W -f '${Version}' tmux)" = "${TMUX_VERSION}" ]; \
    scratch=$(mktemp -d); \
    ssh-keygen -q -t ed25519 -N '' -f "$scratch/probe-key"; ssh-keygen -l -f "$scratch/probe-key.pub"; \
    rm -rf "$scratch"; \
    for program in /usr/bin/file /usr/local/libexec/gh-real /usr/local/bin/yq /usr/local/bin/node /usr/bin/tmux; do \
      file -L "$program" | grep -F "$(case "$machine" in x86_64) echo x86-64 ;; aarch64) echo aarch64 ;; esac)" \
        || { echo "$program is not built for $machine" >&2; exit 1; }; \
    done; \
    python3 -c 'import yaml'; \
    LC_ALL=en_US.UTF-8 bash -c '[[ "ä" =~ ^[a-z]$ ]]' 2>/dev/null || { locale -a; echo 'en_US.UTF-8 is not generated' >&2; exit 1; }
