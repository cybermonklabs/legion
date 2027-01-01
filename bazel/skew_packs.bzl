_PACK_NAMES = ["daemon-pack", "dispatch-pack"]

def _skew_packs_impl(rctx):
    directory = rctx.getenv("RT_INPUTS", "")
    present = []
    missing = []
    for name in _PACK_NAMES:
        if directory.startswith("/"):
            source = rctx.path(directory).get_child(name)
            rctx.watch(source)
            if source.exists:
                rctx.symlink(source, name)
                present.append(name)
                continue
        missing.append(name)
    rctx.file("missing", " ".join(missing), executable = False)
    rctx.file("state.bzl", "PACKS_PRESENT = %s\n" % (not missing), executable = False)
    rctx.file("BUILD.bazel", """\
exports_files(["missing", "state.bzl"])
filegroup(name = "packs", srcs = %s, visibility = ["//visibility:public"])
""" % repr(present), executable = False)

skew_packs = repository_rule(
    implementation = _skew_packs_impl,
    environ = ["RT_INPUTS"],
)
