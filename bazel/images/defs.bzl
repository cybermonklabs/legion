"""The loaders for digest-pinned pulls and locally built OCI images.

Each entry of IMAGE_TAGS is one oci_load: its name is the entry's target name, its image is the
repository the oci.pull of that same name in images.MODULE.bazel makes (rules_oci's alias over the pull's
platforms, which picks the target CPU's image), and its tag is the entry's value. So a loader holds
the bytes of the pull its name names under the tag its entry gives, and nothing in the BUILD file
can say otherwise; .github/scripts/check-ci-images.sh holds each pull's digest and each entry's tag
to the same row of .github/ci-images.yaml.
"""

load("@rules_oci//oci:defs.bzl", "oci_load")
load(":tags.bzl", "BUILT_IMAGE_LOADERS", "BUILT_IMAGE_LOADER_SUFFIX", "IMAGE_TAGS", "built_image_tag")

def built_image_loader(name, image, **kwargs):
    """Load a Bazel-built OCI image under the tag that follows from the registered loader label."""
    loader = name + BUILT_IMAGE_LOADER_SUFFIX
    label = native.package_relative_label(loader)
    if label not in [Label(registered) for registered in BUILT_IMAGE_LOADERS]:
        fail("%s is not registered in bazel/images/tags.bzl's BUILT_IMAGE_LOADERS" % label)
    oci_load(
        name = loader,
        image = image,
        repo_tags = [built_image_tag(label)],
        **kwargs
    )

def ci_image_loaders():
    """One oci_load for each entry of IMAGE_TAGS. Called last in bazel/images/BUILD.bazel, it fails
    where the package declares an oci_load of its own, which would load bytes under a tag this table
    does not tie to a pull."""
    for label, tag in IMAGE_TAGS.items():
        name = Label(label).name
        oci_load(
            name = name,
            image = "@" + name,
            repo_tags = [tag],
            visibility = ["//visibility:public"],
        )
    loaders = [Label(label).name for label in IMAGE_TAGS]
    for rule in native.existing_rules().values():
        if rule["kind"] == "oci_load" and rule["name"] not in loaders:
            fail("//bazel/images:%s is an oci_load of its own; every loader of this package is an entry of bazel/images/tags.bzl, which ci_image_loaders makes from the oci.pull of its name" % rule["name"])
