"""The release checks: the release scripts' harnesses, the cross-built release binaries, their
third-party notices and the version paths of the legion release.

Each is a target of //.github/scripts: its BUILD.bazel calls release_targets()."""

load("@rules_go//go:def.bzl", "go_binary", "go_cross_binary")
load("//bazel/go:srcs.bzl", "go_srcs")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test", "with_tools_test")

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
    # with, the declared PyYAML workflow_conditions.py reads and the declared tar the release
    # tarball cases pack and read with, in the sandbox: no case reaches the network, so the result
    # is reused until an input changes.
    tool_harness_test(
        name = "release_push_test",
        timeout = "long",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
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
            "pyyaml",
            "tar",
        ],
    )

    # Job test-arm64: push-tag's pinned host keys against GitHub itself. Its host-key cases push
    # over SSH to github.com:22, and its pinned-keys case asks GitHub's API (gh api meta), each
    # where the network reaches them: requires-network, so its result is never reused from the
    # cache.
    harness_test(
        name = "release_push_host_keys_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        src = "release-push-host-keys.test.sh",
        data = [
            "release-push.sh",
            "test-lib.sh",
            "//:.github/private-names.toml",
        ],
        tags = ["requires-network"],
    )

    # Job test-arm64: the release version bump.
    harness_test(
        name = "release_bump_test",
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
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
        timeout = "moderate",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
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
        timeout = "moderate",
        src = "check-release-credentials.test.sh",
        data = [
            "check-release-credentials.sh",
            "shell_commands.py",
            "test-lib.sh",
            "workflow_conditions.py",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the legion release path check and the legion build it asks. It runs the
    # declared go's go list (the go tool: the SDK go.work selects, with caches of this test's own)
    # over scratch modules of its own, which require no module, so it runs in the sandbox, and
    # Bazel reuses its result until an input changes.
    tool_harness_test(
        name = "check_legion_release_paths_test",
        timeout = "moderate",
        src = "check-legion-release-paths.test.sh",
        data = [
            "check-legion-release-paths.sh",
            "gh-read.sh",
            "release-build-legion.sh",
            "release-bump.sh",
            "release-push.sh",
            "test-lib.sh",
        ],
        tools = ["go"],
    )

    # Job test-arm64: the legion release path check and the legion build it asks, its second
    # harness. Its build cases run the declared go's go build for linux/amd64 and darwin/arm64 over
    # a scratch module of its own, with a build cache of this test's own, in the sandbox, as
    # check_legion_release_paths_test above, and pack and list each target's archive with the
    # declared tar.
    tool_harness_test(
        name = "release_build_legion_test",
        timeout = "moderate",  # longest passing run in CI 2026-12-13 to 18: 33.7 s
        src = "release-build-legion.test.sh",
        data = [
            "release-build-legion.sh",
            "release-push.sh",
            "test-lib.sh",
        ],
        tools = [
            "go",
            "tar",
        ],
    )

    # Job test-arm64: every changelog fragment renders (release-push.sh fold-check over the packages
    # .github/changelog-packages lists). Not a harness: the check, over the fragments each listed
    # package's HEAD holds (it lists them with git), so it runs in the checkout. It renders them
    # with the changie on PATH (.github/actions/install-changie).
    harness_test(
        name = "release_push_fold_check",
        timeout = "moderate",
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

    # The release commands go-release-notices.sh writes the notices of: their go_srcs declare the Go
    # sources the notices read, compiling nothing.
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
    # cross-built commands compile", into the run's own directory. Bazel builds the cross-built
    # commands above before the test starts; the test checks that they are the ones the target lists
    # and release-build-legion.sh name, then writes the notices. checkout.sh runs it in the tree of
    # the files declared here (source_tree), where the declared go (the go tool) loads every release
    # binary's packages from the declared module proxy and go-licenses is the go_licenses tool's,
    # built from its pinned module: no host go, no download, so it runs in the sandbox, and Bazel
    # reuses its result until an input changes. Its data are the files the notices read, so a change
    # to a Go package a release command links, a module file, a target list or the scripts reaches
    # it. The records of the binaries it is handed are runfiles, named as checkout.sh expands
    # ${TEST_SRCDIR}.
    with_tools_test(
        name = "go_release_notices",
        timeout = "long",
        args = [
            ".github/scripts/go-release-notices.sh",
            "$${TEST_TMPDIR}/notices",
        ] + [
            "$${TEST_SRCDIR}/$(rlocationpath :release-binaries/%s_%s)" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        data = _RELEASE_PUSH + [
            "go-release-notices.sh",
            ":go_release_notices_go_srcs",
            "//:.github/agent-secrets-client-targets.json",
            "//:.github/envoy-infra-targets.json",
            "//:bazel_pins",
            "//:go_work",
            # go-third-party-notices.sh copies the LICENSE of internal/natschart, and each NOTICE
            # file beside it, into the notices of pulumi-resource-envoy-infra, which links that
            # package, and the LICENSE of internal/dispatch/specform/ste into the notices of a
            # command that links that one.
            "//packages/envoy/infra/internal/natschart:all_files",
            "//packages/envoy/internal/dispatch/specform/ste:all_files",
            # Every file of the infra module, so `go list ./cmd/...` there names each of its
            # commands, a command added later among them, which the check then holds to the list of
            # commands built here.
            "//packages/envoy/infra:tree",
            "//scripts:go-third-party-notices.sh",
            # go-third-party-notices.sh holds the go_licenses tool to the release this module
            # requires.
            "//tools:pinned_go_licenses",
        ] + [
            ":release-binaries/%s_%s" % (command, target.replace("/", "_"))
            for command, binary, target in _RELEASE_BINARIES
        ],
        env = {"LEGION_RELEASE_LDFLAGS": " ".join(["-X %s=%s" % item for item in _LEGION_RELEASE_X_DEFS.items()])},
        test = "//bazel/sh:checkout.sh",
        tools = [
            "go",
            "go_licenses",
            "source_tree",
        ],
    )

    # Job test-arm64: "Check the legion release's version paths cover every package the binary
    # links". checkout.sh runs the check in the tree of the files declared here, made a git
    # repository of one commit (source_tree_git): the declared go (the go tool) lists legion's
    # packages there for each release target, from the declared module proxy, and git lists the
    # files of that commit release.yaml's version paths cover, so no host go and no download, in
    # the sandbox, and Bazel reuses its result until an input changes. Its data are the files the
    # step reads, legion's Go among them; a source file legion links that they do not declare is
    # not in the tree, so go list fails rather than the check reading past it.
    with_tools_test(
        name = "check_legion_release_paths",
        timeout = "long",  # main's timeout kept: its package changed after the measurement, and no run has passed the current tree
        args = [".github/scripts/check-legion-release-paths.sh"],
        data = _RELEASE_PUSH + [
            "check-legion-release-paths.sh",
            "//:.github/workflows/release.yaml",
            "//:bazel_pins",
            "//:go_work",
            "//packages/daemon:legion_go_srcs",
        ],
        test = "//bazel/sh:checkout.sh",
        tools = [
            "go",
            "source_tree_git",
        ],
    )
