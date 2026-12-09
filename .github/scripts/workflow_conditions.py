"""Top-level condition terms for check-release-credentials.sh's workflow_run rule (rule 9) and
release-push.test.sh's worker_image_release gate on worker_image_attest.

A condition is the raw string YAML gives, read as GitHub reads an `if:`. One holding no `${{` is
an expression written whole. One holding a `${{` anywhere is template text: GitHub reads it as
one expression only where it opens with `${{` at its first character and the first `}}` after
that outside a single-quoted literal is its last two, and reads any other such text as a string
with the expression formatted into it, true however that evaluates, or not at all. So such text
is refused: two expressions, a space or a block scalar's trailing newline outside the `${{ }}`,
and a quoted `${{` in a condition written whole, since GitHub finds the template before it reads
any quote. A `${{` or `}}` outside a single-quoted literal of the expression is refused too.

The expression's whitespace is then collapsed, and the parentheses around the whole condition
are removed before splitting. An operator splits it only where no parenthesis and no string
literal is open, so `a && (b || c)` has two conjuncts and no `||` at its top level, while
`a && b || c` has two alternatives.

Both importers run `PYTHONDONTWRITEBYTECODE=1 PYTHONPATH=.github/scripts python3`, or the same
with this directory's absolute path, so nothing is written beside this file.
"""

OPEN, CLOSE = "${{", "}}"
NOT_ONE_EXPRESSION = (
    "template text that is not exactly one complete ${{ }} expression with no text outside it"
)
TEMPLATE_DELIMITERS = "template delimiters outside a single-quoted literal"


class ConditionError(ValueError):
    """A condition that these two readers cannot interpret as one expression."""


def expression_of(raw: str) -> str:
    """raw's expression: raw itself where it holds no `${{`, else the text inside the one
    `${{ }}` that opens at raw's first character and closes, at the first `}}` no single-quoted
    literal holds, at its last, as GitHub finds an expression's end. Raise
    ConditionError(NOT_ONE_EXPRESSION) for any other raw text holding a `${{`."""
    if OPEN not in raw:
        return raw
    if raw.startswith(OPEN):
        quoted = False
        for index in range(len(OPEN), len(raw)):
            if raw[index] == "'":
                quoted = not quoted
            elif not quoted and raw.startswith(CLOSE, index):
                if index + len(CLOSE) == len(raw):
                    return raw[len(OPEN):index]
                break
    raise ConditionError(NOT_ONE_EXPRESSION)


def condition_text(cond) -> str:
    """cond's expression on one line: expression_of the raw string, each run of whitespace in it
    then made one space. The empty string for a condition that is no string.
    Raise ConditionError as expression_of does, and ConditionError(TEMPLATE_DELIMITERS) for a
    `${{` or `}}` left in the expression outside a single-quoted literal."""
    if not isinstance(cond, str):
        return ""
    text = expression_of(cond)
    quoted = False
    for index, char in enumerate(text):
        if char == "'":
            quoted = not quoted
        elif not quoted and (text.startswith(OPEN, index) or text.startswith(CLOSE, index)):
            raise ConditionError(TEMPLATE_DELIMITERS)
    return " ".join(text.split())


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
    Raise ConditionError as condition_text does."""
    text = condition_text(cond)
    while enclosed(text):
        text = text[1:-1].strip()
    if len(operands(text, "||")) > 1:
        return None
    return operands(text, "&&")
