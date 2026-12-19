"""The prepared files of a CI image recipe that .github/workflows/ci-image-build.yaml builds.

A recipe's apt locks (`apt/<stem>.<arch>.lock` beside its Dockerfile) and its `sources.lock` name
every file its build takes from no network: each archive of an apt transaction, and each other
file, such as a source archive or a signing key. This rule downloads each of them for one
architecture by its URL and SHA-256, so Bazel's repository cache holds them by their SHA-256 and a
download whose bytes disagree is refused. One repository for each recipe and architecture, so a
runner fetches no file of another architecture.

The rows are read by .github/scripts/apt-lock-lib.sh's parser, the one the lock tools and the
image build's own check read them with. The filegroup is tagged `manual`, and no test reaches
this repository, so no `//...` build or class population fetches it: only the image build's
`inputs` job and the fill of its cache entry build it (.github/scripts/image-inputs.sh).
"""

def _apt_archives_impl(rctx):
    lib = rctx.path(rctx.attr._lib)
    rctx.watch(lib)
    context = rctx.path(rctx.attr.recipe).dirname
    locks = context.get_child("apt")
    if locks.exists:
        rctx.watch_tree(locks)
    else:
        rctx.watch(locks)
    rctx.watch(context.get_child("sources.lock"))
    result = rctx.execute(
        ["sh", "-c", ". \"$1\"; apt_recipe_downloads \"$2\" \"$3\"", "apt_recipe_downloads", str(lib), str(context), rctx.attr.architecture],
        environment = {"LC_ALL": "C"},
    )
    if result.return_code != 0:
        fail("apt_archives: the locks of %s for %s do not parse: %s" % (context, rctx.attr.architecture, result.stderr))
    files = []
    for line in result.stdout.splitlines():
        filename, sha256, url = line.split(" ")
        rctx.download(url = url, output = filename, sha256 = sha256)
        files.append(filename)
    rctx.file("BUILD.bazel", "filegroup(name = \"files\", srcs = %s, tags = [\"manual\"], visibility = [\"//visibility:public\"])\n" % json.encode(files))

apt_archives = repository_rule(
    implementation = _apt_archives_impl,
    attrs = {
        "architecture": attr.string(mandatory = True, values = ["amd64", "arm64"]),
        "recipe": attr.label(mandatory = True, allow_single_file = [".Dockerfile"]),
        "_lib": attr.label(default = "//.github/scripts:apt-lock-lib.sh", allow_single_file = True),
    },
    doc = "Each file a CI image recipe's locks name for one architecture, downloaded by SHA-256, as the filegroup `files`.",
)
