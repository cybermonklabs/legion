"""Top-level condition terms for check-release-credentials.sh's workflow_run rule (rule 9) and
release-push.test.sh's worker_image_release gate on worker_image_attest.

A condition is its text, written whole or as one `${{ }}`. Template delimiters outside
single-quoted literals after that wrapper is removed are refused. Parentheses around the whole
condition are removed before splitting. An operator splits it only where no parenthesis and no
string literal is open, so `a && (b || c)` has two conjuncts and no `||` at its top level, while
`a && b || c` has two alternatives.

Both importers run `PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3`, or the same
with this directory's absolute path, so nothing is written beside this file.
"""

import re

EXPRESSION = re.compile(r"\$\{\{(.*)\}\}", re.DOTALL)


class ConditionError(ValueError):
    """A condition that these two readers cannot interpret as one expression."""


def condition_text(cond) -> str:
    """cond's expression on one line: each run of whitespace made one space, and the `${{ }}`
    around the whole dropped. The empty string for a condition that is no string.
    Raise ConditionError for leftover template delimiters outside single-quoted literals."""
    text = " ".join(cond.split()) if isinstance(cond, str) else ""
    if expression := EXPRESSION.fullmatch(text):
        text = expression.group(1).strip()
    quoted = False
    for index, char in enumerate(text):
        if char == "'":
            quoted = not quoted
        elif not quoted and (text.startswith("${{", index) or text.startswith("}}", index)):
            raise ConditionError("template delimiters outside a single-quoted literal")
    return text


def enclosed(text: str) -> bool:
    """Whether text is one parenthesised group: the `(` it starts with closes at its last
    character, a `(` or `)` inside a string literal counting for nothing."""
    if not (text.startswith("(") and text.endswith(")")):
        return False
    depth, quoted = 0, False
    for index, char in enumerate(text):
        if char == "'":
            quoted = not quoted
        elif not quoted and char == "(":
            depth += 1
        elif not quoted and char == ")":
            depth -= 1
            if depth == 0:
                return index == len(text) - 1
    return False


def operands(text: str, operator: str) -> list[str]:
    """text split on operator where no parenthesis and no string literal is open, each operand
    stripped of the parentheses around it whole."""
    parts, depth, quoted, start, index = [], 0, False, 0, 0
    while index < len(text):
        char = text[index]
        if char == "'":
            quoted = not quoted
        elif not quoted and char == "(":
            depth += 1
        elif not quoted and char == ")":
            depth -= 1
        elif not quoted and depth == 0 and text.startswith(operator, index):
            parts.append(text[start:index])
            index += len(operator)
            start = index
            continue
        index += 1
    parts.append(text[start:])
    found = []
    for part in parts:
        part = part.strip()
        while enclosed(part):
            part = part[1:-1].strip()
        found.append(part)
    return found


def top_level_conjuncts(cond) -> list[str] | None:
    """The top-level && operands of cond, or None if it has a top-level ||.
    Raise ConditionError if cond contains unquoted template delimiters after wrapper removal."""
    text = condition_text(cond)
    while enclosed(text):
        text = text[1:-1].strip()
    if len(operands(text, "||")) > 1:
        return None
    return operands(text, "&&")
