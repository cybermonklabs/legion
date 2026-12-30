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

Web unit shards (web-test-shards.bzl) are split the same way. One e2e_unit_closure_index action
reads the shared web sources and writes them and, for each shared module whose imports name no path
outside its root by their spelling (an absolute path, or a relative path that leaves the root) and
whose walk asked about no name above its root that another root could hold, its imports with the
names that walk looked for and did not find and the directories it listed for a dynamic reader
(web/test-reads.bzl). Each shard's e2e_group_closure (stack "none") takes those two files and its
own tests, walks its tests and preloads, and takes a shared module's imports from the index when the
module is not one of its tests and none of its tests is a name that walk looked for or is under a
directory it listed; it walks any other module itself. It checks every module's reads by path, in
its own root, against the files declared for that module in web/test-reads.bzl and its own closure,
and copies the closure and the declared files into its directory.

e2e_import_closure walks one root set alone, with no index. With stack "none", the roots are web
unit modules and their preloads, walked as a web unit shard's group walks them, and the action
copies the closure and the files its unit_reads list into its directory (preview_timing_stream_inputs
uses it for one module). With stack "runtime", the action checks that the rig's runtime imports and
declared by-path reads are in its input set. The original files stay at their ordinary runfiles
paths so the rig can start the shell launcher and resolve package imports from its copied checkout.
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
            doc = "The roots: web unit modules, or the rig's runtime modules; files under the directory.",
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
    doc = "A web unit import closure of one root set and the files it reads, copied into one directory, or a runtime import check.",
)

E2eClosureIndexInfo = provider(
    doc = "The import index and the sources file that an e2e_closure_index or e2e_unit_closure_index target writes.",
    fields = {
        "directory": "The package, from the root, whose e2e/tsconfig.json the walks read, or whose web unit tests the walks start from.",
        "index": "Each shared module's imports and the files its walk read or looked for, as JSON.",
        "sources": "Each shared file's mode and bytes, as JSON.",
        "unit": "True for a web unit index (e2e_unit_closure_index), whose groups have stack none.",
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
        E2eClosureIndexInfo(directory = ctx.label.package, index = index, sources = sources, unit = False),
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

def _e2e_unit_closure_index_impl(ctx):
    files = {file.short_path: file for file in ctx.files.srcs}
    index = ctx.actions.declare_file(ctx.label.name + ".json")
    sources = ctx.actions.declare_file(ctx.label.name + ".sources.json")
    request = ctx.actions.declare_file(ctx.label.name + ".request.json")
    ctx.actions.write(request, json.encode({
        "directory": ctx.label.package,
        "files": {path: file.path for path, file in files.items()},
        "index": index.path,
        "sources": sources.path,
        "unit": {
            "dynamic_readers": ctx.attr.dynamic_readers,
            "roots": ctx.attr.roots,
            "unit_reads": ctx.attr.unit_reads,
            "workspaces": ctx.attr.workspaces,
        },
    }))
    _walk(ctx, request, files.values(), [index, sources], "Indexing the imports of %{label}", "E2eClosureIndex")
    return [
        DefaultInfo(files = depset([index, sources])),
        E2eClosureIndexInfo(directory = ctx.label.package, index = index, sources = sources, unit = True),
    ]

e2e_unit_closure_index = rule(
    implementation = _e2e_unit_closure_index_impl,
    attrs = _WALK_ATTRS | {
        "dynamic_readers": attr.string_list(doc = "Readers whose computed paths are accounted for in their declaration or at their caller."),
        "roots": attr.string_list(doc = "Web unit preloads, as paths from the package or workspace module specifiers."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file an import or a read may name beside a shard's own tests.",
        ),
        "unit_reads": attr.string_list_dict(doc = "Readers and their paths relative to the package. A trailing slash declares a directory."),
        "workspaces": attr.string_dict(doc = "Workspace package names and their directories from the root."),
    },
    doc = "The imports of every shared web module and the shared files, written once for every web unit shard's walk.",
)

def _e2e_group_closure_impl(ctx):
    shared = ctx.attr.index[E2eClosureIndexInfo]
    if shared.unit != (ctx.attr.stack == "none"):
        fail("%s: stack %s does not match the index %s" % (ctx.label, ctx.attr.stack, ctx.attr.index.label))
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
            doc = "The e2e_closure_index of the shared sources, or the e2e_unit_closure_index for stack none.",
        ),
        "specs": attr.label_list(
            allow_files = [".ts", ".tsx"],
            mandatory = True,
            doc = "The group's specs, in order, or the shard's web unit tests; files under the index's package.",
        ),
        "stack": attr.string(
            mandatory = True,
            values = [
                "none",
                "real",
                "stub",
            ],
            doc = "The processes the specs run against: the real stack or the stub server; none for web unit tests.",
        ),
    },
    doc = "A browser spec group's or a web unit shard's import closure and the files it reads, copied into one directory named as the target.",
)
