"""Fetch each pinned Dispatch release and its offline build inputs as a Bazel repository."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load(":dispatch_pins.bzl", "read_dispatch_pins")

_FETCH = """
set -euo pipefail
umask 022
bun=$(readlink -f "$1")
remote=$2
commit=$3
floor=$4
install_tar=$5
finalizer=$6
include_pi_shared=$7
out=$PWD
work=${11}
rm -rf -- "$work"
mkdir -p -- "$work"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/src"
for name in bun bunx node; do ln -s "$bun" "$work/bin/$name"; done
export PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" DO_NOT_TRACK=1 NO_COLOR=1
export GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0

# Fetch the tree by its immutable commit, and check ancestry in a separate history-only clone.
# Fetching history into the shallow repository can break Git's repack of its partial clone.
git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$remote" "$commit"
git init -q --bare "$work/history"
git -C "$work/history" fetch -q --filter=tree:0 "$remote" refs/heads/main:refs/heads/main
git -C "$work/history" merge-base --is-ancestor "$commit" refs/heads/main ||
  { echo "dispatch_release_source: $commit is no commit of main at $remote; a pin names a release of main" >&2; exit 1; }
git -C "$work/history" merge-base --is-ancestor "$floor" "$commit" ||
  { echo "dispatch_release_source: $commit is older than the floor release's commit $floor (FLOOR_COMMIT of dispatch-build-pins.txt), the oldest build a two-build test may run beside this tree" >&2; exit 1; }
git -C "$work/repo" archive --format=tar "$commit" > "$out/source.tar"
tar -xf "$out/source.tar" -C "$work/src"

filters=(--filter '!./packages/pi-envoy' --filter '!./packages/pi-legion')
if [[ $include_pi_shared != True ]]; then filters+=(--filter '!./packages/pi-shared'); fi
filters+=(--filter '!./packages/claude-envoy' --filter '!./docs/site')
(cd "$work/src" && BUN_INSTALL_CACHE_DIR="$work/bun-cache" bun install --frozen-lockfile --ignore-scripts "${filters[@]}" >&2)
bash "$install_tar" "$bun" "$finalizer" "$work/src" "$out/node_modules.tar"
"""

_GO_MODULES_FETCH = """
set -euo pipefail
umask 022
go=$(readlink -f "$1")
pinned=$2
downloader=$3
remote=$4
work=$5
shift 5
out=$PWD
chmod -R u+w -- "$work" 2>/dev/null || true
rm -rf -- "$work"
mkdir -p "$work/home" "$work/tmp" "$work/trees"
trap 'chmod -R u+w -- "$work" 2>/dev/null; rm -rf -- "$work"' EXIT
export HOME="$work/home" TMPDIR="$work/tmp" GIT_CONFIG_NOSYSTEM=1 GIT_ATTR_NOSYSTEM=1 GIT_TERMINAL_PROMPT=0

git init -q --bare "$work/repo"
git -C "$work/repo" fetch -q --depth=1 "$remote" "$@"
for commit in "$@"; do
  git -C "$work/repo" ls-tree -r --name-only "$commit" |
    awk '$0 ~ "(^|/)go[.](mod|sum|work|work[.]sum)$" && $0 !~ "(^|/)node_modules/"' > "$work/files"
  while IFS= read -r path; do
    mkdir -p "$work/trees/$commit/$(dirname -- "$path")"
    git -C "$work/repo" cat-file blob "$commit:$path" > "$work/trees/$commit/$path"
  done < "$work/files"
done
bash "$downloader" "$go" "$pinned" "$work/trees" "$out/goproxy" dispatch_release_go_modules releases
"""

_BUILD = """load("@@//packages/envoy/scripts:defs.bzl", "dispatch_release_inputs")

exports_files(["source.tar", "node_modules.tar"])

