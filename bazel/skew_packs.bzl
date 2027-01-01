"""skew_packs: the two inputs of //scripts/skew-live:daemon_dispatch_skew_live_test and their Go modules.

The repository links daemon-pack and dispatch-pack from the absolute directory that RT_INPUTS names
(the remote runner's --input objects). Its file missing names each pack that is not there, and
state.bzl says whether both are.

With both there, it also makes the target <pack>-modules of each pack: a GOPROXY=file:// tree of the
modules that the pack's own module files name. A pack holds one commit of this repository, the
commit that SKEW_PACK_PINS names with its root tree.
scripts/e2e/daemon-dispatch-skew-pack-module-files.sh, with the host's git, first checks the pack as
the launcher's import does: it holds the pinned commit, with the pinned tree, every object of it,
and no other object. It then reads that commit's go.work, go.work.sum, and the go.mod and go.sum of
each module go.work uses: both commits are from before the repository had one Go module at its root.
fetch_go_module_proxy (bazel/go/module_proxy.bzl) then acquires those modules with module-proxy.sh,
which go verifies against the commit's go.sum and go.work.sum files, and which fails, naming the
pin, where a download does not match its sum. modules/<pack>/commit holds "<commit> <tree>" of the
commit the files came from, which the launcher, with its own copy of the pins, checks against the
commit and tree it imports. The packs stay as staged: the launcher's import checks their bytes.

The skew test reads these trees and not @go_module_proxy, which holds the modules of main's module
files: a module bump on main drops the versions that a pack's commit pins.
"""

load("//bazel/go:module_proxy.bzl", "GO_MODULE_PROXY_FETCH_ATTRS", "fetch_go_module_proxy", "go_module_proxy_go")

# The commit and root tree that each pack must hold. scripts/e2e/daemon-dispatch-skew-live.sh holds
# the same pins and checks each pack and its modules against them again.
SKEW_PACK_PINS = {
    "daemon-pack": ("a8d1243215896292303a83ca01ebe3213e20485f", "e1bb7969bac5f60267fcc32de148782c909a5b50"),
    "dispatch-pack": ("05cdb479489f0cb6fca2362c549173e3d85161d2", "96936e289b64c565941acc076dff9ca18bae9ab4"),
}

def _pack_modules(rctx, name):
    git = rctx.which("git")
    if not git:
        fail("skew_packs: git is required to read the module files of %s" % name)
    commit, tree = SKEW_PACK_PINS[name]
    directory = "modules/" + name
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr._module_files), rctx.path(name), commit, tree, rctx.path(directory + "/input"), go_module_proxy_go(rctx), rctx.path(rctx.attr._import)],
        environment = {
            "BASH_ENV": None,
            "LC_ALL": "C",
            "PATH": "%s:/usr/bin:/bin" % git.dirname,
            "TMPDIR": str(rctx.path(".")),
        },
    )
    if result.return_code or result.stdout.strip() != commit + " " + tree:
        fail("skew_packs: cannot read the module files of %s at commit %s tree %s: %s%s" % (name, commit, tree, result.stdout, result.stderr))
    rctx.file(directory + "/commit", commit + " " + tree + "\n", executable = False)
    fetch_go_module_proxy(rctx, directory, "skew_packs %s, commit %s" % (name, commit))

def _skew_packs_impl(rctx):
    directory = rctx.getenv("RT_INPUTS", "")
    present = []
    missing = []
    for name in SKEW_PACK_PINS:
        if directory.startswith("/"):
            source = rctx.path(directory).get_child(name)
            rctx.watch(source)
            if source.exists:
                rctx.symlink(source, name)
                present.append(name)
                continue
        missing.append(name)
    build = """\
exports_files(["missing", "state.bzl"])

filegroup(name = "packs", srcs = %s, visibility = ["//visibility:public"])
""" % repr(present)
    if not missing:
        build = 'load("@@//bazel/go:module_proxy.bzl", "extract_go_module_proxy")\n\n' + build
        for name in present:
            _pack_modules(rctx, name)
            build += """
exports_files(["modules/{name}/commit"])

extract_go_module_proxy(
    name = "{name}-modules",
    archive = "modules/{name}/files.tar",
    visibility = ["//visibility:public"],
)
""".format(name = name)
    rctx.file("missing", " ".join(missing), executable = False)
    rctx.file("state.bzl", "PACKS_PRESENT = %s\n" % (not missing), executable = False)
    rctx.file("BUILD.bazel", build, executable = False)

skew_packs = repository_rule(
    implementation = _skew_packs_impl,
    attrs = {
        "_import": attr.label(default = "//scripts:e2e/import-daemon-dispatch-skew-pack.sh", allow_single_file = True),
        "_module_files": attr.label(default = "//scripts:e2e/daemon-dispatch-skew-pack-module-files.sh", allow_single_file = True),
    } | GO_MODULE_PROXY_FETCH_ATTRS,
    environ = ["RT_INPUTS"],
)
