"""dispatch_checkout_builds: builds this tree's envoy-dispatch once in a cacheable action.

The checkout proof also takes a newer-schema build. The merge-bot runtime proof takes a build
with its step-completion instrumentation instead. Both keep the stamped build and its commit.

The variants are not go_binary rules: an overlay changes a dependency, and the commit is known only
once the files are read, never at analysis. The action reaches no network: its modules come from
@go_module_proxy, the declared GOPROXY=file:// tree of every module go.work's modules require. It
runs the host's tar and git, which its key does not hold: the commit git writes for the files, with
a fixed author, committer, date and message, is fixed by git's object format, so the declared files
are a sound key for it."""

def _dispatch_checkout_builds_impl(ctx):
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    schema = ctx.file.schema
    if schema.path not in sources:
        fail("%s: the schema %s is not in srcs, the files the builds read" % (ctx.label, schema.short_path))
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.file._jq.path,
            listing.path,
            ctx.label.package,
            schema.path,
            output.path,
            "runtime" if ctx.attr.runtime_instrumentation else "checkout",
        ],
        inputs = depset(
            [listing, ctx.file._proxy, ctx.file._jq, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        # CI's linux-sandbox gives an action with block-network a network namespace of its own.
        execution_requirements = {"block-network": "1"},
        mnemonic = "DispatchCheckoutBuilds",
        progress_message = "Building the stamped envoy-dispatch variants of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_checkout_builds = rule(
    implementation = _dispatch_checkout_builds_impl,
    attrs = {
        "runtime_instrumentation": attr.bool(
            default = False,
            doc = "Build the merge bot's instrumented server instead of the newer-schema server.",
        ),
        "schema": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "The block schema manifest the newer build's overlay raises: pmdoc's schema/blocks.json, also in srcs.",
        ),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the builds read, each a source file, copied under its path from the root.",
        ),
        "_build": attr.label(
            default = "//packages/envoy/cmd/dispatch:checkout-builds.sh",
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
        "_jq": attr.label(default = "//bazel/tools:jq", allow_single_file = True, cfg = "exec"),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A stamped server, its commit, and a selected overlay build (checkout-builds.sh).",
)
