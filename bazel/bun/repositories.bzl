"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of a project, from `bun install --frozen-lockfile --ignore-scripts`
  over the bun.lock and package.json of the manifest's directory, every workspace manifest it
  lists, each file: tarball a manifest installs, and that directory's patches/ where it has one:
  the whole workspace at the root, or a project of its own, such as the worker image's CodeGraph
  plugin or CLI. After installation, missing bins of resolved dependencies in isolated-store
  dependency cycles are finalized without changing existing links.
bun_cache: the download cache of a frozen Bun install, for tests that run a fresh install offline.
"""

load("//bazel:ci_tools.bzl", "ci_tools_row")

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

    cached = rctx.download(
        url = "file:///nonexistent/bun-%s" % digest,
        output = "bun",
        sha256 = digest,
        executable = True,
        allow_fail = True,
    )
    if cached.success:
        _export_bun(rctx)
        return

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
        _export_bun(rctx)
        return
    fail("bun_toolchain: neither source of the row %s could be downloaded: %s" % (name, ", ".join(failures)))

def _export_bun(rctx):
    rctx.symlink("bun", "bunx")
    rctx.file("BUILD.bazel", _TOOLCHAIN_BUILD)

_TOOLCHAIN_BUILD = """exports_files(["bun", "bunx"], visibility = ["//visibility:public"])
"""

bun_toolchain = repository_rule(
    implementation = _bun_toolchain_impl,
    attrs = {
        "ci_tools": attr.label(allow_single_file = True, mandatory = True, doc = "The tool manifest whose bun rows hold the binary's digest."),
        "version_file": attr.label(allow_single_file = True, mandatory = True, doc = "The file that pins the Bun version: //:.bun-version."),
    },
    doc = "The Bun binary for the host, at .bun-version's release and its .github/ci-tools.yaml digest.",
)

def _copy(rctx, base, path, prefix):
    rctx.file(prefix + path, rctx.read(base.get_child(path)), executable = False, legacy_utf8 = False)

def copy_bun_install_inputs(rctx, package_json, prefix = ""):
    """Copy the install's manifests, lockfile, file dependencies and patches."""
    base = rctx.path(package_json).dirname
    manifest = json.decode(rctx.read(package_json))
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
        _copy(rctx, base, path, prefix)
    patches = base.get_child("patches")
    if patches.exists:
        rctx.watch_tree(patches)
        for patch in patches.readdir():
            _copy(rctx, base, "patches/" + patch.basename, prefix)
    return workspaces

def _bun_install_impl(rctx):
    workspaces = copy_bun_install_inputs(rctx, rctx.attr.package_json)

    shared_cache = rctx.getenv("BUN_INSTALL_CACHE_DIR")
    home = rctx.path(".home")
    environment = {
        "BUN_INSTALL_CACHE_DIR": shared_cache or str(rctx.path(".bun-cache")),
        "DO_NOT_TRACK": "1",
        "HOME": str(home),
    }
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts"],
        timeout = 1800,
        quiet = False,
        environment = environment,
    )
    if result.return_code != 0:
        fail("bun install failed:\n" + result.stdout + result.stderr)

    result = rctx.execute(
        [rctx.path(rctx.attr.bun), rctx.path(rctx.attr._cyclic_bin_finalizer), str(rctx.path("."))],
        timeout = 180,
        quiet = False,
        environment = environment,
    )
    if result.return_code != 0:
        fail("bun cyclic-bin finalization failed:\n" + result.stdout + result.stderr)
    if not shared_cache:
        rctx.delete(".bun-cache")
    rctx.delete(home)

    rctx.file("workspaces.txt", "".join([workspace + "\n" for workspace in workspaces]))
    rctx.file("BUILD.bazel", """exports_files(["package.json", "workspaces.txt"], visibility = ["//visibility:public"])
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
    },
    environ = ["BUN_INSTALL_CACHE_DIR"],
    doc = "A project's frozen, script-free install, with missing cyclic dependency bins finalized.",
)

def _bun_cache_impl(rctx):
    rctx.file("package.json", rctx.read(rctx.attr.manifest), executable = False)
    rctx.file("bun.lock", rctx.read(rctx.attr.lock), executable = False)
    home = str(rctx.path(".home"))
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts"],
        environment = {
            "BUN_INSTALL_CACHE_DIR": str(rctx.path("cache")),
            "DO_NOT_TRACK": "1",
            "HOME": home,
            "XDG_CONFIG_HOME": home,
        },
        timeout = 600,
    )
    if result.return_code != 0:
        fail("bun_cache: frozen install failed:\n" + result.stdout + result.stderr)
    if not rctx.path("cache").exists:
        fail("bun_cache: frozen install wrote no cache")
    for path in ["package.json", "bun.lock", "node_modules", ".home"]:
        rctx.delete(path)

    # Bun's unversioned cache aliases are absolute symlinks; only the versioned directories move.
    result = rctx.execute(["find", "cache", "-type", "l", "-delete"])
    if result.return_code != 0:
        fail("bun_cache: cannot remove absolute cache aliases: " + result.stderr)
    rctx.file("cache/.root", "", executable = False)
    rctx.file("BUILD.bazel", """
package(default_visibility = ["//visibility:public"])
exports_files(["cache/.root"])
filegroup(name = "cache", srcs = glob(["cache/**"]))
""")

bun_cache = repository_rule(
    implementation = _bun_cache_impl,
    attrs = {
        "bun": attr.label(allow_single_file = True, mandatory = True),
        "lock": attr.label(allow_single_file = True, mandatory = True),
        "manifest": attr.label(allow_single_file = True, mandatory = True),
    },
)
