"""go_proxy_tree: a Go module proxy's tree of files, each fetched by its sha256.

The repository holds, under tree/, the .info, .mod and .zip file of every module that a build of
packages/envoy/scripts/forced-order.sh reads, as https://proxy.golang.org serves them, at the
path a GOPROXY=file:// tree serves each one from (<escaped module path>/@v/<version>.<ext>). The
list of files and their checksums is bazel/go/go_proxy_tree.bzl, which
packages/envoy/scripts/forced-order-inputs.sh writes from a run of the harness itself on every
selection of internal/testnats/testdata/hooked/selections.txt; no line of it is written by hand.

Each harness target of packages/envoy/scripts holds :files and the marker tree/MODULE_TREE in
its data and names the marker by its runfiles path in FORCED_ORDER_MODULE_TREE, so forced-order.sh
reads every module from the tree (GOPROXY=file://<tree>,off) and from the job's module cache, and
from no network.
"""

load(":go_proxy_tree.bzl", "GO_PROXY_FILES")

def _go_proxy_tree_impl(rctx):
    pending = []
    for path, sha256 in GO_PROXY_FILES.items():
        pending.append(rctx.download(
            url = rctx.attr.proxy + "/" + path,
            output = "tree/" + path,
            sha256 = sha256,
            block = False,
        ))
    for download in pending:
        download.wait()

    # A file at the tree's root, which names the tree by its runfiles path: no module path is
    # MODULE_TREE, so a GOPROXY=file:// read never meets it.
    rctx.file("tree/MODULE_TREE", "The root of a GOPROXY=file:// tree (bazel/go/proxy_tree.bzl).\n")
    rctx.file("BUILD.bazel", """\
# The module tree of bazel/go/proxy_tree.bzl.
filegroup(
    name = "files",
    srcs = glob(["tree/**"]),
    visibility = ["//visibility:public"],
)

exports_files(["tree/MODULE_TREE"])
""")

go_proxy_tree = repository_rule(
    implementation = _go_proxy_tree_impl,
    attrs = {
        "proxy": attr.string(
            default = "https://proxy.golang.org",
            doc = "The module proxy each file of GO_PROXY_FILES is fetched from.",
        ),
    },
    doc = "The module files of GO_PROXY_FILES (bazel/go/go_proxy_tree.bzl), each by its sha256.",
)
