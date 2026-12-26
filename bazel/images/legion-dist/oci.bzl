"""Assemble a scratch image from the worker stages' export."""

load("@rules_oci//oci:defs.bzl", "oci_image", "oci_image_index")

def distribution_image():
    """Declare the image once archive.sh has staged all three inputs."""
    inputs = ["release-env.txt", "release-labels.txt", "release-payload.tar.gz"]
    if len(native.glob(inputs, allow_empty = True)) != len(inputs):
        return

    oci_image(
        name = "image",
        architecture = "amd64",
        env = "release-env.txt",
        labels = "release-labels.txt",
        os = "linux",
        tags = ["manual"],
        tars = ["release-payload.tar.gz"],
    )

    oci_image_index(
        name = "index",
        images = [":image"],
        tags = ["manual"],
    )
