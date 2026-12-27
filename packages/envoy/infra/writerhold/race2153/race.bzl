"""The writerhold and buckets race tests, linked to nats-server v2.15.3 in place of the release the
infra module requires.

race_2153_binaries builds the packages' race test binaries once, in one action Bazel caches
(build.sh): the module alone (GOWORK=off) with a copy of its go.mod that replaces nats-server by
v2.15.3, every module read from @go_module_proxy, which holds v2.15.3 through
bazel/tools/nats-server-modules/v2.15.3, and no network. Its C compiler is Zig's, which the race
detector's cgo needs, as forced_order_binaries' (packages/envoy/scripts/forced-order.bzl).

race_2153_tests runs one package's binary in small targets (run.sh): one for each part of the
package's own go_test, with that part's args, and one for the rest, with the -test.skip it is
given. A test moved between the package's parts moves between these targets too, and each target
fails unless each selected top-level test and declared subtest passes and no test skips.

The runtime tests are manual: the hub runs a later release, so CI builds and runs none of them,
and a run names each one."""

load("//bazel/go:required_cases.bzl", "selected_cases_check")
load("//bazel/sh:defs.bzl", "deadline_test")

def _race_2153_binaries_resources(_os, _inputs_size):
    return {"cpu": 4, "memory": 3300}

def _race_2153_binaries_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run(
        executable = ctx.executable._build,
        arguments = [
            sdk.go.path,
            ctx.file._cc.path,
            ctx.file._zig.path,
            ctx.file._proxy.path,
            ctx.file.tree.path,
            ctx.attr.module,
            output.path,
        ] + ctx.attr.packages,
        inputs = depset(
            [sdk.go, sdk.root_file, sdk.package_list, ctx.file.tree, ctx.file._proxy, ctx.file._cc, ctx.file._zig] + ctx.files._zig_lib,
            transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers],
        ),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "Race2153Binaries",
        resource_set = _race_2153_binaries_resources,
        progress_message = "Building the nats-server v2.15.3 race tests of %{label}",
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

race_2153_binaries = rule(
    implementation = _race_2153_binaries_impl,
    attrs = {
        "module": attr.string(
            mandatory = True,
            doc = "The directory of the Go module the packages are in, from the root.",
        ),
        "packages": attr.string_list(
            mandatory = True,
            doc = "The packages to build race test binaries of, from the module's directory (./writerhold).",
        ),
        "tree": attr.label(
            allow_single_file = True,
            mandatory = True,
            doc = "A go_source_tree of the packages' go_srcs and //:go_work.",
        ),
        "_build": attr.label(default = "//packages/envoy/infra/writerhold/race2153:build.sh", executable = True, cfg = "exec", allow_single_file = True),
        "_cc": attr.label(default = "//bazel/tools:zig-cc.sh", allow_single_file = True, cfg = "exec"),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_zig": attr.label(default = "//bazel/tools:zig", allow_single_file = True, cfg = "exec"),
        "_zig_lib": attr.label(default = "//bazel/tools:zig_lib", cfg = "exec"),
    },
    toolchains = ["@rules_go//go:toolchain"],
    doc = "A directory of each package's race test binary, <package>.test, linked to nats-server v2.15.3.",
)

def race_2153_tests(binaries, module, package, runs, rest, skip, required, shards = 1):
    """The race tests of one package of race_2153_binaries, each small with a 60 s deadline.

    Args:
      binaries: the race_2153_binaries target.
      module: its module.
      package: the package, one of its packages, from the module's directory (writerhold).
      runs: the parts of the package's go_test, each name mapped to its args; each part's test is
        race2153_<name>, run with those args.
      rest: the name of the test that runs what no part of runs does.
      skip: the -test.skip argument of rest: the package's go_test's own, and any test that holds only
        for the server the infra module links.
      required: each part's required cases, from the package's selected-case declaration.
      shards: how many targets the other tests are dealt over, as go_test's shards deals them:
        rest runs the first shard, and <rest>_shard_<n> shard n.
    """
    tests = {"race2153_" + part: args for part, args in runs.items()}
    cases = {"race2153_" + part: required[part] for part in runs}
    check = ":" + package + "_race2153_parts_check"
    adapter = "@rules_go//go/tools/bzltestutil/caprunner"
    selected_cases_check(
        name = package + "_race2153_parts_check",
        cases = cases,
    )
    for shard in range(1, shards + 1):
        name = rest if shard == 1 else "%s_shard_%d" % (rest, shard)
        tests[name] = ["-test.skip", skip] + (["-shard", "%d/%d" % (shard, shards)] if shards > 1 else [])
    for name, args in tests.items():
        checked = [
            "-adapter",
            "$(rlocationpath %s)" % adapter,
            "-check",
            "$(rlocationpath %s)" % check,
        ] if name in cases else []
        deadline_test(
            name = name,
            src = "run.sh",
            size = "small",
            deadline = 60,
            args = ["$(rootpath %s)" % binaries, module, package] + checked + args,
            data = [
                binaries,
                "//%s/%s:test_files" % (module, package),
            ] + ([adapter, check] if checked else []),
            services = ["postgres"],
            tags = [
                "manual",
                "no-sandbox",
                "requires-network",
            ],
        )
