ARG BASE_IMAGE
FROM ${BASE_IMAGE}
ARG BASE_IMAGE
ARG COMMIT
ARG ARCHIVE_SHA256
ARG PROBE_SHA256
ARG CLIENT_SHA256

RUN --mount=type=bind,target=/input,readonly set -eu; \
    test "$(uname -s)/$(uname -m)" = Linux/x86_64; \
    case "$BASE_IMAGE" in *@sha256:*) ;; *) exit 1 ;; esac; \
    cd /input; \
    printf '%s  %s\n' "$ARCHIVE_SHA256" runtime.tar.gz \
        "$PROBE_SHA256" dispatch-command-worker-boundary.sh "$CLIENT_SHA256" agentwire-probe \
        | sha256sum --check --strict; \
    mkdir -p /work; \
    test ! -e /work/runtime; \
    tar -xzpf runtime.tar.gz -C /work; \
    runtime=/work/runtime; \
    (cd "$runtime" && sha256sum --check --strict --quiet .preview/contents.sha256); \
    tar -xpf "$runtime/.preview/system.tar" -C /; \
    ldconfig; \
    jq -e --arg base "$BASE_IMAGE" --arg head "$COMMIT" --arg archive "$ARCHIVE_SHA256" \
        --arg probe "$PROBE_SHA256" --arg client "$CLIENT_SHA256" \
        '.base_image == $base and .head == $head and .archive_sha256 == $archive and .platform == "linux/amd64" and .probe_sha256 == $probe and .client_sha256 == $client' \
        build-inputs.json >/dev/null; \
    install -d -m 0755 /opt/s7a; \
    install -m 0644 build-inputs.json /opt/s7a/; \
    install -m 0755 dispatch-command-worker-boundary.sh agentwire-probe /opt/s7a/; \
    install -m 0755 "$runtime/packages/dispatch/e2e/preview/serve-seeded.sh" \
        "$runtime/packages/dispatch/e2e/preview/dispatch-native-exec.sh" \
        "$runtime/packages/dispatch/e2e/preview/provision-private-tls.sh" /opt/s7a/; \
    getent group 1000 >/dev/null || groupadd --gid 1000 preview; \
    getent passwd 1000 >/dev/null || useradd --uid 1000 --gid 1000 --no-create-home preview; \
    for executable in "$runtime/packages/envoy/dispatch-e2e" "$runtime/packages/envoy/going-eval" \
        "$runtime/.preview/node/bin/node" "$runtime/.preview/home/.bun/bin/bun" \
        /usr/lib/postgresql/18/bin/postgres /usr/lib/postgresql/18/bin/initdb /opt/s7a/agentwire-probe; do \
        test -x "$executable"; \
        links=$(LC_ALL=C ldd "$executable" 2>&1) || test "$links" = 'not a dynamic executable' || \
            test "$(printf '%s' "$links" | xargs)" = 'statically linked'; \
        case "$links" in *'not found'*) printf '%s\n' "$links" >&2; exit 1 ;; esac; \
    done

ENV COMMIT=${COMMIT} ARCHIVE_SHA256=${ARCHIVE_SHA256}
USER 1000:1000
ENTRYPOINT ["/opt/s7a/serve-seeded.sh"]
