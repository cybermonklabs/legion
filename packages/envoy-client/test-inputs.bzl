load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_test")

def _test_inputs_impl(ctx):
    files = {file.short_path: file for file in ctx.files.candidates + ctx.files.roots}
    packages = {}
    for entry, import_name in ctx.attr.packages.items():
        for file in entry[DefaultInfo].files.to_list():
            files[file.short_path] = file
        packages[import_name] = entry.label.package
    reads = {}
    for entry in ctx.attr.reads:
        paths = entry[DefaultInfo].files.to_list()
        for file in paths:
            files[file.short_path] = file
        for reader in ctx.attr.reads[entry].split(" "):
            key = ctx.label.package + "/" + reader
            reads[key] = reads.get(key, []) + [file.short_path for file in paths]
    out = ctx.actions.declare_directory(ctx.label.name)
    spec = ctx.actions.declare_file(ctx.label.name + ".json")
    ctx.actions.write(spec, json.encode({
        "files": {name: file.path for name, file in files.items()},
        "generated": [file.path for file in ctx.files.generated],
        "out": out.path,
        "packagePath": ctx.label.package,
        "packages": packages,
        "reads": reads,
        "roots": [file.short_path for file in ctx.files.roots],
    }))
    ctx.actions.run(
        executable = ctx.file._bun,
        arguments = [ctx.file._walker.path, spec.path],
        inputs = depset([spec, ctx.file._walker] + files.values() + ctx.files.generated),
        outputs = [out],
        env = {"BUN_RUNTIME_TRANSPILER_CACHE_PATH": "0", "DO_NOT_TRACK": "1"},
        mnemonic = "EnvoyClientTestInputs",
    )
    return [DefaultInfo(files = depset([out]))]

_test_inputs = rule(
    implementation = _test_inputs_impl,
    attrs = {
        "candidates": attr.label_list(allow_files = True),
        "generated": attr.label_list(),
        "packages": attr.label_keyed_string_dict(allow_files = True),
        "reads": attr.label_keyed_string_dict(allow_files = True),
        "roots": attr.label_list(allow_files = True),
        "_bun": attr.label(default = "@bun//:bun", cfg = "exec", allow_single_file = True),
        "_walker": attr.label(default = "//packages/envoy-client:scripts/test-inputs.ts", allow_single_file = True),
    },
)

def envoy_bun_test(name, srcs, candidates, reads, api = False, packages = {}, **kwargs):
    inputs = name + "_inputs"
    _test_inputs(
        name = inputs,
        candidates = candidates + ["package.json"],
        generated = [API_GENERATED] if api else [],
        packages = packages,
        reads = reads,
        roots = srcs,
        testonly = True,
    )
    bun_test(name = name, srcs = srcs, overlay = ":" + inputs, **kwargs)
