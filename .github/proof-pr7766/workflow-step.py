#!/usr/bin/env python3
"""Prints the `run:` script of one named step of a workflow file, as GitHub runs it.

    workflow-step.py <workflow file> <step name>

The pull request #7766 proof runs the lint job's own preparation commands from the head it
tests, so a change to those commands at the head is what the proof runs, and no copy of them
can drift from the file. The reader is the block-scalar shape of that file's steps (`- name:`
then `run: |` with its body indented below it) and refuses anything else, so a step it cannot
read stops the proof as a preparation failure instead of running a wrong script.
"""

import sys


def main() -> int:
    path, wanted = sys.argv[1], sys.argv[2]
    lines = open(path, encoding="utf-8").read().split("\n")
    starts = [i for i, line in enumerate(lines) if line.strip() == f"- name: {wanted}"]
    if len(starts) != 1:
        print(f"workflow-step: {path} holds {len(starts)} steps named {wanted!r}, not one", file=sys.stderr)
        return 1
    start = starts[0]
    step_indent = len(lines[start]) - len(lines[start].lstrip())
    for i in range(start + 1, len(lines)):
        line = lines[i]
        indent = len(line) - len(line.lstrip())
        if line.strip() and indent <= step_indent:
            break
        stripped = line.strip()
        if stripped == "run: |":
            body = []
            body_indent = None
            for later in lines[i + 1:]:
                if later.strip() == "":
                    body.append("")
                    continue
                later_indent = len(later) - len(later.lstrip())
                if later_indent <= indent:
                    break
                if body_indent is None:
                    body_indent = later_indent
                body.append(later[body_indent:])
            while body and body[-1] == "":
                body.pop()
            if not body:
                break
            print("\n".join(body))
            return 0
        if stripped.startswith("run: ") and stripped != "run: |":
            print(stripped[len("run: "):])
            return 0
    print(f"workflow-step: the step {wanted!r} of {path} has no run script this reader takes", file=sys.stderr)
    return 1


if __name__ == "__main__":
    sys.exit(main())
