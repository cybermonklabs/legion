"""The worker image's named build contexts: the two tables Bazel hands buildx.

Each download of packages/daemon/docker/worker.Dockerfile is a repository rule of
bazel/oci/inputs.bzl that checks the bytes' sha256 and exports them as `@<repository>//:context`.
scripts/check-dockerfile-contexts.sh holds the Dockerfile to both tables: every RUN takes
--network=none, and every name a FROM, a COPY --from= or a mount's from= reads is a stage of the
Dockerfile or a key here.

packages/daemon/docker has no BUILD.bazel, so its files belong to the //packages/daemon package and
this one is loaded as //packages/daemon:docker/contexts.bzl.
"""

# The base images, each keyed by the full reference a FROM names,
# `ghcr.io/cybermonklabs/legion/ci@sha256:<64 hex>`, since BuildKit builds a FROM on the context of
# that name and the FROM line stays as it is. Each label is `@worker_base_<name>//:context`.
WORKER_IMAGE_BASES = {
    # -- bases (Part A Task 5)
    "ghcr.io/cybermonklabs/legion/ci@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4": "@worker_base_bun//:context",
    "ghcr.io/cybermonklabs/legion/ci@sha256:99c0b25c46d0214d5a2091092e7908907dcaecd6a962cde0ac700acee222b6f3": "@worker_base_bookworm//:context",
    "ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb": "@worker_base_golang//:context",
    "ghcr.io/cybermonklabs/legion/ci@sha256:f6b08b09a05725f9431502d3b5714f5c4576e82c1a84fa1debe0c24a7e0c3ec4": "@worker_base_trixie//:context",
    "ghcr.io/cybermonklabs/legion/ci@sha256:4766722817b3ff0481853feed2bfd20d4275cfd114313013105d6e54b26d7700": "@worker_base_tar_build//:context",
}

# The other contexts, each keyed by the name a COPY --from= or a mount's from= reads,
# `<kind>-<name>` with kind one of debs, fetch, gomod, npm, bun, pip and src. Each label is
# `@worker_<kind>_<name>//:context`.
WORKER_IMAGE_CONTEXTS = {
    # -- apt (Part A Task 3)
    "debs-plugin-deps": "@worker_debs_plugin_deps//:context",
    "debs-tools": "@worker_debs_tools//:context",
    "debs-toolchain": "@worker_debs_toolchain//:context",
    "debs-textsearch-bootstrap": "@worker_debs_textsearch_bootstrap//:context",
    "debs-textsearch": "@worker_debs_textsearch//:context",
    "debs-runtime-bootstrap": "@worker_debs_runtime_bootstrap//:context",
    "debs-runtime": "@worker_debs_runtime//:context",
    "fetch-pgdg-key": "@worker_fetch_pgdg_key//:context",
    # -- go modules (Part A Task 4)

    # -- pinned downloads (Part A Task 6)

    # -- package installs (Part A Task 7)

    # -- azure-cli wheels (Part A Task 8)

    # -- notices (Part A Task 9)

}
