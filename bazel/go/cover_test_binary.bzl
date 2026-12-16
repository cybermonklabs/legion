"""go_cover_test_binary: the test binary of the Go package it sits in, with coverage counters.

A test that counts the statements a run executes runs a second build of its package's tests, one
whose counters it reads from the profile `-test.coverprofile` writes. rules_go cannot make that
build: its coverage instruments only the Bazel packages of the coverage configuration, and it
builds the standard library without coverage, so the helpers (slices, sort, maps) that do a scan on
a package's behalf go uncounted. So this rule builds it as `go test -c -covermode=<covermode>
-coverpkg=...` does, in a build action: its output is keyed by its inputs and reused, from the
remote cache too, by every run of every test that names it in its data, which then runs the binary
and builds nothing.

The packages it counts are coverpkg's, and with cover_imports also the package and every package
outside the standard library that it imports, directly or through another, as `go list -deps`
names them in the same action, so a dependency the package gains is counted with no edit here.
Beside the binary, in its runfiles, `<name>.packages` lists each counted package, one a line, with
its module after a space where it has one (none for the standard library), and `<name>.imports`
lists the same way the package and what it imports outside the standard library, whatever this
target counts: a test that must count all of those holds the first list to the second, so a
target that counts fewer is refused rather than trusted.

The action's Go SDK, target configuration (GOOS, GOARCH, GOEXPERIMENT, GOAMD64 or GOARM,
CGO_ENABLED, build tags and gc_goopts) and C toolchain come from rules_go's go_context, and it gives
cmd/go the environment rules_go's own GoStdlib action gives it: CC, CGO_CFLAGS and CGO_LDFLAGS from
the selected C toolchain, whose files are inputs. So a change of the toolchain, of its tools or of
its flags (--copt, --linkopt) re-keys this action as it re-keys rules_go's cgo actions. The plain
binary is built in every configuration, --config=race included: the tests that read it run only in
the plain build.

cmd/go runs the C compiler in each package's directory, so a tool or a path option that is relative
to the execution root would break there. Such a value is written __EXECROOT__/<value> and the
script replaces the token with the execution root, as rules_go's builder makes the same values
absolute; the script fails if a token is left. The sources and //:go_work are copied into a scratch
tree under the action's working directory, which also holds the module cache, the build cache,
cmd/go's work directory (GOTMPDIR) and the response files it writes for long command lines
(TMPDIR), so nothing is written under the action's own TMPDIR; the pinned module proxy
(@go_module_proxy//:proxy, bazel/go/module_proxy.bzl), the only module source, is read in place
through GOPROXY=file://. -trimpath and -ldflags='-s -w -buildid=' keep the binary's bytes
free of paths and of cmd/go's build IDs, which hash the C environment; a coverage profile names
packages by import path, so neither changes what a profile counts.

The build compiles the package's whole closure from an empty cache whenever an input changes, four
packages at a time (-p 4), so the action reserves 4 CPUs, a hosted arm64 runner's count, and the
memory its target names (memory_mb) from what its build was measured to use.
"""

load("@rules_go//go:def.bzl", "go_context", "go_rule")

# rules_go 0.65.0's own list of the C coverage options its GoStdlib action drops from CGO_LDFLAGS
# (go/private/actions/stdlib.bzl); rules_go exports no public copy.
load("@rules_go//go/private:common.bzl", "COVERAGE_OPTIONS_DENYLIST")

_TOKEN = "__EXECROOT__"

# The options whose value is a path, in the order of rules_go 0.65.0's cgoAbsEnvFlags
# (go/tools/builders/env.go), which its builder makes absolute.
_PATH_OPTIONS = [
    "-I",
    "-L",
    "-isysroot",
    "-isystem",
    "-internal-isystem",
    "-internal-externc-isystem",
    "-stdlib++-isystem",
    "-iquote",
    "-include",
    "-imacros",
    "-gcc-toolchain",
    "--sysroot",
    "-resource-dir",
    "-fsanitize-blacklist",
    "-fsanitize-ignorelist",
    "--warning-suppression-mappings",
    "-idirafter",
    "-isystem-after",
]

# The link options GoStdlib drops: the C++ runtime, which the standard library does not use, and
# static linking (stdlib.bzl, _build_env).
_DROPPED_LINK_OPTIONS = ["-lstdc++", "-lc++", "-static"]

_REGEXP_META = "\\.+*?()|[]{}^$"

