"""Check the timeouts Bazel used against the inventory caps at the change base."""

import argparse
import json
import sys
import tempfile
from pathlib import Path

from size_ratchet import (
    BAZEL_TIMEOUTS,
    CI_WORKFLOW,
    RC,
    TIMEOUTS,
    files_at,
    limits,
    timeout_caps,
    timeout_pin,
    workflow_timeout_pins,
)


def effective_options(bep):
    """Read Bazel's effective options; the canonical event omits unset defaults."""
    with bep.open(encoding="utf-8") as events:
        for line in events:
            command = json.loads(line).get("structuredCommandLine", {})
            if command.get("commandLineLabel") != "canonical":
                continue
            sections = {section["sectionLabel"]: section for section in command["sections"]}
            if sections["command"]["chunkList"]["chunk"] != ["test"]:
                raise ValueError("expected a Bazel test command, not another invocation")
            options = sections["command options"]["optionList"]["option"]
            if not isinstance(options, list) or not options:
                raise ValueError("the canonical test command has no command options")
            relevant = {
                option["optionName"]: option.get("optionValue", "")
                for option in options
                if option["optionName"] in {"test_timeout", "test_timeout_filters"}
            }
            filters = relevant.get("test_timeout_filters", "")
            if not isinstance(filters, str):
                raise ValueError("invalid test_timeout_filters value")
            if "test_timeout" in relevant:
                return timeout_pin(relevant["test_timeout"]), filters
            return tuple(BAZEL_TIMEOUTS[category] for category in TIMEOUTS), filters
    raise ValueError("no canonical command line in the build event file")


def check(base, bep):
    try:
        observed, filters = effective_options(bep)
        with tempfile.TemporaryDirectory(prefix="ci-test-timeouts-") as scratch:
            files = files_at(base, Path(scratch))
            caps = timeout_caps(
                limits(files / RC, required=False),
                workflow_timeout_pins(files / CI_WORKFLOW, required=False),
            )
    except (AttributeError, KeyError, OSError, TypeError, ValueError) as error:
        print(f"::error::Effective Bazel test timeouts UNKNOWN: {error}", file=sys.stderr)
        return 1

    print(f"Effective Bazel test timeouts (seconds): {','.join(map(str, observed))}; "
          f"test_timeout_filters: {filters!r}")
    failed = False
    for category, actual in zip(TIMEOUTS, observed):
        if actual > caps[category]:
            failed = True
            print(f"::error::Bazel {category} timeout rose from {caps[category]} s to {actual} s "
                  f"(change base {base}).", file=sys.stderr)
    return int(failed)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", help="comparison base commit")
    parser.add_argument("bep", type=Path, help="Bazel test build event file")
    args = parser.parse_args()
    return check(args.base, args.bep)


if __name__ == "__main__":
    sys.exit(main())
