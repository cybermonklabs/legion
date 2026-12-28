"""Fetches a pinned tar.gz, with a transfer deadline on GitHub Actions."""

load("@bazel_tools//tools/build_defs/repo:cache.bzl", "DEFAULT_CANONICAL_ID_ENV", "get_default_canonical_id")

def _bounded_http_archive_impl(ctx):
    url = ctx.attr.url
    canonical_id = get_default_canonical_id(ctx, [url])
    source = url
    if ctx.getenv("GITHUB_ACTIONS") == "true":
        name = url.rpartition("/")[2]
        cached = ctx.download_and_extract(
            url = "file:///nonexistent/" + name,
            sha256 = ctx.attr.sha256,
            canonical_id = canonical_id,
            strip_prefix = ctx.attr.strip_prefix,
            allow_fail = True,
        )
        if cached.success:
            ctx.file("BUILD.bazel", ctx.attr.build_file_content, executable = False)
            return ctx.repo_metadata(reproducible = True)

        _check_downloads_enabled(ctx)
        archive = ctx.path("_download/" + name)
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
        source = "file://" + str(archive)

    ctx.download_and_extract(
        url = source,
        sha256 = ctx.attr.sha256,
        canonical_id = canonical_id,
        strip_prefix = ctx.attr.strip_prefix,
    )
    if source != url:
        ctx.delete("_download")
    ctx.file("BUILD.bazel", ctx.attr.build_file_content, executable = False)
    return ctx.repo_metadata(reproducible = True)

def _check_downloads_enabled(ctx):
    """Bazel checks --repository_disable_download before opening a local URL."""
    source = "_download/source"
    copy = "_download/copy"
    ctx.file(source, "", executable = False)
    ctx.download(url = "file://" + str(ctx.path(source)), output = copy)
    ctx.delete(source)
    ctx.delete(copy)

bounded_http_archive = repository_rule(
    implementation = _bounded_http_archive_impl,
    attrs = {
        "build_file_content": attr.string(mandatory = True),
        "sha256": attr.string(mandatory = True),
        "strip_prefix": attr.string(mandatory = True),
        "url": attr.string(mandatory = True),
    },
    environ = [DEFAULT_CANONICAL_ID_ENV],
)