_SCRIPT = """\
set -euo pipefail
root=$PWD
go=$root/$1
out=$root/$2
packages=$root/$3
imported=$root/$4
package=$5
coverpkg=$6
gcflags=$7
proxy=$root/$8
covermode=$9
with_imports=${10}
srcs=${11}
quoted_root=$(printf '%s' "$root" | sed 's/[][\\.*^$+?(){}|]/\\\\&/g')
for name in CC CXX PATH CGO_CFLAGS CGO_CXXFLAGS CGO_LDFLAGS; do
  if [ -n "${!name+set}" ]; then
    value=${!name}
    export "$name=${value//__EXECROOT__/"$root"}"
  fi
done
if [ -n "${CGO_LDFLAGS_ALLOW+set}" ]; then
  export CGO_LDFLAGS_ALLOW="${CGO_LDFLAGS_ALLOW//__EXECROOT__/"$quoted_root"}"
fi
if env | grep -q __EXECROOT__; then
  echo "go_cover_test_binary: __EXECROOT__ is left in the environment after its substitution:" \\
    "$(env | grep __EXECROOT__ | cut -d= -f1 | paste -sd' ' -)" >&2
  exit 1
fi
work=$(mktemp -d "$root/_go_cover_test_binary.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
mkdir "$work/src" "$work/tmp"
xargs -d '\\n' cp --parents -t "$work/src" -- <"$srcs"
export GOROOT="${go%/bin/go}" GOMODCACHE="$work/modcache" GOCACHE="$work/cache" GOPATH="$work/path" \\
  GOTMPDIR="$work/tmp" TMPDIR="$work/tmp" \\
  HOME="$work/home" GOFLAGS=-modcacherw GOTOOLCHAIN=local GOPROXY="file://$proxy" GOSUMDB=off \\
  GONOSUMDB= GONOPROXY= GOPRIVATE= GOINSECURE= GOENV=off GOWORK=
cd "$work/src/$package"
"$go" list -deps ${GOTAGS:+-tags="$GOTAGS"} -f '{{if not .Standard}}{{.ImportPath}}{{with .Module}} {{.Path}}{{end}}{{end}}' . |
  sed '/^$/d' | LC_ALL=C sort -u >"$imported"
if [ "$with_imports" = imports ]; then
  coverpkg=${coverpkg:+$coverpkg,}$(cut -d' ' -f1 "$imported" | paste -sd, -)
fi
"$go" list ${GOTAGS:+-tags="$GOTAGS"} -f '{{.ImportPath}}{{with .Module}} {{.Path}}{{end}}' ${coverpkg//,/ } |
  LC_ALL=C sort -u >"$packages"
"$go" test -c -p 4 -o "$out" -trimpath -ldflags='-s -w -buildid=' ${GOTAGS:+-tags="$GOTAGS"} \\
  ${gcflags:+-gcflags="all=$gcflags"} -vet=off "$covermode" -coverpkg="$coverpkg" .
"""

# The memory a build reserves, by its memory_mb: the steps of patches/rules_go-action-memory.patch's
# compiles. resource_set takes only a top-level function, so each step is one, and each reserves the
# four CPUs of the script's -p 4.
def _build_resources_1300(_os, _inputs_size):
    return {"cpu": 4, "memory": 1300}

def _build_resources_1900(_os, _inputs_size):
    return {"cpu": 4, "memory": 1900}

def _build_resources_2900(_os, _inputs_size):
    return {"cpu": 4, "memory": 2900}

def _build_resources_4300(_os, _inputs_size):
    return {"cpu": 4, "memory": 4300}

def _build_resources_6400(_os, _inputs_size):
    return {"cpu": 4, "memory": 6400}

def _build_resources_8500(_os, _inputs_size):
    return {"cpu": 4, "memory": 8500}

_BUILD_RESOURCES = {
    1300: _build_resources_1300,
    1900: _build_resources_1900,
    2900: _build_resources_2900,
    4300: _build_resources_4300,
    6400: _build_resources_6400,
    8500: _build_resources_8500,
}

def _abs(path):
    """path when it is absolute, else path under the execution root's token."""
    return path if path.startswith("/") else _TOKEN + "/" + path

def _abs_options(options):
    """options with the value of each path option under the execution root's token: the option
    after one of _PATH_OPTIONS (past a -Xclang or -Xpreprocessor between them), or the rest of an
    option that starts with one, after a leading =. rules_go's builder rewrites the same values
    (transformArgs, go/tools/builders/env.go)."""
    result = []
    path_next = False
    for option in options:
        if path_next and option in ("-Xclang", "-Xpreprocessor"):
            result.append(option)
            continue
        if path_next:
            result.append(_abs(option))
            path_next = False
            continue
        rewritten = option
        for flag in _PATH_OPTIONS:
            if not option.startswith(flag):
                continue
            value = option[len(flag):]
            if not value:
                path_next = True
                break
            separator = ""
            if value.startswith("="):
                value = value[1:]
                separator = "="
            rewritten = flag + separator + _abs(value)
            break
        result.append(rewritten)
    return result

def _quote_meta(s):
    """s with a backslash before each regular-expression metacharacter, as Go's regexp.QuoteMeta."""
    return "".join(["\\" + c if c in _REGEXP_META else c for c in s.elems()])

