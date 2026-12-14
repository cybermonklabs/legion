# The image every CI job that can launch WebKit or Firefox runs in: Playwright's own browser
# host image, with the few tools the Dispatch end-to-end harness needs added at image-build
# time, so that no CI job installs a browser host package from Ubuntu's apt mirror pool
# (dispatch://INFRA-1443).
#
# .github/workflows/ci-image-build.yaml builds and publishes it, and .github/ci-images.yaml holds
# its row: `built: .github/docker/browser.Dockerfile` where a copied row holds `upstream:`, with
# the digest the two `container:` jobs of .github/workflows/dispatch-browser.yaml pin, `shard`
# and `alone`. They are named and not numbered: a line number in another file goes stale at the
# next edit there, and a job name is what a reader greps for anyway. ci.yaml declares no
# `container:` of its own: it reaches those jobs by calling that workflow.
#
# The base bakes the browsers and every host package they need under /ms-playwright, with
# PLAYWRIGHT_BROWSERS_PATH pointing at it, and its Playwright version is the one bun.lock
# resolves (1.64.1: `bun.lock#"@playwright/test@1.64.1"` and `bun.lock#"playwright@1.64.1"`).
# .github/scripts/check-playwright-version.sh refuses a
# head where the two disagree: it reads the base FROM below, finds that digest's row, and takes
# the Playwright release out of that row's upstream tag. The base is this repository's own copy
# of mcr.microsoft.com/playwright:v1.64.1-noble, row playwright-v1.64.1-noble-2f05f8a7;
# 990,220,611 bytes compressed in 7 layers for linux/amd64.
#
# PostgreSQL 18 carries pgvector and pg_textsearch 1.5.1, and the server's postgresql.conf.sample
# preloads pg_textsearch, so every cluster the Dispatch browser harness's own initdb makes
# preloads it (packages/dispatch/e2e/harness-postgres.ts).
#
# The file store the Dispatch browser suite uploads through, which CI ran as a `docker run` of
# chrislusf/seaweedfs:3.97 published on 127.0.0.1:18333. A job inside a container cannot reach a
# container the job started, so the binary is baked in below and the job starts it on that same
# address. The source is this repository's own copy of that image, row seaweedfs-3.97-bb05d66d
# of .github/ci-images.yaml; `weed` lives at /usr/bin/weed there and is a static ELF, so it
# needs nothing else copied with it.
#
# The SHA-256 of apt.postgresql.org's armored signing key, checked in both stages that read that
# repository (textsearch-build and the final stage) before apt reads one index signed by it: apt
# trusts every package the key signs, so a rotated or re-exported key has to fail this build and
# be read by a person rather than be trusted as served. It is the same key, from the same URL,
# that packages/daemon/docker/worker.Dockerfile fetches, and this value is that file's own ARG
# PGDG_KEY_SHA256 copied across; its header records which key it stands for, RSA-4096 B97B 0AFC
# AA1A 47F0 44F2 44A0 7FCC 7D46 ACCC 4CF8, uid "PostgreSQL Debian Repository". It is declared
# before the first FROM so both stages take one value.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76

# A named stage, and never `COPY --from=<a registry reference>`:
# .github/scripts/check-ci-images.sh reads a FROM argument and does not read a COPY --from, so
# the second form would take this digest past the gate that holds every CI image to a row of
# .github/ci-images.yaml.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:bb05d66d2963b1cc48073190781c3dd29e2c4c88a2ae2986bf58e38c86d89c6e AS weed

# pg_textsearch is built from source in a stage of its own, so the final image carries only its
# installed files and none of postgresql-server-dev-18 or the source tree. The stage starts from
# the same Playwright base, whose git and curl it uses, and builds against noble-pgdg's 18, the
# server the final stage installs.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f AS textsearch-build
ARG PGDG_KEY_SHA256
# Use the same noble-pgdg headers and checked key as the server below.
# Use the final stage's 120 s key and index bounds, and its 300 s package bound.
# The local checksum check remains outside the retry.
# hadolint ignore=DL3008
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eu; \
    install -d /usr/share/postgresql-common/pgdg; \
    retry 120 "pgdg key" curl -fsSL https://www.postgresql.org/media/keys/ACCC4CF8.asc \
      -o /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc; \
    printf '%s  %s\n' "$PGDG_KEY_SHA256" \
      /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc > /tmp/pgdg-key.sha256; \
    sha256sum --check --strict /tmp/pgdg-key.sha256; \
    rm -f /tmp/pgdg-key.sha256; \
    echo 'deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] https://apt.postgresql.org/pub/repos/apt noble-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list; \
    retry 120 "apt-get update" apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1; \
    retry 300 "apt-get install" apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 build-essential postgresql-server-dev-18; \
    rm -rf /var/lib/apt/lists/*

