"""Prebuilt disclosure proofs, with an isolated PostgreSQL service and pinned historical source."""

load("@rules_itest//:itest.bzl", "ServiceTestLauncherInfo", "service_test_binary")
load("@rules_shell//shell:sh_binary.bzl", "sh_binary")
load("//bazel/go:defs.bzl", "go_tagged_inner")
load("//bazel/go:services.bzl", "SERVICES", "service_env")
load("//bazel/go:srcs.bzl", "go_source_tree", "go_srcs")

_REVISION = "cd8b69e8f5daf7356720aa54f83f85ff807baef1"
_DATA = "testdata/references-disclosure-oracle/"

_HistoricalSourceInfo = provider(fields = ["archive", "proxy", "receipt"])

def _resources(_os, _inputs_size):
    return {"cpu": 3, "memory": 7200}

def _sdk_inputs(sdk, files):
    return depset(files + [sdk.go, sdk.root_file, sdk.package_list], transitive = [sdk.tools, sdk.srcs, sdk.libs, sdk.headers])

def _historical_source_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    archive = ctx.actions.declare_file(ctx.label.name + "/source.tar")
    proxy = ctx.actions.declare_directory(ctx.label.name + "/goproxy")
    receipt = ctx.actions.declare_file(ctx.label.name + "/source.txt")
    ctx.actions.run_shell(
        command = "exec bash \"$@\"",
        arguments = [ctx.file._script.path, "source", ctx.file._git.path, sdk.go.path, ctx.file._downloader.path, ctx.file._pinned.path, _REVISION, archive.path, proxy.path, receipt.path],
        inputs = depset(
            [ctx.file._script, ctx.file._downloader, ctx.file._pinned, ctx.file._git],
            transitive = [_sdk_inputs(sdk, []), ctx.attr._git[DefaultInfo].default_runfiles.files],
        ),
        outputs = [archive, proxy, receipt],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"no-remote-exec": "1", "requires-network": "1"},
        mnemonic = "ReferencesOracleSource",
        progress_message = "Fetching reference oracle source at " + _REVISION,
    )
    return [
        DefaultInfo(files = depset([archive, proxy, receipt])),
        _HistoricalSourceInfo(archive = archive, proxy = proxy, receipt = receipt),
    ]

