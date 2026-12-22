"""dispatch_readme_revisions and dispatch_revision_build: the servers dispatch-readme-guard compares,
built by actions Bazel caches rather than by the host go at each run of the guard.

dispatch_readme_revisions is a repository keyed on the change base. CI names it in
LEGION_BASE_SHA, which .github/scripts/ci-leg.sh exports to every Bazel command of a test leg, beside
REGISTRY_MODE (merged-range on a run that checks a merged range) and REGISTRY_HEAD_SHA, the commit the
leg tests; a run with no base carries CI_COMPARISON_KIND=none (bazel/change_base.bzl says more). A
repository rule sees Bazel's whole client environment, so a developer names a base the same way,
`LEGION_BASE_SHA=<commit> bazel test <target>`, and Bazel fetches the repository again whenever one
of those variables, the server README or revisions.sh changes. revisions.sh picks the revisions as
the guard does and writes each one's packages/envoy as a tar of the files alone, named by its key,
the sha256 of that tar, and its go.mod and go.sum under its module key, a sha256 of the two. The
repository holds:
  manifest.json  {"state": <base, none or unset>, "base": <the base's commit, or "">,
                 "builds": {<commit>: <its key, the build's file name beside the manifest>}};
  :builds        the manifest, with each build in its runfiles;
a go_module_proxy for each module key (bazel/go/module_proxy.bzl), and a dispatch_revision_build for
each key, of its tar with its module key's proxy. Every file, target and output path is named by a
key, never by a commit: commits whose packages/envoy holds the same files share one build target,
trees whose go.mod and go.sum are the same share one module download, and a base whose files an
earlier run built reads that build from the cache.

The working tree's own server is //packages/envoy/cmd/dispatch:dispatch, which Bazel builds from the
workspace, so no revision here stands for it.

dispatch_revision_build builds ./cmd/dispatch of one tree with the rules_go SDK, offline (its
modules come from the revision's own module tree), without cgo and with -trimpath
(revision-build.sh)."""

_VARIABLES = ["LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_MODE", "REGISTRY_HEAD_SHA"]

def _dispatch_readme_revisions_impl(rctx):
    environment = {}
    for name in _VARIABLES:
        value = rctx.getenv(name, None)
        if value != None:
            environment[name] = value

    # The README the guard reads in the working tree, and the script: an edit of either refetches.
    rctx.watch(rctx.path(rctx.attr._readme))
    script = rctx.path(rctx.attr._script)
    rctx.watch(script)
    result = rctx.execute(
        ["bash", script, rctx.path(rctx.attr._workspace).dirname, rctx.path(".")],
        environment = environment,
        timeout = 1200,
        quiet = False,
    )
    if result.return_code != 0:
        fail("dispatch_readme_revisions: revisions.sh exited %d: %s" % (result.return_code, result.stderr.strip()))
    state = rctx.read("state").strip()
    revisions = [line.split(" ") for line in rctx.read("revisions").splitlines() if line]
    builds = {}
    modules = []
    for _, key, mods in revisions:
        builds[key] = mods
        if mods not in modules:
            modules.append(mods)
    rctx.file("manifest.json", json.encode_indent({
        "base": environment.get("LEGION_BASE_SHA", "") if state == "base" else "",
        "builds": {commit: key for commit, key, _ in revisions},
        "state": state,
    }) + "\n", executable = False)
    build = [
        'load("@@//bazel/go:module_proxy.bzl", "go_module_proxy")',
        'load("@@//packages/envoy/cmd/dispatch-readme-guard:revisions.bzl", "dispatch_revision_build")',
        "",
    ]
    for mods in modules:
        build.append("""go_module_proxy(
    name = "proxy_{m}",
    srcs = [
        "mods/{m}/packages/envoy/go.mod",
        "mods/{m}/packages/envoy/go.sum",
    ],
)
""".format(m = mods))
    for key, mods in builds.items():
        build.append("""dispatch_revision_build(
    name = "build_{k}",
    key = "{k}",
    proxy = ":proxy_{m}",
    tree = "trees/{k}.tar",
)
""".format(k = key, m = mods))
    build.append("""filegroup(
    name = "builds",
    srcs = ["manifest.json"],
    data = [{data}],
    visibility = ["//visibility:public"],
)
""".format(data = ", ".join(['":build_%s"' % key for key in builds])))
    rctx.file("BUILD.bazel", "\n".join(build), executable = False)

dispatch_readme_revisions = repository_rule(
    implementation = _dispatch_readme_revisions_impl,
    attrs = {
        "_readme": attr.label(default = "//packages/envoy/cmd/dispatch:README.md", allow_single_file = True),
        "_script": attr.label(default = "//packages/envoy/cmd/dispatch-readme-guard:revisions.sh", allow_single_file = True),
        "_workspace": attr.label(default = "//:MODULE.bazel", allow_single_file = True),
    },
    doc = "The servers dispatch-readme-guard compares below the working tree, as the target :builds (revisions.sh).",
)

# Before the revision builds became actions, the guard's processes held 1,864 MB at once in
# run 50592398535's test-arm64 (1), 06:50:04Z. Reserve that peak with a tenth more for each build.
def _revision_build_resources(_os, _inputs_size):
    return {"cpu": 1, "memory": 2100}

def _dispatch_revision_build_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    binary = ctx.actions.declare_file(ctx.attr.key)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [sdk.go.path, ctx.file.proxy.path, ctx.file.tree.path, binary.path],
        inputs = depset(
            [ctx.file.tree, ctx.file.proxy, sdk.go, sdk.root_file, sdk.package_list],
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [binary],
        env = {"PATH": "/usr/bin:/bin"},
        # CI's linux-sandbox gives an action with block-network a network namespace of its own.
        execution_requirements = {"block-network": "1"},
        mnemonic = "DispatchRevisionBuild",
        progress_message = "Building envoy-dispatch from tree %s for %%{label}" % ctx.attr.key[:12],
        resource_set = _revision_build_resources,
    )
    return [DefaultInfo(files = depset([binary]), runfiles = ctx.runfiles(files = [binary]))]

dispatch_revision_build = rule(
    implementation = _dispatch_revision_build_impl,
    attrs = {
        "key": attr.string(mandatory = True, doc = "The sha256 of the tree's tar, which names the binary, so no commit id is in the action's key."),
        "proxy": attr.label(mandatory = True, allow_single_file = True, doc = "The tree's module tree, a go_module_proxy."),
        "tree": attr.label(mandatory = True, allow_single_file = [".tar"], doc = "A packages/envoy, as revisions.sh writes it."),
        "_build": attr.label(
            default = Label("//packages/envoy/cmd/dispatch-readme-guard:revision-build.sh"),
            executable = True,
            cfg = "exec",
            allow_single_file = True,
        ),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "envoy-dispatch built from one revision's packages/envoy, offline (revision-build.sh).",
)