WORKDIR /src/pg_textsearch
# v1.5.1, packages/daemon/docker/worker.Dockerfile's ARG PG_TEXTSEARCH_COMMIT copied across. Fetch
# the commit, not a movable tag, and skip PGXS's LLVM bitcode.
# worker.Dockerfile records the same shallow fetch's 0.75 s gVisor measurement and 60 s bound.
# Checkout and compilation stay outside the retry.
RUN permanent='^fatal: repository [^ ]+ not found$|^fatal: unable to access [^ ]+: The requested URL returned error: (401|403|404|410)$|^fatal: (Authentication failed for|could not read (Username|Password) for) |^fatal: remote error: upload-pack: not our ref [0-9a-f]+$'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; } \
    && git init \
    && retry 60 "pg_textsearch source" git fetch --depth 1 https://github.com/timescale/pg_textsearch.git fa142d049d08eac45a263f5abc250c8877ae076e \
    && git checkout --detach FETCH_HEAD \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install DESTDIR=/install

FROM ghcr.io/cybermonklabs/legion/ci@sha256:2f05f8a734509a7b3f26a912639488ee08f58a7b292d14d62271bcff9038768f

LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion
LABEL org.opencontainers.image.description="Playwright v1.64.1-noble with PostgreSQL 18, pgvector and pg_textsearch 1.5.1, weed, jq, python3 with PyYAML, flock, a C/C++ toolchain and a DejaVu core font: the image every CI job that can launch WebKit or Firefox runs in"

# What the base image already carries, read from its own config history and then from the built
# image rather than guessed: node 26 and npm (NODE_VERSION=26, not 24), yarn, curl, wget, gpg,
# ca-certificates (so the openssl CLI too, which `packages/dispatch/e2e/run-server.sh#openssl genrsa`
# needs), git,
# openssh-client, zstd, `flock` (util-linux is an Ubuntu base package), a `pwuser` at
# **uid 1001, gid 1001** -- not 1000 -- and the browsers at /ms-playwright. Its apt sources
# point at azure.archive.ubuntu.com, which this build inherits. A stalled mirror here fails one
# image build and no test job, which is the whole point of installing at build time.
# What it does not carry is a toolchain: its own build installs curl, wget, gpg,
# ca-certificates, nodejs, git, openssh-client and zstd, adds yarn through npm, and then runs
# `playwright-core install-deps`, which is the browsers' runtime libraries and no compiler.
# Read rather than inferred from an error: mcr.microsoft.com/playwright:v1.64.1-noble answers
# today with this base's own digest, none of the seven layers of its linux/amd64 manifest holds
# usr/bin/make, gcc, g++, cc or c++, and the 515 packages of its dpkg status hold no make, gcc,
# g++, binutils or libc6-dev. build-essential below is what answers for that.
ARG DEBIAN_FRONTEND=noninteractive

# PostgreSQL's own apt repository (apt.postgresql.org), because Ubuntu noble carries 16 and the
# harness's migration 0072 needs a `vector` extension built against the server it runs
# (packages/dispatch/e2e/harness-postgres.ts). The install pins postgresql-18-pgvector at the
# pgvector of CI's Postgres service (packages/envoy/internal/testpg/testpg.go), so the build
# fails once noble-pgdg stops serving that version.
# pg_textsearch is built above for the same server major.
ARG PG_MAJOR=18
ARG PGDG_KEY_SHA256
# The uid GitHub's ubuntu-24.04 runner runs as, and the uid that owns $GITHUB_WORKSPACE and
# every bind mount a `container:` job gets. `initdb` refuses to run as root, so the job runs the
# container as this uid -- and `initdb` refuses a uid with no passwd entry too. This base
# already answers for uid 1001: it is `pwuser`, created by the base image's own `adduser
# pwuser`. Nothing here creates that user, so the assertion block below is what holds the
# promise: a future base that numbers pwuser differently fails the build by name instead of
# publishing an image whose steps run as somebody else.
ARG RUNNER_UID=1001

