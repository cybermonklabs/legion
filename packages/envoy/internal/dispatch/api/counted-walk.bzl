"""counted_walk_binary: this package's test binary with coverage counters in the packages its counted
tests count, built in this checkout by an action Bazel caches (counted-walk-build.sh), which
api_norace_counted_test's tests run in place of building it within their deadline
(spec_form_terms_counted_test.go, countedWalkBinary). The action reaches no network: its modules
come from @go_module_proxy, the declared GOPROXY=file:// tree of every module go.work's modules
require."""

# The memory the build reserves from Bazel's local resources, which reserves 250 MB for an action
# that names none. The build compiles this package with its 1,730 files, whose compile alone was
# measured at 7.4 GB, and 8.1 GB in CI (patches/rules_go-action-memory.patch, which reserves
# 8,500 MB for it), with the packages it imports compiling beside it: built inside the test, the
# build's compile stood at 5.2 GB and still growing when the test's deadline stopped it (CI run
# 50317733907, test-arm64 (2)). That is more than .bazelrc's build:ci
# --local_resources=memory=8000, so the action runs with no other local action beside it. A
# resource_set callback must be a top-level function.
def _counted_walk_memory(_os, _inputs_size):
    return {"cpu": 1, "memory": 8500}

def _counted_walk_binary_impl(ctx):
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_file(ctx.label.name + ".test")
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [sdk.go.path, ctx.file._proxy.path, listing.path, output.path, ctx.label.package, ",".join(ctx.attr.coverpkg)],
        inputs = depset(
            [listing, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        # CI's linux-sandbox gives an action with block-network a network namespace of its own.
        execution_requirements = {"block-network": "1"},
        resource_set = _counted_walk_memory,
        mnemonic = "CountedWalkBinary",
        progress_message = "Building the counted test binary of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

counted_walk_binary = rule(
    implementation = _counted_walk_binary_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the build reads, each a source file, copied under its path from the root.",
        ),
        "coverpkg": attr.string_list(
            mandatory = True,
            doc = "The packages the binary counts the statements of (go test -coverpkg), countedWalkPackages's list.",
        ),
        "_build": attr.label(
            default = "//packages/envoy/internal/dispatch/api:counted-walk-build.sh",
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The package's counted test binary, `go test -c -covermode=atomic -coverpkg=<coverpkg>`, built once in this checkout (counted-walk-build.sh).",
)
