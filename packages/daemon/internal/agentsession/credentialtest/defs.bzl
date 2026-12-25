"""The declared image for tests using the credentialtest Go helper."""

load("//bazel/images:tags.bzl", "IMAGE_TAGS")

CREDENTIAL_IMAGES = ["//bazel/images:ci_ubuntu_24_04"]
CREDENTIAL_ENV = {"LEGION_TEST_CREDENTIAL_IMAGE": IMAGE_TAGS[CREDENTIAL_IMAGES[0]]}
