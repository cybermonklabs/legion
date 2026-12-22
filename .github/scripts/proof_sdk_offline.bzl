"""proof_sdk_fetch: the network half of //.github/scripts:proof_sdk_offline, as a build action.

The action runs `proof-sdk-offline.sh fetch` (that script's header says what it proves) in a copy
of the install's inputs, //:bun_install_inputs: the two community skill packages seeded from
GitHub, then the cold frozen install behind the fault proxy, which refuses the proof SDK's old
GitHub route. Its output is one directory: cache/, the Bun cache that install filled, and
proxy.log, the install's exit and the proxy's log. The test reads that verdict and installs again
from the cache in the sandbox, with no network.

The output is an action's, not a repository rule's, so a leg whose install inputs match an earlier
run's reads it from the remote cache, and only where the test runs; a repository would install the
whole workspace again in every leg that analyzes the test. Its key is the install inputs, the
script, the proxy and the pinned Bun. Every registry package in the cache is the version and
sha512 bun.lock pins, which Bun checks as it downloads. The two skill packages are each the commit
its pi-legion tag resolves to when the action runs, which the key does not hold; the frozen install
uses one only where it is the commit bun.lock pins, and Bun keeps it under that commit's name, so
where a tag has moved upstream the install asks GitHub for bun.lock's commit, the proxy refuses it,
and that refusal is the cached verdict until an input changes. Two runs of the action with the same
inputs write byte-identical trees (the PR that added it measured this). The action reads the
package registry and the skills' GitHub repositories (requires-network), with the host's shell,
coreutils, python3, curl and certificate roots, which its key does not hold either.

proof_sdk_fetch_repository: a repository whose one target, :fetch, is that action's output. It
sits in a repository of its own so that its runfiles are outside the main repository's, which
bazel/sh/harness.sh copies whole into the test's own tree (as go_module_proxy_repository does).
"""

_SCRIPT = """\
set -euo pipefail
script=$PWD/$1
proxy=$PWD/$2
bun=$PWD/$3
out=$PWD/$4
shift 4
work=$(mktemp -d "${TMPDIR:-/tmp}/proof-sdk-fetch.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
for pair in "$@"; do
  dest=$work/workspace/${pair#*=}
  mkdir -p "${dest%/*}"
  cp "${pair%%=*}" "$dest"
done
mkdir -p "$work/bin" "$work/home" "$work/tmp"
ln -s "$bun" "$work/bin/bun"
cd "$work/workspace"
# HOME and both XDG directories are the action's own, so no user's .bunfig.toml or Bun cache
# reaches the install.
PATH="$work/bin:$PATH" HOME="$work/home" XDG_CONFIG_HOME="$work/home" XDG_CACHE_HOME="$work/home" \\
  TMPDIR="$work/tmp" DO_NOT_TRACK=1 CI_FAULT_PROXY="$proxy" bash "$script" fetch "$out"
"""

def _proof_sdk_fetch_impl(ctx):
    out = ctx.actions.declare_directory(ctx.label.name)
    args = ctx.actions.args()
    args.add(ctx.file._script)
    args.add(ctx.file._proxy)
    args.add(ctx.file._bun)
    args.add(out.path)
    for src in ctx.files._inputs:
        args.add("%s=%s" % (src.path, src.short_path))
    ctx.actions.run_shell(
        command = _SCRIPT,
        arguments = [args],
        inputs = ctx.files._inputs + [ctx.file._script, ctx.file._proxy, ctx.file._bun],
        outputs = [out],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"requires-network": "1"},
        mnemonic = "ProofSdkFetch",
        progress_message = "Installing the workspace behind the fault proxy for %{label}",
    )
    return [DefaultInfo(files = depset([out]), runfiles = ctx.runfiles([out]))]

proof_sdk_fetch = rule(
    implementation = _proof_sdk_fetch_impl,
    attrs = {
        "_bun": attr.label(default = Label("@bun//:bun"), allow_single_file = True, cfg = "exec", doc = "The Bun .bun-version pins."),
        "_inputs": attr.label(default = Label("//:bun_install_inputs"), doc = "What decides the install: the lock, the manifests, the file: tarballs, the patches and the Bun version."),
        "_proxy": attr.label(default = Label("//.github/scripts:ci-fault-proxy.py"), allow_single_file = True),
        "_script": attr.label(default = Label("//.github/scripts:proof-sdk-offline.sh"), allow_single_file = True),
    },
    doc = "The cold frozen install behind the fault proxy: its Bun cache and the proxy's log, in one directory.",
)

def _proof_sdk_fetch_repository_impl(rctx):
    rctx.file("BUILD.bazel", """load("@@//.github/scripts:proof_sdk_offline.bzl", "proof_sdk_fetch")

proof_sdk_fetch(
    name = "fetch",
    visibility = ["//visibility:public"],
)
""")

proof_sdk_fetch_repository = repository_rule(
    implementation = _proof_sdk_fetch_repository_impl,
    doc = "A repository whose target :fetch is the proof_sdk_fetch of the main repository's install.",
)
