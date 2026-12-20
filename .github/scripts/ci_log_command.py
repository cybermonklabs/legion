"""Send own workflow commands through ci-log-command, which owns their byte encoding.

Guarded steps require the absolute executable CI_LOG_STEP_WRITER. Local calls run the
readable sibling writer with no step variables, so commands go to plain stderr.
"""

import os
from pathlib import Path
import subprocess


def emit(name: str, message: str | bytes = "", **properties: str | int) -> None:
    env = None
    if os.environ.get("CI_LOG_STEP_TOKEN_FILE"):
        writer = os.environ.get("CI_LOG_STEP_WRITER", "")
        path = Path(writer)
        if not path.is_absolute() or not path.is_file() or not os.access(path, os.X_OK):
            raise RuntimeError(f"CI_LOG_STEP_WRITER={writer!r} must name an absolute executable file")
        command = [writer]
    else:
        writer = str(Path(__file__).resolve().with_name("ci-log-command"))
        command = ["/bin/sh", writer]
        env = {key: value for key, value in os.environ.items()
               if key not in ("CI_LOG_STEP_TOKEN_FILE", "CI_LOG_STEP_SINK", "CI_LOG_STEP_WRITER")}
    data = message.encode("utf-8") if isinstance(message, str) else message
    try:
        result = subprocess.run([*command, name, *(f"{key}={value}" for key, value in properties.items())],
                                input=data, env=env, check=False)
    except OSError as error:
        raise RuntimeError(f"ci_log_command: cannot invoke writer {writer!r}: {error}") from error
    if result.returncode:
        raise SystemExit(128 - result.returncode if result.returncode < 0 else result.returncode)
