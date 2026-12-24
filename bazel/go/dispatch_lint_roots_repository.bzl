def _dispatch_lint_roots_impl(ctx):
    markers = ctx.workspace_root.get_child("packages/envoy/internal/dispatch/tables/lint-packages")
    roots = {}
    for marker in markers.readdir(watch = "yes"):
        if marker.is_dir:
            fail("Dispatch lint marker is a directory: %s" % marker)
        fields = ctx.read(marker).split()
        if len(fields) != 1 or not fields[0].startswith("./"):
            fail("Expected one relative Dispatch lint pattern in %s" % marker)
        root = fields[0][2:].partition("...")[0].rstrip("/")
        if not root:
            fail("Dispatch module order cannot take the entire Envoy tree: %s" % marker)
        roots["packages/envoy/" + root] = True
    ctx.file("BUILD.bazel", "")
    ctx.file("roots.bzl", "LINT_ROOTS = " + repr(sorted(roots)) + "\n")

dispatch_lint_roots_repository = repository_rule(implementation = _dispatch_lint_roots_impl)
