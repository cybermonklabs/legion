"""The build-tag sets a derived vet of a tree of VET_ROOTS (bazel/go/vet_roots.bzl) runs under.

This file alone reads @legion_vet_tags, so only the tree roots that call vet_tag_sets are
reanalysed when a build constraint or a package's declared tags change.
"""

load("@legion_vet_tags//:vet_tags.bzl", "VET_TAG_SETS")

def vet_tag_sets():
    """The build-tag sets a derived vet of the calling package's tree runs under.

    Each package declares the tags its own Go files are built under, as `# gazelle:build_tags
    <tag>`, which Gazelle needs to put those files in a target, and
    bazel/go/vet_tags_repository.bzl reads those declarations and the files' own build constraints
    to work out which choices of those tags the tree needs on each platform its vets check: every
    tag on, and a further set for each file no earlier set builds there, such as one that needs a
    tag off while another stays on, or one that needs them off on Linux alone.
    So a new build tag, and a new file under it, edit only the package that uses them, and no list
    the tree shares. `<name>_tag_sets` checks these sets against what `go list` compiles
    (bazel/go/vet.bzl, bazel/go/go_build_tags.py).
    """
    root = native.package_name()
    sets = VET_TAG_SETS.get(root)
    if sets == None:
        fail("//%s: @legion_vet_tags has no build-tag matrix for this tree; it holds %s" %
             (root, ", ".join(sorted(VET_TAG_SETS))))
    return sets