_historical_source = rule(
    implementation = _historical_source_impl,
    attrs = {
        "_script": attr.label(default = ":references_oracle_build.sh", allow_single_file = True),
        "_git": attr.label(default = "//bazel/tools:git", allow_single_file = True, cfg = "exec"),
        "_downloader": attr.label(default = "//bazel/go:module-proxy.sh", allow_single_file = True),
        "_pinned": attr.label(default = "//bazel/tools:go-module-pinned.sh", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _historical_binary_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    source = ctx.attr.source[_HistoricalSourceInfo]
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = "exec bash \"$@\"",
        arguments = [ctx.file._script.path, "base", sdk.go.path, source.archive.path, source.proxy.path, source.receipt.path, ctx.file.driver.path, ctx.file.compatibility.path, output.path],
        inputs = _sdk_inputs(sdk, [ctx.file._script, source.archive, source.proxy, source.receipt, ctx.file.driver, ctx.file.compatibility]),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "ReferencesOracleBase",
        progress_message = "Compiling historical reference oracle %{label}",
        resource_set = _resources,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_historical_binary = rule(
    implementation = _historical_binary_impl,
    attrs = {
        "source": attr.label(mandatory = True, providers = [_HistoricalSourceInfo]),
        "driver": attr.label(mandatory = True, allow_single_file = [".go"]),
        "compatibility": attr.label(mandatory = True, allow_single_file = [".sh"]),
        "_script": attr.label(default = ":references_oracle_build.sh", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _name_binary_impl(ctx):
    sdk = ctx.toolchains["@rules_go//go:toolchain"].sdk
    output = ctx.actions.declare_directory(ctx.label.name)
    ctx.actions.run_shell(
        command = "exec bash \"$@\"",
        arguments = [ctx.file._script.path, "names", sdk.go.path, ctx.file.source.path, ctx.file._proxy.path, ctx.file.probe.path, ctx.file.driver.path, ctx.file.mutation.path if ctx.file.mutation else "", output.path],
        inputs = _sdk_inputs(sdk, [ctx.file._script, ctx.file.source, ctx.file._proxy, ctx.file.probe, ctx.file.driver] + ctx.files.mutation),
        outputs = [output],
        env = {"PATH": "/usr/bin:/bin"},
        execution_requirements = {"block-network": "1"},
        mnemonic = "ReferencesNameProbe",
        progress_message = "Compiling disposable naming probe %{label}",
        resource_set = _resources,
    )
    return [DefaultInfo(files = depset([output]), runfiles = ctx.runfiles(files = [output]))]

_name_binary = rule(
    implementation = _name_binary_impl,
    attrs = {
        "source": attr.label(mandatory = True, allow_single_file = True),
        "probe": attr.label(mandatory = True, allow_single_file = [".patch"]),
        "driver": attr.label(mandatory = True, allow_single_file = [".go"]),
        "mutation": attr.label(allow_single_file = [".patch"]),
        "_proxy": attr.label(default = "@go_module_proxy//:proxy", allow_single_file = True),
        "_script": attr.label(default = ":references_oracle_build.sh", allow_single_file = True),
    },
    toolchains = ["@rules_go//go:toolchain"],
)

def _service_run_impl(ctx):
    service = ctx.attr.service
    launcher = service[ServiceTestLauncherInfo]
    executable = ctx.actions.declare_file(ctx.label.name)
    ctx.actions.write(executable, """#!/usr/bin/env bash
set -euo pipefail
runfiles=$(readlink -f "${RUNFILES_DIR:-$0.runfiles}")
export RUNFILES_DIR="$runfiles" TEST_SRCDIR="$runfiles" TEST_WORKSPACE=%s
export TEST_TMPDIR=${TEST_TMPDIR:-$(mktemp -d)}
export TEST_TARGET=%s XML_OUTPUT_FILE="$TEST_TMPDIR/service.xml"
cd "$runfiles/%s"
exec timeout --signal=TERM --kill-after=30s %d "$runfiles/%s/%s" "$@"
""" % (ctx.workspace_name, ctx.label, ctx.workspace_name, ctx.attr.seconds, ctx.workspace_name, launcher.launcher.short_path), is_executable = True)
    return [
        DefaultInfo(executable = executable, runfiles = ctx.runfiles(files = [launcher.launcher]).merge(service[DefaultInfo].default_runfiles)),
        RunEnvironmentInfo(environment = launcher.environment, inherited_environment = launcher.inherited_environment),
    ]

_service_run = rule(
    implementation = _service_run_impl,
    executable = True,
    attrs = {
        "service": attr.label(mandatory = True, providers = [ServiceTestLauncherInfo]),
        "seconds": attr.int(mandatory = True),
    },
)

def _proof(name, mode, data, env):
    service = "postgres" if mode == "oracle" else "postgres_dispatch"
    sh_binary(
        name = name + "_runner",
        srcs = [_DATA + "bazel-run.sh"],
        data = data + [_DATA + "run.sh", _DATA + "run-names.sh"],
        env = env | {"DISCLOSURE_PROOF_MODE": mode},
        tags = ["ci-service-inner", "manual"],
        testonly = True,
    )
    service_test_binary(
        name = name + "_service",
        test = ":" + name + "_runner",
        services = [SERVICES[service].label],
        data = [],
        env = service_env(name, [service], {}),
        tags = ["ci-service-inner", "manual"],
        testonly = True,
    )
    _service_run(name = name, service = ":" + name + "_service", seconds = 7200 if mode == "oracle" else 1200, tags = ["manual"], testonly = True)

def references_disclosure_proofs(of):
    """Declare the source-built executables and the two prebuilt-only proof entry points.

    Args:
      of: the ordinary API test whose source and dependency lists compile the tagged driver.
    """
    go_tagged_inner(name = "references_disclosure_head_binary", of = of, tag = "referenceoracle", data = [], standalone = True)
    sh_binary(
        name = "references_disclosure_head",
        srcs = ["//bazel/go:by-hand.sh"],
        data = [":references_disclosure_head_binary"],
        args = [
            "$(rootpath :references_disclosure_head_binary)",
            "-test.run",
            "^TestEachDisclosureFormAnswersAsTheWholeRead$$",
            "-test.v",
        ],
        tags = ["manual"],
        testonly = True,
    )
    _historical_source(name = "references_disclosure_source", tags = ["manual"], testonly = True)
    _historical_binary(
        name = "references_disclosure_base",
        source = ":references_disclosure_source",
        driver = "references_disclosure_oracle_test.go",
        compatibility = "references_oracle_compatibility.sh",
        tags = ["manual"],
        testonly = True,
    )
    go_srcs(
        name = "references_names_go_sources",
        deps = [":" + of],
        tags = ["manual"],
        testonly = True,
    )
    go_source_tree(
        name = "references_names_source",
        srcs = [":references_names_go_sources", "//:go_work"],
        tags = ["manual"],
        testonly = True,
    )
    for suffix, mutation in [("green", None), ("plain", "name-all-plain-candidates.patch"), ("class", "name-all-class-candidates.patch"), ("counts", "name-count-candidates.patch")]:
        _name_binary(
            name = "references_names_" + suffix,
            source = ":references_names_source",
            probe = _DATA + "name-probe.patch",
            driver = _DATA + "references_name_probe_test.go",
            mutation = _DATA + mutation if mutation else None,
            tags = ["manual"],
            testonly = True,
        )
    _proof(
        name = "references_disclosure_oracle",
        mode = "oracle",
        data = [":references_disclosure_base", ":references_disclosure_head_binary"],
        env = {
            "DISCLOSURE_BUILD_BASE": "$(rootpath :references_disclosure_base)",
            "DISCLOSURE_BUILD_HEAD": "$(rootpath :references_disclosure_head_binary)",
        },
    )
    _proof(
        name = "references_disclosure_names",
        mode = "names",
        data = [":references_names_" + suffix for suffix in ["green", "plain", "class", "counts"]],
        env = {"DISCLOSURE_BUILD_" + suffix.upper(): "$(rootpath :references_names_" + suffix + ")" for suffix in ["green", "plain", "class", "counts"]},
    )
