"""Fetch a Goose proof archive as a Bazel input, never from the test sandbox."""

_REGISTRY = "ghcr.io"
_PACKAGE = "cybermonklabs/legion/ci"
_ARCHIVE = "goose.tar.zst"

def _goose_archive_impl(ctx):
    arch = {"aarch64": "arm64", "amd64": "amd64", "arm64": "arm64", "x86_64": "amd64"}.get(ctx.os.arch)
    if not arch:
        fail("Goose archives are available for amd64 and arm64 hosts")
    platform = "linux/" + arch
    pin = json.decode(ctx.read(ctx.attr.lock)).get("archives", {}).get(platform, {})
    digest = pin.get("sha256", "")
    if len(digest) != 64 or digest.strip("0123456789abcdef"):
        fail("archive.lock: no SHA-256 pinned for %s; dispatch image-publish.yaml with goose-archive=true" % platform)

    # The known sha256 looks up the repository cache before it tries the URL. A cold
    # cache needs an anonymous GHCR bearer; never send that bearer to a redirect.
    cached = ctx.download(
        url = "file:///nonexistent/goose-" + digest,
        output = _ARCHIVE,
        sha256 = digest,
        allow_fail = True,
    )
    if not cached.success:
        token_file = "ghcr-token.json"
        ctx.download(
            url = "https://%s/token?service=%s&scope=repository:%s:pull" % (_REGISTRY, _REGISTRY, _PACKAGE),
            output = token_file,
        )
        token = json.decode(ctx.read(token_file)).get("token", "")
        ctx.delete(token_file)
        if not token:
            fail("GHCR returned no anonymous pull token for %s" % _PACKAGE)
        url = "https://%s/v2/%s/blobs/sha256:%s" % (_REGISTRY, _PACKAGE, digest)
        ctx.download(
            url = url,
            output = _ARCHIVE,
            sha256 = digest,
            auth = {url: {"type": "pattern", "pattern": "Bearer <password>", "password": token}},
        )
    ctx.file("BUILD.bazel", 'exports_files(["%s"], visibility = ["//visibility:public"])\n' % _ARCHIVE)

goose_archive = repository_rule(
    implementation = _goose_archive_impl,
    attrs = {"lock": attr.label(mandatory = True, allow_single_file = True)},
)
