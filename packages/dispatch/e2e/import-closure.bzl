"""e2e_import_closure: the source files a test group reads, computed from its imports.

Each spec group target of packages/dispatch/BUILD.bazel takes one as data: a directory that holds
the group's import closure (its specs, the Playwright config, its stack's processes and every
module they import, transitively) and what those modules read by path (e2e/browser-reads.bzl), each
file at its path from the root. Each directory target of the web unit lane takes one too
(stack "none"): its test files, the lane's preloads (`roots`), every module they import,
transitively, across the workspace packages `workspaces` names (each import of a package walked
into the file its `exports` give Bun, beside the package's manifest), and what those modules read
by path (web/test-reads.bzl). Its action, e2e/browser-imports.ts, walks the imports of the files
it declares and of no other file, so an import of a file outside them fails the build. So does an
import whose path is computed, unless it is inside a callback that Playwright runs in the browser
(page.evaluate, evaluateHandle), whose module the served web build offers, or in a module whose
reads are declared. A group's test key holds the directory's contents, not every file the action
read: an edit to a module none of the group's files import runs the action again, which writes the
same directory, and the test's key stays as it was. :import_closure_fixture_test in
packages/dispatch/BUILD.bazel runs the rule on a fixture harness.
"""

def _e2e_import_closure_impl(ctx):
    files = {file.short_path: file for file in ctx.files.srcs + ctx.files.specs}
    reads = {}
    for target, modules in ctx.attr.reads.items():
        read = target[DefaultInfo].files.to_list()
        for file in read:
            files[file.short_path] = file
        for module in modules.split(" "):
            reads[module] = reads.get(module, []) + [file.short_path for file in read]
    directory = ctx.attr.directory or ctx.label.package
    prefix = directory + "/"
    specs = []
    for file in ctx.files.specs:
        if not file.short_path.startswith(prefix):
            fail("%s: the spec %s is not under %s" % (ctx.label, file.short_path, directory))
        specs.append(file.short_path[len(prefix):])
    out = ctx.actions.declare_directory(ctx.label.name)
    request = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(request, json.encode({
        "directory": directory,
        "files": {path: file.path for path, file in files.items()},
        "out": out.path,
        "outside": ctx.attr.outside,
        "readers": ctx.attr.readers,
        "reads": reads,
        "roots": ctx.attr.roots,
        "specs": specs,
        "stack": ctx.attr.stack,
        "workspaces": ctx.attr.workspaces,
    }))
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._generator.path, request.path],
        inputs = depset([request, ctx.file._generator, ctx.file._typescript] + files.values()),
        outputs = [out],
        env = {
            "BROWSER_IMPORT_TYPESCRIPT": ctx.file._typescript.path,
            # Bun caches a large module's transpiled form under the home directory, which is no
            # input or output of the action.
            "BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0",
            "DO_NOT_TRACK": "1",
            "NO_COLOR": "1",
        },
        mnemonic = "E2eImportClosure",
        progress_message = "Walking the browser imports of %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

e2e_import_closure = rule(
    implementation = _e2e_import_closure_impl,
    attrs = {
        "directory": attr.string(
            doc = "The directory, from the root, that holds the harness's e2e/ directory and the specs; this package's when empty.",
        ),
        "outside": attr.string_list(
            doc = "For a unit-test group: each module, from the directory, that reads only paths outside the tree (temporary directories, /proc, a path its caller gives), which the walk then does not hold to resolved paths. Its file calls still name no path inside the tree it does not declare.",
        ),
        "readers": attr.string_list(
            doc = "For a unit-test group: each module, from the directory, whose reads by path are declared (web/test-reads.bzl), with or without files. The walk refuses a module of the closure that calls a file or process API and is not one of them.",
        ),
        "reads": attr.label_keyed_string_dict(
            allow_files = True,
            doc = "Each file or target a module reads by path (e2e/browser-reads.bzl), and the modules that read it, from the directory, separated by spaces.",
        ),
        "roots": attr.string_list(
            doc = "More roots of a unit-test group (stack none): the lane's preloads, each a path from the directory or a workspace package's specifier.",
        ),
        "specs": attr.label_list(
            allow_files = [
                ".ts",
                ".tsx",
            ],
            mandatory = True,
            doc = "The group's specs or test files, files under the directory.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file an import may name: the walk reads these and the specs, and no other file.",
        ),
        "stack": attr.string(
            mandatory = True,
            values = [
                "none",
                "real",
                "stub",
            ],
            doc = "The stack a browser group runs on, whose processes are roots of the closure; none for a group of Bun unit tests.",
        ),
        "workspaces": attr.string_dict(
            doc = "Each workspace package whose imports the walk follows, by name: its directory from the root. A browser group names none.",
        ),
        "_bun": attr.label(
            default = "@bun//:bun",
            allow_single_file = True,
            cfg = "exec",
        ),
        "_generator": attr.label(
            default = "//packages/dispatch:e2e/browser-imports.ts",
            allow_single_file = True,
        ),
        "_typescript": attr.label(
            default = "//bazel/bun:typescript",
            allow_single_file = True,
            cfg = "exec",
        ),
    },
    doc = "A test group's import closure and the files it reads, copied into one directory.",
)
