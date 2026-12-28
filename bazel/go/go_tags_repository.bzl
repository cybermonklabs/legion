"""The build tags that this repository's Go packages declare (`# gazelle:build_tags`).

Gazelle leaves a file out of a third-party package when the file needs a tag that Gazelle was not told of, and only our
own packages tell it of these. So a third-party package is the same with and without them, and
//bazel/patches:rules_go-own-tags.patch builds it without them, once for all tag sets of our tests and vets.

It reads BUILD files alone, so an edit of a Go file does not run it again. A tag that no package declares stays in the
configuration of a third-party package: that costs a second build of the package and changes no result.
"""

load("//bazel/go:vet_tags_repository.bzl", "directive_tags", "not_vet_tags")

def _go_tags_repository_impl(ctx):
    ignored = not_vet_tags(ctx)
    tags = {}
    for package, module in json.decode(ctx.read(Label("@legion_workspace_packages//:packages.json"))):
        if not module:
            continue
        directory = ctx.workspace_root.get_child(package)
        build_file = directory.get_child("BUILD.bazel")
        if not build_file.exists:
            build_file = directory.get_child("BUILD")
        for tag in directive_tags(ctx, build_file, ignored):
            tags[tag] = True
    if not tags:
        fail("no Go package of the main repository declares a build tag")
    ctx.file("BUILD.bazel", "")
    ctx.file("go_tags.bzl", "OWN_TAGS = " + repr(sorted(tags)) + "\n")

go_tags_repository = repository_rule(implementation = _go_tags_repository_impl)
