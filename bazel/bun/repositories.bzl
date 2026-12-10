"""The repository rules of the Bun targets.

bun_toolchain: the Bun binary for the host, of the version .bun-version pins, held to the digest
  of its row of .github/ci-tools.yaml, as .github/actions/setup-bun holds the Bun a CI job runs.
bun_install: the node_modules of the whole workspace, from `bun install --frozen-lockfile
  --ignore-scripts --cache-dir=/tmp/legion-bazel/bun-cache` over bun.lock, the root package.json,
  every workspace manifest it lists, each file: tarball a manifest installs, and patches/.
  install_fields.json retains the root manifest's read fields (_MANIFEST_FIELDS).
  install.tar declares the complete installed tree, including relative links and file modes.
  Runners extract that archive into their own copy, never read a neighboring undeclared install.
"""

# Bun's install cache for bun_install: setup-bazel's path, outside the runner's work directory as
# its other caches are (.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel).
_BUN_CACHE = "/tmp/legion-bazel/bun-cache"

# rctx.os.arch spells a machine as the JVM does; Bun's assets and the rows of
# .github/ci-tools.yaml spell it as Bun does.
_BUN_ARCH = {
    "aarch64": "aarch64",
    "amd64": "x64",
    "arm64": "aarch64",
    "x86_64": "x64",
}

def _tool_row(text, name):
    """The fields of the row `name` in .github/ci-tools.yaml, under tools: or pins:, as strings.

    The rows are flat `key: value` lines under `  - name: <name>`, which a line reader reads;
    Starlark has no YAML reader, and a row of another shape fails the fetch below by name.
    tools/bazelci/pins's ParseRows and .github/scripts/check-ci-tools.sh's line_rows read the rows
    the same way, and //bazel/bun:tool_row_test, that package's TestRowsGolden and a case of
    .github/scripts/check-ci-tools.test.sh hold the three readers to one golden.
    """
    fields = None
    for line in text.splitlines():
        if line.startswith("  - name: "):
            if fields != None:
                break
            if line[len("  - name: "):].strip() == name:
                fields = {}
            continue
        if fields == None:
            continue
        if line and not line.startswith(" "):
            break
        stripped = line.strip()
        if not line.startswith("    ") or stripped.startswith("#") or ":" not in stripped:
            continue
        key, _, value = stripped.partition(":")
        fields[key.strip()] = value.strip().strip("\"")
    return fields

# The reader, for its golden test (tool_row_test.bzl).
tool_row = _tool_row

def _bun_toolchain_impl(rctx):
    version = rctx.read(rctx.attr.version_file).strip()
    arch = _BUN_ARCH.get(rctx.os.arch)
    system = "darwin" if rctx.os.name in ("mac os x", "darwin") else rctx.os.name
    if system not in ("linux", "darwin") or not arch:
        fail("bun_toolchain: no Bun row of .github/ci-tools.yaml is for %s on %s" % (rctx.os.name, rctx.os.arch))
    name = "bun-" + system + "-" + arch
    row = _tool_row(rctx.read(rctx.attr.ci_tools), name)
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

# The fields of a manifest that bun install, Bun's module resolution and its bundler read, and
# that the dashboard's build writes its notices from, in the order install_fields.json holds them.
# tools/bazelci/cmd/bun-manifest-fields writes each workspace's package_fields.json from the same
# list, and its test holds the two lists equal.
_MANIFEST_FIELDS = [
    "name",
    "version",
    "workspaces",
    "catalog",
    "catalogs",
    "dependencies",
    "devDependencies",
    "optionalDependencies",
    "peerDependencies",
    "peerDependenciesMeta",
    "bundleDependencies",
    "bundledDependencies",
    "overrides",
    "resolutions",
    "patchedDependencies",
    "trustedDependencies",
    "type",
    "main",
    "module",
    "browser",
    "types",
    "exports",
    "imports",
    "sideEffects",
    "bin",
    "license",
    "licenses",
    "repository",
    "homepage",
]

