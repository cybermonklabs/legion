"""The GoArchive of a Go target a rule names, a wrapped go_test's by its public label.

A wrapped go_test (bazel/go/defs.bzl) is named by its public label, or by that of any one of its
shards, whose data directly holds the inner Go test <name>_inner. A rule whose deps carry the
inner_archive aspect reads that test's GoArchive with go_archive, as it reads a direct Go
dependency's: bazel/go/srcs.bzl's go_srcs.
"""

load("@rules_go//go:def.bzl", "GoArchive")

InnerArchiveInfo = provider(
    doc = "The GoArchive of the inner test of a wrapped go_test, read from its public test.",
    fields = {"archive": "the inner test's GoArchive"},
)

def _inner_archive_impl(target, ctx):
    if GoArchive in target:
        return []
    split, _, number = target.label.name.rpartition("_shard_")
    names = [target.label.name] + ([split] if number.isdigit() else [])
    inners = [(target.label.workspace_name, target.label.package, name + "_inner") for name in names]
    for dep in getattr(ctx.rule.attr, "data", None) or []:
        if (dep.label.workspace_name, dep.label.package, dep.label.name) in inners and GoArchive in dep:
            return [InnerArchiveInfo(archive = dep[GoArchive])]
    return []

inner_archive = aspect(
    implementation = _inner_archive_impl,
    doc = "Of a wrapped go_test's public test, or of one of its shards, the GoArchive of its inner test <name>_inner.",
)

def go_archive(rule, dep):
    """dep's GoArchive: its own, or, for a wrapped go_test's public test, its inner test's.

    Args:
      rule: the calling rule's name, for the failure.
      dep: a dependency of an attribute that carries inner_archive.

    Returns:
      The GoArchive.
    """
    if GoArchive in dep:
        return dep[GoArchive]
    if InnerArchiveInfo in dep:
        return dep[InnerArchiveInfo].archive
    fail(("%s: %s is no go_binary, go_library or go_test, and no wrapped go_test, or shard of one, " +
          "whose data holds its inner test (bazel/go/defs.bzl)") % (rule, dep.label))
