"""e2e_import_closure: the source files a browser spec group reads, computed from its imports.

Each spec group target of packages/dispatch/BUILD.bazel takes one as data: a directory that holds
the group's import closure (its specs, the Playwright config, its stack's processes and every
module they import, transitively) and what those modules read by path (e2e/browser-reads.bzl), each
file at its path from the root. Its action, e2e/browser-imports.ts, walks the imports of the files
it declares and of no other file, so an import of a file outside them fails the build. So does an
import whose path is computed, unless it is inside a callback that Playwright runs in the browser
(page.evaluate, evaluateHandle), whose module the served web build offers. A group's test key
holds the directory's contents, not every file the action read: an edit to a module none of the
group's files import runs the action again, which writes the same directory, and the test's key
stays as it was.

With stack "none", the roots are web unit tests and their preloads. The action also walks
workspace package exports and copies the files listed in web/test-reads.bzl for each module.

With stack "runtime", the action checks that the rig's runtime imports and declared by-path
reads are in its input set. The original files stay at their ordinary runfiles paths so the
rig can start the shell launcher and resolve package imports from its copied checkout.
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
    runtime_only = ctx.attr.stack == "runtime"
    out = ctx.actions.declare_file(ctx.label.name + ".validated") if runtime_only else ctx.actions.declare_directory(ctx.label.name)
    request = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(request, json.encode({
        "directory": directory,
        "files": {path: file.path for path, file in files.items()},
        "out": out.path,
        "reads": reads,
        "specs": specs,
        "stack": ctx.attr.stack,
        "roots": ctx.attr.roots,
        "workspaces": ctx.attr.workspaces,
        "unit_reads": ctx.attr.unit_reads,
        "dynamic_readers": ctx.attr.dynamic_readers,
    }))
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._generator.path, request.path],
        inputs = depset([request, ctx.file._generator, ctx.file._typescript, ctx.file._unit_reads] + files.values()),
        outputs = [out],
        env = {
            "BROWSER_IMPORT_TYPESCRIPT": ctx.file._typescript.path,
            "BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0",
            "DO_NOT_TRACK": "1",
            "NO_COLOR": "1",
        },
        mnemonic = "E2eImportClosure",
        progress_message = "Walking the imports of %{label}",
    )
    if runtime_only:
        inputs = depset(ctx.files.srcs + ctx.files.specs)
        return [
            DefaultInfo(files = inputs, runfiles = ctx.runfiles(transitive_files = inputs)),
            OutputGroupInfo(_validation = depset([out])),
        ]
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

e2e_import_closure = rule(
    implementation = _e2e_import_closure_impl,
    attrs = {
        "directory": attr.string(
            doc = "The directory, from the root, that holds the harness's e2e/ directory and the specs; this package's when empty.",
        ),
        "reads": attr.label_keyed_string_dict(
            allow_files = True,
            doc = "Each file or target a module reads by path (e2e/browser-reads.bzl), and the modules that read it, from the directory, separated by spaces.",
        ),
        "roots": attr.string_list(doc = "Web unit preloads, as paths from the package or workspace module specifiers."),
        "workspaces": attr.string_dict(doc = "Unit-mode workspace package names and their directories from the root."),
        "unit_reads": attr.string_list_dict(doc = "Unit-mode readers and their paths relative to the package. A trailing slash declares a directory."),
        "dynamic_readers": attr.string_list(doc = "Unit-mode readers whose computed paths are accounted for in their declaration or at their caller."),
        "specs": attr.label_list(
            allow_files = [".ts", ".tsx"],
            mandatory = True,
            doc = "The group's specs, files under the directory.",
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
                "runtime",
                "stub",
            ],
            doc = "The browser stack, web unit mode, or runtime import validation without a copied directory.",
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
        "_unit_reads": attr.label(
            default = "//packages/dispatch:e2e/web-unit-reads.ts",
            allow_single_file = True,
        ),
    },
    doc = "A browser spec group's import closure and the files it reads, copied into one directory.",
)
