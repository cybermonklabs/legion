#!/usr/bin/env python3
"""Runs one command as this process's only child and records the child's peak memory.

    measure-child.py <record file> <program> [argument...]

The ShellCheck stand-in of the pull request #7766 proof runs the pinned ShellCheck through this,
once for each file check-shellcheck.sh hands it. It appends one line to the record file,
`<peak RSS in KiB>\t<seconds>\t<status>\t<last argument>`, where the peak is the kernel's
ru_maxrss of the waited child and a child ended by a signal has status 128 plus the signal, and it
exits with that status, with the child's own output passed through untouched.
"""

import os
import resource
import subprocess
import sys
import time


def main() -> int:
    record, command = sys.argv[1], sys.argv[2:]
    started = time.monotonic()
    completed = subprocess.run(command, check=False)
    seconds = time.monotonic() - started
    status = completed.returncode if completed.returncode >= 0 else 128 - completed.returncode
    peak = resource.getrusage(resource.RUSAGE_CHILDREN).ru_maxrss
    line = f"{peak}\t{seconds:.1f}\t{status}\t{command[-1]}\n".encode()
    descriptor = os.open(record, os.O_WRONLY | os.O_APPEND | os.O_CREAT, 0o644)
    try:
        os.write(descriptor, line)
    finally:
        os.close(descriptor)
    return status


if __name__ == "__main__":
    sys.exit(main())
