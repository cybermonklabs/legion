"""dispatch_checkout_builds: the three builds of this tree's envoy-dispatch that
dispatch_checkout_builds_test and dispatch_merge_bot_runtime_test run, made once by one action
Bazel caches rather than in the tests (checkout-builds.sh): one with a block schema manifest a
version ahead, swapped in by a Go overlay (older_build_test.go); one stamped with the commit of the
files it is built from (legion_observations_process_test.go, and the merge bot runtime proof's
server); and that stamped build with the merge bot's step-completion log, swapped in by a Go
overlay of its bot.go (the merge bot runtime proof's inactive cases). The three share the action's
Go build cache.

None is a go_binary: an overlay replaces a file a package embeds or compiles, and that commit is
known only once the files are read, never at analysis. The action reaches no network: its modules
come from @go_module_proxy, the declared GOPROXY=file:// tree of every module go.work's modules
require. It runs the host's tar and git, which its key does not hold: the commit git writes for the
files, with a fixed author, committer, date and message, is fixed by git's object format, so the
declared files are a sound key for it."""

# The reservation of an action that runs go builds of envoy-dispatch. Before these builds became an
# action, the test's Go processes held 5,216 MB at once in run 50601219288's test-arm64 (3),
# 08:35:10Z. Reserve that peak with a tenth more and two CPUs.
def checkout_builds_resources(_os, _inputs_size):
    return {"cpu": 2, "memory": 5800}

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
        resource_set = checkout_builds_resources,
        progress_message = "Building the stamped, the newer-schema and the merge bot step-logging envoy-dispatch of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

dispatch_checkout_builds = rule(
    implementation = _dispatch_checkout_builds_impl,
    attrs = {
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
    doc = "envoy-dispatch-observations, COMMIT, envoy-dispatch-newer with newer-blocks.json, and envoy-dispatch-runtime-inactive, built once from the package's main in this tree (checkout-builds.sh).",
)
