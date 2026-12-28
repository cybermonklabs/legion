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
action one CPU and the memory its compiles take (memory). The srcs are the Go source files the
build reads and //:go_work, so an edit to a file no Go build reads builds no new binary: a go_srcs
(bazel/go/srcs.bzl) over the package's test, or over its library beside the test files to run, each
of which then compiles without the package's others. The action copies the srcs, links dereferenced (a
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

Two more attributes, each empty by default, change what the binary counts. std_coverpkg adds
standard-library packages to the -coverpkg that modules derives; the modules file still names
only non-standard packages. overlay_tool names a tool, built for the platform that runs the
action, which the runner runs in the package's directory of its tree before go test -c, as
`<tool> <GOROOT> <file>`, with the SDK's directory as GOROOT: it writes at <file> the JSON that go
test -c then reads by -overlay, and beside it a private SDK at goroot/. The runner sets GOROOT
to that SDK so the cover subprocess, which opens source paths without applying -overlay, sees
real replacement and added files. A repository file the JSON names is among the srcs.

A target that sets neither passes the runner its eleven arguments; the two arguments more and the
tool come only with a target that sets one. The runner is a tool of every target's action, so any
change to it, its handling of these two attributes too, makes Bazel build each target's binary
again, the dispatch API's among them.

The action reserves one CPU although go compiles on each CPU it sees, as do this repository's other
actions that use several. Bazel starts a waiting action when the CPUs in use and six tenths of those
it reserves fit into the machine's. On 4 CPUs, a CPU that comes free goes to a waiting action of one
CPU, so three stay in use, and an action that reserves two or more is passed over for as long as
others come. The memory is the real reservation: it alone decides which large builds run side by
side, so it must cover the build's peak.

seed names a go_module_seed (bazel/go/module_seed.bzl) of the same flags, so that the build compiles
this repository's packages alone. The stamp stays out of the seed's flags: go keys a link by
-ldflags, and no compiled package. A coverpkg that names slices, sort or maps changes the archive of
nearly every package, since each imports them, so such a build needs a seed whose flags name them too.
"""

load(":nats_server_stamp.bzl", "NATS_SERVER_GIT_COMMIT")

_NATS_SERVER_STAMP = "-X=github.com/nats-io/nats-server/v2/server.gitCommit=" + NATS_SERVER_GIT_COMMIT

def _memory_1500(_os, _inputs_size):
    return {"cpu": 1, "memory": 1500}

def _memory_3000(_os, _inputs_size):
    return {"cpu": 1, "memory": 3000}

_MEMORY = {
    1500: _memory_1500,
    3000: _memory_3000,
}

def _source_pair(src):
    return "%s\t%s" % (src.path, src.short_path)

_SEEDED_GO = """#!/bin/bash
root=${0%%/bazel-out/*}
exec "$root/%s" exec "$root/%s" "$root/%s" "$@"
"""

def _seeded_go(ctx, go):
    """A go that runs the SDK's under seedcache, which the action runner starts by its absolute path."""
    seeded = ctx.actions.declare_file(ctx.label.name + ".seeded-go")
    ctx.actions.write(seeded, _SEEDED_GO % (ctx.executable._seedcache.path, ctx.file.seed.path, go.path), is_executable = True)
    return seeded

def _go_coverage_test_binary_impl(ctx):
    modules = ctx.outputs.modules
    if bool(ctx.attr.coverpkg) == bool(modules):
        fail("%s: supply either coverpkg or a modules output, not both" % ctx.label)
    if ctx.attr.std_coverpkg and not modules:
        fail("%s: std_coverpkg adds to the packages modules lists; name standard-library packages in coverpkg instead" % ctx.label)
    if modules and ctx.file.seed:
        fail("%s: the go list that writes modules reads no build cache, so a seed serves only coverpkg" % ctx.label)
    if ctx.file.seed and ctx.attr.overlay_tool:
        fail("%s: a seed's archives are built against the SDK that overlay_tool's overlay replaces, so a target takes one or the other" % ctx.label)
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    for src in ctx.files.srcs:
        if src.owner.workspace_name or src.short_path.startswith("../"):
            fail("%s: %s is a file of another repository; the action copies each src to its workspace path in the main repository" % (ctx.label, src.short_path))
    binary = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add("coverage")
    seed = [ctx.file.seed] if ctx.file.seed else []
    seeded_go = [_seeded_go(ctx, sdk.go)] if seed else []
    args.add((seeded_go or [sdk.go])[0])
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
    arguments, tools = [args, sources], [sdk.go]
    if seed:
        tools = tools + seeded_go + [ctx.executable._seedcache]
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
        inputs = depset(ctx.files.srcs + seed + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = tools,
        arguments = arguments,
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
        "overlay_tool": attr.label(executable = True, cfg = "exec", doc = "A tool the action runs as `<tool> <GOROOT> <file>` before go test -c: it writes go's overlay JSON at <file> and a private SDK at <directory of file>/goroot, which the action selects as GOROOT."),
        "seed": attr.label(allow_single_file = True, doc = "The go_module_seed of this build's flags."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The source files the build reads, at their workspace paths: //:go_work; a go_srcs (bazel/go/srcs.bzl) over the package's test, or over its library beside the test files to run; and each file overlay_tool's overlay adds."),
        "std_coverpkg": attr.string_list(doc = "Standard-library packages the binary also counts, added to the -coverpkg that modules derives."),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The declared module tree, go's one module source."),
        "_seedcache": attr.label(default = Label("//bazel/go/internal/seedcache"), executable = True, cfg = "exec"),
        "_runner": attr.label(default = Label("//bazel/go/internal/actionrunner"), executable = True, cfg = "exec"),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The test binary of this package, with statement coverage in the selected packages.",
)