# One layer for everything that is installed. The apt lists are removed in the same layer, so
# they never reach the pushed image.
# Its three fetches retry in the one inline loop every network RUN of this repository's
# Dockerfiles opens with (packages/daemon/docker/worker.Dockerfile describes it above its first
# copy, THE INLINE retry()), on the bounds packages/daemon/docker/worker.Dockerfile writes: 120 s
# for the signing key, one small file, and for the index read, 300 s for the package set, and the
# index read carries apt's error-mode option, so a failed index fails the attempt rather than
# warning past it. Its `permanent` pattern holds curl's and apt-get's answers no retry changes, so
# a 404 of the key or of a package ends the RUN at that attempt. Both apt calls carry
# `-o Debug::pkgAcquire::Worker=1`, whose line for each failed URL holds its status
# (worker.Dockerfile's paragraph on apt-get update says why). The key's
# URL and the repository's are each set once and both fetched and named from that one variable,
# so a fetch that exhausts its attempts names what it failed on.
RUN permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'; \
  retry() { b=$1; what=$2; shift 2; i=1; e=$(mktemp); while :; do timeout -k 5 "$b" "$@" 2> "$e" && { cat "$e" >&2; rm -f "$e"; return 0; }; s=$?; \
  cat "$e" >&2; refusals='^E: (Failed to fetch [^ ]+ +(401|403|404|410) |Some files failed to download|Some index files failed to download\. |The repository .* (does not have a Release file|no longer has a Release file|is not signed|is no longer signed)\.|Unable to fetch some archives, maybe run apt-get update or try with --fix-missing\?)'; if [ -n "$permanent" ] && [ "$s" -ne 124 ] && [ "$s" -ne 137 ] && [ "$s" -ne 143 ] && grep -Eiq -e "$permanent" "$e" && ! grep -Eiq -e 'Transient-Failure:%20true|Hash Sum mismatch' "$e" && ! grep -F 'URI%20Failure' "$e" | grep -Eiv -e 'FailReason:%20HttpError(401|403|404|410)(%0a|$)' > /dev/null && ! grep -E '^E: ' "$e" | grep -Ev -e "$refusals" > /dev/null && { ! grep -qF 'URI%20Failure' "$e" || grep -Eq -e "$refusals" "$e"; }; then rm -f "$e"; \
  echo "retry: $what: attempt $i of 5 failed with an answer no retry changes (exit $s)" >&2; return "$s"; fi; \
  echo "retry: $what: attempt $i of 5 failed" >&2; \
  [ "$i" -ge 5 ] && { echo "$what failed after $i attempts (last exit $s)" >&2; rm -f "$e"; return "$s"; }; \
  sleep "$(( 10 << (i - 1) ))"; i=$((i + 1)); done; }; \
    set -eux; \
    # postgresql-common's postinst runs `pg_createcluster` and so a whole `initdb` for a cluster
    # at /var/lib/postgresql/18/main that nothing here ever starts: the harness makes its own
    # under the run's temporary directory. Turning it off keeps both the build and the image
    # smaller.
    install -d /etc/postgresql-common; \
    echo 'create_main_cluster = false' > /etc/postgresql-common/createcluster.conf; \
    install -d /usr/share/postgresql-common/pgdg; \
    u=https://www.postgresql.org/media/keys/ACCC4CF8.asc; \
    retry 120 "pgdg signing key download from $u" \
      curl -fsSLo /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc "$u"; \
    # The key is checked before the source that trusts it is written, so no index signed by an
    # unexpected key is ever read. The ARG above says what the value is and where it came from.
    printf '%s  %s\n' "$PGDG_KEY_SHA256" \
      /usr/share/postgresql-common/pgdg/apt.postgresql.org.asc > /tmp/pgdg-key.sha256; \
    sha256sum --check --strict /tmp/pgdg-key.sha256; \
    rm -f /tmp/pgdg-key.sha256; \
    repo=https://apt.postgresql.org/pub/repos/apt; \
    echo "deb [signed-by=/usr/share/postgresql-common/pgdg/apt.postgresql.org.asc] $repo noble-pgdg main" \
      > /etc/apt/sources.list.d/pgdg.list; \
    retry 120 "apt-get update from the base's Ubuntu sources and $repo noble-pgdg" \
      apt-get update -o APT::Update::Error-Mode=any -o Debug::pkgAcquire::Worker=1; \
    retry 300 "apt-get install from the base's Ubuntu sources and $repo noble-pgdg" \
      apt-get install -y --no-install-recommends -o Debug::pkgAcquire::Worker=1 \
      "postgresql-${PG_MAJOR}" \
      "postgresql-client-${PG_MAJOR}" \
      "postgresql-${PG_MAJOR}-pgvector=0.8.7-2.pgdg24.04+1" \
      python3 \
      # yaml, which .github/scripts/ci-tools.sh imports to read a row of
      # .github/ci-tools.yaml (its functions ci_tools__row and ci_tools_rows). GitHub's
      # ubuntu-24.04 runner carries PyYAML in its system python, so the second source every
      # tool install reads was written against an interpreter that has it; this base's python3
      # has it not. Without this package ./.github/actions/setup-bun dies with
      # `ModuleNotFoundError: No module named 'yaml'` in its second-source step, which runs
      # before any browser step of the jobs this image serves -- measured in runs 42564330394
      # and 42564284422, where all seven container legs of each died there.
      python3-yaml \
      util-linux \
      jq \
      # fc-list and fc-match, and the font the runner image resolves `sans-serif` to.
      # Measured: on ubuntu-24.04 `fc-match sans-serif` answers the system's DejaVuSans.ttf,
      # family "DejaVu Sans", style "Book", and in this base, which carries Playwright's
      # `tools` fonts and no DejaVu at all, it answers wqy-zenhei.ttc, family
      # "WenQuanYi Zen Hei", style "Regular" -- a CJK face with different metrics.
      # Every layout row of the suite measures text, and one of them, the reasoning link's padded
      # box (`packages/dispatch/e2e/agent-view.e2e.ts#on a phone the live view keeps a reasoning link's padded box off the line above`), failed by 0.8 px in runs
      # 42338254048, 42339402235 and 42340825955 for exactly that reason. fonts-dejavu-core is
      # 1.1 MB and makes the two machines resolve the same family. The assertion block below is
      # what holds the answer where it has to be.
      fontconfig \
      fonts-dejavu-core \
      # oven-sh/setup-bun extracts Bun's release zip with @actions/tool-cache, whose
      # extractZip execs `unzip` on Linux (dist/setup/index.js, extractZipNix). Without it
      # ./.github/actions/setup-bun fails in a container before anything else runs.
      unzip \
      # build-essential supplies C and C++ tools for Bazel's `rules_cc` toolchain, used by the
      # `shard` and `alone` jobs of .github/workflows/dispatch-browser.yaml to build and test.
      # Their `bun install` steps use --ignore-scripts, so installs build no dependency from source.
      #
      # build-essential and not a hand-picked `make gcc g++`: gcc pulls libc6-dev and g++
      # pulls libstdc++-13-dev either way, so the trio is 41 new packages and 236 MiB
      # installed where the metapackage is 48 and 240 MiB -- 4.4 MiB for the name the runner
      # itself carries. Those figures are summed from noble's own package indexes against this
      # base's dpkg status rather than measured in a built image, which no machine outside CI
      # here can build.
      build-essential \
      # gst-inspect-1.0, which Playwright's own dependency list does not install: it ships the
      # GStreamer libraries and plugins WebKit links and loads, not the command-line tools. The
      # registry assertion below is the thing that needs it.
      gstreamer1.0-tools; \
    apt-get clean; \
    rm -rf /var/lib/apt/lists/*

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
    # The Dispatch end-to-end harness, run-server.sh and Bazel's `rules_cc` toolchain need these
    # tools on PATH. A missing tool fails the image build here.
    for tool in psql initdb pg_ctl pg_config python3 flock jq weed git openssl unzip tar curl \
      node fc-match make gcc g++ cc c++; do \
      command -v "$tool" >/dev/null || { echo "::error::the image holds no $tool"; exit 1; }; \
      printf '%-10s %s\n' "$tool" "$(command -v "$tool")"; \
    done; \
    # The uid every `container:` job of .github/workflows/dispatch-browser.yaml runs as
    # (`--user 1001`), which the base's own `adduser pwuser` answers for. Nothing in this file
    # creates it, so this read is what holds that promise: a base numbering pwuser differently
    # fails the build here by name, rather than publishing an image whose steps run as a uid
    # with no passwd entry -- which `initdb` refuses outright.
    getent passwd "${RUNNER_UID}" \
      || { echo "::error::no passwd entry holds uid ${RUNNER_UID}, which every container: job runs as"; exit 1; }; \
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
