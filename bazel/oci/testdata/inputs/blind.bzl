"""blind_fetch: the shape version 2 of the worker image plan gave a Dockerfile download, kept as a control.

It reads the Dockerfile's A_VERSION and A_SHA256 ARGs and downloads a-${A_VERSION}.tar with
sha256 = A_SHA256 and canonical_id = the URL. A remote downloader serves a blob by its sha256 alone
and reads no canonical_id, so after a version bump that leaves A_SHA256 behind, a fetch through one
still gets the old bytes. bazel/oci/inputs-fixture.sh's control_canonical_id_rule_is_blind shows it:
the reason dockerfile_fetch reads a pins lock that scripts/check-pins-locks.sh holds to the ARGs.
"""

_ARGS = ["A_VERSION", "A_SHA256"]

def _blind_fetch_impl(rctx):
    values = {}
    for line in rctx.read(rctx.attr.dockerfile).splitlines():
        fields = [word for word in line.replace("\t", " ").split(" ") if word]
        if len(fields) == 2 and fields[0] == "ARG" and "=" in fields[1]:
            name, _, value = fields[1].partition("=")
            if name in _ARGS:
                values[name] = value
    for name in _ARGS:
        if name not in values:
            fail("blind_fetch: %s has no line `ARG %s=<value>`" % (rctx.attr.dockerfile, name))
    url = rctx.attr.url.replace("${A_VERSION}", values["A_VERSION"])
    rctx.download(url = url, output = "context/a.tar", sha256 = values["A_SHA256"], canonical_id = url)
    rctx.file("BUILD.bazel", """package(default_visibility = ["//visibility:public"])

filegroup(
    name = "context",
    srcs = glob(["context/**"]),
)
""")

blind_fetch = repository_rule(
    implementation = _blind_fetch_impl,
    attrs = {
        "dockerfile": attr.label(mandatory = True, allow_single_file = True, doc = "The Dockerfile whose ARGs name the download."),
        "url": attr.string(mandatory = True, doc = "The URL, where ${A_VERSION} is the ARG's default."),
    },
    doc = "context/a.tar, downloaded from url with the Dockerfile's A_SHA256 and canonical_id = the URL.",
)
