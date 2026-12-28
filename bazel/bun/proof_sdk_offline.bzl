load("//bazel/bun:repositories.bzl", "copy_bun_install_inputs")

_FETCH = """\
set -euo pipefail
bun=$1
script=$2
proxy=$3
zstd=$4
work=$5
out=$6
mkdir -p "$work/bin" "$work/home" "$work/tmp"
ln -s "$bun" "$work/bin/bun"
cd "$work/project"
PATH="$work/bin:$PATH" HOME="$work/home" XDG_CONFIG_HOME="$work/home" XDG_CACHE_HOME="$work/home" \\
  TMPDIR="$work/tmp" DO_NOT_TRACK=1 CI_FAULT_PROXY="$proxy" bash "$script" fetch "$work/result"
tar --sort=name --mtime=@0 --owner=0 --group=0 -C "$work/result" -cf - . | "$zstd" -q -1 --single-thread -c > "$out"
"""

def _proof_sdk_fetch_repository_impl(rctx):
    copy_bun_install_inputs(rctx, rctx.attr._manifest, "work/project/")
    inputs = [rctx.path(label) for label in [rctx.attr._bun, rctx.attr._script, rctx.attr._proxy, rctx.attr._zstd]]
    for src in inputs:
        rctx.watch(src)
    rctx.watch(rctx.path(Label("//bazel/deb:zstd.lock.json")))
    rctx.watch(rctx.path(Label("@zstd//:host-runtime.json")))
    result = rctx.execute(
        ["/bin/bash", "-c", _FETCH, "proof-sdk-fetch"] + inputs + [rctx.path("work"), rctx.path("fetch")],
        environment = {"PATH": "/usr/bin:/bin"},
        timeout = 300,
    )
    if result.return_code:
        fail("offline SDK cache fetch failed:\n" + result.stdout + result.stderr)
    rctx.delete("work")
    rctx.file("BUILD.bazel", 'exports_files(["fetch"])\n')

proof_sdk_fetch_repository = repository_rule(
    implementation = _proof_sdk_fetch_repository_impl,
    attrs = {
        "_bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True),
        "_manifest": attr.label(default = Label("//:package.json"), allow_single_file = True),
        "_proxy": attr.label(default = Label("//bazel/bun:ci-fault-proxy.py"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/bun:proof-sdk-offline.sh"), allow_single_file = True),
        "_zstd": attr.label(default = Label("@zstd//:bin/zstd"), allow_single_file = True),
    },
)
