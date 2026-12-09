# Browser targets that can launch WebKit or Firefox run in Playwright's browser host image.
# The extra harness tools are installed from the digest-pinned package closure prepared before
# the Docker build, without reading an Ubuntu or PGDG mirror during installation.
#
# .github/workflows/browser-image.yaml builds it, .github/workflows/browser-image-publish.yaml
# publishes it from main, and .github/ci-images.yaml holds its row: `built:
# .github/docker/browser.Dockerfile` where a copied row holds `upstream:`, with
# the digest .github/scripts/dispatch-browser-target.sh pins for shard and alone targets.
# CI requests those Bazel targets through its existing shard and browser jobs.
# The image's build and loaded-image probe run as //:browser_image without publication.
# Only main's publisher pushes it, before an independent trusted pin update.
#
# The base bakes the browsers and every host package they need under /ms-playwright, with
# PLAYWRIGHT_BROWSERS_PATH pointing at it, and its Playwright version is the one bun.lock
# resolves (1.64.1: `bun.lock#"@playwright/test@1.64.1"` and `bun.lock#"playwright@1.64.1"`).
# .github/scripts/check-playwright-version.sh refuses a
# head where the two disagree: it reads the base FROM below, finds that digest's row, and takes
# the Playwright release out of that row's upstream tag. The base is this repository's own copy
# of mcr.microsoft.com/playwright:v1.64.1-noble, row playwright-v1.64.1-noble-2f05f8a7;
# 990,220,611 bytes compressed in 7 layers for linux/amd64.
# A shard target starts the file store from this image's weed binary on 127.0.0.1:18333.
# dispatch-browser-target.sh runs the target through docker run without a Docker daemon inside.
# The source is this repository's own copy of chrislusf/seaweedfs:3.97, row
# seaweedfs-3.97-bb05d66d of .github/ci-images.yaml. Its /usr/bin/weed is a static ELF,
# so it needs nothing else copied with it.
#
# PostgreSQL 18 carries pgvector and pg_textsearch 1.5.1, preloaded by each cluster's sample.
#
# Both installation stages verify the prepared PGDG key against its pinned digest.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76

# A named stage, and never `COPY --from=<a registry reference>`:
# .github/scripts/check-ci-images.sh reads a FROM argument and does not read a COPY --from, so
# the second form would take this digest past the gate that holds every CI image to a row of
# .github/ci-images.yaml.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:bb05d66d2963b1cc48073190781c3dd29e2c4c88a2ae2986bf58e38c86d89c6e AS weed

