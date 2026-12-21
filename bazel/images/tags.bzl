"""The tag each loader of //bazel/images loads its image under, the one place it is written.

The loader's repo_tags and the env of each requires-docker test that starts the image both read
IMAGE_TAGS, and with_tools_test refuses an env value that is a loader's tag when the test's images
do not name that loader (bazel/sh/defs.bzl, docker_refusal): every requires-docker test of a job
shares one Docker and its image store, so a test that started another target's image by its tag
could pass on bytes that are in no input of its own. A tag is the one .github/ci-images.yaml gives
the row whose digest MODULE.bazel's oci.pull of the same name fetches, which
.github/scripts/check-ci-images.sh holds; it carries the first eight hex of the digest, so a move
of the digest is a new tag and a new key.
"""

IMAGE_TAGS = {
    "//bazel/images:ci_busybox": "ghcr.io/cybermonklabs/legion/ci:busybox-1.37-a7dbc319",
    "//bazel/images:ci_clickhouse_server": "ghcr.io/cybermonklabs/legion/ci:clickhouse-server-26.8.34.13-8b28eb09",
    "//bazel/images:ci_debian_bookworm_certs": "ghcr.io/cybermonklabs/legion/ci:debian-bookworm-certs-1d1bf80f",
    "//bazel/images:ci_debian_trixie_git": "ghcr.io/cybermonklabs/legion/ci:debian-trixie-git-fa6cbf44",
    "//bazel/images:ci_golang_1_27_3_alpine": "ghcr.io/cybermonklabs/legion/ci:golang-1.27.3-alpine-d200d2dd",
    "//bazel/images:ci_nats_2_10": "ghcr.io/cybermonklabs/legion/ci:nats-2.10-5498ba57",
    "//bazel/images:ci_nats_2_15_4_alpine": "ghcr.io/cybermonklabs/legion/ci:nats-2.15.4-alpine-fa092d22",
    "//bazel/images:ci_pgvector_textsearch": "ghcr.io/cybermonklabs/legion/ci:pgvector-textsearch-62290c15",
    "//bazel/images:ci_redpanda_connect": "ghcr.io/cybermonklabs/legion/ci:connect-4.123.0-ab320197",
}
