"""Fetch each pinned Dispatch release and its offline build inputs as a Bazel repository."""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load(":dispatch_inputs.bzl", "DISPATCH_RELEASE_RECIPE_FILES")
load(":dispatch_pins.bzl", "read_dispatch_pins")
load(":dispatch_release_archives.bzl", "DISPATCH_CI_ARCHIVE_FLOOR", "DISPATCH_CI_ARCHIVE_ROOT", "DISPATCH_CI_ARCHIVES")

_FETCH = """
set -euo pipefail
umask 022
bun=$(readlink -f "$1")
go=$(readlink -f "$2")
pinned=$3
downloader=$4
remote=$5
commit=$6
floor=$7
install_tar=$8
finalizer=$9
include_pi_shared=${10}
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
bash "$downloader" "$go" "$pinned" "$work/src" "$out/goproxy" dispatch_release_source released
"""

_BUILD = """load("@@//packages/envoy/scripts:defs.bzl", "dispatch_release_inputs")

dispatch_release_inputs(
    name = "release",
    archive = "source.tar",
    commit = {commit},
    install = "node_modules.tar",
    proxy = glob(["goproxy/**"], allow_empty = False),
    visibility = ["//visibility:public"],
)
"""

_ARCHIVE_BUILD = """load("@@//packages/envoy/scripts:defs.bzl", "dispatch_release_fetch")

dispatch_release_fetch(
    name = "release",
    commit = {commit},
    sha256 = {sha256},
    url = {url},
    visibility = ["//visibility:public"],
)
"""

# The two releases that ci's small tests run.
_UNPACKED = ["dispatch_base_release_source", "dispatch_previous_release_source"]

def _is_commit(value):
    return len(value) == 40 and all([char in "0123456789abcdef" for char in value.elems()])

def _dispatch_release_source_impl(rctx):
    for field in ["commit", "floor"]:
        value = getattr(rctx.attr, field)
        if not _is_commit(value):
            fail("%s: %s must be a full sha of 40 lower-case hex, not %r" % (rctx.name, field, value))

    bun = rctx.path(rctx.attr._bun)
    go = rctx.path(rctx.attr._go)
    pinned = rctx.path(DISPATCH_RELEASE_RECIPE_FILES["pinned"])
    downloader = rctx.path(DISPATCH_RELEASE_RECIPE_FILES["downloader"])
    install_tar = rctx.path(DISPATCH_RELEASE_RECIPE_FILES["install_tar"])
    finalizer = rctx.path(DISPATCH_RELEASE_RECIPE_FILES["finalizer"])
    for path in [bun, go, pinned, downloader, install_tar, finalizer, "/bin/bash", "/usr/bin/git", "/usr/bin/tar"]:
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
        go,
        pinned,
        downloader,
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

    # The archive is by commit, the frozen install tar normalizes order, ownership and times,
    # and module-proxy.sh verifies the pinned zips and normalizes proxy metadata. No output links
    # to the checkout, the SDK, or the temporary directory.
    return rctx.repo_metadata(reproducible = True)

_dispatch_release_source = repository_rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "floor": attr.string(mandatory = True),
        "include_pi_shared": attr.bool(),
        "remote": attr.string(mandatory = True),
        "_bun": attr.label(default = Label("@bun//:bun")),
        "_go": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("bin/go")),
    },
)

def _dispatch_release_archive_impl(rctx):
    rctx.file("BUILD.bazel", _ARCHIVE_BUILD.format(
        commit = repr(rctx.attr.commit),
        sha256 = repr(rctx.attr.sha256),
        url = repr(rctx.attr.url),
    ), executable = False)
    return rctx.repo_metadata(reproducible = True)

_dispatch_release_archive = repository_rule(
    implementation = _dispatch_release_archive_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
    doc = """A published archive, which a build action downloads.

Bazel hashes every file of an external repository that an action reads, so an archive fetched here
is on the disk even where the remote cache holds all that is built from it.""",
)

