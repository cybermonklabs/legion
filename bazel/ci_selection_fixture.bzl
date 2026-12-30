"""The repository cache of the nested Bazel that //:ci_selection_e2e_test runs on its fixture.

ci_selection_fixture_cache writes repository-cache/, laid out as Bazel lays out a repository cache
(content_addressable/sha256/<sha256>/file): each registry file the fixture's MODULE.bazel.lock
names, held to the SHA-256 the lock gives it, and the source archive of each module in `modules`,
held to the integrity of the source.json the lock pins for it. A Bazel 8.9.0 given that cache, with
its downloads off, resolves the fixture's module graph and fetches every repository the fixture's
build and bazel-diff's queries read; the test fails where it needs a file the cache lacks.
"""

_BCR = "https://bcr.bazel.build/"

def _cache(sha256):
    return "repository-cache/content_addressable/sha256/%s/file" % sha256

def _download_integrity(rctx, urls, integrity):
    """Downloads urls held to integrity into the cache, and returns the file's SHA-256."""
    result = rctx.download(url = urls, output = "_download", integrity = integrity)
    if not rctx.path(_cache(result.sha256)).exists:
        rctx.download(url = "file://" + str(rctx.path("_download")), output = _cache(result.sha256), sha256 = result.sha256)
    rctx.delete("_download")
    return result.sha256

def _ci_selection_fixture_cache_impl(rctx):
    lock = json.decode(rctx.read(rctx.attr.lock))
    sources = []
    for url, sha256 in lock["registryFileHashes"].items():
        if sha256 == None:
            continue
        if not url.startswith(_BCR):
            fail("ci_selection_fixture_cache: the fixture's lock names a registry file outside %s: %s" % (_BCR, url))
        if not rctx.path(_cache(sha256)).exists:
            rctx.download(url = url, output = _cache(sha256), sha256 = sha256)
        if url.endswith("/source.json"):
            sources.append((url, sha256))
    if not sources:
        fail("ci_selection_fixture_cache: the fixture's lock names no module source, so this cache would hold no archive")
    for url, sha256 in sources:
        source = json.decode(rctx.read(_cache(sha256)))
        if source.get("type", "archive") != "archive":
            fail("ci_selection_fixture_cache: %s is a %s source, which this rule does not fetch" % (url, source.get("type")))
        archive = source["url"]
        urls = ["https://mirror.bazel.build/" + archive.removeprefix("https://"), archive] + source.get("mirror_urls", [])
        _download_integrity(rctx, urls, source["integrity"])
        base = url.removesuffix("/source.json")
        for kind in ["patches", "overlay"]:
            for name, integrity in source.get(kind, {}).items():
                _download_integrity(rctx, [base + "/" + kind + "/" + name], integrity)
    listed = rctx.execute(["find", "repository-cache", "-type", "f"])
    if listed.return_code != 0:
        fail("ci_selection_fixture_cache: find: %s" % listed.stderr)
    rctx.file("repository-cache.txt", "\n".join(sorted(listed.stdout.splitlines())) + "\n", executable = False)
    rctx.file("BUILD.bazel", """\
filegroup(
    name = "repository_cache",
    srcs = glob(["repository-cache/**"]) + ["repository-cache.txt"],
    visibility = ["//visibility:public"],
)
""", executable = False)

ci_selection_fixture_cache = repository_rule(
    implementation = _ci_selection_fixture_cache_impl,
    attrs = {
        "archives": attr.string_dict(doc = "The other files the fixture's Bazel downloads, each URL with its SHA-256: those a module extension of bazel_tools fetches by a digest the lock does not hold."),
        "lock": attr.label(allow_single_file = True, mandatory = True, doc = "The fixture's MODULE.bazel.lock."),
        "modules": attr.string_list(doc = "The modules whose source archive the fixture's Bazel extracts."),
    },
    doc = "The repository cache of the ci selection fixture's nested Bazel: the registry files its lock pins and the archives of `modules`, and its listing, repository-cache.txt.",
)
