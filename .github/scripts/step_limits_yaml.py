"""Shared workflow YAML reading, matrix resolution, and step identity helpers."""
from __future__ import annotations

import itertools
import json
import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any, Callable

import yaml
from workflow_paths import YAML_LOADER, mapping_get, one_line


# ---------------------------------------------------------------------------
# YAML step reading, matrix resolution, and identity keys
# ---------------------------------------------------------------------------

def _load_yaml_file(path: Path) -> Any:
    try:
        return yaml.load(path.read_text(errors="replace"), Loader=YAML_LOADER)
    except (OSError, yaml.YAMLError):
        return None


@dataclass
class _YamlText:
    """A workflow or action file read once: its lines, its document as yaml.load gives it, and the 1-based numbers
    of the lines of every step's `uses:` and `run:`."""
    lines: list[str]
    data: Any
    step_lines: frozenset[int]


def _read_yaml(path: Path) -> _YamlText:
    try:
        text = path.read_text(errors="replace")
    except OSError:
        return _YamlText([], None, frozenset())
    try:
        node = yaml.compose(text, Loader=YAML_LOADER)
        data = YAML_LOADER("").construct_document(node) if node is not None else None
    except yaml.YAMLError:
        node = data = None
    return _YamlText(text.splitlines(), data, _step_lines(node))


def _workflow_files(root: Path) -> list[Path]:
    """The workflow files under root's .github/workflows, by name."""
    wf_dir = root / ".github/workflows"
    return sorted(p for p in wf_dir.iterdir() if p.is_file() and p.suffix in {".yaml", ".yml"}) if wf_dir.is_dir() else []


def _parse_int(val: Any) -> int | None:
    """A whole number above 0 written as an int or a string of digits; None for anything else."""
    if isinstance(val, bool):
        return None
    if isinstance(val, int):
        return val if val > 0 else None
    if isinstance(val, str):
        s = val.strip()
        if re.fullmatch(r"\d+", s) and int(s) > 0:
            return int(s)
    return None


def _e2e_legs(text: str) -> list[dict[str, Any]] | None:
    """The legs of e2e.yaml's proof job from the text of .github/e2e-scripts.json: each hosted row as
    select-e2e-proofs.sh writes it into the matrix, its `apt` list joined with spaces and `proof` the name of its
    script without `.sh`. None for a text that holds no hosted rows."""
    try:
        data = json.loads(text)
    except json.JSONDecodeError:
        return None
    hosted = data.get("hosted") if isinstance(data, dict) else None
    legs = []
    for row in hosted if isinstance(hosted, list) else []:
        if not isinstance(row, dict):
            continue
        leg = dict(row)
        if isinstance(leg.get("apt"), list):
            leg["apt"] = " ".join(str(package) for package in leg["apt"])
        if isinstance(leg.get("script"), str):
            leg["proof"] = leg["script"].removesuffix(".sh")
        legs.append(leg)
    return legs or None


def _expand_matrix_legs(job: dict[str, Any], wf_path: str, root: Path | None,
                        e2e_text: str | None = None) -> list[dict[str, Any]] | None:
    """Return list of matrix leg dicts for `job`, or None if dynamic and unresolvable. e2e.yaml's legs come from
    `e2e_text` where it is given (the file at a run's head), else from root's .github/e2e-scripts.json."""
    strategy = job.get("strategy")
    if not isinstance(strategy, dict):
        return [{}]
    matrix = strategy.get("matrix")
    if not isinstance(matrix, dict):
        return [{}]

    # Special case: e2e.yaml's dynamic matrix from .github/e2e-scripts.json
    include = matrix.get("include")
    if isinstance(include, str) and "fromJSON" in include:
        if wf_path.endswith("/e2e.yaml") or wf_path == "e2e.yaml":
            if e2e_text is None and root is not None and (root / ".github/e2e-scripts.json").is_file():
                try:
                    e2e_text = (root / ".github/e2e-scripts.json").read_text()
                except OSError:
                    return None
            if e2e_text is not None:
                return _e2e_legs(e2e_text)
        return None

    # Base cartesian product of list-valued axes (excluding include/exclude).
    axes: dict[str, list[Any]] = {}
    for k, v in matrix.items():
        if k in ("include", "exclude"):
            continue
        if isinstance(v, list):
            axes[k] = v
        else:
            # Dynamic axis expression we cannot expand
            return None

    if axes:
        keys = list(axes.keys())
        legs: list[dict[str, Any]] = [
            dict(zip(keys, vals)) for vals in itertools.product(*(axes[k] for k in keys))
        ]
    else:
        legs = []

    # Apply exclude
    exclude = matrix.get("exclude")
    if isinstance(exclude, list):
        filtered = []
        for leg in legs:
            excluded = False
            for rule in exclude:
                if isinstance(rule, dict) and all(leg.get(k) == v for k, v in rule.items()):
                    excluded = True
                    break
            if not excluded:
                filtered.append(leg)
        legs = filtered

    # Apply include (GitHub semantics): an entry is added to each combination of the axes whose values it does not
    # overwrite, and is a combination of its own where it is added to none, as each entry of a matrix of `include`
    # alone is. Entries are added to the axes' combinations only, never to another entry's.
    if isinstance(include, list):
        combinations = list(legs)
        for entry in include:
            if not isinstance(entry, dict):
                continue
            matched_any = False
            for leg in combinations:
                if all(leg.get(k) == v for k, v in entry.items() if k in axes):
                    leg.update(entry)
                    matched_any = True
            if not matched_any:
                legs.append(dict(entry))

    return legs if legs else [{}]


