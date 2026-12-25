"""The build-tag sets a derived vet of a Go module runs under.

This file alone reads @legion_vet_tags, so only the module roots that call vet_tag_sets are
reanalysed when a build constraint or a package's declared tags change.
"""

load("@legion_vet_tags//:vet_tags.bzl", "VET_TAG_SETS")

def vet_tag_sets():
    """The build-tag sets a derived vet of the calling Go module runs under.

    Each package declares the tags its own Go files are built under, as `# gazelle:build_tags
    <tag>`, which Gazelle needs to put those files in a target, and
    bazel/go/vet_tags_repository.bzl reads those declarations and the files' own build constraints
    to work out which choices of those tags the module needs: every tag on, and a further set for
    each file that no earlier set builds, such as one that needs a tag off while another stays on.
    So a new build tag, and a new file under it, edit only the package that uses them, and no list
    the module shares. `<name>_tag_sets` checks these sets against what `go list` compiles
    (bazel/go/vet.bzl, bazel/go/go_build_tags.py).
    """
    module = native.package_name()
    sets = VET_TAG_SETS.get(module)
    if sets == None:
        fail("//%s: @legion_vet_tags has no build-tag matrix for this module; it holds %s" %
             (module, ", ".join(sorted(VET_TAG_SETS))))
    return sets
