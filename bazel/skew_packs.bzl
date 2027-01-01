"""skew_packs: the two inputs of //scripts/skew-live:daemon_dispatch_skew_live_test and their Go modules.

The repository links daemon-pack and dispatch-pack from the absolute directory that RT_INPUTS names
(the remote runner's --input objects). Its file missing names each pack that is not there, and
state.bzl says whether both are.

With both there, it also makes the target <pack>-modules of each pack: a GOPROXY=file:// tree of
the modules that the pack's own module files name. A pack holds one commit of this repository,
and scripts/e2e/daemon-dispatch-skew-pack-module-files.sh, with the host's git, reads that commit's
go.work, go.work.sum, and the go.mod and go.sum of each module go.work uses (the files //:go_work
names on main). fetch_go_module_proxy (bazel/go/module_proxy.bzl) then acquires those modules with
module-proxy.sh, which go verifies against the commit's go.sum and go.work.sum files, and which
fails, naming the pin, where a download does not match its sum. modules/<pack>/commit holds
"<commit> <tree>" of the commit the files came from, which the launcher checks against the commit
and tree it imports. The packs stay as staged: the launcher's import checks their bytes.

The skew test reads these trees and not @go_module_proxy, which holds the modules of main's module
files: a module bump on main drops the versions that a pack's commit pins.
"""

load("//bazel/go:module_proxy.bzl", "GO_MODULE_PROXY_FETCH_ATTRS", "fetch_go_module_proxy", "go_module_proxy_go")

_PACK_NAMES = ["daemon-pack", "dispatch-pack"]

def _pack_modules(rctx, name):
    git = rctx.which("git")
    if not git:
        fail("skew_packs: git is required to read the module files of %s" % name)
    directory = "modules/" + name
    result = rctx.execute(
        ["bash", rctx.path(rctx.attr._module_files), rctx.path(name), rctx.path(directory + "/input"), go_module_proxy_go(rctx), rctx.path(rctx.attr._import)],
        environment = {
            "BASH_ENV": None,
            "LC_ALL": "C",
            "PATH": "%s:/usr/bin:/bin" % git.dirname,
            "TMPDIR": str(rctx.path(".")),
        },
    )
    source = result.stdout.strip().split(" ")
    if result.return_code or len(source) != 2 or [part for part in source if len(part) != 40]:
        fail("skew_packs: cannot read the module files of %s: %s%s" % (name, result.stdout, result.stderr))
    rctx.file(directory + "/commit", " ".join(source) + "\n", executable = False)
    fetch_go_module_proxy(rctx, directory, "skew_packs %s, commit %s" % (name, source[0]))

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