_EXPR_RE = re.compile(r"^\$\{\{\s*(.*?)\s*\}\}$", re.S)
_MATRIX_REF_RE = re.compile(r"^\s*matrix\.([A-Za-z_][A-Za-z0-9_-]*)\s*$")
_LEG_TERM_RE = re.compile(
    r"^(?P<not>!\s*)?matrix\.(?P<key>[A-Za-z_][\w-]*)$"
    r"|^matrix\.(?P<ckey>[A-Za-z_][\w-]*)\s*(?P<op>==|!=)\s*(?:'(?P<sq>(?:[^']|'')*)'|\"(?P<dq>[^\"]*)\"|(?P<num>\d+))$"
    r"|^contains\(\s*matrix\.(?P<hkey>[A-Za-z_][\w-]*)\s*,\s*'(?P<needle>(?:[^']|'')*)'\s*\)$"
)


def _expression_text(value: Any) -> str:
    """A matrix value as an expression compares it: null as '', a boolean as true or false, in lower case, since
    GitHub compares strings with no regard to case."""
    if value is None:
        return ""
    if isinstance(value, bool):
        return "true" if value else "false"
    return str(value).lower()


def _leg_term(term: str) -> tuple[str, Callable[[dict[str, Any]], bool]] | None:
    """One term of a step's `if:` over a matrix key: `matrix.k`, `!matrix.k`, `matrix.k == 'v'`, `matrix.k != 'v'`
    or `contains(matrix.k, 's')`, as the key and a test of a leg; None for any other term."""
    m = _LEG_TERM_RE.match(term.strip())
    if m is None:
        return None
    if m.group("key"):
        key, negated = m.group("key"), bool(m.group("not"))
        return key, lambda leg: (leg.get(key) not in (None, False, 0, "")) != negated
    if m.group("ckey"):
        key, op = m.group("ckey"), m.group("op")
        literal = m.group("num") or (m.group("sq").replace("''", "'") if m.group("sq") is not None else m.group("dq"))
        want = literal.lower()
        return key, lambda leg: (_expression_text(leg.get(key)) == want) == (op == "==")
    key, needle = m.group("hkey"), m.group("needle").replace("''", "'").lower()

    def holds(leg: dict[str, Any]) -> bool:
        value = leg.get(key)
        if isinstance(value, list):
            return any(_expression_text(item) == needle for item in value)
        return needle in _expression_text(value)

    return key, holds


def _filter_legs_by_if(legs: list[dict[str, Any]], step_if: Any) -> list[dict[str, Any]]:
    """The legs a step's `if:` runs on, where it is a conjunction (`&&`) of terms _leg_term reads, each over a key the
    legs hold; every leg for any other condition, or where it runs on none."""
    if not step_if or not legs or legs == [{}]:
        return legs
    expr = str(step_if).strip()
    m_wrap = _EXPR_RE.match(expr)
    if m_wrap:
        expr = m_wrap.group(1)
    if "||" in expr:
        return legs
    tests = []
    for term in expr.split("&&"):
        read = _leg_term(term)
        if read is None or not any(read[0] in leg for leg in legs):
            return legs
        tests.append(read[1])
    matched = [leg for leg in legs if all(test(leg) for test in tests)]
    return matched or legs


