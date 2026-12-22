"""Send own workflow commands through ci-log-command, which owns their byte encoding.

Guarded steps require the absolute executable CI_LOG_STEP_WRITER. Without a token file, the
readable sibling writer runs and prints the plain command on stderr.
"""

import os
from pathlib import Path
import subprocess


def emit(name: str, message: str | bytes = "", **properties: str | int) -> None:
    if os.environ.get("CI_LOG_STEP_TOKEN_FILE"):
        writer = os.environ.get("CI_LOG_STEP_WRITER", "")
        path = Path(writer)
        if not path.is_absolute() or not path.is_file() or not os.access(path, os.X_OK):
            raise RuntimeError(f"CI_LOG_STEP_WRITER={writer!r} must name an absolute executable file")
        command = [writer]
    else:
        # The path as the caller reached it, not resolve(): in a Bazel runfiles tree the resolved
        # path is the source tree, which holds the writer whether or not the target's data does.
        writer = str(Path(os.path.abspath(__file__)).with_name("ci-log-command"))
        command = ["/bin/sh", writer]
    data = message.encode("utf-8") if isinstance(message, str) else message
    try:
        result = subprocess.run([*command, name, *(f"{key}={value}" for key, value in properties.items())],
                                input=data, check=False)
    except OSError as error:
        raise RuntimeError(f"ci_log_command: cannot invoke writer {writer!r}: {error}") from error
    if result.returncode:
        raise SystemExit(128 - result.returncode if result.returncode < 0 else result.returncode)
