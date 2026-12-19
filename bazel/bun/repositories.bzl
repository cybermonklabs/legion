"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of a project, from `bun install --frozen-lockfile --ignore-scripts`
  over the bun.lock and package.json of the manifest's directory, every workspace manifest it
  lists, each file: tarball a manifest installs, and that directory's patches/ where it has one:
  the whole workspace at the root, or a project of its own, such as the worker image's CodeGraph
  plugin or CLI. After installation, missing bins of resolved dependencies in isolated-store
  dependency cycles are finalized without changing existing links.
"""

load("//bazel:ci_tools.bzl", "ci_tools_row")

# rctx.os.arch spells a machine as the JVM does; Bun's assets and the rows of
# .github/ci-tools.yaml spell it as Bun does.
_BUN_ARCH = {
    "aarch64": "aarch64",
    "amd64": "x64",
    "arm64": "aarch64",
    "x86_64": "x64",
}

def _bun_toolchain_impl(rctx):
    version = rctx.read(rctx.attr.version_file).strip()
    arch = _BUN_ARCH.get(rctx.os.arch)
    if rctx.os.name != "linux" or not arch:
        fail("bun_toolchain: no Bun row of .github/ci-tools.yaml is for %s on %s" % (rctx.os.name, rctx.os.arch))
    name = "bun-linux-" + arch
    row = ci_tools_row(rctx.read(rctx.attr.ci_tools), name)
    if not row or not row.get("digest") or not row.get("npm_package") or not row.get("npm_member"):
        fail("bun_toolchain: .github/ci-tools.yaml has no row %s with a digest, an npm_package and an npm_member" % name)
    if row.get("version") != version:
        fail("bun_toolchain: the row %s of .github/ci-tools.yaml is Bun %s, and .bun-version pins %s" % (name, row.get("version"), version))
    digest = row["digest"]

    # The binary is kept in the repository cache under its own digest, so a fetch whose cache
    # holds it downloads nothing: a download with a sha256 reads the cache before any URL.
    cached = rctx.download(
        url = "file:///nonexistent/bun-%s" % digest,
        output = "bun",
        sha256 = digest,
        executable = True,
        allow_fail = True,
    )
    if cached.success:
        rctx.file("BUILD.bazel", _TOOLCHAIN_BUILD)
        return

    # The two sources of the row, in its order: the GitHub release zip, then the npm package that
    # holds the same binary. Each is held to the one digest, and bytes of another digest are
    # refused by the source that served them, never taken from the next.
    package = row["npm_package"]
    sources = [
        struct(
            url = "https://github.com/oven-sh/bun/releases/download/bun-v%s/%s.zip" % (version, name),
            member = name + "/bun",
        ),
        struct(
            url = "https://registry.npmjs.org/%s/-/%s-%s.tgz" % (package, package.split("/")[-1], version),
            member = row["npm_member"],
        ),
    ]
    failures = []
    for source in sources:
        fetched = rctx.download_and_extract(url = source.url, output = "archive", allow_fail = True)
        if not fetched.success:
            failures.append(source.url)
            rctx.delete("archive")
            continue
        held = rctx.download(
            url = "file://%s" % rctx.path("archive/" + source.member),
            output = "bun",
            sha256 = digest,
            executable = True,
            allow_fail = True,
        )
        rctx.delete("archive")
        if not held.success:
            fail("bun_toolchain: %s holds no %s whose sha256 is %s, the digest of the row %s of .github/ci-tools.yaml" % (source.url, source.member, digest, name))
        rctx.file("BUILD.bazel", _TOOLCHAIN_BUILD)
        return
    fail("bun_toolchain: neither source of the row %s could be downloaded: %s" % (name, ", ".join(failures)))

_TOOLCHAIN_BUILD = """exports_files(["bun"], visibility = ["//visibility:public"])
"""

bun_toolchain = repository_rule(
    implementation = _bun_toolchain_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose bun rows hold the binary's digest."),
        "version_file": attr.label(allow_single_file = True, mandatory = True, doc = "The file that pins the Bun version: //:.bun-version."),
    },
    doc = "The Bun binary for the host, at .bun-version's release and its .github/ci-tools.yaml digest.",
)

def _copy(rctx, base, path):
    """Copies a file under base into the repository, byte for byte, and watches it."""
    rctx.file(path, rctx.read(base.get_child(path)), executable = False, legacy_utf8 = False)

def _bun_install_impl(rctx):
    # Bun installs the optional dependencies of its own OS and CPU, so the host's Bun binary, a
    # different file on each platform, is an input of the install: watched, an entry of the repo
    # contents cache made on one platform is never served on another.
    rctx.watch(rctx.attr.bun)
    # The finalizer it runs is an input too, and Bazel watches no file rctx.path only resolves.
    rctx.watch(rctx.attr._cyclic_bin_finalizer)
    # The manifest's own directory: the workspace's root, or a project of its own below it.
    base = rctx.path(rctx.attr.package_json).dirname
    manifest = json.decode(rctx.read(rctx.attr.package_json))
    inputs = ["bun.lock", "package.json"]
    workspaces = manifest.get("workspaces", [])
    for workspace in workspaces:
        path = workspace + "/package.json"
        inputs.append(path)
        for field in ["dependencies", "devDependencies", "optionalDependencies"]:
            for spec in json.decode(rctx.read(base.get_child(path))).get(field, {}).values():
                if spec.startswith("file:"):
                    inputs.append(_normalize(workspace + "/" + spec[len("file:"):]))
    for path in inputs:
        _copy(rctx, base, path)
    # A project without patches/ names none in its package.json, which is watched: adding one
    # changes that file, and the install runs again.
    patches = base.get_child("patches")
    if patches.exists:
        rctx.watch_tree(patches)
        for patch in patches.readdir():
            _copy(rctx, base, "patches/" + patch.basename)

    # Bun's install cache lives in this repository's own directory and goes with the install:
    # no path outside Bazel holds a byte of it.
    cache = rctx.path(".bun-cache")
    home = rctx.path(".home")
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts"],
        timeout = 1800,
        quiet = False,
        environment = {
            "BUN_INSTALL_CACHE_DIR": str(cache),
            "DO_NOT_TRACK": "1",
            "HOME": str(home),
        },
    )
    if result.return_code != 0:
        fail("bun install failed:\n" + result.stdout + result.stderr)

    # Only this fresh private install may be finalized; readers and publishers never repair it.
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), rctx.path(rctx.attr._cyclic_bin_finalizer), str(rctx.path("."))],
        timeout = 180,
        quiet = False,
        environment = {
            "BUN_INSTALL_CACHE_DIR": str(cache),
            "DO_NOT_TRACK": "1",
            "HOME": str(home),
        },
    )
    if result.return_code != 0:
        fail("bun cyclic-bin finalization failed:\n" + result.stdout + result.stderr)
    rctx.delete(cache)
    rctx.delete(home)

    # The runner (bazel/bun/runner.sh) finds node_modules beside this repository's package.json,
    # and each workspace's own node_modules under the directories this file lists.
    rctx.file("workspaces.txt", "".join([workspace + "\n" for workspace in workspaces]))

    # :install declares every byte of the install a test reads: each file of the node_modules
    # trees, and each link in them as a link of the same relative target (bun_install_files), so
    # the hermetic sandbox, which shows a test its declared inputs alone, holds the install's own
    # layout. Bun's isolated store links each package's dependencies to their entries in
    # node_modules/.bun, so a link must stay a link: copied, the store would repeat every
    # dependency closure under each dependent.
    members = ["node_modules"] + [
        workspace + "/node_modules"
        for workspace in workspaces
        if rctx.path(workspace + "/node_modules").exists
    ]
    # Each entry is three NUL-ended fields (kind, path, link target): a package's author names its
    # files, and a name may hold a tab or a newline, never a NUL.
    listing = rctx.execute(
        ["find"] + members + ["(", "-type", "f", "-o", "-type", "l", ")", "-printf", "%y\\0%p\\0%l\\0"],
        timeout = 300,
        quiet = True,
    )
    if listing.return_code != 0:
        fail("bun install: cannot list the install's files and links:\n" + listing.stderr)
    fields = listing.stdout.split("\0")
    if len(fields) % 3 != 1 or fields[-1] != "":
        fail("bun install: the listing of the install's files and links is not whole NUL-ended entries")
    files, links = [], {}
    for i in range(0, len(fields) - 1, 3):
        kind, path, target = fields[i], fields[i + 1], fields[i + 2]
        if kind == "f":
            files.append(path)
        elif target.startswith("/"):
            fail("bun install: %s links to the absolute path %s, which no sandbox holds" % (path, target))
        else:
            links[path] = target
    files = sorted(files)
    rctx.file("BUILD.bazel", _INSTALL_BUILD.format(
        install_bzl = repr(str(Label("//bazel/bun:install.bzl"))),
        files = "".join(["        %s,\n" % repr(path) for path in files]),
        links = "".join(["        %s: %s,\n" % (repr(path), repr(target)) for path, target in sorted(links.items())]),
    ))

    # --frozen-lockfile checks every package against bun.lock's integrity and --ignore-scripts runs
    # no lifecycle script, so the install is a function of its watched inputs: the repo contents
    # cache may keep it, and a fresh output base, such as a CI leg's or the outage run's, reads it
    # from there instead of the npm registry.
    return rctx.repo_metadata(reproducible = True)

_INSTALL_BUILD = """load({install_bzl}, "bun_install_files")

exports_files(["package.json"], visibility = ["//visibility:public"])

bun_install_files(
    name = "install",
    srcs = [
        "package.json",
        "workspaces.txt",
{files}    ],
    links = {{
{links}    }},
    visibility = ["//visibility:public"],
)
"""

def _normalize(path):
    parts = []
    for part in path.split("/"):
        if part == "..":
            parts.pop()
        elif part and part != ".":
            parts.append(part)
    return "/".join(parts)

bun_install = repository_rule(
    implementation = _bun_install_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True, doc = "The Bun binary: @bun//:bun."),
        "package_json": attr.label(allow_single_file = True, mandatory = True, doc = "The project's manifest: //:package.json for the workspace."),
        "_cyclic_bin_finalizer": attr.label(default = "//bazel/bun:finalize-cyclic-bins.mjs", allow_single_file = True),
    },
    doc = "A project's frozen, script-free install, with missing cyclic dependency bins finalized.",
)
