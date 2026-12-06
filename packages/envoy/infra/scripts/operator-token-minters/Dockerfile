# The minter auditor extends the published worker image of the legion-v26.113.0 release, by digest.
# That image already carries bash, jq, gcloud (the Google Cloud SDK 594.0.0), kubectl, curl and
# agent-secrets (which the check no longer calls); this image adds the GKE exec plugin and the
# auditor entrypoint and check.
#
# WORKER_RELEASE is the release whose body names FROM's digest, and WORKER_COMMIT the commit of its
# tag, which worker-image.yaml built that digest from on main. release-minters-auditor.yaml's
# verify_base job reads the three from this file and builds nothing unless
#   gh attestation verify oci://ghcr.io/cybermonklabs/legion-worker@sha256:<FROM's digest> \
#     --repo cybermonklabs/legion \
#     --cert-identity https://github.com/cybermonklabs/legion/.github/workflows/worker-image.yaml@refs/heads/main \
#     --source-ref refs/heads/main --source-digest <WORKER_COMMIT> --deny-self-hosted-runners
# exits 0 (docs/kubernetes.md, "Pin by digest, never by tag"), so a bump moves the three together.
ARG WORKER_RELEASE=legion-v26.113.0
ARG WORKER_COMMIT=5106334ce2ec4e9d770f17423d9f5e7df163e91b
FROM ghcr.io/cybermonklabs/legion-worker@sha256:f7626f82f9939e05c2c4476e854fbfb5c083722a93f53ff722fd476eb4f28197
LABEL org.opencontainers.image.source=https://github.com/cybermonklabs/legion

USER root
# gke-gcloud-auth-plugin 0.5.21, the component the rapid channel's components-v594.0.0.json lists
# for the base's SDK (packages/daemon/docker/worker.Dockerfile's GCLOUD_VERSION): its build
# 20261030071842 archive, checked against the checksum that list gives, rather than whatever
# `gcloud components install` is served. The RUN refuses an SDK of another version, whose list
# this pin was not read from. The archive's one member lands in the SDK's own bin directory, which
# is not on PATH; kubectl's exec credential plugin is looked up on PATH, so it is linked there.
ARG GCLOUD_VERSION=594.0.0
ARG GKE_AUTH_PLUGIN_BUILD=20261030071842
ARG GKE_AUTH_PLUGIN_SHA256=b8d3bf3ebce3aff0146d85457146869ea66da7dc62d291e176cb88b6e73dd452
RUN set -eu; \
    sdk=/opt/google-cloud-sdk; \
    version=$(cat "$sdk/VERSION"); \
    [ "$version" = "$GCLOUD_VERSION" ] || { echo "gke-gcloud-auth-plugin: $sdk/VERSION is $version, and the pin is read for $GCLOUD_VERSION" >&2; exit 1; }; \
    t=$(mktemp -d); \
    curl --retry 1 --retry-all-errors -fsSLo "$t/plugin.tar.gz" \
      "https://dl.google.com/dl/cloudsdk/channels/rapid/components/google-cloud-sdk-gke-gcloud-auth-plugin-linux-x86_64-${GKE_AUTH_PLUGIN_BUILD}.tar.gz"; \
    printf '%s  %s\n' "$GKE_AUTH_PLUGIN_SHA256" "$t/plugin.tar.gz" > "$t/SHA256SUMS"; \
    sha256sum --check --strict "$t/SHA256SUMS"; \
    tar -xzf "$t/plugin.tar.gz" -C "$sdk" --no-same-owner bin/gke-gcloud-auth-plugin; \
    rm -rf "$t"; \
    ln -s "$sdk/bin/gke-gcloud-auth-plugin" /usr/local/bin/gke-gcloud-auth-plugin; \
    gke-gcloud-auth-plugin --version

COPY packages/envoy/infra/scripts/operator-token-minters.sh /usr/local/bin/operator-token-minters.sh
COPY packages/envoy/infra/scripts/operator-token-minters /opt/legion/operator-token-minters
RUN chmod 0755 /usr/local/bin/operator-token-minters.sh /opt/legion/operator-token-minters/entrypoint.sh \
    && ln -s /opt/legion/operator-token-minters /usr/local/bin/operator-token-minters

USER 1000:1000
ENTRYPOINT ["/opt/legion/operator-token-minters/entrypoint.sh"]