def _release_inputs(ctx):
    pins = read_dispatch_pins(ctx, Label("//packages/envoy/scripts:dispatch-build-pins.txt"))
    platform = None
    if pins["FLOOR_COMMIT"] == DISPATCH_CI_ARCHIVE_FLOOR and ctx.os.name == "linux" and ctx.getenv("LEGION_BUILD_DISPATCH_CI_INPUTS", "") != "1":
        platform = {
            "aarch64": "linux-arm64",
            "amd64": "linux-amd64",
            "arm64": "linux-arm64",
            "x86_64": "linux-amd64",
        }.get(ctx.os.arch)
    return pins, platform

def _release_commit(release, pins):
    if bool(release.pin) == bool(release.commit):
        fail("%s: give a dispatch-build-pins.txt key or a full commit, not both" % release.name)
    return pins[release.pin] if release.pin else release.commit

def _matching_archive(release, commit, platform):
    archive = DISPATCH_CI_ARCHIVES.get(release.name) if platform else None
    variant = "with-pi-shared" if release.include_pi_shared else "without-pi-shared"
    if archive and archive.commit == commit and archive.variant == variant:
        return archive
    return None

def _release_recipes_impl(rctx):
    pins, platform = _release_inputs(rctx)
    uses_source = {}
    for entry in rctx.attr.releases:
        release = struct(**json.decode(entry))
        uses_source[release.name] = _matching_archive(release, _release_commit(release, pins), platform) == None
    rctx.file("BUILD.bazel", "", executable = False)
    rctx.file("recipes.bzl", "USES_SOURCE = %s\n" % repr(uses_source), executable = False)
    return rctx.repo_metadata(reproducible = True)

_release_recipes = repository_rule(
    implementation = _release_recipes_impl,
    attrs = {"releases": attr.string_list()},
)

def _dispatch_release_sources_impl(mctx):
    pins, platform = _release_inputs(mctx)
    floor = pins["FLOOR_COMMIT"]
    recipes = []
    for module in mctx.modules:
        if not module.is_root:
            continue
        for release in module.tags.release:
            commit = _release_commit(release, pins)
            # Resolved pins here would change the shared metadata repository's definition on each roll.
            recipes.append(json.encode({
                "name": release.name,
                "pin": release.pin,
                "commit": release.commit,
                "include_pi_shared": release.include_pi_shared,
            }))
            archive = _matching_archive(release, commit, platform)
            if archive:
                sha256 = archive.sha256.get(platform, "")
                if len(sha256) != 64 or any([char not in "0123456789abcdef" for char in sha256.elems()]):
                    fail("%s: archive requires a full SHA-256 for %s" % (release.name, platform))
                url = DISPATCH_CI_ARCHIVE_ROOT + "%s-%s-%s-%s.tar.zst" % (release.name, commit, platform, archive.variant)
                if release.name not in _UNPACKED:
                    _dispatch_release_archive(name = release.name, commit = commit, sha256 = sha256, url = url)
                    continue
                http_archive(
                    name = release.name,
                    build_file_content = _BUILD.format(commit = repr(commit)),
                    sha256 = sha256,
                    type = "tar.zst",
                    urls = [url],
                )
                continue
            _dispatch_release_source(
                name = release.name,
                commit = commit,
                floor = floor,
                include_pi_shared = release.include_pi_shared,
                remote = "https://github.com/cybermonklabs/legion.git",
            )
    _release_recipes(name = "dispatch_release_recipes", releases = recipes)
    return mctx.extension_metadata(reproducible = True)

dispatch_release_sources = module_extension(
    arch_dependent = True,
    implementation = _dispatch_release_sources_impl,
    os_dependent = True,
    tag_classes = {
        "release": tag_class(attrs = {
            "name": attr.string(mandatory = True),
            "commit": attr.string(),
            "include_pi_shared": attr.bool(),
            "pin": attr.string(),
        }),
    },
)
