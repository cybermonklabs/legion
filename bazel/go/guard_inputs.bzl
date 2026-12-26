"""go_guard_inputs: the package metadata and compiler exports Dispatch's write guards read, built by one action.

The write guards (the dispatch API's api_write_guards_test) parse and type-check the Dispatch
server's first-party packages, and import every other package from compiler export data. Listing
those packages and compiling their exports is most of the guards' time when the test does it, so
here one action does it, and Bazel keeps its output until an input changes. Bazel reserves for the
action the CPUs and the memory its compiles take (_resources).

The declared action runner (//bazel/go/internal/actionrunner) copies the srcs to their workspace
paths in a temporary tree and runs the producer (//tools/go-guard-inputs) there, with the SDK's go,
that SDK as GOROOT, the declared module tree (bazel/go/module_proxy.bzl) as its one module source,
build and module caches of its own, no go env file, workspace or toolchain switch, and without cgo
or host tools. The producer runs the query that packages/envoy/testguardinputs declares and writes
one bundle that records it: metadata whose source paths are relative to the checkout, and each
export copied under the bundle.
"""

def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 8500}

def _source_pair(src):
    return "%s\t%s" % (src.path, src.short_path)

def _go_guard_inputs_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    files = depset(ctx.files.srcs).to_list()
    for src in files:
        if src.owner.workspace_name or src.short_path.startswith("../"):
            fail("%s: %s is not a main-repository source" % (ctx.label, src.short_path))
    bundle = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add("guardinputs")
    args.add(sdk.go)
    args.add(sdk.root_file.dirname)
    args.add(bundle.path)
    args.add(ctx.file._proxy.path)
    args.add(ctx.executable._producer)
    sources = ctx.actions.args()
    sources.set_param_file_format("multiline")
    sources.use_param_file("%s", use_always = True)
    sources.add_all(files, map_each = _source_pair)
    ctx.actions.run(
        executable = ctx.executable._runner,
        outputs = [bundle],
        inputs = depset(files + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go, ctx.attr._producer[DefaultInfo].files_to_run],
        arguments = [args, sources],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        resource_set = _resources,
        mnemonic = "GoGuardInputs",
        progress_message = "Preparing the Dispatch guard inputs %{label}",
    )
    return [DefaultInfo(files = depset([bundle]), runfiles = ctx.runfiles(files = [bundle]))]

go_guard_inputs = rule(
    implementation = _go_guard_inputs_impl,
    attrs = {
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The files the query reads, at their workspace paths: the Envoy module's sources and //:go_work."),
        "_producer": attr.label(default = Label("//tools/go-guard-inputs"), executable = True, cfg = "exec"),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The declared module tree, go's one module source."),
        "_runner": attr.label(default = Label("//bazel/go/internal/actionrunner"), executable = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The package metadata and compiler exports of the Dispatch write guards' query, in one relocatable bundle.",
)
