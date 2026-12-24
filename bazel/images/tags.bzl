"""The labels and tags of Docker image loaders that tests may use.

IMAGE_TAGS ties each pulled loader to a tag that contains the first eight hex digits of its
oci.pull digest in MODULE.bazel. Update the tag and pull together. A locally built loader is
listed in BUILT_IMAGE_LOADERS and its tag comes from its Bazel label.

The loader and the test that starts it use the same tag. Docker tests in one job share an
image store, so docker_refusal rejects a tag that names a loader the test did not declare.
"""

IMAGE_TAGS = {
    "//bazel/images:base_debian_bookworm_slim": "ghcr.io/cybermonklabs/legion/ci:debian-bookworm-slim-99c0b25c",
    "//bazel/images:base_debian_trixie_slim": "ghcr.io/cybermonklabs/legion/ci:debian-trixie-slim-f6b08b09",
    "//bazel/images:ci_alpine_3_24_4": "ghcr.io/cybermonklabs/legion/ci:alpine-3.24.4-f59abe65",
    "//bazel/images:ci_busybox": "ghcr.io/cybermonklabs/legion/ci:busybox-1.37-a7dbc319",
    "//bazel/images:ci_clickhouse_server": "ghcr.io/cybermonklabs/legion/ci:clickhouse-server-26.8.34.13-8b28eb09",
    "//bazel/images:ci_dispatch_aws_cli": "ghcr.io/cybermonklabs/legion/ci:aws-cli-bdb0dd07",
    "//bazel/images:ci_dispatch_pgvector": "ghcr.io/cybermonklabs/legion/ci:pgvector-7b822b0a",
    "//bazel/images:ci_dispatch_postgres_client": "ghcr.io/cybermonklabs/legion/ci:postgres-16.11-alpine-4327b9fd",
    "//bazel/images:ci_nats_2_10": "ghcr.io/cybermonklabs/legion/ci:nats-2.10-5498ba57",
    "//bazel/images:ci_nats_2_15_4": "ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-a1289766",
    "//bazel/images:ci_nats_2_15_4_alpine": "ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-alpine-fa092d22",
    "//bazel/images:ci_pgvector_textsearch": "ghcr.io/cybermonklabs/legion/ci:pgvector-textsearch-9521c4ab",
    "//bazel/images:ci_playwright_v1_64_1_noble": "ghcr.io/cybermonklabs/legion/ci:playwright-v1.64.1-noble-2f05f8a7",
    "//bazel/images:ci_redpanda_connect": "ghcr.io/cybermonklabs/legion/ci:connect-4.123.0-ab320197",
    "//bazel/images:ci_ubuntu_24_04": "ghcr.io/cybermonklabs/legion/ci:ubuntu-534baea6",
    "//bazel/images:ci_ubuntu_26_04": "ghcr.io/cybermonklabs/legion/ci:ubuntu-26.04-d66b366d",
}

BUILT_IMAGE_LOADERS = [
    "//packages/envoy:intake_receiver_image_built_load",
    "//packages/envoy:smoke_image_built_load",
    "//packages/envoy/infra/host/heldportwrapper:heldport_loader_built_load",
]

BUILT_IMAGE_LOADER_SUFFIX = "_built_load"
BUILT_IMAGE_REPOSITORY = "legion-built/"

def built_image_tag(loader):
    """Return the tag a built_image_loader publishes for its label."""
    label = loader if type(loader) == "Label" else Label(loader)
    if not label.name.endswith(BUILT_IMAGE_LOADER_SUFFIX):
        fail("%s is not a built image loader; its name must end in %s" % (label, BUILT_IMAGE_LOADER_SUFFIX))
    return "%s%s:%s" % (BUILT_IMAGE_REPOSITORY, label.package, label.name[:-len(BUILT_IMAGE_LOADER_SUFFIX)])
