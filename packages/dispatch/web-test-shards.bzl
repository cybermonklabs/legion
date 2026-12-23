"""Dispatch web tests: one Bun target per directory, over their declared import and file inputs."""

load("//bazel/bun:defs.bzl", "bun_test")
load(":e2e/import-closure.bzl", "e2e_import_closure")
load(":web/test-reads.bzl", "WEB_DYNAMIC_READERS", "WEB_READS", "WEB_WIDE_READS")

_CONFIG = [
    "bunfig.toml",
    "package.json",
    "tsconfig.base.json",
    "tsconfig.json",
    "web/tsconfig.app.json",
    "web/tsconfig.scripts.json",
    "web/tsconfig.test.json",
]

def web_test_shard(name, files, srcs, tags = [], size = "medium", bun_args = [], case_groups = []):
    """Run named files. Where given, assign each case to the first matching group."""
    closure = name + "_closure"
    e2e_import_closure(
        name = closure,
        testonly = True,
        srcs = srcs,
        specs = files,
        stack = "none",
        roots = [
            "web/src/__tests__/register-dom.ts",
            "web/src/__tests__/setup.ts",
            "@legion/test-fixtures/row-deadline",
        ],
        workspaces = {
            "@legion/cipher-client": "packages/cipher-client",
            "@legion/contracts": "packages/contracts",
            "@legion/design": "packages/design",
            "@legion/envoy-client": "packages/envoy-client",
            "@legion/proof-editor": "packages/proof-editor",
            "@legion/test-fixtures": "packages/test-fixtures",
        },
        dynamic_readers = WEB_DYNAMIC_READERS,
        unit_reads = WEB_READS,
    )
    parts = [(name, bun_args)]
    if case_groups:
        if len(files) != 1:
            fail("%s: case groups require one test file" % name)
        parts = []
        previous = []
        for suffix, pattern in case_groups + [("other", "")]:
            earlier = r"(?![\s\S]*(?:%s))" % "|".join(previous) if previous else ""
            filter = r"^%s[\s\S]*(?:%s)" % (earlier, pattern)
            parts.append((name + "_" + suffix, bun_args + ["--test-name-pattern", filter]))
            previous.append(pattern)
        native.test_suite(name = name, tests = [":" + target for target, _ in parts])

    for target, args in parts:
        bun_test(
            name = target,
            size = size,
            srcs = files,
            bun_args = args + files,
            data = _CONFIG,
            overlay = ":" + closure,
            script = "test:web",
            tags = tags,
        )

def web_test_shards(name, files, srcs):
    """Each file runs once; keep source-tree scans apart from their directory's other tests."""
    wide = sorted(WEB_WIDE_READS.keys())
    unknown = [file for file in wide if file not in files]
    if unknown:
        fail("%s: wide names files outside the suite: %s" % (name, unknown))
    groups = {}
    for file in files:
        if file not in WEB_WIDE_READS:
            directory = file.rpartition("/")[0]
            groups.setdefault(directory, []).append(file)
    labels = []
    for directory, tests in groups.items():
        suffix = directory.removeprefix("web/src/").replace("/", "_")
        target = name + "_" + (suffix if directory != "web/src" else "root")
        web_test_shard(
            name = target,
            files = sorted(tests),
            srcs = srcs,
            tags = ["cpu:4", "resources:memory:2800"],
        )
        labels.append(":" + target)
    web_test_shard(
        name = "bun_test_web_wide",
        files = wide,
        srcs = srcs,
        tags = ["cpu:4", "resources:memory:2800"],
    )
    native.test_suite(name = name, tests = sorted(labels + [":bun_test_web_wide"]))
