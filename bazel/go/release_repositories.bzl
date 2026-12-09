"""Load the release platforms and linker assignments without a network fetch."""

load("@go_host_compatible_sdk_label//:defs.bzl", "HOST_COMPATIBLE_SDK")

def _targets(rctx, label, key, architecture_only = False):
    targets = json.decode(rctx.read(label)).get(key)
    if type(targets) != "list" or (key == "legion" and not targets):
        fail("%s must hold a %s target list (nonempty for legion)" % (label, key))
    seen = {}
    for target in targets:
        parts = target.split("/") if type(target) == "string" else []
        if len(parts) != (1 if architecture_only else 2) or not all([
            part and all([c in "abcdefghijklmnopqrstuvwxyz0123456789" for c in part.elems()])
            for part in parts
        ]):
            fail("%s: invalid %s target %r" % (label, key, target))
        seen[target] = True
    return seen.keys()

def _release_manifests_impl(rctx):
    platforms = {
        "legion": _targets(rctx, rctx.attr.targets, "legion"),
        "listener": ["linux/" + arch for arch in _targets(rctx, rctx.attr.targets, "envoy", architecture_only = True)],
        "cipher": _targets(rctx, rctx.attr.client_targets, "agent-secrets-client"),
        "infra": _targets(rctx, rctx.attr.infra_targets, "envoy-infra"),
    }
    stamps = json.decode(rctx.read(rctx.attr.stamps))
    x_defs = {stamp["symbol"]: stamp["ci"] for stamp in stamps}
    if not stamps or len(x_defs) != len(stamps):
        fail("release linker assignments must be nonempty and have unique symbols")
    rctx.file("release.bzl", "RELEASE_PLATFORMS = %s\nLEGION_X_DEFS = %s\n" % (
        repr(platforms),
        repr(x_defs),
    ), executable = False)
    rctx.file("BUILD.bazel", 'exports_files(["release.bzl"])\n', executable = False)

release_manifests = repository_rule(
    implementation = _release_manifests_impl,
    attrs = {
        "targets": attr.label(mandatory = True, allow_single_file = True),
        "client_targets": attr.label(mandatory = True, allow_single_file = True),
        "infra_targets": attr.label(mandatory = True, allow_single_file = True),
        "stamps": attr.label(mandatory = True, allow_single_file = True),
    },
)

def _release_sdk_notices_impl(rctx):
    root = rctx.path(rctx.attr.sdk_root).dirname
    copied = []
    for name in ["LICENSE", "NOTICE", "NOTICE.txt", "NOTICE.md"]:
        source = root.get_child(name)
        if source.exists:
            rctx.file(name, rctx.read(source), executable = False)
            copied.append(name)
        elif name == "LICENSE":
            fail("the release Go SDK has no LICENSE")
    rctx.file("BUILD.bazel", 'filegroup(name = "notices", srcs = %s, visibility = ["//visibility:public"])\n' % repr(copied), executable = False)

release_sdk_notices = repository_rule(
    implementation = _release_sdk_notices_impl,
    attrs = {"sdk_root": attr.label(default = HOST_COMPATIBLE_SDK.same_package_label("ROOT"), allow_single_file = True)},
)
