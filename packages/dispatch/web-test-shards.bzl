"""Dispatch web tests: one Bun target per directory, over their declared import and file inputs."""

load("//bazel/bun:defs.bzl", "bun_test")
load(":e2e/import-closure.bzl", "e2e_import_closure")
load(":web/test-reads.bzl", "WEB_DYNAMIC_READERS", "WEB_READS")

_CONFIG = [
    "bunfig.toml",
    "package.json",
    "tsconfig.base.json",
    "tsconfig.json",
    "web/tsconfig.app.json",
    "web/tsconfig.scripts.json",
    "web/tsconfig.test.json",
]

def web_test_shard(name, files, srcs, tags = [], size = "medium", bun_args = []):
    """Run only the named files, with the closure copied at its workspace paths."""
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
    bun_test(
        name = name,
        size = size,
        srcs = files,
        bun_args = bun_args + files,
        data = _CONFIG,
        overlay = ":" + closure,
        script = "test:web",
        tags = tags,
    )

def web_test_shards(name, files, srcs, small = []):
    groups = {}
    for file in files:
        directory = file.rpartition("/")[0]
        groups.setdefault(directory, []).append(file)
    stray = [directory for directory in small if directory not in groups]
    if stray:
        fail("%s: small names directories with no test of the suite: %s" % (name, stray))
    labels = []
    for directory, tests in groups.items():
        suffix = directory.removeprefix("web/src/").replace("/", "_")
        target = name + "_" + (suffix if directory != "web/src" else "root")
        web_test_shard(
            name = target,
            files = sorted(tests),
            srcs = srcs,
            tags = ["cpu:4", "resources:memory:2800"],
            size = "small" if directory in small else "medium",
        )
        labels.append(":" + target)
    native.test_suite(name = name, tests = sorted(labels))
