_RUN_FETCH = """\
set -euo pipefail
status=0
printf 'Offline SDK cache: starting timed work at %ss\\n' "$SECONDS" >&2
timeout --verbose --signal=KILL 300s /bin/bash -c "$1" proof-sdk-offline "${@:2}" || status=$?
printf 'Offline SDK cache: finished timed work at %ss (exit %s)\\n' "$SECONDS" "$status" >&2
if [ "$status" != 0 ]; then
  printf 'offline SDK cache fetch failed (exit %s)\\n' "$status" >&2
  exit "$status"
fi
"""

_FETCH = """\
set -euo pipefail
umask 022
work=$(mktemp -d "${TMPDIR:-/tmp}/proof-sdk-offline.XXXXXX")
cleanup() {
  local fetch_status=$? cleanup_status=0
  printf 'Offline SDK cache: starting scratch cleanup at %ss (fetch exit %s)\\n' "$SECONDS" "$fetch_status" >&2
  if ! rm -rf -- "$work" 2>/dev/null; then
    printf 'Offline SDK cache: retrying scratch cleanup with write permissions at %ss\\n' "$SECONDS" >&2
    chmod -R u+w "$work" 2>/dev/null || true
    rm -rf -- "$work" || cleanup_status=$?
  fi
  printf 'Offline SDK cache: finished scratch cleanup at %ss (cleanup exit %s)\\n' "$SECONDS" "$cleanup_status" >&2
  if [ "$fetch_status" != 0 ]; then
    exit "$fetch_status"
  fi
  exit "$cleanup_status"
}
trap cleanup EXIT
out=$PWD/$1
bun=$PWD/$2
script=$PWD/$3
proxy=$PWD/$4
tar=$PWD/$5
zstd=$PWD/$6
shift 6
printf 'Offline SDK cache: staging install inputs at %ss\\n' "$SECONDS" >&2
mkdir -p "$work/bin" "$work/home" "$work/project" "$work/tmp"
cp --parents -- "$@" "$work/project"
ln -s "$bun" "$work/bin/bun"
cd "$work/project"
printf 'Offline SDK cache: starting fetch at %ss\\n' "$SECONDS" >&2
PATH="$work/bin:$PATH" HOME="$work/home" XDG_CONFIG_HOME="$work/home" XDG_CACHE_HOME="$work/home" \\
  TMPDIR="$work/tmp" DO_NOT_TRACK=1 CI_FAULT_PROXY="$proxy" bash "$script" fetch "$work/result"
printf 'Offline SDK cache: starting archive at %ss\\n' "$SECONDS" >&2
"$tar" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -C "$work/result" -cf - . | "$zstd" -q -1 --single-thread -c > "$out"
printf 'Offline SDK cache: finished archive at %ss (%s bytes)\\n' "$SECONDS" "$(stat -c %s "$out")" >&2
"""

def _proof_sdk_offline_archive_impl(ctx):
    archive = ctx.actions.declare_file(ctx.label.name + ".tar.zst")
    tools = [ctx.file._bun, ctx.file._script, ctx.file._proxy, ctx.file._tar, ctx.file._zstd]
    args = ctx.actions.args()
    args.add_all(ctx.files._install_inputs)
    ctx.actions.run_shell(
        command = _RUN_FETCH,
        arguments = [_FETCH, archive.path] + [tool.path for tool in tools] + [args],
        inputs = depset(
            ctx.files._install_inputs + tools,
            transitive = [
                ctx.attr._tar[DefaultInfo].data_runfiles.files,
                ctx.attr._zstd[DefaultInfo].data_runfiles.files,
            ],
        ),
        outputs = [archive],
        env = {"LC_ALL": "C", "PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "ProofSdkOfflineFetch",
        progress_message = "Fetching the offline proof SDK cache for %{label}",
    )
    return [DefaultInfo(files = depset([archive]), runfiles = ctx.runfiles(files = [archive]))]

proof_sdk_offline_archive = rule(
    implementation = _proof_sdk_offline_archive_impl,
    attrs = {
        "_bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True, cfg = "exec"),
        "_install_inputs": attr.label(default = Label("//:bun_install_inputs")),
        "_proxy": attr.label(default = Label("//bazel/bun:ci-fault-proxy.py"), allow_single_file = True),
        "_script": attr.label(default = Label("//bazel/bun:proof-sdk-offline.sh"), allow_single_file = True),
        "_tar": attr.label(default = Label("@tar//:tar"), allow_single_file = True, cfg = "exec"),
        "_zstd": attr.label(default = Label("@zstd//:zstd"), allow_single_file = True, cfg = "exec"),
    },
)

def _proof_sdk_offline_repository_impl(rctx):
    rctx.file("BUILD.bazel", """\
load("@@//bazel/bun:proof_sdk_offline.bzl", "proof_sdk_offline_archive")

proof_sdk_offline_archive(
    name = "fetch",
    visibility = ["//visibility:public"],
)
""", executable = False)
    return rctx.repo_metadata(reproducible = True)

proof_sdk_offline_repository = repository_rule(
    implementation = _proof_sdk_offline_repository_impl,
    doc = "A repository whose :fetch build action supplies the archive outside the main runfiles tree.",
)