def _go_cover_test_binary_impl(ctx):
    go = go_context(ctx)
    sdk = go.sdk
    env = dict(go.env)
    if "PATH" in env:
        env["PATH"] = ":".join([_abs(entry) for entry in env["PATH"].split(":")])

    # rules_go adds the race and msan tags for its race and msan modes (context.bzl); the binary is
    # built plain, so it takes neither from the mode.
    tags = [
        tag
        for tag in go.mode.tags
        if not (tag == "race" and go.mode.race) and not (tag == "msan" and go.mode.msan)
    ]
    if tags:
        env["GOTAGS"] = ",".join(tags)
    if go.cgo_tools:
        tools = go.cgo_tools
        ldflags = _abs_options([
            option
            for option in tools.ld_executable_options
            if option not in _DROPPED_LINK_OPTIONS and option not in COVERAGE_OPTIONS_DENYLIST
        ])

        # rules_go compiles C and C++ with the C compiler (actions/compilepkg.bzl).
        env.update({
            "CC": _abs(tools.c_compiler_path),
            "CXX": _abs(tools.c_compiler_path),
            "CGO_CFLAGS": " ".join(_abs_options(tools.c_compile_options)),
            "CGO_CXXFLAGS": " ".join(_abs_options(tools.cxx_compile_options)),
            "CGO_LDFLAGS": " ".join(ldflags),
            # cmd/go refuses a link option it does not know (golang/go#42565); GoStdlib's builder
            # allows each of the toolchain's (go/tools/builders/stdlib.go).
            "CGO_LDFLAGS_ALLOW": "|".join([_quote_meta(option) for option in ldflags]),
        })
    if not ctx.attr.coverpkg and not ctx.attr.cover_imports:
        fail("go_cover_test_binary %s: coverpkg is empty and cover_imports is off, so it would count nothing" % ctx.label)
    out = ctx.actions.declare_file(ctx.label.name)
    packages = ctx.actions.declare_file(ctx.label.name + ".packages")
    imported = ctx.actions.declare_file(ctx.label.name + ".imports")
    args = ctx.actions.args()
    args.add(sdk.go)
    args.add(out)
    args.add(packages)
    args.add(imported)
    args.add(ctx.label.package)
    args.add(",".join(ctx.attr.coverpkg))
    args.add(" ".join(go.mode.gc_goopts))
    args.add(ctx.file._proxy.path)
    args.add("-covermode=" + ctx.attr.covermode)
    args.add("imports" if ctx.attr.cover_imports else "noimports")
    srcs = ctx.actions.args()
    srcs.add_all(ctx.files.srcs)
    srcs.use_param_file("%s", use_always = True)
    srcs.set_param_file_format("multiline")
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args, srcs],
        inputs = depset(
            ctx.files.srcs + [ctx.file._proxy, sdk.go, sdk.root_file],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers, go.cc_toolchain_files],
        ),
        outputs = [out, packages, imported],
        env = env,
        mnemonic = "GoCoverTestBinary",
        progress_message = "Building the coverage test binary %{label}",
        resource_set = _BUILD_RESOURCES[ctx.attr.memory_mb],
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out, packages, imported]))]

go_cover_test_binary = go_rule(
    implementation = _go_cover_test_binary_impl,
    attrs = {
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the build reads, at its workspace path: a go_srcs over the package's go_test, and //:go_work.",
        ),
        "coverpkg": attr.string_list(
            doc = "The import paths whose statements the counters count (go test's -coverpkg), standard library packages among them.",
        ),
        "cover_imports": attr.bool(
            doc = "Count also the package and every package outside the standard library that it imports, as `go list -deps` names them.",
        ),
        "covermode": attr.string(
            default = "atomic",
            # set records only whether a block ran, so a test of how much work a run did cannot read it.
            values = ["count", "atomic"],
            doc = "go test's -covermode: what a block's counter holds, and the mode line of each profile the binary writes.",
        ),
        "memory_mb": attr.int(
            default = 8500,
            values = sorted(_BUILD_RESOURCES),
            doc = "The memory, in MB, the build reserves from Bazel's local resources: the smallest step at or above its " +
                  "process tree's peak measured cold in linux-sandbox on 4 CPUs, times 1.1, the ratio of a compile's peak " +
                  "in CI to its peak on x86_64, and times 1.2 for what a sample every 0.1 s misses and for the package's " +
                  "growth. A build above build:ci's 8,000 MB runs alone.",
        ),
        "_proxy": attr.label(
            default = Label("@go_module_proxy//:proxy"),
            allow_single_file = True,
            doc = "The module tree the build's GOPROXY names.",
        ),
        "_go_config": attr.label(
            default = "@rules_go//:go_config",
            doc = "The target configuration go_context reads: GOOS, GOARCH, tags, gc_goopts, pure.",
        ),
    },
    doc = "The package's test binary with coverage counters in coverpkg (and cover_imports' packages), built by go test -c in a build action, and beside it <name>.packages and <name>.imports.",
)
