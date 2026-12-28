"""Fetch each pinned Dispatch release and its offline build inputs as a Bazel repository."""

load("@bazel_tools//tools/build_defs/repo:http.bzl", "http_archive")
load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")
load(":dispatch_inputs.bzl", "DISPATCH_RELEASE_RECIPE_FILES")
load(":dispatch_pins.bzl", "parse_pins", "read_dispatch_pins")
load(":dispatch_release_archives.bzl", "DISPATCH_CI_ARCHIVES", "DISPATCH_CI_ARCHIVE_FLOOR", "DISPATCH_CI_ARCHIVE_ROOT")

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
if [[ $GO_MODULES == own ]]; then
  bash "$downloader" "$go" "$pinned" "$work/src" "$out/goproxy" dispatch_release_source released
fi
"""

_BUILD = """load("@@//packages/envoy/scripts:defs.bzl", "dispatch_release_inputs")

exports_files(["source.tar", "node_modules.tar"])

dispatch_release_inputs(
    name = "release",
    archive = "source.tar",
    commit = {commit},
    install = "node_modules.tar",
    proxy = {proxy},
    visibility = ["//visibility:public"],
)
"""

_LOCKED_PROXY = '["@dispatch_release_go_modules//:goproxy"]'

_OWN_PROXY = 'glob(["goproxy/**"], allow_empty = False)'

_GO_MODULES_BUILD = """filegroup(
    name = "goproxy",
    srcs = glob(["goproxy/**"], allow_empty = False),
    visibility = ["//visibility:public"],
)
"""

_LOCK = "//packages/envoy/scripts:dispatch-release-go-modules.lock"

_LOCK_SCRIPT = "packages/envoy/scripts/dispatch-release-go-modules-lock.sh"

_PROXY_URL = "https://proxy.golang.org/"

def _is_commit(value):
    return len(value) == 40 and all([char in "0123456789abcdef" for char in value.elems()])

def _is_sha256(value):
    return len(value) == 64 and all([char in "0123456789abcdef" for char in value.elems()])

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
        "GO_MODULES=" + ("locked" if rctx.attr.locked else "own"),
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
    proxy = _LOCKED_PROXY if rctx.attr.locked else _OWN_PROXY
    rctx.file("BUILD.bazel", _BUILD.format(commit = repr(rctx.attr.commit), proxy = proxy), executable = False)

    return rctx.repo_metadata(reproducible = True)

_dispatch_release_source = repository_rule(
    implementation = _dispatch_release_source_impl,
    attrs = {
        "commit": attr.string(mandatory = True),
        "floor": attr.string(mandatory = True),
        "include_pi_shared": attr.bool(),
        "locked": attr.bool(doc = "Whether dispatch_release_go_modules holds this commit's Go modules; without it, the repository downloads its own into goproxy/."),
        "remote": attr.string(mandatory = True),
        "_bun": attr.label(default = Label("@bun//:bun")),
        "_go": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("bin/go")),
    },
)

def _unescape(version):
    out = []
    upper = False
    for char in version.elems():
        if upper:
            out.append(char.upper())
            upper = False
        elif char == "!":
            upper = True
        else:
            out.append(char)
    return "".join(out)

def _dispatch_release_go_modules_impl(rctx):
    pending = []
    infos = {}
    for entry in rctx.attr.files:
        sha256, _, path = entry.partition(" ")
        if not _is_sha256(sha256) or not (path.endswith(".zip") or path.endswith(".mod")) or "/@v/" not in path:
            fail("%s: %r is not a lock entry, a sha256 and a .zip or .mod path of a Go module proxy" % (rctx.name, entry))
        pending.append(rctx.download(url = _PROXY_URL + path, output = "goproxy/" + path, sha256 = sha256, block = False))
        stem = path[:-len(".zip")]
        infos[stem + ".info"] = _unescape(stem[stem.rindex("/@v/") + len("/@v/"):])
    rctx.report_progress("Downloading the %d Go module files of the pinned Dispatch releases" % len(pending))
    for download in pending:
        download.wait()
    for info, version in infos.items():
        rctx.file("goproxy/" + info, '{"Version":"%s"}\n' % version, executable = False)
    rctx.file("BUILD.bazel", _GO_MODULES_BUILD, executable = False)
    return rctx.repo_metadata(reproducible = True)

_dispatch_release_go_modules = repository_rule(
    implementation = _dispatch_release_go_modules_impl,
    attrs = {
        "files": attr.string_list(mandatory = True, allow_empty = False, doc = "The lock's file lines: each a sha256 and a path of the proxy tree."),
    },
    doc = """The Go modules of every release commit the lock covers, as one GOPROXY=file:// tree, :goproxy.

Each .zip and .mod file of the lock (dispatch-release-go-modules.lock, which
dispatch-release-go-modules-lock.sh writes from a released-mode download of each commit) is
downloaded from proxy.golang.org by its sha256, so it lands in Bazel's content-addressed
repository cache: a fetch with a warm cache downloads nothing, and a new pin downloads only the
versions no other pin uses. Each .info file is written as {"Version":"<version>"}, as
module-proxy.sh writes it. The build still holds each zip and .mod to the release's own sums.""",
)

