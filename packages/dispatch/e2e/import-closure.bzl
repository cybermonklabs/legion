"""Import closures: the source files a browser spec group or a web unit shard reads, computed from its imports.

Each browser spec group of packages/dispatch/BUILD.bazel takes an e2e_group_closure as data: a
directory, named as the target, that holds the group's import closure (its specs, the Playwright
config, its stack's processes and every module they import, transitively) and what those modules
read by path (e2e/browser-reads.bzl), each file at its path from the root.

The work is split in two so that an edit to one spec runs only that spec's groups. One
e2e_closure_index action reads the shared sources (every file an import may name beside a group's
own specs) and writes two files: the sources themselves, with their modes, and an index that gives,
for each shared module, the modules it imports and every file its walk read or looked for and did
not find. Each group's e2e_group_closure action takes those two files and its own specs and walks
the group: it parses its specs, and for a shared module it takes the index's imports when its own
files give the walk the same answers, that is when none of its specs is a file that walk read or
looked for and the module is in the same TypeScript program. Otherwise it walks that module again
over its own files. So each group sees the files it declares and no other: the shared sources, the
files read by path and its own specs, not another group's, and an import of a file outside them
fails its build. So does an import whose path is computed, unless it is inside a callback that
Playwright runs in the browser (page.evaluate, evaluateHandle), whose module the served web build
offers. A group's test key holds its directory's contents, not every file the action read: an edit
to a shared module none of the group's files import runs the action again, which writes the same
directory, and the test's key stays as it was.

e2e_import_closure walks one root set alone. With stack "none", the roots are web unit tests and
their preloads. The action also walks workspace package exports and copies the files listed in
web/test-reads.bzl for each module.

With stack "runtime", the action checks that the rig's runtime imports and declared by-path
reads are in its input set. The original files stay at their ordinary runfiles paths so the
rig can start the shell launcher and resolve package imports from its copied checkout.
"""

def _reads(ctx, files):
    reads = {}
    for target, modules in ctx.attr.reads.items():
        read = target[DefaultInfo].files.to_list()
        for file in read:
            files[file.short_path] = file
        for module in modules.split(" "):
            reads[module] = reads.get(module, []) + [file.short_path for file in read]
    return reads

def _walk(ctx, request, inputs, outputs, progress_message, mnemonic = "E2eImportClosure"):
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
        mnemonic = mnemonic,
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

E2eClosureIndexInfo = provider(
    doc = "The import index and the sources file that an e2e_closure_index target writes.",
    fields = {
        "directory": "The package, from the root, whose e2e/tsconfig.json the walks read.",
        "index": "Each shared module's imports and the files its walk read or looked for, as JSON.",
        "sources": "Each shared file's mode and bytes, as JSON.",
    },
)

def _e2e_closure_index_impl(ctx):
    read_files = {}
    reads = _reads(ctx, read_files)
    files = {file.short_path: file for file in ctx.files.srcs} | read_files
    index = ctx.actions.declare_file(ctx.label.name + ".json")
    sources = ctx.actions.declare_file(ctx.label.name + ".sources.json")
    request = ctx.actions.declare_file(ctx.label.name + ".request.json")
    ctx.actions.write(request, json.encode({
        "directory": ctx.label.package,
        "files": {path: file.path for path, file in files.items()},
        "index": index.path,
        "read_files": sorted(read_files),
        "reads": reads,
        "sources": sources.path,
    }))
    _walk(ctx, request, files.values(), [index, sources], "Indexing the imports of %{label}", "E2eClosureIndex")
    return [
        DefaultInfo(files = depset([index, sources])),
        E2eClosureIndexInfo(directory = ctx.label.package, index = index, sources = sources),
    ]

e2e_closure_index = rule(
    implementation = _e2e_closure_index_impl,
    attrs = _WALK_ATTRS | {
        "reads": attr.label_keyed_string_dict(
            allow_files = True,
            doc = "Each file or target a module reads by path (e2e/browser-reads.bzl), and the modules that read it, from the package, separated by spaces.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file an import may name beside a group's own specs.",
        ),
    },
    doc = "The imports of every shared module and the shared files, written once for every browser spec group's walk.",
)

def _e2e_group_closure_impl(ctx):
    shared = ctx.attr.index[E2eClosureIndexInfo]
    prefix = shared.directory + "/"
    specs = []
    for file in ctx.files.specs:
        if not file.short_path.startswith(prefix):
            fail("%s: the spec %s is not under %s" % (ctx.label, file.short_path, shared.directory))
        specs.append(file.short_path[len(prefix):])
    tree = ctx.actions.declare_directory(ctx.label.name)
    request = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(request, json.encode({
        "index": shared.index.path,
        "out": tree.path,
        "sources": shared.sources.path,
        "spec_files": {file.short_path: file.path for file in ctx.files.specs},
        "specs": specs,
        "stack": ctx.attr.stack,
    }))
    _walk(ctx, request, [shared.index, shared.sources] + ctx.files.specs, [tree], "Walking the imports of %{label}", "E2eImportClosure")
    return [DefaultInfo(files = depset([tree]), runfiles = ctx.runfiles(files = [tree]))]

e2e_group_closure = rule(
    implementation = _e2e_group_closure_impl,
    attrs = _WALK_ATTRS | {
        "index": attr.label(
            mandatory = True,
            providers = [E2eClosureIndexInfo],
            doc = "The e2e_closure_index of the shared sources.",
        ),
        "specs": attr.label_list(
            allow_files = [".ts", ".tsx"],
            mandatory = True,
            doc = "The group's specs, in order, files under the index's package.",
        ),
        "stack": attr.string(
            mandatory = True,
            values = [
                "real",
                "stub",
            ],
            doc = "The processes the specs run against: the real stack or the stub server.",
        ),
    },
    doc = "A browser spec group's import closure and the files it reads, copied into one directory named as the target.",
)
