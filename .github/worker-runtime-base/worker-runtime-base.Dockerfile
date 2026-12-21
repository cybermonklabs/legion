# The worker's Debian and PostgreSQL packages. The worker build consumes this image by
# digest, so its build never reads the Debian or PostgreSQL package indexes.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4 AS pgdg-base

# Check the PostgreSQL repository key before reading any index signed by it. PGDG supplies
# PostgreSQL 18 and libpq5; all other packages prefer Debian. The pgvector version comes
# from PGDG's archive pool because the live index drops superseded versions.
ARG PGDG_KEY_SHA256=0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76
RUN install -d -m 0755 /etc/apt/keyrings \
    && apt-get update && apt-get install -y --no-install-recommends ca-certificates curl \
    && curl --retry 1 --retry-all-errors -fsSL -o /etc/apt/keyrings/pgdg.asc https://www.postgresql.org/media/keys/ACCC4CF8.asc \
    && printf '%s  %s\n' "$PGDG_KEY_SHA256" /etc/apt/keyrings/pgdg.asc > /tmp/pgdg-key.sha256 \
    && sha256sum --check --strict /tmp/pgdg-key.sha256 \
    && rm -f /tmp/pgdg-key.sha256 \
    && echo 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt trixie-pgdg main' \
      > /etc/apt/sources.list.d/pgdg.list \
    && printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
      'Package: postgresql* libpq5' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg \
    && rm -rf /var/lib/apt/lists/*

FROM pgdg-base AS runtime-packages
# Do not ship the cluster or private key that postgresql-common creates during installation.
# Keep the Chrome and WebKit host libraries, but install no browser.
ARG PGVECTOR_VERSION=0.8.7-2.pgdg13+1
ARG PGVECTOR_SHA256=c0943d51cba6f7150f0be2b75adaa47f160e12404cfbab78426ddf31f7ebd0be
# hadolint ignore=DL3008
RUN curl --retry 1 --retry-all-errors -fsSL -o /tmp/postgresql-18-pgvector.deb \
      "https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-18-pgvector_${PGVECTOR_VERSION}_amd64.deb" \
    && printf '%s  %s\n' "$PGVECTOR_SHA256" /tmp/postgresql-18-pgvector.deb > /tmp/pgvector.sha256 \
    && sha256sum --check --strict /tmp/pgvector.sha256 \
    && rm -f /tmp/pgvector.sha256 \
    && apt-get update \
    && apt-get install -y --no-install-recommends bind9-dnsutils busybox bzip2 ca-certificates curl fonts-liberation gcc \
      git gstreamer1.0-libav gstreamer1.0-plugins-bad gstreamer1.0-plugins-base gstreamer1.0-plugins-good jq \
      libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libatomic1 libavif16 libc6-dev libcairo2 \
      libcups2t64 libcurl4t64 libdbus-1-3 libdrm2 libexpat1 \
      libegl1 libenchant-2-2 libepoxy0 libevdev2 libevent-2.1-7t64 libfontconfig1 libfreetype6 libgbm1 \
      libgdk-pixbuf-2.0-0 libgles2 libglib2.0-0t64 libglx0 libgstreamer-gl1.0-0 \
      libgstreamer-plugins-base1.0-0 libgstreamer1.0-0 libgtk-4-1 libgudev-1.0-0 libharfbuzz-icu0 \
      libharfbuzz0b libhyphen0 libicu76 libjpeg62-turbo liblcms2-2 libmanette-0.2-0 libnotify4 libnspr4 libnss3 libopengl0 \
      libopenjp2-7 libopus0 libpango-1.0-0 libpng16-16t64 libproxy1v5 libsecret-1-0 libsoup-3.0-0 libudev1 libvulkan1 \
      libwayland-client0 libwayland-egl1 libwayland-server0 libwebp7 libwebpdemux2 libwoff1 libx11-6 libxcb1 \
      libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxml2 libxrandr2 libxslt1.1 locales netcat-openbsd openssh-client patch pigz \
      postgresql-18 /tmp/postgresql-18-pgvector.deb postgresql-client-18 procps python3 python3-yaml redis-tools socat sqlite3 \
      tmux unzip util-linux wget xdg-utils xz-utils zstd \
    && echo 'en_US.UTF-8 UTF-8' > /etc/locale.gen && locale-gen \
    && rm -rf /var/lib/apt/lists/* /var/lib/postgresql /etc/postgresql /tmp/postgresql-18-pgvector.deb \
      /etc/ssl/private/ssl-cert-snakeoil.key /etc/ssl/certs/ssl-cert-snakeoil.pem \
    && find /etc/ssl/certs -xtype l -delete \
    && chmod u-s /usr/lib/openssh/ssh-keysign \
    && chmod g-s /usr/bin/ssh-agent

# Compile against the Trixie PGDG headers as the worker did before. Keep the build
# dependencies and the source in this stage, not in the base that the worker ships.
FROM pgdg-base AS textsearch-build
# The commit of pg_textsearch 1.5.1. The browser and CI PostgreSQL images use this commit too.
ARG PG_TEXTSEARCH_COMMIT=fa142d049d08eac45a263f5abc250c8877ae076e
RUN printf '%s\n' 'Package: libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
      > /etc/apt/preferences.d/pgdg-build \
    && apt-get update \
    && apt-get install -y --no-install-recommends build-essential git postgresql-server-dev-18 \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src/pg_textsearch
RUN git init \
    && fetch() { git fetch --depth 1 https://github.com/timescale/pg_textsearch.git "$PG_TEXTSEARCH_COMMIT"; } \
    && { fetch || fetch; } \
    && git checkout --detach FETCH_HEAD \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no \
    && make PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config with_llvm=no install DESTDIR=/install

FROM runtime-packages
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/lib/postgresql/18/lib/pg_textsearch.so /usr/lib/postgresql/18/lib/
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /install/usr/share/postgresql/18/extension/pg_textsearch.control /install/usr/share/postgresql/18/extension/pg_textsearch--*.sql /usr/share/postgresql/18/extension/
COPY --from=textsearch-build --chown=0:0 --chmod=0644 /src/pg_textsearch/LICENSE /usr/share/doc/pg_textsearch/copyright
