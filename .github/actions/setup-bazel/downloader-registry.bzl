"""The pinned registry inputs for the downloader-config test.

The lock is Bazel 8.9.0's default Bzlmod graph, not this repository's much larger graph. All
registry files are fetched with the lock's SHA-256, and each archive, patch, and overlay with the
integrity in its locked source.json. The flat layout keeps overlay BUILD files from becoming Bazel
packages in the runfiles tree; registry.json maps their original paths to their pinned bytes.
"""

_BAZEL_VERSION = "8.9.0"
_LOCK_URL = "https://raw.githubusercontent.com/bazelbuild/bazel/b8ba1a3e027f566d2b22b9a51d2f946cadc9830d/src/test/tools/bzlmod/MODULE.bazel.lock"
_LOCK_SHA256 = "a9b02d24a68cc40f209b7a7544e9096df9cb0b1e231a7c8a901788b6505ad223"
_BCR = "https://bcr.bazel.build/"


def _download(rctx, urls, output, integrity):
    if not integrity.startswith("sha256-"):
        fail("downloader registry: unsupported integrity %r for %s; expected sha256 SRI" % (integrity, output))
    return rctx.download(url = urls, output = output, integrity = integrity)


def _downloader_registry_impl(rctx):
    version = rctx.read(rctx.attr.bazel_version).strip()
    if version != _BAZEL_VERSION:
        fail("downloader registry: .bazelversion is %r, but the pinned default graph is for Bazel %s; update the lock pin" % (version, _BAZEL_VERSION))

    rctx.download(url = _LOCK_URL, output = "_lock.json", sha256 = _LOCK_SHA256)
    lock = json.decode(rctx.read("_lock.json"))
    if lock.get("selectedYankedVersions") != {}:
        fail("downloader registry: default lock contains yanked versions; update the fixture metadata")
    entries = lock["registryFileHashes"]
    files = {}
    modules = {}
    source_files = []
    seen = {}
    for url, sha in entries.items():
        if not url.startswith(_BCR) or type(sha) != "string":
            fail("downloader registry: unsupported registry entry %s: %r" % (url, sha))
        path = url[len(_BCR):]
        if path == "bazel_registry.json":
            continue
        parts = path.split("/")
        if len(parts) != 4 or parts[0] != "modules" or parts[3] not in ["MODULE.bazel", "source.json"]:
            fail("downloader registry: unsupported locked path %s" % path)
        modules[parts[1]] = True
        files[path] = sha
        if sha not in seen:
            rctx.download(url = url, output = "files/" + sha, sha256 = sha)
            seen[sha] = True
        if parts[3] == "source.json":
            source_files.append(path)

    if not source_files:
        fail("downloader registry: the default lock names no source files")
    for path in source_files:
        metadata = json.decode(rctx.read("files/" + files[path]))
        if metadata.get("type", "archive") != "archive":
            fail("downloader registry: unsupported source type %r in %s" % (metadata.get("type"), path))
        archive_url = metadata.get("url", "")
        if not archive_url.startswith("https://"):
            fail("downloader registry: unsupported archive URL %r in %s" % (archive_url, path))
        integrity = metadata.get("integrity", "")
        urls = ["https://mirror.bazel.build/" + archive_url[len("https://"):], archive_url] + metadata.get("mirror_urls", [])
        result = _download(rctx, urls, "_archive", integrity)
        archive = "archives/" + result.sha256
        if not rctx.path(archive).exists:
            rctx.download(url = "file://" + str(rctx.path("_archive")), output = archive, sha256 = result.sha256)
        rctx.delete("_archive")
        base = path.rsplit("/", 1)[0]
        for kind in ["patches", "overlay"]:
            for name, sri in metadata.get(kind, {}).items():
                patch_path = base + "/" + kind + "/" + name
                result = _download(rctx, _BCR + patch_path, "_patch", sri)
                files[patch_path] = result.sha256
                saved = "files/" + result.sha256
                if not rctx.path(saved).exists:
                    rctx.download(url = "file://" + str(rctx.path("_patch")), output = saved, sha256 = result.sha256)
                rctx.delete("_patch")

    rctx.file("registry.json", json.encode({"files": files, "modules": sorted(modules.keys())}), executable = False)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])
exports_files(["registry.json"])
filegroup(name = "registry", srcs = glob(["files/*", "archives/*"]) + ["registry.json"])
""", executable = False)
    rctx.delete("_lock.json")


downloader_registry = repository_rule(
    implementation = _downloader_registry_impl,
    attrs = {"bazel_version": attr.label(mandatory = True, allow_single_file = True)},
    doc = "Pinned Bazel default registry graph and its verified archive bytes.",
)
