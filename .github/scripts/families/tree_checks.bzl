"""The lint checks over the tree, the private-name check and the checks that compare a change with
its base, each with its harnesses.

Each is a target of //.github/scripts: its BUILD.bazel calls tree_checks_targets()."""

load("//bazel:shellcheck.bzl", "shellcheck_results")
load("//bazel:tree_files.bzl", "tree_files")
load("//bazel/bun:defs.bzl", "bun_script_test")
load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

# Checks that read the whole tree: each looks for its files at any path (a Dockerfile, an
# action.yml, a Bun install, a tool address in CI's reach), so its data is every file, and a file
# that a narrower list left out would pass unread.
_TREE_CHECKS = {
}

# Checks that read the files and directories their scripts name, each with those files as its
# data, so a change to any other file leaves its result cached. A named file a target lacks is a
# missing label, which fails the build; a directory is a package's glob of the files the script
# reads under it, which fails the build when it matches none; a workspace manifest missing from
# //:bun_install_inputs fails check-zod-version.sh by name; and a local action of a release
# workflow missing from check_release_credentials's data is one the check cannot read, which it
# refuses in a credentialed job.
_FILE_CHECKS = {
    # "Check the browser image's Playwright is the one bun.lock resolves"
    "check_playwright_version": ("check-playwright-version.sh", [
        "ci_images.py",
        "//:.github/ci-images.yaml",
        "//:.github/docker/browser.Dockerfile",
        "//:bun.lock",
    ]),
    # "Check every manifest names the one exact zod": package.json and each workspace's manifest.
    "check_zod_version": ("check-zod-version.sh", ["//:bun_install_inputs"]),
    # "Check every Claude Code pin is a release recovery's coverage list holds": the two pins and
    # the list.
    "check_claude_code_pin": ("check-claude-code-pin.sh", [
        "//:.claude-code-pin",
        "//packages/daemon:docker/claude-code/package-lock.json",
        "//packages/daemon/internal/claudebridge:coverage-versions.json",
    ]),
    # "Check the saved gh help is the worker image's gh"
    "check_gh_version": ("check-gh-version.sh", [
        "//packages/daemon:docker/worker.Dockerfile",
        "//packages/daemon/cmd/legion:testdata/gh-help/VERSION",
    ]),
    # "Check the gitleaks the release lane fetches is the one the daemon links"
    "check_gitleaks_version": ("check-gitleaks-version.sh", [
        "release-push.sh",
        "//packages/daemon:go.mod",
    ]),
    # "Check every fireEvent call of the Dispatch suite carries its own reason": the web app's
    # TypeScript.
    "check_fireevent_reasons": ("check-fireevent-reasons.sh", ["//packages/dispatch:reads_github_scripts"]),
    # "Check every reading of a reader's place and every scroll write goes through one module":
    # the web app's and the editor's TypeScript.
    "check_readers_place": ("check-readers-place.sh", [
        "//packages/dispatch:reads_github_scripts",
        "//packages/proof-editor:reads_github_scripts",
    ]),
    # "Check the release workflows keep credentials out of jobs that run dependency code": the
    # workflows, the local actions the five it reads use, and the modules it imports.
    "check_release_credentials": ("check-release-credentials.sh", [
        "check-private-names.sh",
        "release-push.sh",
        "shell_commands.py",
        "workflow_conditions.py",
        "//:github_workflows",
        "//.github/actions/install-changie:all_files",
        "//.github/actions/install-pulumi:all_files",
        "//.github/actions/private-names-packed-plugin:all_files",
        "//.github/actions/private-names-release-notes:all_files",
        "//.github/actions/setup-bun:all_files",
    ]),
}

