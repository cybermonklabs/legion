load("//bazel/bun:repositories.bzl", "copy_bun_install_inputs")

_FETCH = """\
set -euo pipefail
bun=$1
script=$2
proxy=$3
work=$4
out=$5
diagnostics=$6
{ mkdir -p "$diagnostics"; } 2>/dev/null || true
phase() {
  { printf '%s %s %s %s\\n' "${EPOCHREALTIME:-$SECONDS}" "$1" "$2" "${3:-}" >>"$diagnostics/phases"; } 2>/dev/null || true
}
mkdir -p "$work/bin" "$work/home" "$work/tmp"
ln -s "$bun" "$work/bin/bun"
cd "$work/project"
phase enter helper
status=0
PATH="$work/bin:$PATH" HOME="$work/home" XDG_CONFIG_HOME="$work/home" XDG_CACHE_HOME="$work/home" \\
  TMPDIR="$work/tmp" DO_NOT_TRACK=1 CI_FAULT_PROXY="$proxy" bash "$script" fetch "$work/result" "$diagnostics" || status=$?
phase exit helper "$status"
[ "$status" = 0 ] || exit "$status"
phase enter final-tar
tar --sort=name --mtime=@0 --owner=0 --group=0 -C "$work/result" -cf "$out" . || status=$?
phase exit final-tar "$status"
exit "$status"
"""

def _proof_sdk_fetch_repository_impl(rctx):
    copy_bun_install_inputs(rctx, rctx.attr._manifest, "work/project/")
    inputs = [rctx.path(label) for label in [rctx.attr._bun, rctx.attr._script, rctx.attr._proxy]]
    observer = rctx.path(rctx.attr._diagnostics)
    rule = rctx.path(rctx.attr._rule)
    for src in inputs + [observer, rule]:
        rctx.watch(src)
    diagnostics = rctx.path("work/diagnostics")
    identity = rctx.execute(
        ["/usr/bin/env", "python3", "-I", "-S", observer, "identify", rctx.path("work/project"), diagnostics] + [
            "--tool",
            "bun",
            inputs[0],
            "--tool",
            "helper",
            inputs[1],
            "--tool",
            "proxy",
            inputs[2],
            "--tool",
            "rule",
            rule,
            "--tool",
            "diagnostics",
            observer,
        ],
        environment = {"PATH": "/usr/bin:/bin"},
        timeout = 2,
        quiet = True,
    )
    result = rctx.execute(
        ["/bin/bash", "-c", _FETCH, "proof-sdk-fetch"] + inputs + [rctx.path("work"), rctx.path("fetch"), diagnostics],
        environment = {"PATH": "/usr/bin:/bin"},
        timeout = 300,
    )
    if result.return_code:
        collected = rctx.execute(
            ["/usr/bin/env", "python3", "-I", "-S", observer, "collect", diagnostics],
            environment = {"PATH": "/usr/bin:/bin"},
            timeout = 1,
            quiet = True,
        )
        diagnostic_text = collected.stdout if collected.return_code == 0 else "SDK diagnostics incomplete collector-failed-or-timed-out\n"
        if identity.return_code:
            diagnostic_text = "SDK diagnostics incomplete identity-command-failed-or-timed-out\n" + diagnostic_text
        fail("offline SDK cache fetch failed:\n" + result.stdout + result.stderr + "\n" + diagnostic_text)
    rctx.delete("work")
    rctx.file("BUILD.bazel", 'exports_files(["fetch"])\n')

proof_sdk_fetch_repository = repository_rule(
    implementation = _proof_sdk_fetch_repository_impl,
    attrs = {
        "_bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True),
        "_diagnostics": attr.label(default = Label("//bazel/bun:proof_sdk_diagnostics.py"), allow_single_file = True),
        "_manifest": attr.label(default = Label("//:package.json"), allow_single_file = True),
        "_proxy": attr.label(default = Label("//bazel/bun:ci-fault-proxy.py"), allow_single_file = True),
        "_rule": attr.label(default = Label("//bazel/bun:proof_sdk_offline.bzl"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/bun:proof-sdk-offline.sh"), allow_single_file = True),
    },
)
