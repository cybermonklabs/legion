"""go_coverage_test_binary: a package's test binary with coverage counters, built by one action.

A test that counts the statements a walk runs (the dispatch API's spec_form_terms_counted_test.go)
runs a test binary of its own package that `go test -c` builds with -covermode=atomic and -coverpkg
over the packages it counts, the standard library's slices, sort and maps among them. rules_go
builds no such binary: its coverage instruments a go_library's own sources under `bazel coverage`,
never a package of the standard library. A test that built the binary itself built it from nothing
on every run, since the declared go keeps its build cache under the test's TEST_TMPDIR
(bazel/tools/with-tools.sh): 1,191 packages for the dispatch API's test binary, inside the test's
deadline, while Bazel counted the test as one CPU. In run 50632657562's test-arm64 (8) it ran past
its 480 s deadline beside go_vet_linux, which compiled the module from nothing at the same time.

Here one action builds the binary, and the test holds it in its runfiles and runs it. Bazel keeps
the binary in its action cache and the remote cache until an input changes, and reserves for the
action the CPUs and the memory its compiles take (memory). The srcs are the Go source files the
build reads, a go_srcs over the package's test (bazel/go/srcs.bzl), and //:go_work, so an edit to
a file no Go build reads builds no new binary. The action copies the srcs, links dereferenced (a
go:embed refuses a link), to their workspace paths in a temporary tree, and runs the
SDK's go test -c in the package's directory there: that SDK as GOROOT, the declared module tree
(bazel/go/module_proxy.bzl) as its one module source, build and module caches of its own, no go env
file or toolchain switch, without cgo, and with -trimpath. The declared action runner stages those
files and turns go list's output into the comma-separated -coverpkg argument without host tools.

An explicit coverpkg selects packages such as the standard-library walks above. Alternatively,
modules emits the go list mapping of every non-standard dependency to its module. The same
list selects the instrumented packages, so counts grouped by module cannot drift from the build.

Every build takes the stamp of nats-server's gitCommit (nats_server_stamp.bzl): go test -c reads the
module's own source, without the patch that stamps Bazel's go_library of the server, and Go's
linker ignores the -X of a package that the binary does not link.
"""

load(":nats_server_stamp.bzl", "NATS_SERVER_GIT_COMMIT")

_NATS_SERVER_STAMP = "-X=github.com/nats-io/nats-server/v2/server.gitCommit=" + NATS_SERVER_GIT_COMMIT

def _memory_1500(_os, _inputs_size):
    return {"cpu": 2, "memory": 1500}

def _memory_8500(_os, _inputs_size):
    return {"cpu": 4, "memory": 8500}

_MEMORY = {
    1500: _memory_1500,
    8500: _memory_8500,
}

def _source_pair(src):
    return "%s\t%s" % (src.path, src.short_path)

def _go_coverage_test_binary_impl(ctx):
    modules = ctx.outputs.modules
    if bool(ctx.attr.coverpkg) == bool(modules):
        fail("%s: supply either coverpkg or a modules output, not both" % ctx.label)
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    for src in ctx.files.srcs:
        if src.owner.workspace_name or src.short_path.startswith("../"):
            fail("%s: %s is a file of another repository; the action copies each src to its workspace path in the main repository" % (ctx.label, src.short_path))
    binary = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add("coverage")
    args.add(sdk.go)
    args.add(sdk.root_file.dirname)
    args.add(binary)
    args.add(ctx.label.package)
    args.add(ctx.file._proxy.path)
    args.add(ctx.attr.covermode)
    args.add(",".join(ctx.attr.coverpkg))
    args.add(modules.path if modules else "")
    args.add(_NATS_SERVER_STAMP)

    sources = ctx.actions.args()
    sources.set_param_file_format("multiline")
    sources.use_param_file("%s", use_always = True)
    sources.add_all(ctx.files.srcs, map_each = _source_pair)
    ctx.actions.run(
        executable = ctx.executable._runner,
        outputs = [binary, modules] if modules else [binary],
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = [sdk.go],
        arguments = [args, sources],
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        resource_set = _MEMORY[ctx.attr.memory],
        mnemonic = "GoCoverageTestBinary",
        progress_message = "Building the coverage test binary %{label}",
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_coverage_test_binary = rule(
    implementation = _go_coverage_test_binary_impl,
    attrs = {
        "covermode": attr.string(default = "atomic", values = ["atomic", "count"], doc = "The Go coverage counter mode."),
        "coverpkg": attr.string_list(doc = "The packages whose statements the binary counts, go test's -coverpkg."),
        "memory": attr.int(
            default = 1500,
            values = sorted(_MEMORY.keys()),
            doc = "The MB of memory the build holds at its peak, reserved from Bazel's local resources. An action that reserves more than Bazel's whole budget runs only when no other does.",
        ),
        "modules": attr.output(doc = "Instead of coverpkg, count every non-standard dependency and write the package to module mapping to this file."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The source files the build reads, at their workspace paths: a go_srcs over the package's test (bazel/go/srcs.bzl) and //:go_work."),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The declared module tree, go's one module source."),
        "_runner": attr.label(default = Label("//bazel/go/internal/actionrunner"), executable = True, cfg = "exec"),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The test binary of this package, with statement coverage in the selected packages.",
)
