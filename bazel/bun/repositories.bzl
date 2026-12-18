"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of a project, from `bun install --frozen-lockfile --ignore-scripts`
  over the bun.lock and package.json of the manifest's directory, every workspace manifest it
  lists, each file: tarball a manifest installs, and that directory's patches/ where it has one:
  the whole workspace at the root, or a project of its own, such as the worker image's CodeGraph
  plugin or CLI. After installation, missing bins of resolved dependencies in isolated-store
  dependency cycles are finalized without changing existing links.
bun_cache: the Bun install cache of a project of its own, from the same frozen, script-free
  install over its package.json and bun.lock, for a program that runs `bun install
  --frozen-lockfile` itself: with BUN_INSTALL_CACHE_DIR naming a copy of this cache, that install
  reads no registry, and Bun checks each package against the lock's sha512 integrity.

bun_install and bun_cache run each Bun command through bazel/bun/no-user-config.sh, which starts
it with an empty environment but for HOME, XDG_CONFIG_HOME and XDG_CACHE_HOME, all a directory of
the repository's own, its install cache and the client's proxy settings, so no user's .bunfig.toml,
.npmrc, BUN_OPTIONS or BASH_ENV changes what an install writes; each rule fails by name where Bun
exits 0 and writes nothing.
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

# The variables of the client's that reach a Bun command of these rules: only the proxy settings,
# which decide whether the registry answers, not what an install writes, since Bun checks each
# package against the lock's sha512 integrity.
_PROXY_VARIABLES = ["HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"]

def _bun(rctx, args, home, cache, timeout):
    """Runs the declared Bun with args through bazel/bun/no-user-config.sh, executed directly, whose
    first line starts it with an empty environment: HOME, XDG_CONFIG_HOME and XDG_CACHE_HOME are
    all home, a directory of this repository's own, its install cache is cache, and nothing else of
    the client's environment but the proxy settings reaches the command, so no user's .bunfig.toml,
    .npmrc or BASH_ENV changes what it writes."""
    passed = ["%s=%s" % (name, rctx.getenv(name)) for name in _PROXY_VARIABLES if rctx.getenv(name) != None]
    return rctx.execute(
        [rctx.path(rctx.attr._no_user_config), str(home), "BUN_INSTALL_CACHE_DIR=" + str(cache), "DO_NOT_TRACK=1"] +
        passed + ["--", rctx.path(rctx.attr.bun)] + args,
        timeout = timeout,
        quiet = False,
    )

def _bun_install_impl(rctx):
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
    result = _bun(rctx, ["install", "--frozen-lockfile", "--ignore-scripts"], home, cache, 1800)
    if result.return_code != 0:
        fail("bun install failed:\n" + result.stdout + result.stderr)
    if not rctx.path("node_modules").exists:
        fail("bun install exited 0 and wrote no node_modules:\n" + result.stdout + result.stderr)

    # Only this fresh private install may be finalized; readers and publishers never repair it.
    result = _bun(rctx, [str(rctx.path(rctx.attr._cyclic_bin_finalizer)), str(rctx.path("."))], home, cache, 180)
    if result.return_code != 0:
        fail("bun cyclic-bin finalization failed:\n" + result.stdout + result.stderr)
    rctx.delete(cache)
    rctx.delete(home)

    # The runner (bazel/bun/runner.sh) finds node_modules beside this repository's package.json,
    # and each workspace's own node_modules under the directories this file lists.
    rctx.file("workspaces.txt", "".join([workspace + "\n" for workspace in workspaces]))
    rctx.file("BUILD.bazel", """exports_files(["package.json"], visibility = ["//visibility:public"])
""")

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
        "_no_user_config": attr.label(default = "//bazel/bun:no-user-config.sh", allow_single_file = True),
    },
    doc = "A project's frozen, script-free install, with missing cyclic dependency bins finalized.",
)

def _bun_cache_impl(rctx):
    # The project's two files at this repository's root, its install there with a cache and a HOME
    # of this repository's own (_bun); the install, the files and HOME are deleted after it, and
    # the cache is kept.
    base = rctx.path(rctx.attr.package_json).dirname
    for path in ["bun.lock", "package.json"]:
        _copy(rctx, base, path)
    result = _bun(rctx, ["install", "--frozen-lockfile", "--ignore-scripts"], rctx.path(".home"), rctx.path("cache"), 600)
    if result.return_code != 0:
        fail("bun_cache: bun install failed:\n" + result.stdout + result.stderr)
    if not rctx.path("cache").exists:
        fail("bun_cache: bun install exited 0 and wrote no cache to BUN_INSTALL_CACHE_DIR:\n" + result.stdout + result.stderr)
    for path in ["bun.lock", "package.json", "node_modules", ".home"]:
        rctx.delete(path)

    # Beside each package's <name>@<version>@@@1 directory Bun writes a link <name>/<version>@@@1
    # to it by its absolute path, which differs with Bazel's output base, and which a glob follows
    # into a second copy of every file. Bun finds a package by its directory alone, so the links
    # and the directories they leave empty are deleted.
    for step in [["-type", "l", "-delete"], ["-mindepth", "1", "-type", "d", "-empty", "-delete"]]:
        result = rctx.execute(["find", "cache"] + step)
        if result.return_code != 0:
            fail("bun_cache: cannot delete the cache's links: " + result.stderr)

    # cache/.root is the file whose directory a tool resolves BUN_INSTALL_CACHE_DIR to
    # (bazel/tools/defs.bzl), and :cache every file of the cache, the runfiles that directory holds.
    rctx.file("cache/.root", "The directory of this file is a Bun install cache: BUN_INSTALL_CACHE_DIR.\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

exports_files(["cache/.root"])

filegroup(
    name = "cache",
    srcs = glob(["cache/**"]),
)
""")

bun_cache = repository_rule(
    implementation = _bun_cache_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True, doc = "The Bun binary: @bun//:bun."),
        "package_json": attr.label(allow_single_file = True, mandatory = True, doc = "The project's manifest, beside its bun.lock."),
        "_no_user_config": attr.label(default = "//bazel/bun:no-user-config.sh", allow_single_file = True),
    },
    doc = "The Bun install cache of a project's frozen, script-free install.",
)
