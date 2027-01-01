"""The branch preview artifact and the tests that consume it."""

load("//bazel/bun:defs.bzl", "bun_build", "bun_script_test")

def activity_preview_targets(
_PREVIEW_RUNFILE = {"BUN_RUNNER_RUNFILE_ONLY_ACTIVITY_PREVIEW": "$(rlocationpath :preview)"}
if False else {
    "BUN_RUNNER_RUNFILE_ONLY_ACTIVITY_PREVIEW": "$(rlocationpath :preview)",
    "BUN_OPTIONS": "test ./perf/page-answer.test.ts",
    "LEGION_PROOF_DEADLINE_MS": "1799971200000",
}):
    app = native.glob(
        ["bunfig.toml", "server/**", "shared/**", "web/**"],
        allow_empty = True,
        exclude = ["**/*.test.ts", "**/*.test.tsx", "web/dist/**", "web/test/**"],
    ) + [
        "package.json",
        "tsconfig.json",
        "vite.config.ts",
        "//packages/design:srcs",
        "//packages/dispatch:web_look",
    ]
    bun_build(
        name = "preview",
        srcs = app + [
            "build-preview.sh",
            "deploy/activity-preview.sh",
            "deploy/legion-activity-git-token.service",
            "deploy/legion-activity-git-token.timer",
            "deploy/legion-activity-preview.service",
            "deploy/legion-activity-preview.slice",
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

    bun_script_test(
        # A budget for the API read on the built artifact, not the page's speed: the page is
        # measured on the running preview with perf/hosted.ts.
        name = "preview_api_budget",
        command = ["bun", "perf/preview.ts"],
        data = app + native.glob(["perf/*.ts"]) + [":preview", "//packages/test-fixtures:srcs"],
        env = _PREVIEW_RUNFILE,
        env_inherit = ["ACTIVITY_PERF_DROP_PROJECT_INDEX"],
        size = "small",
        tags = ["exclusive"],
    )

    browser_shard_count = 3
    browser_shards = range(1, browser_shard_count + 1)
    for shard in browser_shards:
        bun_script_test(
            name = "preview_browser_shard_%d" % shard,
            command = [
                "node",
                "node_modules/@playwright/test/cli.js",
                "test",
                "--config",
                "playwright.config.ts",
                "--shard=%d/%d" % (shard, browser_shard_count),
            ],
            data = app + native.glob(["e2e/**", "perf/*.ts"]) + [
                "playwright.config.ts",
                ":preview",
                "//packages/test-fixtures:srcs",
            ],
            env = _PREVIEW_RUNFILE,
            size = "small",
            tags = ["browser", "exclusive-if-local", "x86_64"],
            tools = ["node", "playwright_chromium"],
        )

    native.test_suite(
        name = "preview_browser",
        tests = [":preview_browser_shard_%d" % shard for shard in browser_shards],
    )