def _read_lock(mctx):
    commits = {}
    files = []
    for number, line in enumerate(mctx.read(Label(_LOCK)).splitlines()):
        kind, _, rest = line.partition(" ")
        if number == 0 and kind == "digest":
            continue
        if kind == "commit" and _is_commit(rest):
            commits[rest] = True
        elif kind == "file":
            files.append(rest)
        else:
            fail("%s:%d is %r, not a digest, commit or file line" % (_LOCK, number + 1, line))
    return commits, files

def _check_lock(mctx, regenerate):
    script = mctx.path(Label("//packages/envoy/scripts:dispatch-release-go-modules-lock.sh"))
    mctx.watch(script)
    result = mctx.execute(["/usr/bin/env", "-i", "PATH=/usr/bin:/bin", "LC_ALL=C", "/bin/bash", script, "--check", mctx.path(Label(_LOCK))])
    if result.return_code != 0:
        fail("%s%s%s" % (result.stdout, result.stderr, regenerate))

def release_sources(releases, pins, checked_in, locked, building_archives):
    """Each release's repository attributes, and the release commits the lock must cover.

    The lock covers the checked-in commits, so a TWO_BUILDS_PREVIOUS override needs no new lock:
    an override the lock does not cover downloads its own Go modules.

    Args:
      releases: the release tags, each with name, pin, commit and include_pi_shared.
      pins: the pins the build uses, with TWO_BUILDS_PREVIOUS in place of the previous release.
      checked_in: the pins as dispatch-build-pins.txt holds them.
      locked: the commits the lock covers.
      building_archives: the archive publisher packs each source repository's own goproxy/.

    Returns:
      A list of structs of name, commit, include_pi_shared and locked, and the sorted commits
      the lock must cover.
    """
    sources = []
    covered = {}
    for release in releases:
        commit = _release_commit(release, pins)
        covered[_release_commit(release, checked_in)] = True
        sources.append(struct(
            name = release.name,
            commit = commit,
            include_pi_shared = release.include_pi_shared,
            locked = not building_archives and commit in locked,
        ))
    return sources, sorted(covered.keys())

def _release_inputs(ctx):
    pins = read_dispatch_pins(ctx, Label("//packages/envoy/scripts:dispatch-build-pins.txt"))
    platform = None
    building_archives = ctx.getenv("LEGION_BUILD_DISPATCH_CI_INPUTS", "") == "1"
    if not building_archives and pins["FLOOR_COMMIT"] == DISPATCH_CI_ARCHIVE_FLOOR and ctx.os.name == "linux":
        platform = {
            "aarch64": "linux-arm64",
            "amd64": "linux-amd64",
            "arm64": "linux-arm64",
            "x86_64": "linux-amd64",
        }.get(ctx.os.arch)
    return pins, platform, building_archives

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
    pins, platform, _ = _release_inputs(rctx)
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
    pins, platform, building_archives = _release_inputs(mctx)
    pins_file = Label("//packages/envoy/scripts:dispatch-build-pins.txt")
    checked_in = parse_pins(mctx.read(pins_file), str(pins_file))
    locked, files = _read_lock(mctx)
    releases = [release for module in mctx.modules if module.is_root for release in module.tags.release]
    sources, covered = release_sources(releases, pins, checked_in, locked, building_archives)
    regenerate = "Run bash %s %s and commit the lock." % (_LOCK_SCRIPT, " ".join(covered))
    _check_lock(mctx, regenerate)
    if covered != sorted(locked.keys()):
        fail("%s covers the release commits %s, and the pins and MODULE.bazel name %s. %s" % (
            _LOCK,
            ", ".join(sorted(locked.keys())),
            ", ".join(covered),
            regenerate,
        ))
    # Resolved pins here would change the shared metadata repository's definition on each roll.
    recipes = [json.encode({
        "name": release.name,
        "pin": release.pin,
        "commit": release.commit,
        "include_pi_shared": release.include_pi_shared,
    }) for release in releases]
    _release_recipes(name = "dispatch_release_recipes", releases = recipes)
    for source in sources:
        archive = _matching_archive(source, source.commit, platform)
        if archive:
            sha256 = archive.sha256.get(platform, "")
            if not _is_sha256(sha256):
                fail("%s: archive requires a full SHA-256 for %s" % (source.name, platform))
            filename = "%s-%s-%s-%s.tar.zst" % (source.name, source.commit, platform, archive.variant)
            http_archive(
                name = source.name,
                build_file_content = _BUILD.format(commit = repr(source.commit), proxy = _OWN_PROXY),
                sha256 = sha256,
                type = "tar.zst",
                urls = [DISPATCH_CI_ARCHIVE_ROOT + filename],
            )
            continue
        _dispatch_release_source(
            name = source.name,
            commit = source.commit,
            floor = pins["FLOOR_COMMIT"],
            include_pi_shared = source.include_pi_shared,
            locked = source.locked,
            remote = "https://github.com/cybermonklabs/legion.git",
        )
    _dispatch_release_go_modules(name = "dispatch_release_go_modules", files = files)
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
