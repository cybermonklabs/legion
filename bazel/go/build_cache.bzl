"""go_build_cache: the declared go's shared build cache, a GOCACHE of every package outside this
repository's modules, standard or of another module, that the workspace's Go files import, and of
the packages those import, compiled once by Bazel. go_build_cache_repository: the repository
@go_build_cache (MODULE.bazel) whose :build_cache is that rule, and whose cc_id.txt is the C
compiler's identity.

A test that runs the declared go (bazel/tools/defs.bzl's go tool) has a GOCACHE of its own in its
TEST_TMPDIR, empty at each run, so each run compiled the standard library and the packages of the
modules it builds with before it compiled one file of this repository. The go tool links this
tree's entries into that GOCACHE first (bazel/tools/with-tools.sh). go decides what it reuses by its
own keys, which hold each source file's hash, the toolchain, the build flags and the cgo compiler,
so a package whose inputs differ from the ones this tree was built from compiles again, as with no
tree. The tree is a file of a repository of its own, as @go_module_proxy is, so it sits outside the
main repository's runfiles, which bazel/sh/harness.sh, bazel/bun/runner.sh and the source_tree tool
copy as real files into a test's TEST_TMPDIR: its 2.26 GB added 18 to 150 s to each such copy.

Two actions. The first lists the packages, with //tools/bazelci/cmd/go-cache-imports over the Go
files of srcs: those the files import, test files included, which are in no module go.work uses. It
reads every Go file of those modules, so it runs again after any change to one, in about a second,
and writes the same list unless an import from outside the workspace changed. The second compiles
that list, and with it each package the listed ones import, with the SDK rules_go selects for
go.work as GOROOT, workspace mode over go.work, and modules from the go_module_proxy alone. Its key
holds the list, the workspace and module files, the SDK and the C compiler's identity, and no file
of this repository's packages, so a change to one leaves the tree as it was, and the tests that
hold it keep their keys. It compiles no package nothing imports: `std` holds
internal/trace/traceviewer, whose go:embed refuses the link the SDK's tree holds for its
static/trace_viewer_full.html, so it does not build here.

go keys a cgo package (net, os/user, runtime/cgo, and through them most of the networked packages
the tree holds) by the C compiler's version line, which no other input of the action holds. The
repository's cc_id.txt is that line and the digest of the compiler proper, or the line alone where
gcc names no cc1 file (cc-id.sh, run when Bazel fetches the repository, and again when gcc or cc1
changes, or a gcc appears on a PATH that had none), an input of the action, which prints the
identity again and refuses to build when it differs, naming the command that fetches the
repository again: a runner with another compiler gets a tree of its own, built with its compiler.

go keys a standard package by its import path, its sources and the toolchain, and a package of a
module also by its directory. So the action and the go tool extract modules into the one
GOMODCACHE, /tmp/legion-go-modcache, a path that every run of either names alike, where one under a
sandbox's execution root or TEST_TMPDIR differs from run to run. That path is a run's own only
where its /tmp is, as under linux-sandbox, which gives each action and test an empty /tmp of its
own; where /tmp holds anything at the start, a run's modules go under its own temporary directory,
and the tree serves it the standard library alone. Neither builds with -trimpath, which would
change what a test's builds record (go leaves -ldflags out of a binary's build information under
it), and neither sets CGO_ENABLED, GOOS or GOARCH beyond the target platform's. go writes the time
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
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 list=$PWD/$5 work=$PWD/$6 cc_id=$PWD/$7 cc_id_script=$PWD/$8
modcache=
if [ ! -e /tmp/legion-go-modcache ] && {
  [ -z "$(ls -A /tmp 2>/dev/null)" ] ||
    awk '$5 == "/tmp" && $4 ~ /\\/_hermetic_tmp$/ {found = 1} END {exit !found}' /proc/self/mountinfo 2>/dev/null
}; then
  modcache=/tmp/legion-go-modcache
fi
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT
here=$(bash "$cc_id_script")
if [ "$here" != "$(cat "$cc_id")" ]; then
  printf 'go_build_cache: the C compiler here is not the one this action is keyed on (%s):\\n%s\\nkeyed on:\\n%s\\n' "$cc_id" "$here" "$(cat "$cc_id")" >&2
  printf 'Fetch the repository again with `bazel fetch --force --repo=@go_build_cache`. Where it still refuses, the PATH of actions (--action_env=PATH, --incompatible_strict_action_env) finds another gcc than the PATH it was fetched with.\\n' >&2
  exit 1
fi
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$out" GOMODCACHE="${modcache:-$tmp/mod}" \\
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
            ctx.files.go_work + ctx.files.proxy + [imports, ctx.file.cc_id, ctx.file._cc_id_script, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [
            sdk.go.path,
            sdk.root_file.dirname,
            ctx.file.proxy.path,
            cache.path,
            imports.path,
            work.path,
            ctx.file.cc_id.path,
            ctx.file._cc_id_script.path,
        ],
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
        },
        # PATH, for mktemp, chmod, rm, cat, find and sed, and the C compiler of cgo packages, which
        # cc_id names; env's variables are set over it.
        use_default_shell_env = True,
        resource_set = _build_resources,
        mnemonic = "GoBuildCache",
        progress_message = "Compiling the declared go's shared build cache %{label}",
    )
    return [DefaultInfo(files = depset([cache]), runfiles = ctx.runfiles([cache]))]

go_build_cache = rule(
    implementation = _go_build_cache_impl,
    attrs = {
        "cc_id": attr.label(allow_single_file = True, mandatory = True, doc = "The C compiler's identity, as cc-id.sh prints it."),
        "go_work": attr.label(mandatory = True, doc = "The workspace and module files (//:go_work)."),
        "modules": attr.string_list(mandatory = True, doc = "The directories, from the repository's root, whose Go files' imports the cache holds."),
        "proxy": attr.label(allow_single_file = True, mandatory = True, doc = "The go_module_proxy of the workspace: the only source of the modules the build reads."),
        "srcs": attr.label_list(mandatory = True, doc = "The files of modules' directories (each one's `tree`)."),
        "_cc_id_script": attr.label(default = Label("//bazel/go:cc-id.sh"), allow_single_file = True),
        "_lister": attr.label(
            default = Label("//tools/bazelci/cmd/go-cache-imports"),
            executable = True,
            cfg = "exec",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A GOCACHE of the standard library and of the packages of other modules the modules' Go files import.",
)

def _go_build_cache_repository_impl(rctx):
    script = rctx.path(Label("//bazel/go:cc-id.sh"))
    result = rctx.execute(["bash", script])
    if result.return_code != 0:
        fail("go_build_cache_repository: cc-id.sh failed: " + result.stderr)
    rctx.file("cc_id.txt", result.stdout)

    # The repository is fetched again when the compiler changes: a new release, or a rebuild of one.
    # Where PATH has no gcc, each place on PATH that would hold one is watched, whether or not it
    # exists, so a gcc installed there later is fetched for. Where gcc names no cc1 file (Apple's
    # clang installed as gcc prints a bare `cc1`), the version line alone keys the cache.
    gcc = rctx.which("gcc")
    if gcc:
        rctx.watch(gcc)
        cc1 = rctx.execute([gcc, "-print-prog-name=cc1"], environment = {"LC_ALL": "C"}).stdout.strip()
        if cc1.startswith("/") and rctx.path(cc1).exists:
            rctx.watch(cc1)
    else:
        for directory in rctx.os.environ.get("PATH", "").split(":"):
            if directory.startswith("/"):
                rctx.watch(directory.rstrip("/") + "/gcc")
    rctx.file("BUILD.bazel", """load("@@//bazel/go:build_cache.bzl", "go_build_cache")

exports_files(["cc_id.txt"])

go_build_cache(
    name = "build_cache",
    srcs = {srcs},
    cc_id = "cc_id.txt",
    go_work = {go_work},
    modules = {modules},
    proxy = {proxy},
    visibility = ["//visibility:public"],
)
""".format(
        srcs = json.encode(rctx.attr.srcs),
        go_work = json.encode(rctx.attr.go_work),
        modules = json.encode(rctx.attr.modules),
        proxy = json.encode(str(rctx.attr.proxy)),
    ))

go_build_cache_repository = repository_rule(
    implementation = _go_build_cache_repository_impl,
    attrs = {
        "go_work": attr.string(mandatory = True, doc = "go_build_cache's go_work, written canonical: @@//:go_work."),
        "modules": attr.string_list(mandatory = True, doc = "go_build_cache's modules."),
        "proxy": attr.label(mandatory = True, doc = "go_build_cache's proxy."),
        "srcs": attr.string_list(mandatory = True, doc = "go_build_cache's srcs, written canonical: @@//packages/daemon:tree."),
    },
    environ = ["PATH"],
    doc = "A repository whose :build_cache is the go_build_cache of its attributes, keyed on cc_id.txt, the identity of the C compiler on PATH.",
)
