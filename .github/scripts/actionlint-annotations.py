#!/usr/bin/env python3
"""Read one actionlint JSON error array from stdin and emit error annotations.

Each error requires filepath, message and kind strings, and line and column integers of 0 or
more. actionlint gives 0 where it knows no line or column, as for most YAML syntax errors, so the
annotation leaves out a 0, and a column with no line, which names no place.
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
            if type(error.get(key)) is not int or error[key] < 0:
                raise ValueError(f"actionlint error {index} has no non-negative integer {key}")
        path, line, column = error["filepath"], error["line"], error["column"]
        place = {"line": line} if line else {}
        if line and column:
            place["col"] = column
        emit("error", f"{path}:{line}:{column}: {error['message']} [{error['kind']}]",
             file=path, **place, title=f"actionlint ({error['kind']})")


if __name__ == "__main__":
    try:
        main()
    except (OSError, RuntimeError, ValueError) as error:
        print(f"actionlint-annotations: {str(error)!r}", file=sys.stderr)
        raise SystemExit(1)