# Build against extracted server headers without installing their LLVM/Clang dependencies.
# Only the extension's installed files and license enter the final image.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f AS textsearch-build
ARG PGDG_KEY_SHA256
ARG DEBIAN_FRONTEND=noninteractive
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e
WORKDIR /src/pg_textsearch
RUN --network=none --mount=type=bind,from=browser_inputs,source=.,target=/tmp/browser-inputs \
    set -eux; \
    cd /tmp/browser-inputs; \
    sha256sum --check --strict manifest.sha256; \
    sha256sum --check --strict build-manifest.sha256; \
    printf '%s  %s\n' "$PGDG_KEY_SHA256" apt.postgresql.org.asc | sha256sum --check --strict; \
    printf '%s  %s\n' 445a546810cbc17e15d05ff8a391f1b693eab382a2ef6efbf72e1c37fa0c48d0 \
      "sources/pg_textsearch-${PG_TEXTSEARCH_COMMIT}.tar.gz" | sha256sum --check --strict; \
    install -d /etc/postgresql-common /tmp/empty-lists/partial /tmp/pg-headers; \
    echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.conf; \
    apt-get install -y --no-install-recommends \
      -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=- \
      -o Dir::State::Lists=/tmp/empty-lists \
      /tmp/browser-inputs/debs/*.deb /tmp/browser-inputs/build-debs/*.deb; \
    dpkg-deb --extract headers-deb/postgresql-server-dev-18_*.deb /tmp/pg-headers; \
    tar -xzf "sources/pg_textsearch-${PG_TEXTSEARCH_COMMIT}.tar.gz" \
      -C /src/pg_textsearch --strip-components=1; \
    cd /src/pg_textsearch; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
      includedir_server=/tmp/pg-headers/usr/include/postgresql/18/server; \
    make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
      includedir_server=/tmp/pg-headers/usr/include/postgresql/18/server install DESTDIR=/install

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
LABEL org.opencontainers.image.description="Playwright v1.64.1-noble with PostgreSQL 18, pgvector and pg_textsearch 1.5.1, weed, jq, python3 with PyYAML, flock, a C/C++ toolchain and a DejaVu core font: the image every CI job that can launch WebKit or Firefox runs in"

# What the base image already carries, read from its own config history and then from the built
# image rather than guessed: node 26 and npm (NODE_VERSION=26, not 24), yarn, curl, wget, gpg,
# ca-certificates (so the openssl CLI too, which `packages/dispatch/e2e/run-server.sh#openssl genrsa`
# needs), git,
# openssh-client, zstd, `flock` (util-linux is an Ubuntu base package), a `pwuser` at
# **uid 1001, gid 1001** -- not 1000 -- and the browsers at /ms-playwright.
# The offline install below ignores every inherited apt source.
# What it does not carry is a toolchain: its own build installs curl, wget, gpg,
# ca-certificates, nodejs, git, openssh-client and zstd, adds yarn through npm, and then runs
# `playwright-core install-deps`, which is the browsers' runtime libraries and no compiler.
# Read rather than inferred from an error: mcr.microsoft.com/playwright:v1.64.1-noble answers
# today with this base's own digest, none of the seven layers of its linux/amd64 manifest holds
# usr/bin/make, gcc, g++, cc or c++, and the 515 packages of its dpkg status hold no make, gcc,
# g++, binutils or libc6-dev. build-essential below is what answers for that, and says why.
ARG DEBIAN_FRONTEND=noninteractive

# PostgreSQL 18 and its matching vector extension come from PGDG, since Ubuntu noble carries 16.
# browser-packages.lock.json pins the complete package closure for this base on linux/amd64.
# pg_textsearch is built above for the same server major.
ARG PG_MAJOR=18
# The SHA-256 of PGDG's armored signing key, checked before it is installed from the prepared
# inputs. A rotated or re-exported key fails rather than being trusted as served.
# This repeats the pgdg-key row's digest in .github/ci-tools.yaml;
# tools/bazelci/pins's TestBrowserImageKeyIsThePgdgKeyRow holds it to that row.
# browser_pgdg_key and browser-inputs read the row to prepare the key.
# This ARG independently checks those bytes inside the build; the recipe also hashes the row.
# Native input keys decide candidate execution, and only main publishes changed recipes.
ARG PGDG_KEY_SHA256
# The uid GitHub's ubuntu-24.04 runner runs as, which owns $GITHUB_WORKSPACE and its bind mounts.
# dispatch-browser-target.sh uses docker run with the runner's uid, not a container: job.
# initdb refuses root and a uid with no passwd entry.
# The base already provides uid 1001 as pwuser, created by its own adduser pwuser.
# Nothing here creates that user. The assertion below refuses a base that numbers pwuser differently.
ARG RUNNER_UID=1001

# Original .debs retain their maintainer scripts: postinst registers the compiler alternatives
# and PostgreSQL wrappers that the assertion block below checks.
# The lock's direct requests include PyYAML for ci-tools.sh, unzip for setup-bun, DejaVu for
# consistent sans-serif metrics, build-essential for node-gyp, and the GStreamer inspection tool.
# Apt reads neither sources nor package indexes, and maintainer scripts have no network.
# The pinned BuildKit image's bundled frontend supports --network=none without a syntax pull.
RUN --network=none --mount=type=bind,from=browser_inputs,source=.,target=/tmp/browser-inputs \
    set -eux; \
    # The harness makes its own cluster, so postgresql-common must not create the default one.
    install -d /etc/postgresql-common; \
    echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.conf; \
    printf '%s  %s\n' "$PGDG_KEY_SHA256" \
      /tmp/browser-inputs/apt.postgresql.org.asc > /tmp/pgdg-key.sha256; \
    sha256sum --check --strict /tmp/pgdg-key.sha256; \
    rm -f /tmp/pgdg-key.sha256; \
    install -D -m 0644 /tmp/browser-inputs/apt.postgresql.org.asc \
      /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc; \
    cd /tmp/browser-inputs; \
    sha256sum --check --strict /tmp/browser-inputs/manifest.sha256; \
    cut -d ' ' -f3- manifest.sha256 | LC_ALL=C sort > /tmp/browser-manifest-files; \
    printf '%s\n' debs/*.deb | LC_ALL=C sort > /tmp/browser-archive-files; \
    cmp /tmp/browser-manifest-files /tmp/browser-archive-files; \
    rm -f /tmp/browser-manifest-files /tmp/browser-archive-files; \
    install -d /tmp/empty-lists/partial; \
    # Apt's file method resolves local archives to absolute paths for dpkg. \
    # --no-download discards that queued work and leaves relative cache filenames. \
    apt-get install -y --no-install-recommends \
      -o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts=- \
      -o Dir::State::Lists=/tmp/empty-lists /tmp/browser-inputs/debs/*.deb; \
    apt-get clean; \
    rm -rf /tmp/empty-lists /var/lib/apt/lists/*

# The `weed` of the stage above, in the one place a PATH lookup finds it.
COPY --from=weed /usr/bin/weed /usr/local/bin/weed
COPY --from=textsearch-build /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=textsearch-build /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
COPY --from=textsearch-build /src/pg_textsearch/LICENSE /usr/share/doc/pg_textsearch/copyright

# initdb copies this sample into each new cluster, including the harness's template.
RUN set -eu; \
    sharedir=$(/usr/lib/postgresql/18/bin/pg_config --sharedir); \
    printf "\nshared_preload_libraries = 'pg_textsearch'\n" >> "$sharedir/postgresql.conf.sample"

# initdb and pg_ctl live only in the version directory (the DISPATCH_E2E_PG_BIN the suite
# names); psql, pg_config and the rest are also reachable through postgresql-common's wrappers
# in /usr/bin. Appended, so nothing here shadows a runner tool of the same name.
ENV PATH="${PATH}:/usr/lib/postgresql/${PG_MAJOR}/bin"

# What this image promises, asserted at build time rather than in a CI step: a base or package
# change fails the build with the thing's own name rather than a browser row a day later.
RUN set -eux; \
    # The five GStreamer decoders WebKit plays media through, each `--exists`, which answers
    # from the registry this very command builds. All five are already in the base:
    # matroskademux and vp8dec from gstreamer1.0-plugins-good, h264parse from
    # gstreamer1.0-plugins-bad, avdec_h264 from gstreamer1.0-libav and vorbisdec from
    # gstreamer1.0-plugins-base, every one of them installed by the base image's own
    # `playwright-core install-deps`. Only gst-inspect-1.0 itself had to be added
    # (gstreamer1.0-tools, above).
    for element in matroskademux vp8dec h264parse avdec_h264 vorbisdec; do \
      gst-inspect-1.0 --exists "$element" \
        || { echo "::error::the GStreamer registry holds no $element"; exit 1; }; \
      echo "gst-inspect-1.0 --exists $element: present"; \
    done; \
    # Every tool the Dispatch end-to-end harness and run-server.sh reach for, and the toolchain
    # a source build of a dependency reaches for, proven here so a missing one fails the build
    # rather than a job. make, gcc and g++ are what build-essential installs; cc and c++ are the
    # update-alternatives links gcc's and g++'s own postinst registers. A node-gyp build reaches
    # for both kinds: the Makefile gyp writes leaves CC and CXX to make's built-in rules, which
    # are `cc` and `g++`, and its host compilers default to the literal `gcc` and `g++`
    # (node-gyp's gyp/pylib/gyp/generator/make.py). All five, so the build fails on a package
    # that went missing and on an alternative that was never registered alike.
    for tool in psql initdb pg_ctl pg_config python3 flock jq weed git openssl unzip tar curl \
      node fc-match make gcc g++ cc c++; do \
      command -v "$tool" >/dev/null || { echo "::error::the image holds no $tool"; exit 1; }; \
      printf '%-10s %s\n' "$tool" "$(command -v "$tool")"; \
    done; \
    # dispatch-browser-target.sh runs browser targets through docker run as the runner's uid.
    # The base's adduser pwuser provides uid 1001. Nothing here creates it.
    # Refuse a base numbering pwuser differently, since initdb requires a passwd entry.
    getent passwd "${RUNNER_UID}" \
      || { echo "::error::no passwd entry holds uid ${RUNNER_UID}, which native browser targets run as"; exit 1; }; \
    # The generic family the docs site's screenshots and the suite's layout rows measure text
    # in. This image must answer it as GitHub's ubuntu-24.04 runner does, which is the whole
    # reason fonts-dejavu-core is installed above; without it fontconfig falls through to
    # Playwright's own CJK faces, whose metrics differ.
    expected='DejaVuSans.ttf: "DejaVu Sans" "Book"'; \
    answer=$(fc-match sans-serif); \
    echo "fc-match sans-serif: $answer"; \
    [ "$answer" = "$expected" ] \
      || { echo "::error::fc-match sans-serif answered '$answer', not '$expected'"; exit 1; }; \
    pg_config --version; \
    python3 --version; \
    # The module above, since `python3 --version` passes without it and setup-bun's
    # second-source step, which runs before any browser step, needs it.
    python3 -c 'import yaml; print("python3 yaml", yaml.__version__)'; \
    weed version

# Boot from the sample as the same user as the browser jobs, with no TCP listener.
RUN set -eu; \
    pgbin=/usr/lib/postgresql/18/bin; \
    sharedir=$("$pgbin/pg_config" --sharedir); \
    grep -Eq "^default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*$" \
      "$sharedir/extension/pg_textsearch.control" \
      || { echo 'pg_textsearch.control: expected default_version 1.5.1' >&2; exit 1; }; \
    test -f "$("$pgbin/pg_config" --pkglibdir)/pg_textsearch.so"; \
    grep -Fx "shared_preload_libraries = 'pg_textsearch'" "$sharedir/postgresql.conf.sample"; \
    test "$(id -u pwuser)" = "$RUNNER_UID"; \
    scratch=$(mktemp -d /tmp/pg-textsearch.XXXXXXXX); \
    trap 'runuser -u pwuser -- "$pgbin/pg_ctl" -D "$scratch/data" -m immediate -w stop >/dev/null 2>&1 || true; rm -rf "$scratch"' EXIT; \
    chown "$RUNNER_UID" "$scratch"; \
    runuser -u pwuser -- "$pgbin/initdb" -D "$scratch/data"; \
    runuser -u pwuser -- "$pgbin/pg_ctl" -D "$scratch/data" -l "$scratch/postgres.log" \
      -o "-c listen_addresses='' -k $scratch" -w start \
      || { cat "$scratch/postgres.log"; exit 1; }; \
    loaded=$(runuser -u pwuser -- "$pgbin/psql" -XAt -v ON_ERROR_STOP=1 -h "$scratch" -d postgres \
      -c 'show shared_preload_libraries'); \
    test "$loaded" = pg_textsearch \
      || { echo "shared_preload_libraries: expected pg_textsearch, got '$loaded'" >&2; exit 1; }; \
    runuser -u pwuser -- "$pgbin/psql" -X -v ON_ERROR_STOP=1 -h "$scratch" -d postgres \
      -c 'create extension pg_textsearch'; \
    runuser -u pwuser -- "$pgbin/pg_ctl" -D "$scratch/data" -m fast -w stop; \
    rm -rf "$scratch"; \
    trap - EXIT
