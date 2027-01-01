"""The systems and architectures that the release lists name, for the rules that check what it builds."""

def listed_platforms(rctx, manifest, key):
    """Returns the platforms of a release list, and fails with the file's name when it holds none.

    Args:
      rctx: the repository context.
      manifest: the label of the release list, a JSON file.
      key: the key of the list in it.

    Returns:
      The list's entries, as the file has them.
    """
    platforms = json.decode(rctx.read(manifest)).get(key)
    if type(platforms) != "list" or not platforms:
        fail("%s lists no platforms for %s" % (manifest, key))
    return platforms

def _go_release_platforms_repository_impl(rctx):
    platforms = {
        platform if "/" in platform else "linux/" + platform: True
        for manifest, key in rctx.attr.manifests.items()
        for platform in listed_platforms(rctx, manifest, key)
    }
    rctx.file("platforms.bzl", "PLATFORMS = %s\n" % json.encode(sorted(platforms)))
    rctx.file("BUILD.bazel")

go_release_platforms_repository = repository_rule(
    implementation = _go_release_platforms_repository_impl,
    attrs = {
        "manifests": attr.label_keyed_string_dict(allow_files = True, mandatory = True, doc = "Each release list, with the key of its platforms. An entry that is an architecture alone is a Linux one."),
    },
    doc = "Writes PLATFORMS to platforms.bzl: each GOOS/GOARCH pair that one of the lists names, once.",
)
