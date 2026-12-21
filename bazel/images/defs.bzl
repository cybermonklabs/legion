"""The loaders of //bazel/images, made from bazel/images/tags.bzl alone, and the loader of an image
this repository builds.

Each entry of IMAGE_TAGS is one oci_load: its name is the entry's target name, its image is the
repository MODULE.bazel's oci.pull of that same name makes (rules_oci's alias over the pull's
platforms, which picks the target CPU's image), and its tag is the entry's value. So a loader holds
the bytes of the pull its name names under the tag its entry gives, and nothing in the BUILD file
can say otherwise; .github/scripts/check-ci-images.sh holds each pull's digest and each entry's tag
to the same row of .github/ci-images.yaml.

built_image_loader makes the loader of an image this repository builds, in that image's own
package, so nothing under bazel/ depends on the package's targets.
"""

load("@rules_oci//oci:defs.bzl", "oci_load")
load("//bazel/sh:defs.bzl", "BUILT_IMAGE_LOADER_SUFFIX", "built_image_tag")
load(":tags.bzl", "IMAGE_TAGS")

def built_image_loader(name, image, **kwargs):
    """The oci_load `<name>_built_load` of `image`, a single-platform oci_image of the target
    platform, under the tag built_image_tag (bazel/sh/defs.bzl) derives from that loader's own
    label, legion-built/<package>:<name>: no table holds it, and no two loaders share it. A
    requires-docker test names the loader in `images` and passes that tag in `env`, which
    docker_refusal holds to the loaders the test names. Call it in the image package's BUILD file:
    .github/scripts/graph_inputs.py refuses an oci_load outside //bazel/images whose
    generator_function, the macro the BUILD file called, is not built_image_loader. kwargs go to
    oci_load (visibility, tags)."""
    loader = name + BUILT_IMAGE_LOADER_SUFFIX
    oci_load(
        name = loader,
        image = image,
        repo_tags = [built_image_tag(native.package_relative_label(loader))],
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
