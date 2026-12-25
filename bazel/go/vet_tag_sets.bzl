"""The build-tag sets a derived vet of a Go module runs under, from what its packages declare.

This file alone reads @legion_workspace_packages, so only the three module roots that call
vet_tag_sets are reanalysed when a package's build-tag directives change.
"""

load("@legion_workspace_packages//:vet_tags.bzl", "VET_TAGS", "VET_TAGS_OFF")

def vet_tag_sets():
    """The build-tag sets a derived vet of the calling Go module runs under.

    Each package declares the tags its own Go files are built under, as `# gazelle:build_tags
    <tag>`, which Gazelle needs to put those files in a target, and a package with a file built
    only while a tag is off declares that too, as `# legion:vet_tags_off <tag>`;
    bazel/go/workspace_packages_repository.bzl reads both off the module's packages. So the module
    vets its files under every tag its packages declare, and under those again without the tags a
    file needs off, and a new build tag edits only the BUILD.bazel of the package that uses it.
    `<name>_tag_sets` checks these sets against the sets bazel/go/go_build_tags.py reads off the
    module's own Go files (bazel/go/vet.bzl).

    A module whose packages declare no tag vets under no tag. A file that needs one tag on and
    another off needs a set these two forms do not reach; `<name>_tag_sets` then fails and prints
    both matrices, and the form it needs is still to be written.
    """
    module = native.package_name()
    on = VET_TAGS.get(module, [])
    off = VET_TAGS_OFF.get(module, [])
    if not on:
        return [""]
    sets = [",".join(on)]
    if off:
        sets.append(",".join([tag for tag in on if tag not in off]))
    return sets
