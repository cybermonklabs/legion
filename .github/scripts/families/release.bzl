"""The release checks: the release scripts' harnesses, the cross-built release binaries, their
third-party notices and the version paths of the legion release.

Each is a target of //.github/scripts: its BUILD.bazel calls release_targets()."""

load("@rules_go//go:def.bzl", "go_binary", "go_cross_binary")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def _notice_platforms_impl(_settings, _attr):
    return {
        platform: {"//command_line_option:platforms": "@rules_go//go/toolchain:" + platform}
        for platform in ["darwin_amd64", "darwin_arm64", "linux_amd64", "linux_arm64"]
    }

_notice_platforms = transition(
    implementation = _notice_platforms_impl,
    inputs = [],
    outputs = ["//command_line_option:platforms"],
)

def _notice_sources_impl(ctx):
    files = depset(transitive = [
        target[DefaultInfo].files
        for target in ctx.split_attr.sources.values()
    ])
    return [DefaultInfo(files = files, runfiles = ctx.runfiles(transitive_files = files))]

_notice_sources = rule(
    implementation = _notice_sources_impl,
    attrs = {
        "sources": attr.label(cfg = _notice_platforms, mandatory = True),
        "_allowlist_function_transition": attr.label(
            default = "@bazel_tools//tools/allowlists/function_transition_allowlist",
        ),
    },
)

# The scripts the release checks below run beside their own, and the files those read: the legion
# targets release-push.sh prints, and the private-name rules it reads.
_RELEASE_PUSH = [
    "check-private-names.sh",
    "release-build-legion.sh",
    "release-push.sh",
    "//:.github/changelog-packages",
    "//:.github/go-release-targets.json",
    "//:.github/private-names.toml",
    "//:.github/workflows/private-names.yaml",
]

# The release targets of each command go_release_notices builds: the legion list of
# .github/go-release-targets.json, .github/agent-secrets-client-targets.json and
# .github/envoy-infra-targets.json, which a BUILD file cannot read. go-release-notices.sh fails,
# naming the difference, when a list and the binaries built here differ.
_LEGION_RELEASE_TARGETS = [
    "linux/amd64",
    "linux/arm64",
    "darwin/amd64",
    "darwin/arm64",
]

_AGENT_SECRETS_CLIENT_TARGETS = [
    "darwin/amd64",
    "darwin/arm64",
]

_ENVOY_INFRA_TARGETS = [
    "linux/amd64",
    "linux/arm64",
    "darwin/amd64",
    "darwin/arm64",
]

# The -X list that release-build-legion.sh's link mode links legion with (release_ldflags with its
# placeholder values), in its order. go-release-notices.sh holds the mode's go command to this list
# (LEGION_RELEASE_LDFLAGS below), so an -X the release gains fails the check until it is linked here.
_LEGION_RELEASE_X_DEFS = {
    "main.revision": "0000000000000000000000000000000000000000",
    "main.release": "v0.0.0",
    "main.piLegionVersion": "0.0.0",
    "main.piEnvoyVersion": "0.0.0",
    "github.com/sjawhar/legion/daemon/internal/api.contractOrder": "v1:",
}

# Each command the releases cross-compile and no other target compiles for every release target:
# legion (release.yaml), the darwin agent-secrets client (release-envoy-listener.yaml) and every
# command of packages/envoy/infra/cmd (release-envoy-infra.yaml), as (command, binary, target).
# Each is built for the target's rules_go platform, which has cgo off, as each of those release
# builds sets CGO_ENABLED=0. These are Bazel actions, cached as any other, so a change compiles
# again only the packages it touches, for each platform. A test's host go has no build cache that
# holds these platforms' packages, and compiling them all there takes longer than the test's timeout.
_RELEASE_BINARIES = [
    ("legion", ":legion_release", target)
    for target in _LEGION_RELEASE_TARGETS
] + [
    ("cipher", "//packages/envoy/cmd/cipher", target)
    for target in _AGENT_SECRETS_CLIENT_TARGETS
] + [
    (command, "//packages/envoy/infra/cmd/" + command, target)
    for command in [
        "envoy-infra",
        "pulumi-resource-envoy-infra",
    ]
    for target in _ENVOY_INFRA_TARGETS
]

