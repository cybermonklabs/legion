"""moto_runtime: the pinned CPython with each pinned wheel unpacked into its site-packages.

Each wheel holds only files that its RECORD lists and no two wheels share a path, so unpacking one
installs it. //bazel/moto:runtime compiles the bytecode in a build action: this rule runs on the
host, which need not be the x86_64 Linux the interpreter runs on.
"""

_BUILD = """\
alias(
    name = "python",
    actual = "bin/{python}",
    visibility = ["//visibility:public"],
)

filegroup(
    name = "lib",
    srcs = glob(
        ["lib/{python}/**"],
        exclude = ["lib/{python}/%s/**" % part for part in ["ensurepip", "idlelib", "tkinter", "turtledemo"]],
    ),
    visibility = ["//visibility:public"],
)
"""

def _moto_runtime_impl(rctx):
    rctx.download_and_extract(url = rctx.attr.python_url, sha256 = rctx.attr.python_sha256, stripPrefix = "python")
    site = "lib/%s/site-packages" % rctx.attr.python
    rctx.delete(site)
    for url, sha256 in rctx.attr.wheels.items():
        rctx.download_and_extract(url = url, sha256 = sha256, type = "zip", output = site)
    rctx.file("BUILD.bazel", _BUILD.format(python = rctx.attr.python))

moto_runtime = repository_rule(
    implementation = _moto_runtime_impl,
    attrs = {
        "python": attr.string(mandatory = True),
        "python_sha256": attr.string(mandatory = True),
        "python_url": attr.string(mandatory = True),
        "wheels": attr.string_dict(mandatory = True),
    },
)
