# The userland of CI's host test legs (.github/ci-images.yaml's host-leg row). Each test-arm64 and
# test-x86_64 leg of .github/workflows/ci.yaml starts one container of this image and runs every
# Bazel command in it (.github/actions/host-userland), so a test runs these programs and loads
# these libraries, which the image's digest names, and not the GitHub runner image's, which GitHub
# replaces every week or two and serves in two releases at once while it rolls one out
# (.github/ci-notes/ci-caches.md#the-host-userland). The leg's other steps, its caches, its
# services and the test Docker stay on the runner, and the container shares the runner's network,
# processes, cgroups and the directories the leg writes. It is an index for linux/amd64 and
# linux/arm64; image-publish.yaml's host-leg-image job builds it through ci-image-build.yaml.
#
# What it holds is what the runner image gave a host leg's tests, read from both runner images on
# 2026-12-17 (ubuntu24 20261129.29 on x86_64, ubuntu24-arm64 20261213.212 on arm64): each program
# of tools/bazelci/runtimeinputs/runner_tools.txt that the runner has in its system directories,
# from the source the runner has it from, and none that it lacks, so a test that skips without a
# program still skips. Ubuntu's archive gives most of them; git-core's PPA gives git 2.56, as on
# the runner; GitHub's repository gives gh; PostgreSQL's gives the PostgreSQL 16 server (off PATH,
# in /usr/lib/postgresql/16/bin) and its clients; Docker's gives the docker client, 28.0.4 as on
# the runner; Node.js 22 and mikefarah's yq come from their releases. zsh and tmux are here too,
# which the legs installed on the runner before. What the leg's install steps put in its home,
# $RUNNER_TEMP or the tool cache (jj, bun, go, changie, crane, elan, the model tools, uv, helm,
# pulumi, the prepush strace recorder) the container reads from those directories, which it shares.
#
# The container runs as uid 1001, the runner's own user, which owns those directories (initdb
# refuses root, and a uid with no passwd entry). It is `runner` here, with passwordless sudo as on
# the runner, and in group 117, the runner's group of /var/run/docker.sock.

# Ubuntu 24.04, an index for linux/amd64 and linux/arm64 (the ubuntu-534baea6 row).
FROM ghcr.io/cybermonklabs/legion/ci@sha256:534baea6a22c03a63003dbc8dbe78fe34bc0d7e595d9a9dc9834884ff530eb55

ARG DEBIAN_FRONTEND=noninteractive
ARG TARGETARCH

# The SHA-256 of each repository key, checked before apt reads an index that key signs: apt trusts
# every package a key signs, so a rotated key fails this build and a person reads it. PGDG's is
# .github/docker/browser.Dockerfile's ARG PGDG_KEY_SHA256. The git-core PPA's key comes from
# Ubuntu's keyserver, whose export can change its bytes, so its fingerprint is checked instead.
ARG DOCKER_KEY_SHA256=1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570
ARG GH_KEY_SHA256=6084d5d7bd8e288441e0e94fc6275570895da18e6751f70f057485dc2d1a811b
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
ARG GIT_CORE_FINGERPRINT=F911AB184317630C59970973E363C90F8F1B6217

# The docker client of Docker 28.0.4, the release on both runner images (API 1.48).
ARG DOCKER_VERSION=5:28.0.4-1~ubuntu.24.04~noble
# Node.js 22, the major of the runner's /usr/local/bin/node, and mikefarah's yq, the runner's
# /usr/bin/yq: each release asset held to its SHA-256 (nodejs.org's SHASUMS256.txt, yq's
# checksums-bsd).
ARG NODE_VERSION=22.24.0
ARG NODE_SHA256_AMD64=d97f6cf3dcda8aac8401ffc168b0e6b6debb387a10816752e40e4bc88de33fa2
ARG NODE_SHA256_ARM64=2c80687029b236cb3db838be270e061391b6cee0bf32ac9aa303a3f15c405152
ARG YQ_VERSION=4.55.1
ARG YQ_SHA256_AMD64=6e92be74575f4a03255b0aff9f7fcba37071a26c955387d4f62ca21ed4e190e9
ARG YQ_SHA256_ARM64=69d0349df0e6b6bcedc7261d4672c09169505fbbbce277e4a20dcec8ee7580e9

# The runner's group of /var/run/docker.sock and the uid of its user, before any package makes a
# group or a user that could take either number.
RUN groupadd -g 117 docker \
    && groupadd -g 1001 runner \
    && useradd -u 1001 -g 1001 -G docker -m -s /bin/bash runner

