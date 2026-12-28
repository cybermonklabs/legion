"""The build tags that this repository's Go packages declare, and those that can change each package.

bazel/go/package_tags.py reads them off the BUILD files, and off the Go files of the packages that declare a tag. This
rule watches those files alone, so an edit of another Go file does not run it again.
"""

def _go_tags_repository_impl(ctx):
    reader = ctx.path(Label("//bazel/go:package_tags.py"))
    for module in ["go_build_tags.py", "vet_tag_matrix.py"]:
        ctx.watch(Label("//bazel/go:" + module))
    packages = ctx.path(Label("@legion_workspace_packages//:packages.json"))
    ctx.watch(packages)
    result = ctx.execute(["python3", "-B", str(reader), str(ctx.workspace_root), str(packages)], quiet = True)
    if result.return_code != 0:
        fail("bazel/go/package_tags.py exited %d: %s" % (result.return_code, result.stderr))
    tags = json.decode(result.stdout)
    for file in tags.pop("read"):
        ctx.watch(file)
    ctx.file("BUILD.bazel", """exports_files(["package_tags.json"])\n""")
    ctx.file("go_tags.bzl", "OWN_TAGS = %r\nLIBRARY_TAGS = %r\nTEST_TAGS = %r\n" % (tags["own"], tags["library"], tags["test"]))
    ctx.file("package_tags.json", json.encode(tags))

go_tags_repository = repository_rule(implementation = _go_tags_repository_impl)
