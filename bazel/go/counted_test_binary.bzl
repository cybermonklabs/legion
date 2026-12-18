"""go_counted_test_binary: a Go package's test binary with atomic coverage counters, built by one action.

The walks of the list of terms (packages/envoy/internal/dispatch/api, spec_form_terms_counted_test.go)
count each walk's statements in a test binary whose counters cover the package and the standard
library's helpers that scan or sort for it (slices, sort, maps): `go test -c -covermode=atomic
-coverpkg=<those>`. rules_go instruments no standard library package, so the go command builds it.
A test that built it ran that build itself, from an empty build cache: the standard library and
every package of the module's closure compiled again in each run, two to seven minutes inside the
test's own deadline, beside the leg's other actions, uncounted by Bazel's memory accounting. Here one
action builds it, so Bazel keys it by its inputs, serves it from the cache to every run whose inputs
match, and the test runs only the walks.

The action copies the module's files (srcs) into a scratch tree of real files at their workspace
paths (go:embed reads no link), and runs the SDK rules_go selects with that SDK as GOROOT, the
workspace's module proxy as its only GOPROXY (bazel/go/module_proxy.bzl, which holds the modules
of each module built alone), a build and module cache of its own, no go env file, no toolchain
switch and no workspace (GOWORK=off): the module alone, as the declared go tool built it in the
test before.
"""

_BUILD = """set -eu
go=$PWD/$1 goroot=$PWD/$2 proxy=$PWD/$3 out=$PWD/$4 files=$PWD/$5 module=$6 package=$7 coverpkg=$8 goos=$9 goarch=${10}
tmp=$(mktemp -d)
trap 'chmod -R u+w "$tmp" 2>/dev/null; rm -rf "$tmp"' EXIT
mkdir "$tmp/src"
# Each source file as a file of its own, its links followed, at its workspace path.
tar -chf - -T "$files" | tar -xf - -C "$tmp/src"
cd "$tmp/src/$module"
export HOME="$tmp" GOROOT="$goroot" GOCACHE="$tmp/cache" GOMODCACHE="$tmp/modcache" GOPATH="$tmp/path" \\
  GOENV=off GOFLAGS=-modcacherw GOTOOLCHAIN=local GOPROXY="file://$proxy" GOSUMDB=off GONOSUMDB= \\
  GONOPROXY= GOPRIVATE= GOINSECURE= GOWORK=off GOOS="$goos" GOARCH="$goarch" CGO_ENABLED=0
"$go" test -c -o "$out" -vet=off -covermode=atomic -coverpkg="$coverpkg" "./$package"
"""

def _counted_build_resources(_os, _inputs_size):
    # A compile of the module's closure from an empty cache: the go command runs one compile a CPU,
    # and the package's compile alone reached 5.7 GB in a CI leg.
    return {"cpu": 4, "memory": 6000}

def _go_counted_test_binary_impl(ctx):
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    binary = ctx.actions.declare_file(ctx.label.name)
    srcs = depset(transitive = [target[DefaultInfo].files for target in ctx.attr.srcs])
    files = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(files, ctx.actions.args().add_all(srcs).set_param_file_format("multiline"))
    proxy = ctx.files.proxy
    if len(proxy) != 1:
        fail("%s: proxy names %d files, not the one tree of bazel/go/module_proxy.bzl" % (ctx.label, len(proxy)))
    ctx.actions.run_shell(
        outputs = [binary],
        inputs = depset(
            [sdk.root_file, sdk.package_list, files, proxy[0]],
            transitive = [srcs, sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [sdk.go],
        command = _BUILD,
        arguments = [
            sdk.go.path,
            sdk.root_file.dirname,
            proxy[0].path,
            binary.path,
            files.path,
            ctx.attr.module,
            ctx.attr.package,
            ",".join(ctx.attr.coverpkg),
            toolchain.default_goos,
            toolchain.default_goarch,
        ],
        # PATH, for mktemp, tar, chmod and rm; the script sets every Go variable itself.
        use_default_shell_env = True,
        resource_set = _counted_build_resources,
        mnemonic = "GoCountedTestBinary",
        progress_message = "Building the counted test binary of %s %%{label}" % ctx.attr.package,
    )
    return [DefaultInfo(executable = binary, files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

go_counted_test_binary = rule(
    implementation = _go_counted_test_binary_impl,
    attrs = {
        "coverpkg": attr.string_list(mandatory = True, doc = "The import paths the counters cover (-coverpkg)."),
        "module": attr.string(mandatory = True, doc = "The module's directory in the workspace, such as packages/envoy."),
        "package": attr.string(mandatory = True, doc = "The package's directory in the module, such as internal/dispatch/api."),
        "proxy": attr.label(default = "@go_module_proxy//:proxy", allow_files = True, doc = "The workspace's module proxy tree."),
        "srcs": attr.label_list(allow_files = True, mandatory = True, doc = "Every file the build reads: the module's tree, such as //packages/envoy:tree."),
    },
    executable = True,
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A Go package's test binary with atomic coverage counters over coverpkg, built by the go command in one action.",
)
