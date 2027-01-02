"""One repository for each pinned Dispatch release, whose :release target fetches its offline build inputs."""

load(":dispatch_pins.bzl", "read_dispatch_pins")
load(":dispatch_release_archives.bzl", "DISPATCH_CI_ARCHIVES", "DISPATCH_CI_ARCHIVE_FLOOR", "DISPATCH_CI_ARCHIVE_ROOT")
load(":download_mirror.bzl", "mirror_base", "mirrored_urls")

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
    if release.pin == "PREVIOUS_RELEASE_COMMIT":
        return None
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
    downloads, npm = [
        mirror_base(name, mctx.getenv(name, ""))
        for name in ["LEGION_DOWNLOAD_MIRROR_PREFIX", "LEGION_NPM_MIRROR"]
    ]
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
                filename = "%s-%s-%s-%s.tar.zst" % (release.name, commit, platform, archive.variant)
                _dispatch_release(
                    name = release.name,
                    build = _release_target(
                        "dispatch_release_fetch",
                        commit = commit,
                        sha256 = sha256,
                        urls = mirrored_urls(downloads, DISPATCH_CI_ARCHIVE_ROOT + filename),
                    ),
                )
                continue
            _dispatch_release(
                name = release.name,
                build = _release_target(
                    "dispatch_release_source",
                    commit = commit,
                    floor = pins["ROLLBACK_FLOOR_COMMIT"] if release.pin == "PREVIOUS_RELEASE_COMMIT" else pins["FLOOR_COMMIT"],
                    include_pi_shared = release.include_pi_shared,
                    npm_mirror = npm,
                    remote = "https://github.com/cybermonklabs/legion.git",
                ),
            )
    _release_recipes(name = "dispatch_release_recipes", releases = recipes)
    return mctx.extension_metadata(reproducible = True)

dispatch_release_sources = module_extension(
    arch_dependent = True,
    doc = """The repositories of the pinned Dispatch releases, each with one :release target.

A release whose commit has a published archive fetches it (dispatch_release_fetch), and any other
builds from source (dispatch_release_source). --repo_env=LEGION_DOWNLOAD_MIRROR_PREFIX=http://<host>/
names a mirror that serves https://<path> at http://<host>/<path>: each fetch asks it first, then the
origin. --repo_env=LEGION_NPM_MIRROR=http://<host>/ names an npm registry for the first Bun install
of each source build. Unset or empty, each download reads its origin alone.""",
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