def _resolve_timeout(raw: Any, legs: list[dict[str, Any]] | None) -> tuple[list[int] | None, str]:
    """Resolve a job or step `timeout-minutes` across `legs`.

    Returns (list_of_int_limits_or_None, status) where status is:
      "default"    -> raw was None
      "resolved"   -> every leg resolved to a positive int
      "unresolved" -> expression or non-int could not be resolved
    """
    if raw is None:
        return None, "default"
    n = _parse_int(raw)
    if n is not None:
        return [n], "resolved"
    if isinstance(raw, str):
        m_expr = _EXPR_RE.match(raw.strip())
        if m_expr:
            inner = m_expr.group(1).strip()
            m_mat = _MATRIX_REF_RE.match(inner)
            if m_mat and legs is not None:
                field_name = m_mat.group(1)
                vals: list[int] = []
                for leg in legs:
                    v = _parse_int(leg.get(field_name))
                    if v is None:
                        return None, "unresolved"
                    vals.append(v)
                if vals:
                    return sorted(set(vals)), "resolved"
    return None, "unresolved"


def step_display_name(step: dict[str, Any]) -> str:
    """GitHub Actions display name for a step."""
    name = step.get("name")
    if name is not None and str(name).strip():
        return str(name).strip()
    uses = step.get("uses")
    if uses is not None and str(uses).strip():
        return f"Run {str(uses).strip()}"
    run = step.get("run")
    if run is not None:
        for line in str(run).splitlines():
            if line.strip():
                return f"Run {line.strip()}"
    return "Run"


def step_identity(step: dict[str, Any]) -> str:
    """Stable step identity within a job (shared with the reading's join):
    `id` where it has one, else `uses` without `@ref` plus canonical `with` map,
    else `run` text with whitespace folded."""
    step_id = step.get("id")
    if step_id is not None and str(step_id).strip():
        return f"id:{str(step_id).strip()}"
    uses = step.get("uses")
    if uses is not None and str(uses).strip():
        base = str(uses).strip().split("@", 1)[0]
        with_map = step.get("with")
        if isinstance(with_map, dict) and with_map:
            canon = json.dumps(with_map, sort_keys=True, separators=(",", ":"), default=str)
            return f"uses:{base}|with={canon}"
        return f"uses:{base}"
    run = str(step.get("run", ""))
    folded = " ".join(run.split())
    return f"run:{folded}"


def _step_lines(node: Any) -> frozenset[int]:
    """The 1-based numbers of the lines of every step's `uses:` and `run:` in a composed workflow or composite action."""
    if not isinstance(node, yaml.MappingNode):
        return frozenset()
    covered: set[int] = set()

    def add_steps(steps_node: Any) -> None:
        if not isinstance(steps_node, yaml.SequenceNode):
            return
        for step_node in steps_node.value:
            if not isinstance(step_node, yaml.MappingNode):
                continue
            for k_node, v_node in step_node.value:
                if isinstance(k_node, yaml.ScalarNode) and k_node.value in ("uses", "run"):
                    covered.update(_value_lines(k_node, v_node))

    jobs = mapping_get(node, "jobs")
    if isinstance(jobs, yaml.MappingNode):
        for _, job_node in jobs.value:
            add_steps(mapping_get(job_node, "steps"))
    runs = mapping_get(node, "runs")
    if isinstance(runs, yaml.MappingNode):
        add_steps(mapping_get(runs, "steps"))
    return frozenset(covered)


def _value_lines(k_node: Any, v_node: Any) -> range:
    """The 1-based numbers of the lines of a key and its value."""
    start = k_node.start_mark.line + 1
    # end_mark.line is 0-based; if end_mark.column == 0 it sits on the line after
    end = v_node.end_mark.line + (0 if v_node.end_mark.column == 0 else 1)
    return range(start, max(start, end) + 1)


_CUT_IF_RE = re.compile(r"^steps\.([A-Za-z0-9_-]+)\.outputs\.cut == 'true'$")


def _condition(step: dict[str, Any]) -> str:
    """A step's `if:`, with any ${{ }} around it taken off and its white space folded; "" for none."""
    raw = step.get("if")
    if raw is None:
        return ""
    text = str(raw).strip()
    m = _EXPR_RE.match(text)
    return one_line(m.group(1) if m else text)


def _continues_on_error(step: dict[str, Any]) -> bool:
    coe = step.get("continue-on-error")
    return coe is not None and coe is not False and str(coe).strip().lower() != "false"


