#!/usr/bin/env python3
"""Read one actionlint JSON error array from stdin and emit error annotations.

Each error requires filepath, message, kind, and positive line and column values.
Missing or malformed input and a failed command writer make this command fail.
"""

import json
import sys

from ci_log_command import emit


def main():
    errors = json.load(sys.stdin)
    if not isinstance(errors, list):
        raise ValueError("actionlint JSON must be an array of errors")
    for index, error in enumerate(errors):
        if not isinstance(error, dict):
            raise ValueError(f"actionlint error {index} must be an object")
        for key in ("filepath", "message", "kind"):
            if not isinstance(error.get(key), str):
                raise ValueError(f"actionlint error {index} has no string {key}")
        for key in ("line", "column"):
            if type(error.get(key)) is not int or error[key] < 1:
                raise ValueError(f"actionlint error {index} has no positive integer {key}")
        path, line, column = error["filepath"], error["line"], error["column"]
        emit("error", f"{path}:{line}:{column}: {error['message']} [{error['kind']}]",
             file=path, line=str(line), col=str(column), title=f"actionlint ({error['kind']})")


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError) as error:
        print(f"actionlint-annotations: {str(error)!r}", file=sys.stderr)
        raise SystemExit(1)
