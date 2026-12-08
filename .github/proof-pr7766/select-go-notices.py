#!/usr/bin/env python3
"""Check H's computed go_notices filter with the changes job's path matcher.

The caller runs H's ci-filters-generate.sh first. This reads its output, not a
copied filter or a prediction of which GitHub steps ran.
"""

import sys
from pathlib import Path

import yaml
import workflow_paths as wp
from ci_filter_coverage import flatten


def main() -> None:
    text = Path(sys.argv[1]).read_text()
    assert not text.startswith("# FAIL-OPEN:"), "filter computation failed open"
    filters = yaml.load(text, Loader=wp.UniqueKeyLoader)
    go_notices = wp.PathsFilter(flatten(filters["go_notices"]), "some-with-excludes")
    for path, expected in (
        ("mise.toml", True),
        ("mise.lock", True),
        (".dispatch/architecture/dispatch-graph.md", True),
        ("packages/envoy/cmd/dispatch-modules/baseline.txt", True),
        ("packages/envoy/internal/dispatch/asks/followers.go", True),
        ("docs/testing.md", False),
        ("packages/dispatch/web/src/main.tsx", False),
    ):
        selected = go_notices.covers(path)
        print(f"go_notices {path}: {selected} (expected {expected})")
        assert selected == expected, path


if __name__ == "__main__":
    main()
