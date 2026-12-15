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

# git from the Ubuntu Git Maintainers' PPA, as a runner's image installs it: the reftable store
# and the other git features the workspace tests drive are newer than Ubuntu 24.04's own git. The
# PPA's signing key is held to its fingerprint before apt trusts it.
ARG GIT_PPA_KEY_FINGERPRINT=E1DD270288B4E6030699E45FA1715D88E1DF1F24
# hadolint ignore=DL3008
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl gnupg \
    && install -d -m 0755 /etc/apt/keyrings \
    && curl -fsSL --retry 3 "https://keyserver.ubuntu.com/pks/lookup?op=get&search=0x${GIT_PPA_KEY_FINGERPRINT}" \
      | gpg --dearmor > /etc/apt/keyrings/git-core.gpg \
    && test "$(gpg --show-keys --with-colons /etc/apt/keyrings/git-core.gpg | awk -F: '$1 == "fpr" {print $10; exit}')" = "$GIT_PPA_KEY_FINGERPRINT" \
    && echo "deb [signed-by=/etc/apt/keyrings/git-core.gpg] https://ppa.launchpadcontent.net/git-core/ppa/ubuntu noble main" \
      > /etc/apt/sources.list.d/git-core.list \
    && rm -rf /var/lib/apt/lists/*

# The runner's packages that tests call by name. python3-yaml and python3-boto3 are the modules the
# CI scripts' tests import; postgresql-client gives psql, and postgresql-16 the server binaries
# (initdb, postgres) a runner holds under /usr/lib/postgresql/16/bin, with no cluster made;
# openssh-client gives ssh-keygen.
# hadolint ignore=DL3008
RUN install -d /etc/postgresql-common \
    && echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.conf \
    && apt-get update && apt-get install -y --no-install-recommends \
      bsdextrautils build-essential bzip2 diffutils file gawk git gzip iproute2 jq less libc6-dev \
      make netcat-openbsd openssh-client openssl patch postgresql-16 postgresql-client procps \
      psmisc python3 python3-boto3 python3-yaml rsync shellcheck sqlite3 strace tar tree tzdata \
      unzip util-linux wget xz-utils zip zstd \
    && rm -rf /var/lib/apt/lists/*

# Go: go.work's `go` line, packages/daemon/docker/worker.Dockerfile's ARG GO_VERSION. Each digest is
# the SHA-256 https://go.dev/dl/ publishes for that archive.
ARG GO_VERSION=1.27.3
ARG GO_SHA256_AMD64=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ARG GO_SHA256_ARM64=a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49
# jj, Quint and Quint's Rust evaluator: each address and digest below is, verbatim, the
# `mirror_from` (or `primary`) and the `digest` of a row of .github/ci-tools.yaml, the one place a
# tool asset's address is written (.github/scripts/check-ci-tools.sh refuses any other): the `jj`,
# `quint` and `quint-evaluator` rows for amd64 and their `-aarch64` rows for arm64. jj's digest is
# of the binary inside the tarball; the others' are of the asset whole. The jj release is the fork
# release packages/daemon/docker/worker.Dockerfile's ARG JJ_TOOL names, and Quint is laid out as
# .github/actions/install-model-tools lays it out: quint on PATH, the evaluator under QUINT_HOME
# (bazel/rbe's platforms set it), in the directory of the evaluator's version.
#
# mikefarah's yq, which a runner carries and the CI scripts' tests call, has no row: no action
# installs it, and a row nothing installs fails the tool-fallback job
# (.github/scripts/tool-fallback-row-call-sites.sh). So the image builds it with Go from its
# module at the version packages/daemon/docker/worker.Dockerfile's ARG YQ_VERSION names, which
# the Go checksum database (sum.golang.org, GOSUMDB's default) holds to one content.
ARG YQ_VERSION=4.54.1
# Node 22, the node a runner's PATH gives on both CPUs (Biome's launcher is `#!/usr/bin/env node`).
# Each digest is from https://nodejs.org/dist/v22.23.5/SHASUMS256.txt.
ARG NODE_VERSION=22.23.5
ARG NODE_SHA256_AMD64=cdeb8670a0c81f51b4dc4ac61919f9b1ad917b304bf8221eb939570663d240f8
ARG NODE_SHA256_ARM64=2babb9eb5264860d540849f4b064a6fbdebcdc323657d9d382ce23d313fd5e09
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) go_sha=$GO_SHA256_AMD64 node_arch=x64 node_sha=$NODE_SHA256_AMD64 \
        jj_url="https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261209-063922/jj-v0.46.0-sami.20261209-063922-x86_64-unknown-linux-musl.tar.gz" \
        jj_sha=c014ba367efa7c7af98ae9237dcd653a8ca7c71f45855bc27894659ac278ce1c \
        quint_url="https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64" \
        quint_sha=97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39 \
        evaluator_url="https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz" \
        evaluator_sha=774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51 ;; \
      arm64) go_sha=$GO_SHA256_ARM64 node_arch=arm64 node_sha=$NODE_SHA256_ARM64 \
        jj_url="https://github.com/sjawhar/jj/releases/download/v0.46.0-sami.20261209-063922/jj-v0.46.0-sami.20261209-063922-aarch64-unknown-linux-musl.tar.gz" \
        jj_sha=3b3a645726f1dcc2129a922c3f462f104b54403cc07dc89719d501dd98b9e03c \
        quint_url="https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-arm64" \
        quint_sha=2f0cb3f6715303114b2a36f8c1fbe99bf7163929fd4caea754f5518249bd8ee4 \
        evaluator_url="https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-aarch64-unknown-linux-gnu.tar.gz" \
        evaluator_sha=bba4edec6fc51a0491cc54add445b7204819cbcb013bd32222f5e97c00f126ef ;; \
      *) echo "no pins for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    t=$(mktemp -d); \
    curl -fsSL --retry 3 -o "$t/go.tgz" "https://go.dev/dl/go${GO_VERSION}.linux-${TARGETARCH}.tar.gz"; \
    echo "$go_sha  $t/go.tgz" | sha256sum --check --strict; \
    tar -xzf "$t/go.tgz" -C /usr/local; \
    ln -s /usr/local/go/bin/go /usr/local/go/bin/gofmt /usr/local/bin/; \
    curl -fsSL --retry 3 -o "$t/jj.tgz" "$jj_url"; \
    tar -xzf "$t/jj.tgz" -C "$t" ./jj; \
    echo "$jj_sha  $t/jj" | sha256sum --check --strict; \
    install -m 0755 "$t/jj" /usr/local/bin/jj; \
    curl -fsSL --retry 3 -o "$t/node.txz" \
      "https://nodejs.org/dist/v${NODE_VERSION}/node-v${NODE_VERSION}-linux-${node_arch}.tar.xz"; \
    echo "$node_sha  $t/node.txz" | sha256sum --check --strict; \
    tar -xJf "$t/node.txz" -C /usr/local --strip-components=1 --exclude='*/CHANGELOG.md' --exclude='*/README.md'; \
    GOTOOLCHAIN=local GOFLAGS="-modcacherw -trimpath" GOBIN=/usr/local/bin GOPATH="$t/go" GOCACHE="$t/go-cache" CGO_ENABLED=0 \
      /usr/local/go/bin/go install "github.com/mikefarah/yq/v4@v${YQ_VERSION}"; \
    curl -fsSL --retry 3 -o "$t/quint" "$quint_url"; \
    echo "$quint_sha  $t/quint" | sha256sum --check --strict; \
    install -m 0755 "$t/quint" /usr/local/bin/quint; \
    curl -fsSL --retry 3 -o "$t/evaluator.tgz" "$evaluator_url"; \
    echo "$evaluator_sha  $t/evaluator.tgz" | sha256sum --check --strict; \
    install -d -m 0755 /opt/quint-home/rust-evaluator-v0.8.0; \
    tar -xzf "$t/evaluator.tgz" -C /opt/quint-home/rust-evaluator-v0.8.0 quint_evaluator; \
    rm -rf "$t"

COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
RUN ln -s bun /usr/local/bin/bunx

# The user every action runs as: uid 1001, a runner's, with its home where a runner's is.
RUN groupadd --gid 1001 runner \
    && useradd --uid 1001 --gid 1001 --create-home --home-dir /home/runner --shell /bin/bash runner \
    && chmod 1777 /tmp
USER 1001:1001
WORKDIR /home/runner

RUN go version && jj --version && bun --version && node --version && jq --version && yq --version \
    && psql --version && /usr/lib/postgresql/16/bin/initdb --version && shellcheck --version \
    && gcc --version && git --version && command -v ssh-keygen && quint --version \
    && test -x /opt/quint-home/rust-evaluator-v0.8.0/quint_evaluator \
    && python3 -c 'import yaml, boto3'
