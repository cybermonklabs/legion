"""dead_code_report: one run of a tool that names dead code, as a build action.

The action lays out the declared sources in a new directory and runs the tool in packages/envoy,
offline: its modules come from @go_module_proxy. The tool prints one finding a line on standard
output, `<file>:<line>:<column>: <what>`, with the file's path from packages/envoy. The action
prints each finding, with the time that the run took and the largest of the samples of its memory,
one a second, and fails on a finding or where the tool itself fails. So a flag that lets the tool
pass over a finding, such as golangci-lint's --issues-exit-code=0, hides none, and a file that does
not compile fails the action: deadcode exits 1 on it, and golangci-lint prints it as a finding of
`typecheck`.

The output holds the tool's whole report, also the findings of the directories of `pending`, which
fail nothing. A finding of `typecheck` fails the action in those directories too.

A build_test over the target gives it a label that `ci` runs. The work is in the action, so the
limit on the time of a small test does not hold for it, and Bazel keeps its result until a declared
source changes.

A tool that reads compiled packages, as golangci-lint does, takes those of the standard library and of
other modules from `seed`, a go_module_seed, and compiles this repository's packages alone. go takes an
entry of the seed only for the same files, flags and imports, so the findings are those of a run without it.
"""

load("//bazel/go:module_seed.bzl", "GO_ENVIRONMENT")

_RUN = """
set -euo pipefail
go=$(readlink -f "$1")
proxy=$(readlink -f "$2")
tool=$PWD/$3
sources=$4
pending=$PWD/$5
report=$PWD/$6
label=$7
seedcache=$PWD/$8
seed=${9:+$PWD/$9}
shift 9
sampler=
work=$(mktemp -d "$PWD/dead-code.XXXXXX")
trap '[ -z "$sampler" ] || kill "$sampler" || :; chmod -R u+w -- "$work" 2>/dev/null || :; rm -rf -- "$work"' EXIT
mkdir -p "$work/home" "$work/tmp" "$work/ws"
tar -c -h -T "$sources" -f - | tar -x -C "$work/ws" -f -
""" + GO_ENVIRONMENT + """
export PATH="${go%/go}:$PATH" GOLANGCI_LINT_CACHE="$work/lint"
if [ -n "$seed" ]; then
  # A seed's flags: without -trimpath, go keys a package by its directory, which is new in each run.
  export GOFLAGS="$GOFLAGS -trimpath"
  set -- "$seedcache" exec "$seed" "$tool" "$@"
else
  set -- "$tool" "$@"
fi
cd "$work/ws/packages/envoy"

while sleep 1; do
  ps -eo pid=,ppid=,rss= | awk -v root="$$" '
    { parent[$1] = $2; rss[$1] = $3 }
    END {
      for (pid in rss) {
        for (up = pid; up != root && up in parent; up = parent[up]) { }
        if (up == root) kb += rss[pid]
      }
      print int(kb / 1024)
    }
  '
done >"$work/memory" &
sampler=$!

status=0
"$@" >"$report" || status=$?
echo "$label: ${SECONDS} s, largest sample $(sort -n "$work/memory" | tail -n 1) MB in all its processes" >&2

found=$(awk '
  FILENAME == ARGV[1] { pending[$0]; next }
  / unreachable func: | \\(unused\\)$/ && !/\\(typecheck\\)$/ && match($0, /^[^:]*\\//) && substr($0, 1, RLENGTH - 1) in pending { next }
  { print }
' "$pending" "$report")
if [ -n "$found" ]; then
  printf '%s\\n' "$found" "$label: each line above is dead code in packages/envoy, or a file there that does not compile" >&2
fi
if [ "$status" != 0 ]; then
  echo "$label: the tool failed with exit status $status" >&2
fi
[ -z "$found" ] && [ "$status" = 0 ]
"""

def _memory_5000(_os, _inputs_size):
    return {"cpu": 1, "memory": 5000}

def _memory_7000(_os, _inputs_size):
    return {"cpu": 1, "memory": 7000}

_MEMORY = {5000: _memory_5000, 7000: _memory_7000}

def _dead_code_report_impl(ctx):
    for file in ctx.files.srcs:
        if not file.is_source:
            fail("%s: %s is built by another target, and the action copies source files by their paths from the root" % (ctx.label, file.short_path))
    sources = ctx.actions.declare_file(ctx.label.name + ".sources")
    ctx.actions.write(sources, "".join([file.path + "\n" for file in ctx.files.srcs]))
    pending = ctx.actions.declare_file(ctx.label.name + ".pending")
    ctx.actions.write(pending, "".join([directory + "\n" for directory in ctx.attr.pending]))
    report = ctx.actions.declare_file(ctx.label.name + ".txt")
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    ctx.actions.run_shell(
        command = _RUN,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.executable.tool.path,
            sources.path,
            pending.path,
            report.path,
            "//%s:%s" % (ctx.label.package, ctx.label.name),
            ctx.executable._seedcache.path,
            ctx.file.seed.path if ctx.file.seed else "",
        ] + ctx.attr.flags,
        inputs = depset(
            [sources, pending, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + ctx.files.srcs + ctx.files.seed,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.executable.tool, ctx.executable._seedcache],
        outputs = [report],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        resource_set = _MEMORY[ctx.attr.memory],
        mnemonic = "DeadCode",
        progress_message = "Looking for dead code for %{label}",
    )
    return [DefaultInfo(files = depset([report]))]

dead_code_report = rule(
    implementation = _dead_code_report_impl,
    attrs = {
        "flags": attr.string_list(mandatory = True, doc = "The tool's arguments. A path in them is from packages/envoy."),
        "memory": attr.int(
            mandatory = True,
            values = _MEMORY.keys(),
            doc = "The MB reserved from Bazel's local resources: more than the run holds at its peak on 4 CPUs.",
        ),
        "pending": attr.string_list(doc = "The directories, from packages/envoy, whose own findings fail nothing. A subdirectory needs a line of its own."),
        "seed": attr.label(allow_single_file = True, doc = "A go_module_seed built with -trimpath, for a tool that reads compiled packages."),
        "srcs": attr.label_list(
            allow_files = True,
            mandatory = True,
            doc = "Every file the run reads, each a source file, copied under its path from the root.",
        ),
        "tool": attr.label(allow_files = True, cfg = "exec", executable = True, mandatory = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_seedcache": attr.label(default = "//bazel/go/internal/seedcache", executable = True, cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "The report of a tool that names dead code, over sources of packages/envoy. Its build fails on a finding outside pending.",
)
