"""The declared image for tests using the credentialtest Go helper."""

load("//bazel/images:tags.bzl", "IMAGE_TAGS", "built_image_tag")

CREDENTIAL_IMAGES = ["//bazel/images:ci_ubuntu_24_04"]
CREDENTIAL_ENV = {"LEGION_TEST_CREDENTIAL_IMAGE": IMAGE_TAGS[CREDENTIAL_IMAGES[0]]}

SYSTEMD_IMAGE = "//bazel/images/harness-systemd:ubuntu_built_load"
CGROUP_PROBE_IMAGES = CREDENTIAL_IMAGES + [SYSTEMD_IMAGE]
CGROUP_PROBE_ENV = CREDENTIAL_ENV | {"LEGION_TEST_SYSTEMD_IMAGE": built_image_tag(SYSTEMD_IMAGE)}
