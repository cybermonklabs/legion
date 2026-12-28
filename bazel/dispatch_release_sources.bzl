"""One repository for each pinned Dispatch release, whose :release target fetches its offline build inputs."""

load(":dispatch_pins.bzl", "parse_pins", "read_dispatch_pins")
load(":dispatch_release_archives.bzl", "DISPATCH_CI_ARCHIVE_FLOOR", "DISPATCH_CI_ARCHIVE_ROOT", "DISPATCH_CI_ARCHIVES")

def _dispatch_release_impl(rctx):
    rctx.file("BUILD.bazel", rctx.attr.build, executable = False)
    return rctx.repo_metadata(reproducible = True)

_dispatch_release = repository_rule(
    implementation = _dispatch_release_impl,
    attrs = {"build": attr.string(mandatory = True)},
    doc = """A release's :release target, whose build action does the download.

Bazel hashes every file of an external repository that an action reads, so files fetched here
are on the disk even where the remote cache holds all that is built from them. A repository rule's
download also ends at Bazel's limit of 600 s for one command.""",
)

def _release_target(rule, **attributes):
    return """load("@@//packages/envoy/scripts:defs.bzl", "{rule}")

{rule}(
    name = "release",
{attributes}    visibility = ["//visibility:public"],
)
""".format(
        attributes = "".join(["    %s = %r,\n" % attribute for attribute in attributes.items()]),
        rule = rule,
    )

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
            build = _release_target(
                "dispatch_release_fetch",
                commit = source.commit,
                sha256 = sha256,
                url = DISPATCH_CI_ARCHIVE_ROOT + filename,
            )
        else:
            build = _release_target(
                "dispatch_release_source",
                commit = source.commit,
                floor = pins["FLOOR_COMMIT"],
                include_pi_shared = source.include_pi_shared,
                proxy = "@dispatch_release_go_modules//:goproxy" if source.locked else None,
                remote = "https://github.com/cybermonklabs/legion.git",
            )
        _dispatch_release(name = source.name, build = build)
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
