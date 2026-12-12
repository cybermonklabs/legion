"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of the whole workspace, from `bun install --frozen-lockfile
  --ignore-scripts` over bun.lock, the root package.json, every workspace manifest it lists, each
  file: tarball a manifest installs, and patches/. After installation, missing bins of resolved
  dependencies in isolated-store dependency cycles are finalized without changing existing links.
carry_typescript: the Bun install cache of the TypeScript legion-carry's specifier pass runs
  (tools/moves/internal/tsbridge), from the same install over that directory's own package.json
  and bun.lock. Only the cache is kept: tsbridge's install() runs `bun install --frozen-lockfile`
  in a directory of its own, and with BUN_INSTALL_CACHE_DIR naming a copy of this cache it reads
  no registry. Bun checks each package against the lock's sha512 integrity, which pins the bytes.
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

def _copy(rctx, root, path):
    """Copies a file of the workspace into the repository, byte for byte, and watches it."""
    rctx.file(path, rctx.read(root.get_child(path)), executable = False, legacy_utf8 = False)

def _bun_install_impl(rctx):
    root = rctx.workspace_root
    manifest = json.decode(rctx.read(rctx.attr.package_json))
    inputs = ["bun.lock", "package.json"]
    workspaces = manifest.get("workspaces", [])
    for workspace in workspaces:
        path = workspace + "/package.json"
        inputs.append(path)
        for field in ["dependencies", "devDependencies", "optionalDependencies"]:
            for spec in json.decode(rctx.read(root.get_child(path))).get(field, {}).values():
                if spec.startswith("file:"):
                    inputs.append(_normalize(workspace + "/" + spec[len("file:"):]))
    for path in inputs:
        _copy(rctx, root, path)
    patches = root.get_child("patches")
    rctx.watch_tree(patches)
    for patch in patches.readdir():
        _copy(rctx, root, "patches/" + patch.basename)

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
        "package_json": attr.label(allow_single_file = True, mandatory = True, doc = "The root manifest: //:package.json."),
        "_cyclic_bin_finalizer": attr.label(default = "//bazel/bun:finalize-cyclic-bins.mjs", allow_single_file = True),
    },
    doc = "The frozen, script-free workspace install, with missing cyclic dependency bins finalized.",
)

# The directory of the carry's TypeScript: a project of its own outside the root workspace, with
# its own package.json and bun.lock.
_CARRY_TYPESCRIPT = "tools/moves/internal/tsbridge"

def _carry_typescript_impl(rctx):
    # The install stages the project's two files at their own path in this repository, and its
    # cache and HOME are this repository's too; the staged project and HOME are deleted after it,
    # and the cache is kept.
    root = rctx.workspace_root
    for name in ["package.json", "bun.lock"]:
        _copy(rctx, root, _CARRY_TYPESCRIPT + "/" + name)
    home = rctx.path(".home")
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts"],
        timeout = 600,
        quiet = False,
        working_directory = _CARRY_TYPESCRIPT,
        environment = {
            "BUN_INSTALL_CACHE_DIR": str(rctx.path("cache")),
            "DO_NOT_TRACK": "1",
            "HOME": str(home),
        },
    )
    if result.return_code != 0:
        fail("carry_typescript: bun install failed:\n" + result.stdout + result.stderr)
    rctx.delete(_CARRY_TYPESCRIPT.partition("/")[0])
    rctx.delete(home)

    # Beside each package's <name>@<version>@@@1 directory Bun writes a link <name>/<version>@@@1
    # to it by its absolute path, which differs with Bazel's output base, and which a glob follows
    # into a second copy of every file. Bun finds a package by its directory alone, so the links
    # and the directories they leave empty are deleted.
    for step in [["-type", "l", "-delete"], ["-mindepth", "1", "-type", "d", "-empty", "-delete"]]:
        result = rctx.execute(["find", "cache"] + step)
        if result.return_code != 0:
            fail("carry_typescript: cannot delete the cache's links: " + result.stderr)

    # cache/.root is a file of the cache whose directory bazel/tools/defs.bzl's carry_typescript
    # resolves BUN_INSTALL_CACHE_DIR to; :cache is every file of the cache, the runfiles that
    # directory holds. with-tools.sh copies them into a writable directory of the test's own
    # before the test runs.
    rctx.file("cache/.root", "The directory of this file is a Bun install cache: BUN_INSTALL_CACHE_DIR.\n", executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["cache/.root"])
filegroup(
    name = "cache",
    srcs = glob(["cache/**"]),
)
""")

carry_typescript = repository_rule(
    implementation = _carry_typescript_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True, doc = "The Bun binary: @bun//:bun."),
    },
    doc = "The Bun install cache of tools/moves/internal/tsbridge's frozen, script-free install.",
)
