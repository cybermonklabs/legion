"""The explicit content comparison's recorded Git history and offline executable builds."""

load("//bazel/go:defs.bzl", "go_case_cap")
load("//bazel/sh:defs.bzl", "service_runner_test")
load("//bazel/tools:defs.bzl", "tool_attributes")

_INPUT_BUILD = """exports_files(["status", "history.bundle", "HEAD_SHA", "MAIN_SHA", "BASELINE_SHA"], visibility = ["//visibility:public"])
"""

def _content_cutover_inputs_impl(rctx):
    directory = rctx.getenv("LEGION_CONTENT_CUTOVER_INPUTS", "")
    names = ["history.bundle", "HEAD_SHA", "MAIN_SHA", "BASELINE_SHA"]
    missing = []
    if not directory.startswith("/"):
        missing.append("LEGION_CONTENT_CUTOVER_INPUTS must name an absolute directory holding history.bundle, HEAD_SHA, MAIN_SHA and BASELINE_SHA for the explicit before-merge content comparison")
    else:
        for name in names:
            path = rctx.path(directory).get_child(name)
            rctx.watch(path)
            if not path.exists:
                missing.append("the content comparison input is absent: %s" % path)
    if missing:
        rctx.file("status", "\n".join(missing) + "\n", executable = False)
        for name in names:
            rctx.file(name, "", executable = False)
    else:
        rctx.file("status", "ready\n", executable = False)
        for name in names:
            rctx.symlink(rctx.path(directory).get_child(name), name)
    rctx.file("BUILD.bazel", _INPUT_BUILD, executable = False)

content_cutover_inputs_repository = repository_rule(
    implementation = _content_cutover_inputs_impl,
    environ = ["LEGION_CONTENT_CUTOVER_INPUTS"],
    doc = "Optional staged real Git history; missing inputs fail only the explicit content comparison action.",
)

def _content_cutover_resources(_os, _inputs):
    return {"cpu": 2, "memory": 2048}

def _content_cutover_builds_impl(ctx):
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source or file.short_path.startswith("../"):
            fail("%s: content comparison source %s must be a main-repository source file" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
            ctx.file.status.path,
            ctx.file.bundle.path,
            ctx.file.head.path,
            ctx.file.main.path,
            ctx.file.baseline.path,
            listing.path,
            output.path,
            ctx.file._git.path,
        ],
        inputs = depset(
            [listing, ctx.file._proxy, ctx.file.status, ctx.file.bundle, ctx.file.head, ctx.file.main, ctx.file.baseline, sdk.go, sdk.root_file, sdk.package_list] + sources.values(),
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        tools = [ctx.attr._git[DefaultInfo].files_to_run] + ctx.attr._git[DefaultInfo].default_runfiles.files.to_list(),
        outputs = [output],
        env = {
            "GOARCH": toolchain.default_goarch,
            "GOOS": toolchain.default_goos,
            "PATH": "/usr/bin:/bin",
        },
        execution_requirements = {"block-network": "1"},
        mnemonic = "ContentCutoverBuilds",
        resource_set = _content_cutover_resources,
        progress_message = "Building the recorded head and exact main merge-base of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

content_cutover_builds = rule(
    implementation = _content_cutover_builds_impl,
    attrs = {
        "baseline": attr.label(default = "@dispatch_content_cutover_inputs//:BASELINE_SHA", allow_single_file = True),
        "bundle": attr.label(default = "@dispatch_content_cutover_inputs//:history.bundle", allow_single_file = True),
        "head": attr.label(default = "@dispatch_content_cutover_inputs//:HEAD_SHA", allow_single_file = True),
        "main": attr.label(default = "@dispatch_content_cutover_inputs//:MAIN_SHA", allow_single_file = True),
        "srcs": attr.label_list(allow_files = True, mandatory = True),
        "status": attr.label(default = "@dispatch_content_cutover_inputs//:status", allow_single_file = True),
        "_build": attr.label(default = "//packages/envoy/cmd/dispatch:content-cutover-build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_git": attr.label(default = "//bazel/tools:git", cfg = "exec", allow_single_file = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Offline cached builds of actual recorded head and merge-base, refusing declared sources that differ from the recorded head.",
)

def content_cutover_test(name, test, builds, inner, fixture, data = []):
    """Run one test of the explicit two-executable proof and its API fixture under one 60-second owner."""
    declared = tool_attributes(["git", "jq"])
    wrapper = "//bazel/go:wrapper.sh"
    check = "//packages/envoy/scripts:require_one_go_test_pass"
    runner = ":content-cutover-run.sh"
    held = data + declared.data + [builds, inner, fixture, wrapper, check, runner]
    capped = go_case_cap(name, declared.env, held, None)
    env = dict(capped.env)
    env.update({
        "CONTENT_CUTOVER_BUILDS": "$(rlocationpath %s)" % builds,
        "CONTENT_CUTOVER_CHECK": "$(rlocationpath %s)" % check,
        "CONTENT_CUTOVER_FIXTURE": "$(rlocationpath %s)" % fixture,
        "CONTENT_CUTOVER_WRAPPER": "$(rlocationpath %s)" % wrapper,
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % runner,
    })
    service_runner_test(
        name = name,
        runner = "//bazel/tools:with-tools.sh",
<<<<<<< 05a4f6ee
        args = ["$(rlocationpath %s)" % inner, "-test.run", "^TestTheContentCutoverMatchesTheMainBuild$$"],
||||||| d853902591c6066fe414bd7f2036c97f2a665487
        args = ["-test.run", "^TestTheContentCutoverMatchesTheMainBuild$$"],
=======
        args = ["-test.run", "^%s$$" % test],
>>>>>>> origin/legion/i19-e812
        data = capped.data + ["//bazel/tools:with-tools.sh"],
        env = env,
        tags = ["manual", "external", "release-comparison", "x86_64", "go-case-cap"],
        deadline = 60,
        services = ["postgres"],
        caller = "content_cutover_test //%s:%s" % (native.package_name(), name),
        size = "small",
        timeout = "short",
        shard_count = 1,
    )