dispatch_release_inputs(
    name = "release",
    archive = "source.tar",
    commit = {commit},
    install = "node_modules.tar",
    proxy = ["@dispatch_release_go_modules//:goproxy"],
    visibility = ["//visibility:public"],
)
"""

_GO_MODULES_BUILD = """filegroup(
    name = "goproxy",
    srcs = glob(["goproxy/**"], allow_empty = False),
    visibility = ["//visibility:public"],
)
"""

def _is_commit(value):
    return len(value) == 40 and all([char in "0123456789abcdef" for char in value.elems()])

def _dispatch_release_source_impl(rctx):
    for field in ["commit", "floor"]:
        value = getattr(rctx.attr, field)
        if not _is_commit(value):
            fail("%s: %s must be a full sha of 40 lower-case hex, not %r" % (rctx.name, field, value))

    bun = rctx.path(rctx.attr._bun)
    install_tar = rctx.path(rctx.attr._install_tar)
    finalizer = rctx.path(rctx.attr._cyclic_bin_finalizer)
    for path in [bun, install_tar, finalizer, "/bin/bash", "/usr/bin/git", "/usr/bin/tar"]:
        rctx.watch(path)

    rctx.report_progress("Fetching Dispatch release " + rctx.attr.commit)
    result = rctx.execute([
        "/usr/bin/env",
        "-i",
        "PATH=/usr/bin:/bin",
        "LC_ALL=C",
        "/bin/bash",
        "-c",
        _FETCH,
        "dispatch_release_source",
        bun,
        rctx.attr.remote,
        rctx.attr.commit,
        rctx.attr.floor,
        install_tar,
        finalizer,
        str(rctx.attr.include_pi_shared),
        rctx.path("_fetch"),
    ])
    if result.return_code != 0:
        fail("%s: fetching Dispatch at %s failed:\n%s%s" % (rctx.name, rctx.attr.commit, result.stdout, result.stderr))

    rctx.delete("_fetch")
    rctx.file("BUILD.bazel", _BUILD.format(commit = repr(rctx.attr.commit)), executable = False)

    # The archive is by commit, and the frozen install tar normalizes order, ownership and times.
    # The Go modules are dispatch_release_go_modules's, one tree for every pinned release. No output
    # links to the checkout, the SDK, or the temporary directory.
    return rctx.repo_metadata(reproducible = True)

_dispatch_release_source = repository_rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "floor": attr.string(mandatory = True),
        "include_pi_shared": attr.bool(),
        "remote": attr.string(mandatory = True),
        "_bun": attr.label(default = Label("@bun//:bun")),
        "_cyclic_bin_finalizer": attr.label(default = Label("//bazel/bun:finalize-cyclic-bins.mjs")),
        "_install_tar": attr.label(default = Label("//packages/envoy/scripts:release-install-tar.sh")),
    },
)

def _dispatch_release_go_modules_impl(rctx):
    for commit in rctx.attr.commits:
        if not _is_commit(commit):
            fail("%s: each commit must be a full sha of 40 lower-case hex, not %r" % (rctx.name, commit))

    go = rctx.path(rctx.attr._go)
    pinned = rctx.path(rctx.attr._pinned)
    downloader = rctx.path(rctx.attr._downloader)
    for path in [go, pinned, downloader, "/bin/bash", "/usr/bin/git"]:
        rctx.watch(path)

    rctx.report_progress("Downloading the Go modules of %d Dispatch releases" % len(rctx.attr.commits))
    result = rctx.execute([
        "/usr/bin/env",
        "-i",
        "PATH=/usr/bin:/bin",
        "LC_ALL=C",
        "/bin/bash",
        "-c",
        _GO_MODULES_FETCH,
        "dispatch_release_go_modules",
        go,
        pinned,
        downloader,
        rctx.attr.remote,
        rctx.path("_fetch"),
    ] + rctx.attr.commits)
    if result.return_code != 0:
        fail("%s: downloading the Go modules of %s failed:\n%s%s" % (rctx.name, ", ".join(rctx.attr.commits), result.stdout, result.stderr))

    rctx.delete("_fetch")
    rctx.file("BUILD.bazel", _GO_MODULES_BUILD, executable = False)
    return rctx.repo_metadata(reproducible = True)

_dispatch_release_go_modules = repository_rule(
    implementation = _dispatch_release_go_modules_impl,
    attrs = {
        "commits": attr.string_list(mandatory = True, allow_empty = False),
        "remote": attr.string(mandatory = True),
        "_downloader": attr.label(default = Label("//bazel/go:module-proxy.sh")),
        "_go": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("bin/go")),
        "_pinned": attr.label(default = Label("//bazel/tools:go-module-pinned.sh")),
    },
    doc = """The Go modules every pinned Dispatch release builds with, as one GOPROXY=file:// tree, :goproxy.

One depth-1 fetch of the release commits reads each one's go.work, go.mod, go.sum and go.work.sum
files, and module-proxy.sh, in releases mode, runs the released-mode download of each with one
module cache, so each module version is downloaded once. The releases share most versions (the
union is about a sixth of the sum of each release's own), so one download serves every release's
build in place of one download per release.""",
)

def _dispatch_release_sources_impl(mctx):
    pins = read_dispatch_pins(mctx, Label("//packages/envoy/scripts:dispatch-build-pins.txt"))
    remote = "https://github.com/cybermonklabs/legion.git"
    commits = {}
    for module in mctx.modules:
        if not module.is_root:
            continue
        for release in module.tags.release:
            if bool(release.pin) == bool(release.commit):
                fail("%s: give a dispatch-build-pins.txt key or a full commit, not both" % release.name)
            commit = pins[release.pin] if release.pin else release.commit
            commits[commit] = True
            _dispatch_release_source(
                name = release.name,
                commit = commit,
                floor = pins["FLOOR_COMMIT"],
                include_pi_shared = release.include_pi_shared,
                remote = remote,
            )
    if commits:
        _dispatch_release_go_modules(
            name = "dispatch_release_go_modules",
            commits = sorted(commits.keys()),
            remote = remote,
        )
    return mctx.extension_metadata(reproducible = True)

dispatch_release_sources = module_extension(
    implementation = _dispatch_release_sources_impl,
    tag_classes = {
        "release": tag_class(attrs = {
            "name": attr.string(mandatory = True),
            "commit": attr.string(),
            "include_pi_shared": attr.bool(),
            "pin": attr.string(),
        }),
    },
)
