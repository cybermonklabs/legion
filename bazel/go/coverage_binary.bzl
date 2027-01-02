"""go_coverage_test_binary: a package's test binary with coverage counters, built by one action.

A test that counts the blocks its code runs (packages/envoy/internal/dispatch/delivery/distinct's
distinct_test.go) runs a test binary of its own package that `go test -c` builds with
-covermode=atomic and -coverpkg over the packages it counts, the standard library's slices among
them. rules_go builds no such binary: its coverage instruments a go_library's own sources under
`bazel coverage`, never a package of the standard library. A test that built the binary itself would
build it from nothing on every run, since the declared go keeps its build cache under the test's
TEST_TMPDIR (bazel/tools/with-tools.sh), inside the test's deadline, while Bazel counts the test as
one CPU.

Here one action builds the binary, and the test holds it in its runfiles and runs it. Bazel keeps
the binary in its action cache and the remote cache until an input changes, and reserves for the
action one CPU and the memory its compiles take (_resources). The srcs are the Go source files the
build reads and //:go_work, so an edit to a file no Go build reads builds no new binary: a go_srcs
(bazel/go/srcs.bzl) over the package's test, or over its library beside the test files to run, each
of which then compiles without the package's others. The action copies the srcs, links dereferenced (a
go:embed refuses a link), to their workspace paths in a temporary tree, and runs the
SDK's go test -c in the package's directory there, with the call's gotags as its -tags (testhooks
in the Envoy module, whose every test builds with it): that SDK as GOROOT, the declared module tree
(bazel/go/module_proxy.bzl) as its one module source, build and module caches of its own, no go env
file or toolchain switch, without cgo, and with -trimpath. The declared action runner stages those
files and turns go list's output into the comma-separated -coverpkg argument without host tools.

An explicit coverpkg selects packages such as the standard-library packages above. Alternatively,
modules emits the go list mapping of every non-standard dependency to its module. The same
list selects the instrumented packages, so counts grouped by module cannot drift from the build.

Every build takes the stamp of nats-server's gitCommit (nats_server_stamp.bzl): go test -c reads the
module's own source, without the patch that stamps Bazel's go_library of the server, and Go's
linker ignores the -X of a package that the binary does not link.

Two more attributes, each empty by default, change what the binary counts. std_coverpkg adds
standard-library packages to the -coverpkg that modules derives; the modules file still names
only non-standard packages. overlay_tool names a tool, built for the platform that runs the
action, which the runner runs in the package's directory of its tree before go test -c, as
`<tool> <GOROOT> <file>`, with the SDK's directory as GOROOT: it writes at <file> the JSON that go
test -c then reads by -overlay, and beside it a private SDK at goroot/. The runner sets GOROOT
to that SDK so the cover subprocess, which opens source paths without applying -overlay, sees
real replacement and added files. A repository file the JSON names is among the srcs.

A target that sets neither passes the runner its twelve arguments; the two arguments more and the
tool come only with a target that sets one. The runner is a tool of every target's action, so any
change to it, its handling of these two attributes too, makes Bazel build each target's binary
again.

The action reserves one CPU although go compiles on each CPU it sees, as do this repository's other
actions that use several. Bazel starts a waiting action when the CPUs in use and six tenths of those
it reserves fit into the machine's. On 4 CPUs, a CPU that comes free goes to a waiting action of one
CPU, so three stay in use, and an action that reserves two or more is passed over for as long as
others come. The memory is the real reservation: it alone decides which large builds run side by
side, so it must cover the build's peak.
"""

load(":build_inputs.bzl", "go_build_manifests_attr", "go_build_source_map")
load(":nats_server_stamp.bzl", "NATS_SERVER_GIT_COMMIT")

_NATS_SERVER_STAMP = "-X=github.com/nats-io/nats-server/v2/server.gitCommit=" + NATS_SERVER_GIT_COMMIT

def _resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

def _go_coverage_test_binary_impl(ctx):
    modules = ctx.outputs.modules
    if bool(ctx.attr.coverpkg) == bool(modules):
        fail("%s: supply either coverpkg or a modules output, not both" % ctx.label)
    if ctx.attr.std_coverpkg and not modules:
        fail("%s: std_coverpkg adds to the packages modules lists; name standard-library packages in coverpkg instead" % ctx.label)
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    for src in ctx.files.srcs:
        if src.owner.workspace_name or src.short_path.startswith("../"):
            fail("%s: %s is a file of another repository; the action copies each src to its workspace path in the main repository" % (ctx.label, src.short_path))
    workspace = go_build_source_map(ctx.files.srcs, ctx.attr._manifests)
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
    args.add(",".join(ctx.attr.gotags))
    args.add(_NATS_SERVER_STAMP)

    sources = ctx.actions.args()
    sources.set_param_file_format("multiline")
    sources.use_param_file("%s", use_always = True)
    sources.add_all(["%s\t%s" % (file.path, path) for path, file in workspace.items()])
    arguments, tools = [args, sources], [sdk.go]
    tool = ctx.attr.overlay_tool
    if ctx.attr.std_coverpkg or tool:
        extended = ctx.actions.args()
        extended.add(",".join(ctx.attr.std_coverpkg))
        extended.add(ctx.executable.overlay_tool.path if tool else "")
        arguments = arguments + [extended]
        if tool:
            tools = tools + [tool[DefaultInfo].files_to_run]
    ctx.actions.run(
        executable = ctx.executable._runner,
        outputs = [binary, modules] if modules else [binary],
        inputs = depset(workspace.values() + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = tools,
        arguments = arguments,
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        resource_set = _resources,
        mnemonic = "GoCoverageTestBinary",
        progress_message = "Building the coverage test binary %{label}",
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_coverage_test_binary = rule(
    implementation = _go_coverage_test_binary_impl,
    attrs = {
        "covermode": attr.string(default = "atomic", values = ["atomic", "count"], doc = "The Go coverage counter mode."),
        "coverpkg": attr.string_list(doc = "The packages whose statements the binary counts, go test's -coverpkg."),
        "gotags": attr.string_list(doc = "The build tags of the binary, go test's -tags: in the Envoy module, testhooks, which every test of the module builds with."),
        "modules": attr.output(doc = "Instead of coverpkg, count every non-standard dependency and write the package to module mapping to this file."),
        "overlay_tool": attr.label(executable = True, cfg = "exec", doc = "A tool the action runs as `<tool> <GOROOT> <file>` before go test -c: it writes go's overlay JSON at <file> and a private SDK at <directory of file>/goroot, which the action selects as GOROOT."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The source files the build reads, at their workspace paths: //:go_work; a go_srcs (bazel/go/srcs.bzl) over the package's test, or over its library beside the test files to run; and each file overlay_tool's overlay adds."),
        "std_coverpkg": attr.string_list(doc = "Standard-library packages the binary also counts, added to the -coverpkg that modules derives."),
        "_manifests": go_build_manifests_attr(),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The declared module tree, go's one module source."),
        "_runner": attr.label(default = Label("//bazel/go/internal/actionrunner"), executable = True, cfg = "exec"),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The test binary of this package, with statement coverage in the selected packages.",
)
