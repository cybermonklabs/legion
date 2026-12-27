"""Loading and tag contracts, checked without a Docker daemon."""

load("//bazel/images:tags.bzl", "IMAGE_TAGS", "built_image_tag")
load("//bazel/sh:defs.bzl", "REQUIRES_DOCKER", "docker_refusal", test_tag_list = "test_tags")

_PINNED = "//bazel/images:ci_busybox"
_BUILT = "//bazel/images/testdata/built:probe_built_load"


def loader_contract():
    """Refuse a test that requests a loader it does not have, and keep Docker tests out of external."""
    tags = [REQUIRES_DOCKER]
    built_tag = built_image_tag(_BUILT)
    pinned_tag = IMAGE_TAGS[_PINNED]
    if built_tag != "legion-built/bazel/images/testdata/built:probe":
        fail("unexpected locally built image tag: %s" % built_tag)
    for images, env in [([_BUILT], {"IMAGE": built_tag}), ([_PINNED], {"IMAGE": pinned_tag}), ([_BUILT, _PINNED], {"BUILT": built_tag, "PINNED": pinned_tag})]:
        reason = docker_refusal(tags, images, env = env)
        if reason:
            fail("declared loader %s was refused: %s" % (images, reason))
    for images, env, diagnostic in [
        (["//bazel/images/testdata/built:not_registered_built_load"], {}, "no loader"),
        ([_PINNED], {"IMAGE": built_tag}, "images do not name"),
        ([_BUILT], {"IMAGE": pinned_tag}, "images do not name"),
        ([_BUILT], {"IMAGE": "legion-built/bazel/images/testdata/built:other"}, "no declared image loader"),
    ]:
        reason = docker_refusal(tags, images, env = env)
        if diagnostic not in reason:
            fail("expected %r for %s %s, got %r" % (diagnostic, images, env, reason))
    if sorted(test_tag_list(tags)) != sorted([REQUIRES_DOCKER, "requires-network"]):
        fail("declared Docker tests must keep network access and not be made external")
    if sorted(test_tag_list(tags + ["external"])) != sorted(["external", REQUIRES_DOCKER, "requires-network"]):
        fail("an explicitly external Docker test must stay external")
    if "external" not in test_tag_list(["requires-network"]):
        fail("unrelated network tests must not claim cacheability")