# tarfile preserves the isolated install's relative symlinks without following cycles.
# Fixed metadata and sorted names make the archive depend only on paths, modes and contents.
_PACK_INSTALL = """
import os
import tarfile
import sys

with tarfile.open("install.tar", "w", format=tarfile.PAX_FORMAT) as archive:
    def add(path):
        archive.inodes.clear()
        info = archive.gettarinfo(path, arcname=path)
        info.uid = info.gid = info.mtime = 0
        info.uname = info.gname = ""
        info.pax_headers = {}
        if info.issym() and os.path.isabs(info.linkname):
            raise ValueError("installed symlink must be relative: " + path)
        if info.isfile():
            with open(path, "rb") as source:
                archive.addfile(info, source)
        elif info.isdir() or info.issym():
            archive.addfile(info)
        else:
            raise ValueError("unsupported installed file: " + path)
        if info.isdir():
            for name in sorted(os.listdir(path)):
                add(path + "/" + name)

    for path in sorted(sys.argv[1:]):
        if os.path.lexists(path):
            add(path)
"""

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

    # Bun's install cache, at the one path .github/actions/setup-bazel restores from the bun-cache
    # fill of .github/workflows/ci-caches.yaml on main, so a run whose bun.lock that fill installed
    # takes no package from the network (R13; .github/ci-notes/ci-caches.md#the-bun-install-cache).
    # The install reads each package there or fetches it into it, and the cache stays for the next
    # install; bun.lock's integrity of each package decides what is installed, not the cache. Bun
    # takes BUN_INSTALL_CACHE_DIR over --cache-dir (Bun 1.4.4), so the environment names the same
    # directory, whatever the caller's names.
    home = rctx.path(".home")
    result = rctx.execute(
        [rctx.path(rctx.attr.bun), "install", "--frozen-lockfile", "--ignore-scripts", "--cache-dir=" + _BUN_CACHE],
        timeout = 1800,
        quiet = False,
        environment = {
            "BUN_INSTALL_CACHE_DIR": _BUN_CACHE,
            "DO_NOT_TRACK": "1",
            "HOME": str(home),
        },
    )
    if result.return_code != 0:
        fail("bun install failed:\n" + result.stdout + result.stderr)
    rctx.delete(home)

    # The metadata label stays stable for existing callers. The archive is the only installed
    # tree they read, so its bytes participate in every action key and survive sandboxing.
    fields = {field: manifest[field] for field in _MANIFEST_FIELDS if field in manifest}
    rctx.file("install_fields.json", json.encode_indent(fields, indent = "  ") + "\n")
    rctx.file("workspaces.txt", "".join([workspace + "\n" for workspace in workspaces]))
    packed = rctx.execute(
        ["python3", "-c", _PACK_INSTALL, "install_fields.json", "workspaces.txt", "node_modules"] +
        [workspace + "/node_modules" for workspace in workspaces],
    )
    if packed.return_code:
        fail("cannot archive the Bun install:\n" + packed.stdout + packed.stderr)
    # Bind the patched launcher and the native file from this frozen install.
    # BIOME_BINARY lets native actions use that exact file without Node package
    # discovery, and native/biome exposes the real file for repository-level
    # library closure. Keep the launcher's own package scope declared.
    launcher = rctx.path("node_modules/.bin/biome").realpath
    platform = "linux" if rctx.os.name == "linux" else "darwin"
    architecture = "arm64" if _BUN_ARCH.get(rctx.os.arch) == "aarch64" else "x64"
    native = launcher.dirname.dirname.dirname.get_child("cli-" + platform + "-" + architecture).get_child("biome").realpath
    if not native.exists:
        fail("frozen Bun install lacks the native Biome executable: " + str(native))
    rctx.symlink(native, "native/biome")
    prefix = str(rctx.path("")) + "/"
    launcher_path = str(launcher)[len(prefix):]
    package_path = str(launcher.dirname.dirname.get_child("package.json"))[len(prefix):]
    native_path = str(native)[len(prefix):]
    rctx.file("BUILD.bazel", """exports_files(["install_fields.json", "install.tar", "native/biome"], visibility = ["//visibility:public"])

filegroup(name = "biome", srcs = [%r], data = [":biome_runtime"], visibility = ["//visibility:public"])
filegroup(name = "biome_native", srcs = [%r], visibility = ["//visibility:public"])
filegroup(name = "biome_runtime", srcs = [%r, %r], visibility = ["//visibility:public"])

filegroup(
    name = "files",
    srcs = ["install_fields.json", "install.tar"],
    visibility = ["//visibility:public"],
)
""" % (launcher_path, native_path, package_path, native_path))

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
    },
    doc = "node_modules of every workspace package, from bun.lock with --frozen-lockfile.",
)