# One layer for everything installed; the apt lists go in the same layer.
# hadolint ignore=DL3008
RUN <<'SH'
set -eu
apt-get update
apt-get install -y --no-install-recommends ca-certificates curl gnupg
keys=/etc/apt/keyrings
install -d -m 0755 "$keys"
fetch_key() { # fetch_key <url> <file> <sha256>
  curl -fsSL --retry 5 "$1" -o "$keys/$2"
  printf '%s  %s\n' "$3" "$keys/$2" | sha256sum --check --strict
}
fetch_key https://download.docker.com/linux/ubuntu/gpg docker.asc "$DOCKER_KEY_SHA256"
fetch_key https://cli.github.com/packages/githubcli-archive-keyring.gpg githubcli.gpg "$GH_KEY_SHA256"
fetch_key https://www.postgresql.org/media/keys/ACCC4CF8.asc pgdg.asc "$PGDG_KEY_SHA256"
curl -fsSL --retry 5 "https://keyserver.ubuntu.com/pks/lookup?op=get&options=mr&search=0x$GIT_CORE_FINGERPRINT" -o "$keys/git-core.asc"
got=$(gpg --show-keys --with-colons "$keys/git-core.asc" | awk -F: '$1 == "fpr" {print $10; exit}')
[ "$got" = "$GIT_CORE_FINGERPRINT" ] || { echo "git-core PPA key: fingerprint $got, want $GIT_CORE_FINGERPRINT" >&2; exit 1; }
arch=$(dpkg --print-architecture)
cat > /etc/apt/sources.list.d/host-leg.list <<LIST
deb [arch=$arch signed-by=$keys/docker.asc] https://download.docker.com/linux/ubuntu noble stable
deb [arch=$arch signed-by=$keys/githubcli.gpg] https://cli.github.com/packages stable main
deb [arch=$arch signed-by=$keys/pgdg.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main
deb [arch=$arch signed-by=$keys/git-core.asc] https://ppa.launchpadcontent.net/git-core/ppa/ubuntu noble main
LIST
apt-get update
apt-get install -y --no-install-recommends \
  acl binutils build-essential busybox-static e2fsprogs file gawk gh git iproute2 jq locales \
  lsb-release openssh-client openssl patch perl pkgconf postgresql-16 postgresql-client-16 procps \
  python-is-python3 python3 python3-yaml strace sudo systemd tmux tree tzdata unzip wget xz-utils \
  zip zsh zstd docker-ce-cli="$DOCKER_VERSION"
rm -rf /var/lib/apt/lists/*
# en_US.UTF-8, which the runner has generated and the deploy tests' URL cases run under.
sed -i 's/^# *en_US.UTF-8 UTF-8/en_US.UTF-8 UTF-8/' /etc/locale.gen
locale-gen
printf 'runner ALL=(ALL) NOPASSWD:ALL\n' > /etc/sudoers.d/runner
chmod 0440 /etc/sudoers.d/runner
case $TARGETARCH in
  amd64) node_arch=x64 node_sha=$NODE_SHA256_AMD64 yq_sha=$YQ_SHA256_AMD64 ;;
  arm64) node_arch=arm64 node_sha=$NODE_SHA256_ARM64 yq_sha=$YQ_SHA256_ARM64 ;;
  *) echo "host-leg: no Node.js or yq pin for $TARGETARCH" >&2; exit 1 ;;
esac
scratch=$(mktemp -d)
curl -fsSL --retry 5 "https://nodejs.org/dist/v$NODE_VERSION/node-v$NODE_VERSION-linux-$node_arch.tar.xz" -o "$scratch/node.tar.xz"
printf '%s  %s\n' "$node_sha" "$scratch/node.tar.xz" | sha256sum --check --strict
tar -xJf "$scratch/node.tar.xz" -C /usr/local --strip-components=1 --no-same-owner \
  --exclude=CHANGELOG.md --exclude=LICENSE --exclude=README.md
curl -fsSL --retry 5 "https://github.com/mikefarah/yq/releases/download/v$YQ_VERSION/yq_linux_$TARGETARCH" -o "$scratch/yq"
printf '%s  %s\n' "$yq_sha" "$scratch/yq" | sha256sum --check --strict
install -m 0755 "$scratch/yq" /usr/bin/yq
rm -rf "$scratch"
# The name of this userland, which //.github/actions/host-userland:env_probe_test reads to show that
# its action and its test ran in the container and not on the runner.
printf 'host-leg\n' > /etc/legion-userland
SH

# The runner's locale, for a command the container runs with no environment of the leg's.
ENV LANG=C.UTF-8

# What each consumer relies on, checked here so a build that lost one fails by name rather than a
# leg: the releases above, the PostgreSQL server off PATH, the locale, the user, its groups and sudo.
RUN <<'SH'
set -eu
fail() { echo "host-leg: $*" >&2; exit 1; }
git --version | grep -q '^git version 2\.5[6-9]\.' || fail "git is $(git --version), not the PPA's 2.56 or later"
[ "$(docker --version | awk '{print $3}')" = 28.0.4, ] || fail "docker is $(docker --version)"
[ "$(node --version)" = "v$NODE_VERSION" ] || fail "node is $(node --version)"
yq --version | grep -q "v$YQ_VERSION\$" || fail "yq is $(yq --version)"
[ -x /usr/lib/postgresql/16/bin/initdb ] || fail "no PostgreSQL 16 server in /usr/lib/postgresql/16/bin"
# The check packages/envoy/deploy/scripts/autodeploy_test.sh's url_locale_control makes.
LC_ALL=en_US.UTF-8 bash -c '[[ "ä" =~ ^[a-z]$ ]]' 2> /dev/null || fail "en_US.UTF-8 is not generated"
[ "$(id -u runner):$(id -g runner)" = 1001:1001 ] || fail "runner is $(id runner)"
id -nG runner | tr ' ' '\n' | grep -qx docker || fail "runner is not in the docker group: $(id runner)"
[ "$(getent group docker | cut -d: -f3)" = 117 ] || fail "the docker group is $(getent group docker)"
su runner -c 'sudo -n true' || fail "runner cannot sudo"
python3 -c 'import yaml' || fail "python3 has no PyYAML"
SH
