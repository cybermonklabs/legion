"""The branch preview artifact and the tests that consume it."""

load("//bazel/bun:defs.bzl", "bun_build", "bun_script_test")

_PREVIEW_RUNFILE = {"BUN_RUNNER_RUNFILE_ONLY_ACTIVITY_PREVIEW": "$(rlocationpath :preview)"}


def activity_preview_targets():
    app = native.glob(
        ["server/**", "shared/**", "web/**"],
        exclude = ["**/*.test.ts", "**/*.test.tsx", "web/dist/**", "web/test/**"],
    ) + [
        "package.json",
        "tsconfig.json",
        "vite.config.ts",
        "//packages/design:srcs",
    ]
    bun_build(
        name = "preview",
        srcs = app + [
            "build-preview.sh",
            "deploy/activity-preview.sh",
            "deploy/legion-activity-preview.service",
        ],
        command = ["bash", "build-preview.sh"],
        memory = 2300,
        out_dir = "preview",
    )

    bun_script_test(
        name = "preview_staging_test",
        command = ["bash", "stage-preview.test.sh"],
        data = ["stage-preview.sh", "stage-preview.test.sh"],
        install = False,
        size = "small",
        tools = ["git", "tar"],
    )

    bun_script_test(
        name = "preview_activation_test",
        command = ["bash", "deploy/activity-preview.test.sh"],
        data = ["deploy/activity-preview.sh", "deploy/activity-preview.test.sh"],
        install = False,
        size = "small",
        tools = ["jq"],
    )

    perf = app + native.glob(["perf/*.ts"]) + [":preview"]
    bun_script_test(
        name = "preview_perf",
        command = ["bun", "perf/preview.ts"],
        data = perf,
        env = _PREVIEW_RUNFILE,
        env_inherit = ["ACTIVITY_PERF_DROP_PROJECT_INDEX"],
        size = "small",
    )

    bun_script_test(
        name = "preview_browser_perf",
        command = ["bun", "perf/browser.ts"],
        data = perf,
        env = _PREVIEW_RUNFILE,
        size = "small",
        tags = ["x86_64"],
        tools = ["node", "playwright_chromium"],
    )
