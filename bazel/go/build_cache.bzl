"""go_build_cache: the declared go's shared build cache, a GOCACHE of every package outside this
repository's modules, standard or of another module, that the workspace's Go files import, and of
the packages those import, compiled once by Bazel.

A test that runs the declared go (bazel/tools/defs.bzl's go tool) has a GOCACHE of its own in its
TEST_TMPDIR, empty at each run, so each run compiled the standard library and the packages of the
modules it builds with before it compiled one file of this repository. The go tool links this
tree's entries into that GOCACHE first (bazel/tools/with-tools.sh). go decides what it reuses by its
own keys, which hold each source file's hash, the toolchain, the build flags and the cgo compiler,
so a package whose inputs differ from the ones this tree was built from compiles again, as with no
tree.

Two actions. The first lists the packages, with //tools/bazelci/cmd/go-cache-imports over the Go
files of srcs: those the files import, test files included, which are in no module go.work uses. It
reads every Go file of those modules, so it runs again after any change to one, in about a second,
and writes the same list unless an import from outside the workspace changed. The second compiles
that list, and with it each package the listed ones import, with the SDK rules_go selects for
go.work as GOROOT, workspace mode over go.work, and modules from the go_module_proxy alone. Its key
holds the list, the workspace and module files and the SDK, and no file of this repository's
packages, so a change to one leaves the tree as it was, and the tests that hold it keep their keys.
It compiles no package nothing imports: `std` holds internal/trace/traceviewer, whose go:embed
refuses the link the SDK's tree holds for its static/trace_viewer_full.html, so it does not build
here.

go keys a standard package by its import path, its sources and the toolchain, and a package of a
module also by its directory. So the action and the go tool extract modules into the one
GOMODCACHE, /tmp/legion-go-modcache, a path in the sandbox's own /tmp that every run of either
names alike, where one under a sandbox's execution root or TEST_TMPDIR differs from run to run.
Neither builds with -trimpath, which would change what a test's builds record (go leaves -ldflags
out of a binary's build information under it), and neither sets CGO_ENABLED, GOOS or GOARCH beyond
the target platform's, so a cgo package's key names the same compiler in both. go writes the time
of each entry into the entry's index file and of its last trim into trim.txt; the action sets the
first to 0 and drops the second, so two runs of it write the same tree, and a test's key moves only
when the packages in it do.
"""

_LIST = """set -eu
lister=$1 out=$2 work=$3
shift 3
"$lister" "$work" "$@" > "$out"
"""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 list=$PWD/$5 work=$PWD/$6
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$out" GOMODCACHE=/tmp/legion-go-modcache \\
  GOPATH="$tmp/path" GOENV=off GOFLAGS=-modcacherw GOWORK="$work" GOTOOLCHAIN=local \\
  GOPROXY="file://$proxy" GOSUMDB=off
cd "${work%/*}"
# The list is one import path a line, none with a space.
"$go" build $(cat "$list")
rm -f "$out/trim.txt"
find "$out" -type f -name '*-a' -exec sed -i 's/.\\{20\\}$/                   0/' {} +
"""

# go compiles several of the cache's packages at once, which Bazel's default reservation for an
# action (one CPU, 250 MB) does not cover: a go command over a whole module reached 7.2 and 4.6 GB
# in run 49293949881 (.github/ci-notes/ci-job-test-arm64.md, "Memory").
def _build_resources(_os, _inputs_size):
    return {"cpu": 8, "memory": 6000}

def _go_build_cache_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    work = [f for f in ctx.files.go_work if f.short_path == "go.work"]
    if len(work) != 1:
        fail("go_build_cache %s: go_work holds no go.work at the repository's root" % ctx.label)
    work = work[0]

    imports = ctx.actions.declare_file(ctx.label.name + "_imports.txt")
    ctx.actions.run_shell(
        outputs = [imports],
        inputs = [work] + ctx.files.srcs,
        tools = [ctx.executable._lister],
        command = _LIST,
        arguments = [ctx.executable._lister.path, imports.path, work.path] + ctx.attr.modules,
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        mnemonic = "GoCacheImports",
        progress_message = "Listing the packages %{label} compiles",
    )

    cache = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        outputs = [cache],
        inputs = depset(
            ctx.files.go_work + ctx.files.proxy + [imports, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [sdk.go.path, sdk.root_file.dirname, ctx.file.proxy.path, cache.path, imports.path, work.path],
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        # PATH, for mktemp, chmod, rm, cat, find and sed, and the C compiler of cgo packages; env's
        # variables are set over it.
        use_default_shell_env = True,
        resource_set = _build_resources,
        mnemonic = "GoBuildCache",
        progress_message = "Compiling the declared go's shared build cache %{label}",
    )
    return [DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache]))]

go_build_cache = rule(
    implementation = _go_build_cache_impl,
    attrs = {
        "go_work": attr.label(mandatory = True, doc = "The workspace and module files (//:go_work)."),
        "modules": attr.string_list(mandatory = True, doc = "The directories, from the repository's root, whose Go files' imports the cache holds."),
        "proxy": attr.label(allow_single_file = True, mandatory = True, doc = "The go_module_proxy of the workspace: the only source of the modules the build reads."),
        "srcs": attr.label_list(mandatory = True, doc = "The files of modules' directories (each one's `tree`)."),
        "_lister": attr.label(
            default = "//tools/bazelci/cmd/go-cache-imports",
            executable = True,
            cfg = "exec",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A GOCACHE of the standard library and of the packages of other modules the modules' Go files import.",
)
