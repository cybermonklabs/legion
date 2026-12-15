# The executor image of BuildBuddy's remote execution (.bazelrc's `rbe` configs, the platforms of
# bazel/rbe/BUILD.bazel): every test and build action that runs remotely runs in a container of
# this image, so it carries what a GitHub runner carries for the tests that read the host: Go,
# jj, Bun, Node, a C toolchain, jq, shellcheck, psql and Python with PyYAML and boto3, at the
# paths a runner's PATH names. .github/ci-images.yaml's rbe-executor row holds the digest the
# platforms pin, and the rbe-executor-image job of ci.yaml calls ci-image-build.yaml to publish it,
# for linux/amd64 and linux/arm64, since CI's jobs run on runners of both.
#
# The base is Ubuntu 24.04, the release of GitHub's ubuntu-24.04 and ubuntu-24.04-arm runners, so
# the C toolchain Bazel detects on the runner (@local_config_cc: /usr/bin/gcc and its include
# directories) is at the same paths here. Actions run as `runner`, uid 1001, as a runner's steps
# do: a test that starts its own PostgreSQL needs a user other than root, and a test of file modes
# reads what a non-root user reads.

# ghcr.io/cybermonklabs/legion/ci, the copy of oven/bun:1.4.4-slim (.github/ci-images.yaml)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4 AS bun

# ghcr.io/cybermonklabs/legion/ci, the copy of ubuntu 24.04 (.github/ci-images.yaml's ubuntu row)
FROM ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55
ARG TARGETARCH

# The runner's packages that tests call by name. python3-yaml and python3-boto3 are the modules the
# CI scripts' tests import; postgresql-client gives psql.
# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends \
      bsdextrautils build-essential bzip2 ca-certificates curl diffutils file gawk git gzip \
      iproute2 jq less libc6-dev make netcat-openbsd openssl patch postgresql-client procps \
      psmisc python3 python3-boto3 python3-yaml rsync shellcheck sqlite3 strace tar tree tzdata \
      unzip util-linux wget xz-utils zip zstd \
    && rm -rf /var/lib/apt/lists/*

# Go: go.work's `go` line, packages/daemon/docker/worker.Dockerfile's ARG GO_VERSION. Each digest is
# the SHA-256 https://go.dev/dl/ publishes for that archive.
ARG GO_VERSION=1.27.3
ARG GO_SHA256_AMD64=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ARG GO_SHA256_ARM64=a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49
# jj: the fork release packages/daemon/docker/worker.Dockerfile's ARG JJ_TOOL names. Each digest is
# of the jj binary in the release tarball, the `jj` and `jj-aarch64` rows of .github/ci-tools.yaml.
ARG JJ_VERSION=0.46.0-sami.20261209-063922
ARG JJ_SHA256_AMD64=c014ba367efa7c7af98ae9237dcd653a8ca7c71f45855bc27894659ac278ce1c
ARG JJ_SHA256_ARM64=3b3a645726f1dcc2129a922c3f462f104b54403cc07dc89719d501dd98b9e03c
# Node 20, the node a runner's PATH gives (Biome's launcher is `#!/usr/bin/env node`). Each digest
# is from https://nodejs.org/dist/v20.20.2/SHASUMS256.txt.
ARG NODE_VERSION=20.20.2
ARG NODE_SHA256_AMD64=df770b2a6f130ed8627c9782c988fda9669fa23898329a61a871e32f965e007d
ARG NODE_SHA256_ARM64=73093db209e4e9e09dd7d15a47aeaab1b74833830df03efa5f942a1122c5fa71
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) go_sha=$GO_SHA256_AMD64 jj_arch=x86_64 jj_sha=$JJ_SHA256_AMD64 node_arch=x64 node_sha=$NODE_SHA256_AMD64 ;; \
      arm64) go_sha=$GO_SHA256_ARM64 jj_arch=aarch64 jj_sha=$JJ_SHA256_ARM64 node_arch=arm64 node_sha=$NODE_SHA256_ARM64 ;; \
      *) echo "no pins for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    t=$(mktemp -d); \
    curl -fsSL --retry 3 -o "$t/go.tgz" "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    echo "$go_sha  $t/go.tgz" | sha256sum --check --strict; \
    tar -xzf "$t/go.tgz" -C /usr/local; \
    ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/; \
    curl -fsSL --retry 3 -o "$t/jj.tgz" \
      "https://github.com/sjawhar/jj/releases/download/v${JJ_VERSION}/jj-v${JJ_VERSION}-${jj_arch}-unknown-linux-musl.tar.gz"; \
    tar -xzf "$t/jj.tgz" -C "$t" ./jj; \
    echo "$jj_sha  $t/jj" | sha256sum --check --strict; \
    install -m 0755 "$t/jj" /usr/local/bin/jj; \
    curl -fsSL --retry 3 -o "$t/node.txz" \
      "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    echo "$node_sha  $t/node.txz" | sha256sum --check --strict; \
    tar -xJf "$t/node.txz" -C /usr/local --strip-components=1 --exclude='*/CHANGELOG.md' --exclude='*/README.md'; \
    rm -rf "$t"

COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
RUN ln -s bun /usr/local/bin/bunx

# The user every action runs as: uid 1001, a runner's, with its home where a runner's is.
RUN groupadd --gid 1001 runner \
    && useradd --uid 1001 --gid 1001 --create-home --home-dir /home/runner --shell /bin/bash runner \
    && chmod 1777 /tmp
USER 1001:1001
WORKDIR /home/runner

RUN go version && jj --version && bun --version && node --version && jq --version \
    && psql --version && shellcheck --version && gcc --version \
    && python3 -c 'import yaml, boto3'
