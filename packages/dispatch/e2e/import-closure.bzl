"""Import closures: the source files a browser spec group or a web unit shard reads, computed from its imports.

e2e_import_closures writes the closure of every browser spec group of packages/dispatch/BUILD.bazel
in one action, and each group's e2e_closure_tree gives its test target the group's directory as
data: a directory, named as the tree target, that holds the group's import closure (its specs, the
Playwright config, its stack's processes and every module they import, transitively) and what those
modules read by path (e2e/browser-reads.bzl), each file at its path from the root. The action,
e2e/browser-imports.ts, walks each group over the files that group declares and no other: the
shared sources, the files read by path and the group's own specs, not another group's. It resolves
a module's imports once for all groups and keeps that result for a group when the module and each
file the result names are files of that group: TypeScript resolves an import to the first candidate
file that exists, so the group alone would get the same result. It walks the module again over the
group's own files when they are not. When another group's spec shares its name, less its extension,
with a file of a TypeScript program, the program's file list can differ by group, so such a group
is walked alone, as an action of its own would walk it. So an import of a file outside the group's
files fails the build. So does an import whose path is computed, unless it is inside a callback
that Playwright runs in the browser (page.evaluate, evaluateHandle), whose module the served web
build offers. One failing group fails the action, and the error names the group. A group's test
key holds its directory's contents, not every file the action read: an edit to a module none of
the group's files import runs the action again, which writes the same directory for the group, and
the test's key stays as it was.

e2e_import_closure walks one root set alone. With stack "none", the roots are web unit tests and
their preloads. The action also walks workspace package exports and copies the files listed in
web/test-reads.bzl for each module.

With stack "runtime", the action checks that the rig's runtime imports and declared by-path
reads are in its input set. The original files stay at their ordinary runfiles paths so the
rig can start the shell launcher and resolve package imports from its copied checkout.
"""

E2eClosuresInfo = provider(
    doc = "The directories that an e2e_import_closures target writes.",
    fields = {"trees": "Each closure's name and its directory."},
)

def _reads(ctx, files):
    reads = {}
    for target, modules in ctx.attr.reads.items():
        read = target[DefaultInfo].files.to_list()
        for file in read:
            files[file.short_path] = file
        for module in modules.split(" "):
            reads[module] = reads.get(module, []) + [file.short_path for file in read]
    return reads

def _walk(ctx, request, inputs, outputs, progress_message):
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._generator.path, request.path],
        inputs = depset([request, ctx.file._generator, ctx.file._typescript, ctx.file._unit_reads] + inputs),
        outputs = outputs,
        env = {
            "BROWSER_IMPORT_TYPESCRIPT": ctx.file._typescript.path,
            "BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0",
            "DO_NOT_TRACK": "1",
            "NO_COLOR": "1",
        },
        mnemonic = "E2eImportClosure",
        progress_message = progress_message,
    )

def _e2e_import_closure_impl(ctx):
    files = {file.short_path: file for file in ctx.files.srcs + ctx.files.specs}
    reads = _reads(ctx, files)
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
    _walk(ctx, request, files.values(), [out], "Walking the imports of %{label}")
    if runtime_only:
        inputs = depset(files.values())
        return [
            DefaultInfo(files = inputs, runfiles = ctx.runfiles(transitive_files = inputs)),
            OutputGroupInfo(_validation = depset([out])),
        ]
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles(files = [out]))]

_WALK_ATTRS = {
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
}

e2e_import_closure = rule(
    implementation = _e2e_import_closure_impl,
    attrs = _WALK_ATTRS | {
        "directory": attr.string(
            doc = "The directory, from the root, that holds the specs; this package's when empty.",
        ),
        "reads": attr.label_keyed_string_dict(
            allow_files = True,
            doc = "Each file or target a module reads by path, and the modules that read it, from the directory, separated by spaces.",
        ),
        "roots": attr.string_list(doc = "Web unit preloads, as paths from the package or workspace module specifiers."),
        "workspaces": attr.string_dict(doc = "Unit-mode workspace package names and their directories from the root."),
        "unit_reads": attr.string_list_dict(doc = "Unit-mode readers and their paths relative to the package. A trailing slash declares a directory."),
        "dynamic_readers": attr.string_list(doc = "Unit-mode readers whose computed paths are accounted for in their declaration or at their caller."),
        "specs": attr.label_list(
            allow_files = [".ts", ".tsx"],
            mandatory = True,
            doc = "The roots: web unit tests, or the rig's runtime modules; files under the directory.",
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
                "runtime",
            ],
            doc = "Web unit mode, or runtime import validation without a copied directory.",
        ),
    },
    doc = "A web unit shard's import closure and the files it reads, copied into one directory, or a runtime import check.",
)

