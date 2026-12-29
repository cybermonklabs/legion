"""Fetches a pinned tar.gz, with a transfer deadline in Legion CI."""

load("@bazel_tools//tools/build_defs/repo:cache.bzl", "DEFAULT_CANONICAL_ID_ENV", "get_default_canonical_id")
load("@bazel_tools//tools/build_defs/repo:utils.bzl", "get_auth")

def _bounded_http_archive_impl(ctx):
    url = ctx.attr.url
    canonical_id = get_default_canonical_id(ctx, [url])
    workflow = (ctx.getenv("GITHUB_WORKFLOW_REF") or "").partition("@")[0]
    # These hosted workflows use a downloader config that leaves this archive URL unchanged.
    if ctx.getenv("RUNNER_ENVIRONMENT") == "github-hosted" and workflow in [
        "cybermonklabs/legion/.github/workflows/ci.yaml",
        "cybermonklabs/legion/.github/workflows/main-cache.yaml",
    ]:
        _fetch_and_extract_with_deadline(ctx, url, canonical_id)
    else:
        ctx.download_and_extract(
            url = url,
            sha256 = ctx.attr.sha256,
            canonical_id = canonical_id,
            strip_prefix = ctx.attr.strip_prefix,
            auth = get_auth(ctx, [url]),
        )
    for path in ctx.attr.delete:
        ctx.delete(path)
    ctx.file("BUILD.bazel", ctx.attr.build_file_content, executable = False)
    return ctx.repo_metadata(reproducible = True)

def _fetch_and_extract_with_deadline(ctx, url, canonical_id):
    name = url.rpartition("/")[2]
    verified = "_download/" + name
    cached = ctx.download(
        url = "file:///nonexistent/" + name,
        output = verified,
        sha256 = ctx.attr.sha256,
        canonical_id = canonical_id,
        allow_fail = True,
    )
    if not cached.success:
        _check_downloads_enabled(ctx)
        archive = ctx.path("_download/transfer-" + name)
        _download_with_deadline(ctx, url, archive)
        ctx.download(
            url = "file://" + str(archive),
            output = verified,
            sha256 = ctx.attr.sha256,
            canonical_id = canonical_id,
        )
        ctx.delete(archive)
    ctx.extract(verified, strip_prefix = ctx.attr.strip_prefix)
    ctx.delete("_download")

def _download_with_deadline(ctx, url, archive):
    result = ctx.execute([
        "curl",
        "-q",
        "--fail",
        "--silent",
        "--show-error",
        "--location",
        "--max-redirs",
        "39",
        "--proto",
        "=https",
        "--proto-redir",
        "=https",
        "--connect-timeout",
        "10",
        "--speed-limit",
        "1",
        "--speed-time",
        "30",
        "--max-time",
        "120",
        "--output",
        archive,
        "--url",
        url,
    ], timeout = 125)
    if result.return_code:
        fail("%s: %s: curl exited %s: %s" % (ctx.name, url, result.return_code, result.stderr.strip()))

def _check_downloads_enabled(ctx):
    """Bazel checks --repository_disable_download before opening a local URL."""
    source = "_download/source"
    copy = "_download/copy"
    ctx.file(source, "", executable = False)
    ctx.download(url = "file://" + str(ctx.path(source)), output = copy)

bounded_http_archive = repository_rule(
    implementation = _bounded_http_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True),
        "delete": attr.string_list(doc = "Extracted paths to delete, such as a BUILD.bazel that would make a package of its directory."),
        "sha256": attr.string(mandatory = True),
        "strip_prefix": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
    environ = [DEFAULT_CANONICAL_ID_ENV],
)
