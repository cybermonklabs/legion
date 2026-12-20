"""notices_commands: the Go source paths under packages/envoy/infra/cmd, as a watched manifest.

The repository's one target, :manifest, lists, one a line in byte order, each file below
packages/envoy/infra/cmd that `go list ./cmd/...` of the infra module would read as a package's
non-test Go source: a *.go file not ending in _test.go, outside a directory whose name starts with
. or _, testdata and vendor, and outside a directory holding a go.mod of its own (another module);
and a file whose name starts with . or _ is left out, as go leaves it out. Bazel watches the whole
directory tree (repository_ctx.watch_tree), so a file or directory added, removed or renamed below
it fetches the repository again. //.github/scripts:go_release_notices holds it and refuses a run
whose declared files lack a path it lists: a command added below cmd/ is in the test's copy, and so
in the binaries the test holds to the target lists, whether or not a Bazel target names its package.

The walk runs no program of the host.
"""

_SKIPPED_DIRS = ["testdata", "vendor"]

def _notices_commands_impl(rctx):
    workspace = rctx.path(rctx.attr._workspace).dirname
    prefix = "packages/envoy/infra/cmd"
    commands = workspace.get_child(prefix)
    rctx.watch_tree(commands)
    files = []
    pending = [(commands, prefix)]

    # Starlark has no while loop: each turn takes one directory, and a tree holds fewer directories
    # than the bound, which fails the fetch where it is reached.
    for _ in range(100000):
        if not pending:
            break
        directory, relative = pending.pop()
        if directory.get_child("go.mod").exists and relative != prefix:
            continue
        for entry in directory.readdir(watch = "no"):
            name = entry.basename
            if name.startswith(".") or name.startswith("_"):
                continue
            if entry.is_dir:
                if name not in _SKIPPED_DIRS:
                    pending.append((entry, relative + "/" + name))
            elif name.endswith(".go") and not name.endswith("_test.go"):
                if "\n" in name or "\r" in name:
                    fail("notices_commands: %s/%s holds a line break" % (relative, name))
                files.append(relative + "/" + name)
    if pending:
        fail("notices_commands: %s holds more directories than the walk reads" % prefix)
    if not files:
        fail("notices_commands: %s holds no Go command source" % prefix)
    rctx.file("manifest", "".join([name + "\n" for name in sorted(files)]), executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["manifest"], visibility = ["//visibility:public"])\n')

notices_commands = repository_rule(
    implementation = _notices_commands_impl,
    attrs = {"_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True)},
    doc = "The watched list of the Go sources go list would read below packages/envoy/infra/cmd.",
)