# Checks that walk the tree for the files of their kind, wherever they are. The data of each is the
# files of //:tree that its script's walk keeps, by name or directory, and the files it opens by
# path (bazel/tree_files.bzl: `files` holds tree_files' attributes), with the scripts it imports.
# A change to any other file of the tree leaves its result cached, and a file of its kind that a
# change adds anywhere joins its data through //:tree.
_WALK_CHECKS = {
    # "Check every Bun install reads .bun-version": every workflow and action file, Dockerfile and
    # tool-manager manifest (check-bun-version.sh, the lists its walk() feeds), the pin,
    # .github/ci-images.yaml, whose rows say which Bun a base image carries, MODULE.bazel and the
    # *.MODULE.bazel files it may include; and
    # ci_images.py, whose reference grammar it imports.
    "check_bun_version": {
        "data": ["ci_images.py"],
        "files": {
            "directories": [
                ".config/mise",
                ".github/workflows",
                ".mise",
            ],
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [
                ".Dockerfile",
                ".MODULE.bazel",
            ],
            "names": [
                ".mise.local.toml",
                ".mise.toml",
                ".tool-versions",
                "Dockerfile",
                "action.yaml",
                "action.yml",
                "mise.local.toml",
                "mise.toml",
            ],
            "paths": [
                ".bun-version",
                ".github/ci-images.yaml",
                "MODULE.bazel",
            ],
        },
        "src": "check-bun-version.sh",
    },
    # "Check frozen Bun installs copy every workspace manifest": every Dockerfile, and the root
    # package.json and each workspace manifest it lists, which are package.json files too
    # (check-bun-workspace-manifests.sh).
    "check_bun_workspace_manifests": {
        "data": [],
        "files": {
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [".Dockerfile"],
            "names": [
                "Dockerfile",
                "package.json",
            ],
        },
        "src": "check-bun-workspace-manifests.sh",
    },
    # "Check every tool asset of .github/ci-tools.yaml agrees with its pin": every file under
    # .github/, which rules 3 and 4 sweep and where the manifest, its helper ci-tools.sh and
    # repo-paths.sh are; the pins outside it that a row answers to (check-ci-tools.sh, its data
    # section); and every Dockerfile, since a no_second_source entry's pinned_in outside .github/
    # names one (packages/daemon/docker/worker.Dockerfile today). The check refuses an entry whose
    # file it cannot read, so an entry pinned in a file of another kind outside .github/ adds that
    # path here.
    "check_ci_tools": {
        "data": [],
        "files": {
            "directories": [".github"],
            "name_prefixes": ["Dockerfile."],
            "name_suffixes": [".Dockerfile"],
            "names": ["Dockerfile"],
            "paths": [
                ".bazelversion",
                ".bun-version",
                "packages/daemon/docker/worker.Dockerfile",
                "packages/envoy/infra/internal/pulumitest/pulumitest.go",
                "packages/envoy/loadtest/cluster/render-nats.sh",
            ],
        },
        "src": "check-ci-tools.sh",
    },
    # "Check every remote action is pinned to a commit SHA, every setup-go step reads Go from
    # go.dev, and every buildx step skips the builder's teardown": every workflow and every action
    # file (check-action-pins.sh, its walk()).
    "check_action_pins": {
        "data": [],
        "files": {
            "directories": [".github/workflows"],
            "names": [
                "action.yaml",
                "action.yml",
            ],
        },
        "src": "check-action-pins.sh",
    },
    # "Check every build tag a Go file needs is declared for its package": every Go file, whose
    # //go:build line it reads, and every BUILD file, whose build_tags and exclude directives it
    # reads (check-go-build-tags.sh, its os.walk).
    "check_go_build_tags": {
        "data": [],
        "files": {
            "name_suffixes": [".go"],
            "names": [
                "BUILD",
                "BUILD.bazel",
            ],
        },
        "src": "check-go-build-tags.sh",
    },
}

# Checks that also ask git about the checkout (`git ls-files`, HEAD's tree), which a copy is not.
# An argument @<path> stands for the words of that file, as $(<path>) would (bazel/sh/checkout.sh).
_CHECKOUT_CHECKS = {
    # "Check no current file names the pre-split Oh My Pi plugin"
    "check_plugin_names": ["check-plugin-names.sh"],
    # "Check every thing kept for one release is listed and marked"
    "check_kept_for_one_release": ["check-kept-for-one-release.sh"],
    # "Check every changelog fragment belongs to a listed package", over HEAD's tree; the
    # fold-check mode is release_push_fold_check (families/release.bzl).
    "release_push_fold_orphans": [
        "release-push.sh",
        "fold-orphans",
        "@.github/changelog-packages",
    ],
    # "Check every tracked path has a quality class"
    "quality_class_census": ["quality-class-census.sh"],
}