def _e2e_import_closures_impl(ctx):
    directory = ctx.label.package
    prefix = directory + "/"
    read_files = {}
    reads = _reads(ctx, read_files)
    files = {file.short_path: file for file in ctx.files.srcs} | read_files
    specs = {}
    for file in ctx.files.specs:
        if not file.short_path.startswith(prefix):
            fail("%s: the spec %s is not under %s" % (ctx.label, file.short_path, directory))
        specs[file.short_path] = file
    unrun = {path: None for path in specs}
    groups = {}
    trees = {}
    for name, members in ctx.attr.closures.items():
        if name not in ctx.attr.stacks:
            fail("%s: stacks names no stack for the closure %s" % (ctx.label, name))
        if not members:
            fail("%s: the closure %s names no spec" % (ctx.label, name))
        for member in members:
            if prefix + member not in specs:
                fail("%s: the closure %s names %s, which specs does not list" % (ctx.label, name, member))
            unrun.pop(prefix + member, None)
        trees[name] = ctx.actions.declare_directory(name)
        groups[name] = {"out": trees[name].path, "specs": members, "stack": ctx.attr.stacks[name]}
    if unrun:
        fail("%s: no closure names the specs %s" % (ctx.label, sorted(unrun)))
    stray = [name for name in ctx.attr.stacks if name not in groups]
    if stray:
        fail("%s: stacks names closures that closures does not: %s" % (ctx.label, stray))
    request = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(request, json.encode({
        "directory": directory,
        "files": {path: file.path for path, file in files.items()},
        "groups": groups,
        "read_files": sorted(read_files),
        "reads": reads,
        "specs": {path: file.path for path, file in specs.items()},
    }))
    _walk(ctx, request, files.values() + specs.values(), trees.values(), "Walking the imports of %d browser closures" % len(trees))
    return [DefaultInfo(files = depset(trees.values())), E2eClosuresInfo(trees = trees)]

e2e_import_closures = rule(
    implementation = _e2e_import_closures_impl,
    attrs = _WALK_ATTRS | {
        "closures": attr.string_list_dict(
            mandatory = True,
            doc = "Each closure, by the name of its directory and of its e2e_closure_tree, and its specs in order, as paths from the package.",
        ),
        "reads": attr.label_keyed_string_dict(
            allow_files = True,
            doc = "Each file or target a module reads by path (e2e/browser-reads.bzl), and the modules that read it, from the package, separated by spaces.",
        ),
        "specs": attr.label_list(
            allow_files = [".ts", ".tsx"],
            mandatory = True,
            doc = "Every spec that closures names, files under the package.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file an import may name beside a group's own specs: a group's walk reads these, its specs and its reads, and no other file.",
        ),
        "stacks": attr.string_dict(
            mandatory = True,
            doc = "Each closure, by the name of its directory and of its e2e_closure_tree, and its browser stack: real or stub.",
        ),
    },
    doc = "Every browser spec group's import closure and the files it reads, each copied into its own directory, from one walk.",
)

def _e2e_closure_tree_impl(ctx):
    trees = ctx.attr.closures[E2eClosuresInfo].trees
    if ctx.label.name not in trees:
        fail("%s: %s writes no closure of this name" % (ctx.label, ctx.attr.closures.label))
    tree = trees[ctx.label.name]
    return [DefaultInfo(files = depset([tree]), runfiles = ctx.runfiles(files = [tree]))]

e2e_closure_tree = rule(
    implementation = _e2e_closure_tree_impl,
    attrs = {
        "closures": attr.label(
            mandatory = True,
            providers = [E2eClosuresInfo],
            doc = "The e2e_import_closures target that writes this target's closure under its name.",
        ),
    },
    doc = "One browser spec group's import closure, a directory that e2e_import_closures writes.",
)
