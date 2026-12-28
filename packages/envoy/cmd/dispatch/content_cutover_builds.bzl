"""The explicit content comparison's recorded Git history and offline executable builds."""

load("@rules_go//go:def.bzl", "go_test_binary")
load("//bazel/go:defs.bzl", "anchored", "go_case_cap")
load("//bazel/sh:defs.bzl", "service_runner_test")
load("//bazel/tools:defs.bzl", "tool_attributes")

_INPUTS = ["history.bundle", "HEAD_SHA", "MAIN_SHA", "BASELINE_SHA"]

_INPUTS_FLAG = "//packages/envoy/cmd/dispatch:content_cutover_inputs"

_MISSING = """content-cutover-build: the content comparison's inputs are missing: %s
Stage them and pass --%s, as packages/envoy/cmd/dispatch/compatibility-testing.md says.
"""

def _content_cutover_resources(_os, _inputs):
    return {"cpu": 2, "memory": 2048}

def _content_cutover_builds_impl(ctx):
    output = ctx.actions.declare_directory(ctx.label.name)
    staged = {file.basename: file for file in ctx.files._inputs}
    missing = [name for name in _INPUTS if name not in staged]
    if missing:
        ctx.actions.run_shell(
            command = "printf '%s' \"$1\" >&2; exit 1",
            arguments = [_MISSING % (", ".join(missing), _INPUTS_FLAG)],
            outputs = [output],
            mnemonic = "ContentCutoverInputs",
            progress_message = "Reading the staged inputs of %{label}",
        )
        return [DefaultInfo(files = depset([output]))]
    inputs = [staged[name] for name in _INPUTS]
    sources = {}
    for file in ctx.files.srcs:
        if not file.is_source or file.short_path.startswith("../"):
            fail("%s: content comparison source %s must be a main-repository source file" % (ctx.label, file.short_path))
        sources[file.path] = file
    listing = ctx.actions.declare_file(ctx.label.name + ".files")
    ctx.actions.write(listing, "".join([path + "\n" for path in sorted(sources.keys())]))
    toolchain = ctx.toolchains["@rules_go//go:toolchain"]
    sdk = toolchain.sdk
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._proxy.path,
        ] + [file.path for file in inputs] + [
            listing.path,
            output.path,
            ctx.file._git.path,
        ],
        inputs = depset(
            [listing, ctx.file._proxy, sdk.go, sdk.root_file, sdk.package_list] + inputs + sources.values(),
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
        "srcs": attr.label_list(allow_files = True, mandatory = True),
        "_build": attr.label(default = "//packages/envoy/cmd/dispatch:content-cutover-build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_git": attr.label(default = "//bazel/tools:git", cfg = "exec", allow_single_file = True),
        "_inputs": attr.label(default = _INPUTS_FLAG, allow_files = True),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "Offline cached builds of actual recorded head and merge-base, refusing declared sources that differ from the recorded head.",
)

def content_cutover_fixture(name, of, visibility):
    """Compile the tests of the go_test `of`, written before it in this package, with the tag `basebuild`.

    It is `manual`, a tag that go_tagged_inner cannot set, since only content_cutover_test runs it.
    """
    build = native.existing_rule(of + "_inner")
    go_test_binary(
        name = name,
        srcs = build["srcs"],
        embed = build.get("embed", []),
        embedsrcs = build.get("embedsrcs", []),
        deps = build.get("deps", []),
        x_defs = dict(build.get("x_defs", {})),
        gc_goopts = build.get("gc_goopts", []),
        gotags = ["basebuild"],
        target_compatible_with = build.get("target_compatible_with", []),
        tags = ["manual"],
        testonly = True,
        visibility = visibility,
    )

def content_cutover_test(name, tests, builds, inner, fixture, data = []):
    """Run tests of the explicit two-executable proof in one process, beside its API fixture.

    It takes no deadline: service_runner_test would then add a `<name>_service` executable without
    the `manual` tag, and a wildcard would build the data it holds. `--test_timeout` bounds the
    test, or Bazel's 60 seconds without it.
    """
    declared = tool_attributes(["git", "jq"])
    wrapper = "//bazel/go:wrapper.sh"
    check = "//packages/envoy/scripts:required_cases_check"
    runner = ":content-cutover-run.sh"
    held = data + declared.data + [builds, inner, fixture, wrapper, check, runner]
    capped = go_case_cap(name, declared.env, held, None)
    env = dict(capped.env)
    env.update({
        "CONTENT_CUTOVER_BUILDS": "$(rlocationpath %s)" % builds,
        "CONTENT_CUTOVER_CHECK": "$(rlocationpath %s)" % check,
        "CONTENT_CUTOVER_FIXTURE": "$(rlocationpath %s)" % fixture,
        "CONTENT_CUTOVER_INNER": "$(rlocationpath %s)" % inner,
        "CONTENT_CUTOVER_WRAPPER": "$(rlocationpath %s)" % wrapper,
        "LEGION_WRAPPED_TEST": "$(rlocationpath %s)" % runner,
    })
    service_runner_test(
        name = name,
        runner = "//bazel/tools:with-tools.sh",
        args = ["-test.run", anchored(tests)],
        data = capped.data + ["//bazel/tools:with-tools.sh"],
        env = env,
        tags = ["manual", "external", "release-comparison", "x86_64", "go-case-cap"],
        deadline = None,
        inner_tags = ["manual"],
        services = ["postgres"],
        caller = "content_cutover_test //%s:%s" % (native.package_name(), name),
        size = "small",
        timeout = "short",
        shard_count = 1,
    )
