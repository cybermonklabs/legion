"""go_cover_test_binary: the test binary of the Go package it sits in, with coverage counters.

A test that counts the statements a run executes runs a second build of its package's tests, one
whose counters it reads from the profile `-test.coverprofile` writes. rules_go cannot make that
build: its coverage instruments only the Bazel packages of the coverage configuration, never the
standard library, whose helpers (slices, sort, maps) do a scan on a package's behalf and must be
counted with it. So this rule builds it as `go test -c -covermode=atomic -coverpkg=...` does, in a
build action: its output is keyed by its inputs and reused, from the remote cache too, by every run
of every test that names it in its data, which then runs the binary and builds nothing.

The action copies srcs (a go_srcs over the package's go_test, and //:go_work) into a scratch tree
at their workspace paths and runs the SDK rules_go selects, with the pinned module proxy
(@go_module_proxy//:proxy, bazel/go/module_proxy.bzl) as its only module source and caches of its
own, in the rule's package directory. -trimpath and -ldflags=-s -w keep the binary's bytes the
same from one run of the action to the next and its size down; a coverage profile names packages
by import path, so neither changes what a profile counts. Cgo is on, as for the package's go_test:
the action runs the host's C compiler (/usr/bin), as rules_go's compiles of the same packages do.

The build compiles the package's whole closure from an empty cache whenever an input changes, four
packages at a time (-p 4), so the action reserves what it was measured to use (_build_resources):
4 CPUs, a hosted arm64 runner's count, and the memory of its largest compile.
"""

_SCRIPT = """\
set -euo pipefail
go=$PWD/$1
out=$PWD/$2
proxy=$PWD/$3
package=$4
coverpkg=$5
shift 5
work=$(mktemp -d "${TMPDIR:-/tmp}/go-cover-test-binary.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
for pair in "$@"; do
  src=${pair%%=*}
  dest=$work/src/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "$src" "$dest"
done
export GOROOT="${go%/bin/go}" GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" \\
  HOME="$work/home" GOFLAGS=-modcacherw GOTOOLCHAIN=local GOPROXY="file://$proxy" GOSUMDB=off \\
  GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK=
cd "$work/src/$package"
"$go" test -c -p 4 -o "$out" -trimpath -ldflags='-s -w' -vet=off -covermode=atomic -coverpkg="$coverpkg" .
"""

def _build_resources(_os, _inputs_size):
    """What the action reserves from Bazel's local resources: the four CPUs of its -p 4, and 8,500
    MB. Built cold on 4 CPUs, its process tree peaked at 6,157 MB on x86_64 (its largest process,
    the API package's compile, at 6,029 MB), and that package's plain compile peaks 1.1 times higher
    in CI than here (8.1 against 7.4 GB, .github/ci-notes/ci-job-test-arm64.md), so it takes the
    8,500 MB step patches/rules_go-action-memory.patch gives the largest compiles. Above the 8,000
    MB that build:ci leaves Bazel, it runs alone, as such a compile does."""
    return {"cpu": 4, "memory": 8500}

def _go_cover_test_binary_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    out = ctx.actions.declare_file(ctx.label.name)
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(out)
    args.add(ctx.file._proxy.path)
    args.add(ctx.label.package)
    args.add(",".join(ctx.attr.coverpkg))
    for src in ctx.files.srcs:
        args.add("%s=%s" % (src.path, src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = depset(ctx.files.srcs + [ctx.file._proxy, sdk.go, sdk.root_file], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers]),
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        mnemonic = "GoCoverTestBinary",
        progress_message = "Building the coverage test binary %{label}",
        resource_set = _build_resources,
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

go_cover_test_binary = rule(
    implementation = _go_cover_test_binary_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the build reads, at its workspace path: a go_srcs over the package's go_test, and //:go_work.",
        ),
        "coverpkg": attr.string_list(
            mandatory = True,
            doc = "The import paths whose statements the counters count (go test's -coverpkg), standard library packages among them.",
        ),
        "_proxy": attr.label(
            default = Label("@go_module_proxy//:proxy"),
            allow_single_file = True,
            doc = "The module tree the build's GOPROXY names.",
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The package's test binary with coverage counters in coverpkg, built by go test -c in a build action.",
)
