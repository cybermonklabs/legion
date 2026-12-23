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
action the CPUs and the memory its compiles take (_resources). The srcs are the Go source files the
build reads, a go_srcs over the package's test (bazel/go/srcs.bzl), and //:go_work, so an edit to
a file no Go build reads builds no new binary. The action copies the srcs, links dereferenced (a
go:embed refuses a link), to their workspace paths in a temporary tree, and runs the
SDK's go test -c in the package's directory there: that SDK as GOROOT, the declared module tree
(bazel/go/module_proxy.bzl) as its one module source, build and module caches of its own, no go env
file or toolchain switch, without cgo, and with -trimpath. The host's shell and file utilities
stage the declared files, and awk and paste turn go list's output into the comma-separated
-coverpkg argument. These host tools are not declared inputs to the action.

An explicit coverpkg selects packages such as the standard-library walks above. Alternatively,
modules emits the go list mapping of every non-standard dependency to its module. The same
list selects the instrumented packages, so counts grouped by module cannot drift from the build.

Two more attributes, each empty by default, change what the binary counts. std_coverpkg adds
standard-library packages to the -coverpkg that modules derives; the modules file still names
only non-standard packages. overlay_tool names a tool, built for the platform that runs the
action, which the action runs in the package's directory of its tree before go test -c, as
`<tool> <GOROOT> <file>`, with the SDK's directory as GOROOT: it writes at <file> the JSON that go
test -c then reads by -overlay, and beside it the files that JSON names. A file of the tree that
the JSON names is among the srcs. The SDK's directory is outside the action's GOMODCACHE, beneath
which go refuses to overlay a file. pmdoc's counted binary sets both: its tool
(pmdoc/genbytealg/cmd) replaces the SDK's internal/bytealg with a form that counts the bytes its
searches read, and adds to the package's tests the file that reads that count.

A target that sets neither runs _BUILD with no argument for either: their shell and their
arguments are _BUILD_EXTENDED's alone. A change to them thus leaves the key of that target's
action as it was, the dispatch API's among them, and Bazel keeps the binary it built.
"""

_ARGUMENTS = """set -euo pipefail
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 dir=$5 coverpkg=$6 sources=$7 generated=$8
modules=$9 covermode=${10}
"""

_STAGE = """if [ -n "$modules" ]; then modules=$PWD/$modules; fi
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir -p "$tmp/src" "$tmp/home"
xargs -r -d '\\n' cp -RL --parents -t "$tmp/src" < "$sources"
while IFS= read -r pair; do
  dest=$tmp/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp -RL "${pair%%=*}" "$dest"
done < "$generated"
cd "$tmp/src/$dir"
export HOME="$tmp/home" GOROOT="$goroot" GOCACHE="$tmp/cache" GOMODCACHE="$tmp/modcache" \\
  GOPATH="$tmp/path" GOENV=off GOFLAGS=-modcacherw GOWORK='' GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB='' GONOPROXY='' GOPRIVATE='' GOINSECURE=''
if [ -n "$modules" ]; then
  "$go" list -deps -f '{{if not .Standard}}{{.ImportPath}} {{with .Module}}{{.Path}}{{end}}{{end}}' . > "$modules"
  coverpkg=$(awk 'NF {print $1}' "$modules" | paste -sd, -)
  [ -n "$coverpkg" ] || { echo "no non-standard Go packages to instrument" >&2; exit 1; }
fi
"""

_TEST = '"$go" test -c -o "$out" -p 4 -trimpath -vet=off -covermode="$covermode" -coverpkg="$coverpkg"'

_BUILD = _ARGUMENTS + _STAGE + _TEST + " .\n"

_BUILD_EXTENDED = _ARGUMENTS + """std=${11} tool=${12}
if [ -n "$tool" ]; then tool=$PWD/$tool; fi
""" + _STAGE + """if [ -n "$std" ]; then coverpkg=$coverpkg,$std; fi
overlay=
if [ -n "$tool" ]; then
  overlay=$tmp/overlay/overlay.json
  mkdir "$tmp/overlay"
  "$tool" "$goroot" "$overlay"
fi
""" + _TEST + ' ${overlay:+"-overlay=$overlay"} .\n'

# What the action reserves from Bazel's local resources: the 4 CPUs go compiles packages on at once
# (-p 4), and a bound on its memory. The dispatch API's binary peaked at 6.31 GiB of go's processes'
# summed resident memory, 6.21 GiB of it the API package's own compile (run
# 20261220T173239Z-10dfce3e2110-8c76, arm64, sampled every 0.5 s); 8.5 GB, which rules_go reserves
# for a compile of that package's size (patches/rules_go-action-memory.patch), bounds it. A
# resource_set callback must be a top-level function.
def _resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 8500}

# A generated src's path and the workspace path it is copied to.
def _generated_pair(src):
    return "%s=%s" % (src.path, src.short_path)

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
    binary = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(sdk.root_file.dirname)
    args.add(ctx.file._proxy.path)
    args.add(binary)
    args.add(ctx.label.package)
    args.add(",".join(ctx.attr.coverpkg))

    # A source file's path is its workspace path; a generated file's is under bazel-out, so it is
    # copied to its short_path.
    sources = ctx.actions.args()
    sources.set_param_file_format("multiline")
    sources.use_param_file("%s", use_always = True)
    sources.add_all([src for src in ctx.files.srcs if src.is_source])
    generated = ctx.actions.args()
    generated.set_param_file_format("multiline")
    generated.use_param_file("%s", use_always = True)
    generated.add_all([src for src in ctx.files.srcs if not src.is_source], map_each = _generated_pair)
    options = ctx.actions.args()
    options.add(modules.path if modules else "")
    options.add(ctx.attr.covermode)
    command, arguments, tools = _BUILD, [args, sources, generated, options], [sdk.go]
    tool = ctx.attr.overlay_tool
    if ctx.attr.std_coverpkg or tool:
        extended = ctx.actions.args()
        extended.add(",".join(ctx.attr.std_coverpkg))
        extended.add(ctx.executable.overlay_tool.path if tool else "")
        command, arguments = _BUILD_EXTENDED, arguments + [extended]
        if tool:
            tools = tools + [tool[DefaultInfo].files_to_run]
    ctx.actions.run_shell(
        outputs = [binary, modules] if modules else [binary],
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        tools = tools,
        command = command,
        arguments = arguments,
        env = {
            "CGO_ENABLED": "0",
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        # PATH, for mktemp, cp, xargs and rm; env's variables are set over it.
        use_default_shell_env = True,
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
        "modules": attr.output(doc = "Instead of coverpkg, count every non-standard dependency and write the package to module mapping to this file."),
        "overlay_tool": attr.label(executable = True, cfg = "exec", doc = "A tool the action runs in the package's directory before go test -c, as `<tool> <GOROOT> <file>`: it writes at <file> the JSON of go's -overlay, and beside it the files that JSON names."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "The source files the build reads, at their workspace paths: a go_srcs over the package's test (bazel/go/srcs.bzl), //:go_work and each file overlay_tool's overlay adds."),
        "std_coverpkg": attr.string_list(doc = "Standard-library packages the binary also counts, added to the -coverpkg that modules derives."),
        "_proxy": attr.label(default = Label("@go_module_proxy//:proxy"), allow_single_file = True, doc = "The declared module tree, go's one module source."),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The test binary of this package, with statement coverage in the selected packages.",
)