def tree_checks_targets():
    """Declares the targets."""
    # Job test-arm64: the private-name check. Its merge-group case runs the pr-title step's script,
    # pr-title-check.sh, with the find-pr-payload.sh that one runs for the payloads, the
    # merge-group-entries.sh that one runs for the group's pull requests, and the
    # edited-migrations-base.sh that one runs, in a checkout the history step
    # (fetch-main-history.sh) made whole.
    harness_test(
        name = "check_private_names_test",
        src = "check-private-names.test.sh",
        data = [
            "check-pr-text.sh",
            "check-private-names.sh",
            "check-private-names-test-lib.sh",
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "find-pr-payload.sh",
            "gh-read.sh",
            "merge-group-entries.sh",
            "pr-title-check.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the private-name check's term list, and private-names.yaml's choice of the
    # rules its text step applies (private-names-text-rules.sh). Its audited-match cases copy six
    # files of the compound-engineering package from the install the Bun runner puts in the target's
    # copy (bazel/bun/runner.sh), so they read the files bun.lock pins.
    bun_script_test(
        name = "check_private_names_terms_test",
        command = [
            "bash",
            ".github/scripts/check-private-names-terms.test.sh",
        ],
        data = [
            "check-pr-text.sh",
            "check-private-names.sh",
            "check-private-names-terms.test.sh",
            "check-private-names-test-lib.sh",
            "gh-read.sh",
            "private-names-text-rules.sh",
            "test-lib.sh",
        ],
        directory = "",
    )

    # Job test-arm64: the private-name rules' port runs the Bazel-built daemon binary beside the
    # frozen script, with PRIVATE_NAMES_PORT_LEGION naming the binary. Its fixtures use a local bare
    # repository under TMPDIR, so the deployment's trusted push list cannot affect the verdict.
    harness_test(
        name = "check_private_names_port_test",
        src = "check-private-names-port.test.sh",
        data = [
            "check-private-names.sh",
            "test-lib.sh",
            "//:.github/private-names.toml",
            "//packages/daemon/cmd/legion",
        ],
        env = {"PRIVATE_NAMES_PORT_LEGION": "$(rootpath //packages/daemon/cmd/legion)"},
    )

    # Job test-arm64: the plugin-name check.
    harness_test(
        name = "check_plugin_names_test",
        src = "check-plugin-names.test.sh",
        data = [
            "check-plugin-names.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the kept-for-one-release list check.
    harness_test(
        name = "check_kept_for_one_release_test",
        src = "check-kept-for-one-release.test.sh",
        data = [
            "check-kept-for-one-release.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the fireEvent reason check. Its last case runs the check over the Dispatch web
    # app's own TypeScript.
    harness_test(
        name = "check_fireevent_reasons_test",
        src = "check-fireevent-reasons.test.sh",
        data = [
            "check-fireevent-reasons.sh",
            "test-lib.sh",
            "//packages/dispatch:reads_github_scripts",
        ],
    )

    # Job test-arm64: the reader's-place check. Each case runs the check over a scratch tree of its
    # own, and its last over the TypeScript of the Dispatch web app and the proof editor.
    harness_test(
        name = "check_readers_place_test",
        src = "check-readers-place.test.sh",
        data = [
            "check-readers-place.sh",
            "test-lib.sh",
            "//packages/dispatch:reads_github_scripts",
            "//packages/proof-editor:reads_github_scripts",
        ],
    )

    # Job test-arm64: the build tag check. Each case runs the check over a scratch tree of its own.
    harness_test(
        name = "check_go_build_tags_test",
        src = "check-go-build-tags.test.sh",
        data = [
            "check-go-build-tags.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the whole-tree Biome check. Each fixture links the node_modules of the
    # install that the Bun runner puts in the target's copy (bazel/bun/runner.sh), from the
    # install's inputs, and runs its Biome.
    bun_script_test(
        name = "check_biome_tree_test",
        command = [
            "bash",
            ".github/scripts/check-biome-tree.test.sh",
        ],
        data = [
            "check-biome-tree.sh",
            "check-biome-tree.test.sh",
            "test-lib.sh",
        ],
        directory = "",
    )

    # Job test-arm64: the daemon API contract number check.
    harness_test(
        name = "check_daemon_api_contract_test",
        src = "check-daemon-api-contract.test.sh",
        data = [
            "check-daemon-api-contract.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the whole-tree ShellCheck's reading of its results (fixture results; no
    # ShellCheck runs).
    harness_test(
        name = "shellcheck_tree_test",
        src = "shellcheck-tree.test.sh",
        data = [
            "shellcheck-tree.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the private-names sweep.
    harness_test(
        name = "private_names_sweep_test",
        src = "private-names-sweep.test.sh",
        data = [
            "private-names-sweep.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the repository path derivation.
    harness_test(
        name = "repo_paths_test",
        src = "repo-paths.test.sh",
        data = [
            "repo-paths.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the migration lint's file selection and transaction mode (fixture git
    # repositories; a stand-in Squawk).
    harness_test(
        name = "squawk_migrations_test",
        src = "squawk-migrations.test.sh",
        data = [
            "squawk-migrations.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the Dispatch lint's choice of check or check --exact from the run's base
    # (fixture git remotes; no GitHub): dispatch-modules-mode.sh, which the boundary check
    # (:dispatch_boundary) runs first, alone and through with-legion-base.sh.
    harness_test(
        name = "dispatch_modules_mode_test",
        src = "dispatch-modules-mode.test.sh",
        data = [
            "dispatch-modules-mode.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
            "with-legion-base.sh",
        ],
    )

    # None of the tree's lint checks carries a class tag, so each runs in test-arm64. The two checks
    # that ask Bazel about the tree (the image trigger check and the test inventory) are no target,
    # since a Bazel test cannot run Bazel: they are steps of ci.yaml's targets job. The Gazelle diff
    # is //:gazelle_test, Go formatting targets run bazel/go/gofmt-check.sh, and the names census
    # and the editor import check are targets of //packages/dispatch.

    for name, command in _TREE_CHECKS.items():
        tool_harness_test(
            name = name,
            src = command[0],
            args = command[1:],
            data = ["//:tree"],
            tools = ["pyyaml"],
        )

    for name, (src, data) in _FILE_CHECKS.items():
        tool_harness_test(
            name = name,
            src = src,
            data = data,
            tools = ["pyyaml"],
        )

    for name, check in _WALK_CHECKS.items():
        tree_files(
            name = name + "_files",
            srcs = ["//:tree"],
            **check["files"]
        )
        tool_harness_test(
            name = name,
            src = check["src"],
            data = check["data"] + [":%s_files" % name],
            tools = ["pyyaml"],
        )

    for name, command in _CHECKOUT_CHECKS.items():
        harness_test(
            name = name,
            src = command[0],
            args = command[1:],
            checkout = True,
            data = ["//:tree"],
            tags = ["no-sandbox"],
        )

    # Job test-arm64: "Check every image a CI job fetches names ghcr.io/cybermonklabs/legion/ci by
    # digest", the tree mode, which makes no network read and reads .github/ci-images.yaml with the
    # declared PyYAML; it asks git about the checkout, as the checks above do. The package mode is
    # check_ci_images_package (families/images.bzl).
    tool_harness_test(
        name = "check_ci_images_tree",
        src = "check-ci-images.sh",
        args = ["tree"],
        checkout = True,
        data = ["//:tree"],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    # Job test-arm64: "Check the Azure CLI lock pins requirements.in's versions and records its
    # compile command". It reads the two files of packages/daemon/docker/azure-cli alone, within the
    # short timeout.
    harness_test(
        name = "check_azure_cli_lock",
        timeout = "short",
        src = "check-azure-cli-lock.sh",
        data = [
            "//packages/daemon:docker/azure-cli/requirements.in",
            "//packages/daemon:docker/azure-cli/requirements.txt",
        ],
    )

    # Job test-arm64: "Check no file names the private deployment repository, company or internal
    # host", over every file git tracks, with the rules the script spells alone
    # (PRIVATE_NAME_PUBLIC_ONLY): no test holds the deployment's term list.
    harness_test(
        name = "check_private_names",
        src = "check-private-names.sh",
        checkout = True,
        data = ["//:tree"],
        env = {"PRIVATE_NAME_PUBLIC_ONLY": "yes"},
        tags = ["no-sandbox"],
    )

    # Job test-arm64: "Check the whole tree with Biome", Biome over the whole tree with the Biome
    # bun.lock pins, from the node_modules that the leg's bun install writes into the checkout. It
    # stays in the checkout: Biome ignores the nested biome.json files of a tree under a directory
    # named .cache, as a copy under Bazel's output base (~/.cache/bazel in CI) is, and then checks
    # packages/claude-envoy and packages/test-fixtures with the root configuration.
    # resources:memory: its processes held 3,137 MB at once (run 50601219288's test-arm64 (4), its
    # leg's `ci-leg: machine` line at 08:30:06Z), with a tenth more (INFRA-6469).
    harness_test(
        name = "check_biome_tree",
        src = "check-biome-tree.sh",
        checkout = True,
        data = ["//:tree"],
        tags = [
            "no-sandbox",
            "resources:memory:3500",
        ],
    )

    # Job test-arm64: "Check the TypeScript tests' sleep rule" (check-biome-sleeps.sh says how):
    # the GritQL plugin of .github/biome over every test file in its scope, with the tree's own
    # configurations, then the Bun list's policy against the list at the change base,
    # LEGION_BASE_SHA, which with-legion-base.sh hands it as BIOME_SLEEP_BASE once it has checked
    # that the checkout holds the commit; git fetches the base's list as it reads it
    # (requires-network). It stays in the checkout for check_biome_tree's reason above, and it
    # writes a canary test file there for each configuration that runs the plugin, which it
    # removes before it ends. cpu:4: its command spent 141 CPU-seconds over the 809 test files in
    # scope, 40 s of a native arm64 Job of 4 CPUs, so it reserves a leg's four.
    harness_test(
        name = "check_biome_sleeps",
        size = "medium",
        src = "with-legion-base.sh",
        args = [
            "BIOME_SLEEP_BASE",
            ".github/scripts/check-biome-sleeps.sh",
        ],
        checkout = True,
        data = [
            "check-biome-sleeps.sh",
            "check-biome-sleeps.ts",
            "//:tree",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "cpu:4",
            "no-sandbox",
            "requires-network",
        ],
    )

    # Job test-arm64: "Check each image stage copies every file its Bun builds read". It runs each
    # Bun build an image stage runs, with the bun on PATH and the node_modules that the leg's bun
    # install writes into the checkout, and reads every Dockerfile of the tree with
    # workflow_paths.py, which imports the declared PyYAML.
    tool_harness_test(
        name = "check_image_build_inputs",
        timeout = "long",
        src = "check-image-build-inputs.sh",
        checkout = True,
        data = ["//:tree"],
        tags = ["no-sandbox"],
        tools = ["pyyaml"],
    )

    # Job test-arm64: "Check bun.lock agrees with the workspace manifests" (check-bun-lock.sh says
    # how): bun install --lockfile-only with the pinned Bun, in the target's own copy of the
    # install's inputs, with no node_modules, which it writes none of, and an empty cache of its own
    # (bazel/bun/runner.sh). In the sandbox, with no network: a lockfile that holds what every
    # manifest names resolves from the lockfile alone, and a manifest change it does not hold either
    # rewrites it (a difference) or names a package bun cannot resolve with no registry (bun fails),
    # and the check fails on both.
    bun_script_test(
        name = "check_bun_lock",
        command = [
            "bash",
            ".github/scripts/check-bun-lock.sh",
        ],
        data = [
            "check-bun-lock.sh",
            "//:bun_install_inputs",
        ],
        directory = "",
        install = False,
    )

    # Job test-arm64: "Check the daemon API contract: no numbered entry is added or renumbered, an
    # entry and its fixture stay, and no file commits a number". It compares the change with its
    # base, LEGION_BASE_SHA, which with-legion-base.sh hands it once it has checked that the
    # checkout holds the commit; git fetches a file of the base that the blobless checkout lacks as
    # it reads it (requires-network). With no LEGION_BASE_SHA it fails, naming it, but where the run
    # carries the no-base fact CI_COMPARISON_KIND=none it runs its head-only rules.
    harness_test(
        name = "check_daemon_api_contract",
        src = "with-legion-base.sh",
        args = [
            "DAEMON_API_CONTRACT_BASE",
            ".github/scripts/check-daemon-api-contract.sh",
        ],
        checkout = True,
        data = [
            "check-daemon-api-contract.sh",
            "//:tree",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
        ],
    )

    # Job test-arm64: "ShellCheck at error severity over every shell file". Each file that
    # shellcheck_tree_files keeps is one action of :shellcheck_tree_results (bazel/shellcheck.bzl),
    # in the sandbox, with the ShellCheck .github/ci-tools.yaml pins, and cached on that file alone:
    # an edit runs ShellCheck on the files it changes. The test then reads the result of each file
    # git classes as shell under .gitattributes (shellcheck-tree.sh), and fails on a shell-class
    # file the selectors below missed, so they are a net wider than the class: the shell lines of
    # .gitattributes, each spelled as a selector.
    tree_files(
        name = "shellcheck_tree_files",
        srcs = ["//:tree"],
        directories = ["packages/daemon/docker"],
        name_suffixes = [
            ".bash",
            ".sh",
        ],
        parent_names = ["bin"],
        paths = [
            ".github/scripts/ci-log-command",
            "docs/site/media/broker/agent/bashrc",
            "packages/envoy/scripts/airlock/credential-helper",
            "packages/envoy/scripts/scrub-github-fixture",
            "packages/envoy/scripts/with-envoy-secrets",
        ],
    )
    shellcheck_results(
        name = "shellcheck_tree_results",
        srcs = [":shellcheck_tree_files"],
        tree = "//:tree",
    )
    harness_test(
        name = "shellcheck_tree",
        src = "shellcheck-tree.sh",
        args = [
            ".github/scripts/shellcheck_tree_results",
            ".github/scripts/shellcheck_tree_results.paths",
            ".gitattributes",
        ],
        data = [
            ":shellcheck_tree_results",
            "//:.gitattributes",
        ],
    )

    # Job test-x86_64: the Claude Code coverage run
    # (.github/ci-notes/ci-job-test-x86_64.md#the-claude-code-coverage-run): for each release the
    # change adds to the bridge's coverage list, the coverage test against that release's linux-x64
    # binary, the platform the worker image installs. It installs the release from the package
    # registry and builds the test with the host go in the checkout (requires-network), and finds
    # the added releases against the change's base, LEGION_BASE_SHA, which with-legion-base.sh
    # hands it as BASE. bun's install cache and go's caches outside CI live under HOME. The deadline
    # is the note's estimate for two added releases.
    harness_test(
        name = "capture_coverage_run",
        src = "with-legion-base.sh",
        args = [
            "BASE",
            ".github/scripts/capture-coverage-run.sh",
        ],
        checkout = True,
        data = [
            "capture-coverage-run.sh",
            "//:go_work",
            "//packages/daemon/internal/claudebridge:all_files",
            "//packages/daemon/internal/claudebridge:claudebridge_test_go_srcs",
        ],
        deadline = 3600,
        env_inherit = [
            "HOME",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
            "x86_64",
        ],
    )

    # Job test-arm64: "Dispatch reaches Envoy through public packages" (dispatch-boundary.sh says
    # how), in packages/envoy. The host go installs golangci-lint and fetches the modules the job's
    # module cache lacks: no-sandbox, requires-network. It chooses check or check --exact from the
    # change since the run's base, LEGION_BASE_SHA, which with-legion-base.sh hands it as
    # DISPATCH_MODULES_BASE once it has checked that the checkout holds the commit, whatever the
    # event; with the no-base fact CI_COMPARISON_KIND=none it chooses check. Its data are the files
    # the check reads, so a change to any of them reaches it.
    # resources:memory: its processes held 1,118 MB at once (run 50592398535's test-arm64 (5), its
    # leg's `ci-leg: machine` line at 06:51:24Z), with a tenth more (INFRA-6469).
    harness_test(
        name = "dispatch_boundary",
        timeout = "long",
        src = "with-legion-base.sh",
        args = [
            "DISPATCH_MODULES_BASE",
            ".github/scripts/dispatch-boundary.sh",
        ],
        checkout = True,
        data = [
            "dispatch-boundary.sh",
            "dispatch-modules-mode.sh",
            # The module notes, which check and prove read and prove copies whole.
            "//:dispatch_architecture",
            # The workspace and module files the host go reads, packages/envoy/go.mod among them,
            # whose ignore lines check reads.
            "//:go_work",
            "//packages/envoy:.golangci-boundaries.yml",
            # The go_files of the module's packages, which check reads, and the files those packages
            # embed and the sources of the packages they import, which golangci-lint loads and go
            # run of ./cmd/dispatch-modules builds.
            "//packages/envoy:go_tree",
            # This tree and internal/dispatch's, below, every file of Dispatch's server: where a
            # denied import or a raw NATS handle would be written, and the markers of the packages
            # golangci-lint loads, in internal/dispatch/tables/lint-packages.
            "//packages/envoy/cmd/dispatch:tree",
            "//packages/envoy/cmd/dispatch-modules:baseline.txt",
            "//packages/envoy/internal/dispatch:tree",
            # The module the script builds golangci-lint from.
            "//tools:pinned_golangci_lint",
            # The pin the check reads golangci-lint's version from (GolangciVersion).
            "//tools/quality/internal/tools:golangci.go",
        ],
        env_inherit = [
            "CI_COMPARISON_KIND",
            "LEGION_BASE_SHA",
        ],
        tags = [
            "no-sandbox",
            "requires-network",
            "resources:memory:1300",
        ],
    )

    # Job test-arm64: "Check the change adds no time.Sleep to an in-scope Envoy test file"
    # (check-test-sleeps-since-base.sh says how), through with-legion-base.sh, which sets BASE to
    # LEGION_BASE_SHA. The host go builds golangci-lint, lists the packages and fetches the modules
    # the job's module cache lacks, and forced-order.sh -prepare copies the hooked nats-server out of
    # the module cache: no-sandbox, requires-network. Its data are the files the check reads: every
    # file of both modules, their test files among them, so a change to an in-scope test file
    # reaches it.
    # resources and cpu, as go_vet_linux's: it runs golangci-lint's host go compiles inside its one
    # slot, and its largest, a compile, held 7,425 MB (run 51197596762's test-arm64 (8), attempt 2,
    # its leg's `ci-leg: machine` line at 01:22:39Z), with a tenth more (INFRA-6469). Without them
    # that leg ran it beside go_vet_linux and the runner ran out of memory.
    harness_test(
        name = "check_test_sleeps",
        timeout = "long",
        src = "with-legion-base.sh",
        args = [
            "BASE",
            ".github/scripts/check-test-sleeps-since-base.sh",
        ],
        checkout = True,
        data = [
            "check-test-sleeps-since-base.sh",
            # The workspace and module files the host go and golangci-lint read.
            "//:go_work",
            "//packages/envoy:.golangci-test-sleep.yml",
            # The sources of the packages the envoy module's packages import, which golangci-lint
            # loads.
            "//packages/envoy:go_tree",
            # Every file of the envoy module's packages and of the infra module's, the test files
            # go list and golangci-lint read among them.
            "//packages/envoy:tree",
            # -prepare builds the hooked nats-server the odatrace pass loads, from the patches under
            # internal/testnats/testdata/hooked.
            "//packages/envoy/internal/testnats:all_files",
            "//packages/envoy/scripts:forced-order.sh",
            # The module the script builds golangci-lint from.
            "//tools:pinned_golangci_lint",
            # The pin the script reads golangci-lint's version from (GolangciVersion).
            "//tools/quality/internal/tools:golangci.go",
        ],
        env_inherit = ["LEGION_BASE_SHA"],
        tags = [
            "cpu:2",
            "no-sandbox",
            "requires-network",
            "resources:memory:8200",
        ],
    )
