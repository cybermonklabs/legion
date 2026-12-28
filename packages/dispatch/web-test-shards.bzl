"""Dispatch web tests: one Bun target per directory, over their declared import and file inputs."""

load("//bazel/bun:defs.bzl", "bun_test")
load(":e2e/import-closure.bzl", "e2e_import_closure", "e2e_import_closures")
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

_WALK = {
    "dynamic_readers": WEB_DYNAMIC_READERS,
    "roots": [
        "web/src/__tests__/register-dom.ts",
        "web/src/__tests__/setup.ts",
        "@legion/test-fixtures/row-deadline",
    ],
    "stack": "none",
    "unit_reads": WEB_READS,
    "workspaces": {
        "@legion/cipher-client": "packages/cipher-client",
        "@legion/contracts": "packages/contracts",
        "@legion/design": "packages/design",
        "@legion/envoy-client": "packages/envoy-client",
        "@legion/proof-editor": "packages/proof-editor",
        "@legion/test-fixtures": "packages/test-fixtures",
    },
}

def _web_test(name, files, tags = [], size = "medium", bun_args = []):
    bun_test(
        name = name,
        size = size,
        srcs = files,
        bun_args = bun_args + files,
        data = _CONFIG,
        overlay = ":" + name + "_closure",
        script = "test:web",
        tags = tags,
    )

def web_test_shard(name, files, srcs, **kwargs):
    """Run only the named files, with the closure copied at its workspace paths."""
    e2e_import_closure(name = name + "_closure", srcs = srcs, specs = files, **_WALK)
    _web_test(name, files, **kwargs)

def web_test_shards(name, files, srcs, small = []):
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
    stray = [directory for directory in small if directory not in groups]
    if stray:
        fail("%s: small names directories with no test of the suite: %s" % (name, stray))
    tags = ["cpu:4", "resources:memory:2800"]
    _web_test(name = "bun_test_web_wide", files = wide, tags = tags)
    labels = [":bun_test_web_wide"]
    walks = {name + "_walk": {"bun_test_web_wide_closure": wide}}
    for directory, tests in groups.items():
        suffix = directory.removeprefix("web/src/").replace("/", "_")
        target = name + "_" + (suffix if directory != "web/src" else "root")
        _web_test(
            name = target,
            files = sorted(tests),
            tags = tags,
            size = "small" if directory in small else "medium",
        )
        labels.append(":" + target)

        # bazel-diff does not name the small tests for an edit of another directory's test. It does
        # name the suite below, and CI runs the small tests of a named suite.
        walk = name + ("_small_walk" if directory in small else "_walk")
        walks.setdefault(walk, {})[target + "_closure"] = sorted(tests)
    for walk, closures in walks.items():
        e2e_import_closures(name = walk, srcs = srcs, groups = closures, **_WALK)
    native.test_suite(name = name, tests = sorted(labels))