def release_targets():
    """Declares the targets."""
    # Job test-arm64: the release scripts, with the declared changie the fold-notes cases render
    # with, the declared PyYAML workflow_conditions.py reads, and the pinned git, jq and ssh-keygen
    # (bazel/tools/alpine_tools.bzl, the jq row) the cases' repositories, rewrites and deploy key
    # run, in the sandbox: no case reaches the network, so the result is reused until an input
    # changes.
    tool_harness_test(
        name = "release_push_test",
        timeout = "long",
        src = "release-push.test.sh",
        data = [
            "ci-tools.sh",
            "gh-read.sh",
            "go-release-notices.sh",
            "release-build-legion.sh",
            "release-bump.sh",
            "release-push.sh",
            "test-lib.sh",
            "workflow_conditions.py",
            "//:.github/ci-tools.yaml",
            "//:.github/private-names.toml",
            "//:.github/workflows/release.yaml",
            "//:.github/workflows/release-envoy-listener.yaml",
            "//packages/pi-legion:.changie.yaml",
        ],
        tools = [
            "changie",
            "git",
            "jq",
            "pyyaml",
            "ssh_keygen",
        ],
    )

    # Job test-arm64: push-tag's pinned host keys against GitHub itself, with the pinned git,
    # ssh-keygen and ssh (bazel/tools/alpine_tools.bzl) the seed repository, the throwaway deploy
    # key and the push need. Its host-key cases push over SSH to github.com:22, and its pinned-keys
    # case asks GitHub's API (gh api meta), each where the network reaches them: requires-network,
    # so its result is never reused from the cache.
    tool_harness_test(
        name = "release_push_host_keys_test",
        src = "release-push-host-keys.test.sh",
        data = [
            "release-push.sh",
            "test-lib.sh",
            "//:.github/private-names.toml",
        ],
        tags = ["requires-network"],
        tools = [
            "git",
            "ssh",
            "ssh_keygen",
        ],
    )

    # Job test-arm64: the release version bump.
    harness_test(
        name = "release_bump_test",
        src = "release-bump.test.sh",
        data = [
            "release-bump.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the changelog fragment warnings, which read each fragment with the declared
    # PyYAML.
    tool_harness_test(
        name = "check_changelog_fragments_test",
        src = "check-changelog-fragments.test.sh",
        data = [
            "check-changelog-fragments.py",
            "edited-migrations-base.sh",
            "test-lib.sh",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the release credential check, which reads the workflows with the declared
    # PyYAML.
    tool_harness_test(
        name = "check_release_credentials_test",
        src = "check-release-credentials.test.sh",
        data = [
            "check-release-credentials.sh",
            "shell_commands.py",
            "test-lib.sh",
            "workflow_conditions.py",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the legion release path check and the legion build it asks. It runs the host
    # go's go list and go build over scratch modules of its own, which write the job's build cache
    # (GOCACHE): the sandbox mounts that read-only, so no-sandbox.
    harness_test(
        name = "check_legion_release_paths_test",
        src = "check-legion-release-paths.test.sh",
        data = [
            "check-legion-release-paths.sh",
            "gh-read.sh",
            "release-build-legion.sh",
            "release-bump.sh",
            "release-push.sh",
            "test-lib.sh",
        ],
        tags = ["no-sandbox"],
    )

    # Job test-arm64: the legion release path check and the legion build it asks, its second
    # harness. Its build cases run the host go's go build for linux/amd64 and darwin/arm64 over a
    # scratch module of its own, which writes the job's build cache (GOCACHE): the sandbox mounts
    # that read-only, so no-sandbox, as check_legion_release_paths_test above.
    harness_test(
        name = "release_build_legion_test",
        src = "release-build-legion.test.sh",
        data = [
            "release-build-legion.sh",
            "release-push.sh",
            "test-lib.sh",
        ],
        tags = ["no-sandbox"],
    )

    # Job test-arm64: every changelog fragment renders (release-push.sh fold-check over the packages
    # .github/changelog-packages lists). Not a harness: the check, over the fragments each listed
    # package's HEAD holds (it lists them with git), so it runs in the checkout. It renders them
    # with the changie on PATH (.github/actions/install-changie).
    harness_test(
        name = "release_push_fold_check",
        src = "release-push.sh",
        args = [
            "fold-check",
            "@.github/changelog-packages",
        ],
        checkout = True,
        data = [
            "ci-tools.sh",
            "//:.github/changelog-packages",
            "//:.github/ci-tools.yaml",
            "//.github/actions/install-changie:all_files",
            "//packages/claude-envoy:changelog",
            "//packages/contracts:changelog",
            "//packages/daemon:changelog",
            "//packages/envoy:changelog",
            "//packages/envoy-client:changelog",
            "//packages/pi-envoy:changelog",
            "//packages/pi-legion:changelog",
        ],
        tags = ["no-sandbox"],
    )

    # go-licenses' pinned module, for the notices' own module tree (MODULE.bazel's
    # @go_module_proxy_notices), which a repository outside this package builds.
    native.filegroup(
        name = "go_licenses_proxy_inputs",
        srcs = ["//tools:pinned_go_licenses"],
        visibility = ["//visibility:public"],
    )

    # The Go sources the notices read: each release command's packages and the repository's
    # packages they import, with the files they embed, as each of the release's four platforms
    # configures them (_notice_sources), since a platform's build constraints and selects choose
    # their own files and imports.
    go_srcs(
        name = "go_release_notices_go_srcs",
        deps = [
            "//packages/daemon/cmd/legion",
            "//packages/envoy/cmd/cipher",
            "//packages/envoy/cmd/cipher-helper",
            "//packages/envoy/cmd/listener",
            "//packages/envoy/infra/cmd/envoy-infra",
            "//packages/envoy/infra/cmd/pulumi-resource-envoy-infra",
        ],
    )

    _notice_sources(
        name = "go_release_notices_all_platform_srcs",
        sources = ":go_release_notices_go_srcs",
    )

    # legion linked with the release's -X list, so a variable the linker refuses to set fails its
    # link.
    go_binary(
        name = "legion_release",
        embed = ["//packages/daemon/cmd/legion:legion_lib"],
        tags = ["manual"],
        x_defs = _LEGION_RELEASE_X_DEFS,
    )

    for command, binary, target in _RELEASE_BINARIES:
        go_cross_binary(
            name = "release_%s_%s" % (command, target.replace("/", "_")),
            platform = "@rules_go//go/toolchain:" + target.replace("/", "_"),
            tags = ["manual"],
            target = binary,
        )

    # Each binary's SHA-256, named <command>_<os>_<arch>, which the test holds in place of the
    # binary: a run whose binaries are in the remote cache then downloads a few bytes for each, not
    # the binary.
    for command, binary, target in _RELEASE_BINARIES:
        native.genrule(
            name = "release_%s_%s_sha256" % (command, target.replace("/", "_")),
            srcs = [":release_%s_%s" % (command, target.replace("/", "_"))],
            outs = ["release-binaries/%s_%s" % (command, target.replace("/", "_"))],
            cmd = "sha256sum < $< | cut -d ' ' -f 1 > $@",
            tags = ["manual"],
        )

    # Job test-arm64: "Check every Go release archive's third-party notices can be written and the
    # cross-built commands compile", into the run's own directory, in the sandbox. Bazel builds the
    # cross-built commands above before the test starts; the test checks that they are the ones the
    # target lists and release-build-legion.sh name, then writes the notices with the declared go,
    # whose modules, go-licenses' among them, come from the declared tree @go_module_proxy_notices,
    # and the declared jq. Its data are the files the notices read, so a change to a Go package a
    # release command links on any of its platforms, a module file, a target list or the scripts
    # reaches it, and @go_notices_commands lists every command source go list would read below
    # packages/envoy/infra/cmd, so a command added there is in its copy.
    tool_harness_test(
        name = "go_release_notices",
        timeout = "long",
        src = "go-release-notices.sh",
        args = [
            "$(rlocationpath :release-binaries/%s_%s)" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        data = _RELEASE_PUSH + [
            ":go_release_notices_all_platform_srcs",
            "@go_notices_commands//:manifest",
            "//:.github/agent-secrets-client-targets.json",
            "//:.github/envoy-infra-targets.json",
            "//:go_work",
            # The infra module's every file: go list ./cmd/... names every command below cmd/, one
            # no target lists yet among them.
            "//packages/envoy/infra:tree",
            # go-third-party-notices.sh copies the LICENSE of internal/dispatch/specform/ste and of
            # internal/natschart, and each NOTICE file beside them, into the notices of the commands
            # that link those packages.
            "//packages/envoy/internal/dispatch/specform/ste:all_files",
            "//packages/envoy/infra/internal/natschart:all_files",
            "//scripts:go-third-party-notices.sh",
            # go-third-party-notices.sh builds go-licenses from it.
            "//tools:pinned_go_licenses",
        ] + [
            ":release-binaries/%s_%s" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        env = {
            "LEGION_NOTICES_BAZEL": "1",
            "LEGION_NOTICES_MANIFEST": "$(rlocationpath @go_notices_commands//:manifest)",
            "LEGION_RELEASE_LDFLAGS": " ".join(["-X %s=%s" % item for item in _LEGION_RELEASE_X_DEFS.items()]),
        },
        # In a network namespace of its own where the sandbox gives one: no go command reaches
        # past the declared module tree.
        tags = ["block-network"],
        tools = [
            "cc",
            "go_notices",
            "jq",
        ],
    )

    # Job test-arm64: "Check the legion release's version paths cover every package the binary
    # links". The host go lists legion's packages for each release target, fetching the modules the
    # job's module cache lacks, and git lists the files release.yaml's version paths cover:
    # no-sandbox, requires-network. Its data are the files the step reads, legion's Go among them.
    harness_test(
        name = "check_legion_release_paths",
        timeout = "long",
        src = "check-legion-release-paths.sh",
        checkout = True,
        data = _RELEASE_PUSH + [
            "//:.github/workflows/release.yaml",
            "//:go_work",
            "//packages/daemon:legion_go_srcs",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )
