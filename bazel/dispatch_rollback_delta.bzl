"""Stage the Git comparison used by the Dispatch rollback row."""

load(":dispatch_pins.bzl", "read_dispatch_pins")

_GIT_ENV = {
    "GIT_CONFIG_GLOBAL": "/dev/null",
    "GIT_CONFIG_NOSYSTEM": "1",
    "GIT_NO_REPLACE_OBJECTS": "1",
    "GIT_TERMINAL_PROMPT": "0",
}

def _git(rctx, args, allow_one = False):
    result = rctx.execute(["git", "-C", rctx.workspace_root] + args, environment = _GIT_ENV)
    if result.return_code != 0 and not (allow_one and result.return_code == 1):
        fail("Dispatch rollback comparison: git %s: %s" % (" ".join(args), result.stderr))
    return result.stdout.strip()

def _dispatch_rollback_delta_impl(rctx):
    pins = read_dispatch_pins(rctx, Label("//packages/envoy/scripts:dispatch-build-pins.txt"))
    ref = _git(rctx, ["symbolic-ref", "--quiet", "HEAD"], allow_one = True)
    for path in ["HEAD", "packed-refs"] + ([ref] if ref else []):
        rctx.watch(_git(rctx, ["rev-parse", "--path-format=absolute", "--git-path", path]))
    script = rctx.path(rctx.attr._stage)
    rctx.watch(script)
    result = rctx.execute(
        ["bash", script, "stage", rctx.workspace_root, pins["PREVIOUS_RELEASE_COMMIT"], rctx.path(".")],
        timeout = 120,
        environment = _GIT_ENV,
    )
    if result.return_code != 0:
        fail("Could not stage the Dispatch rollback comparison: %s%s" % (result.stdout, result.stderr))
    rctx.file("BUILD.bazel", 'exports_files(["receipt.txt", "up.sha256"])\n')

dispatch_rollback_delta = repository_rule(
    implementation = _dispatch_rollback_delta_impl,
    local = True,
    attrs = {"_stage": attr.label(default = Label("//bazel:dispatch-rollback-delta.sh"), allow_single_file = True)},
)
