"""Independent Bun test targets for the Dispatch web suite."""

load("//bazel/bun:defs.bzl", "API_GENERATED", "bun_test")

# Split by the Bun reporter's file times. The heavier feature groups have their own
# targets so Bazel can schedule them independently. The last target takes every file
# not assigned by these prefixes, including new directories.
_WEB_SHARDS = {
    "agent": ["features/agent-view/", "features/conversation/", "features/threads/"],
    "documents": ["features/doc/", "features/margin/", "features/artifacts/", "features/ask-body/", "features/decision-card/", "features/document/", "features/verification/"],
    "inbox": ["features/inbox/"],
    "issue_page": ["features/issue-page/"],
    "issues": ["features/issue/", "features/project/"],
    "references": ["features/refs/", "features/priorities/"],
    "shell": ["__tests__/", "api/", "components/", "fonts/", "hooks/", "lib/", "theme/", "features/shell/"],
}


def web_test_shards(name, files, data, before):
    """Each web test file belongs to exactly one target in the public suite."""
    groups = {group: [] for group in _WEB_SHARDS}
    groups["other"] = []
    for file in files:
        group = "other"
        for candidate, paths in _WEB_SHARDS.items():
            if any([file.startswith("web/src/" + path) for path in paths]):
                if group != "other":
                    fail("%s: matches both %s and %s" % (file, group, candidate))
                group = candidate
        groups[group].append(file)

    labels = []
    for group, srcs in groups.items():
        if not srcs:
            fail("%s: no test files in %s" % (name, group))
        target = "%s_%s" % (name, group)
        bun_test(
            name = target,
            size = "medium",
            srcs = srcs,
            before = before,
            bun_args = ["web/src"],
            data = data,
            overlay = API_GENERATED,
            script = "test:web",
            tags = ["cpu:4", "resources:memory:2800"],
        )
        labels.append(":" + target)
    native.test_suite(name = name, tests = labels)
