"""Compare the registrations produced by the actual Bun test actions."""

import hashlib
import json
from collections import Counter, defaultdict
from pathlib import PurePosixPath
from uuid import UUID

BUN_VERSION = "1.4.4"
HOOKS = {"beforeAll", "beforeEach", "afterEach", "afterAll"}


def unique_object(pairs):
    fields = dict(pairs)
    if len(fields) != len(pairs):
        raise ValueError("duplicate JSON field")
    return fields


def json_object(blob):
    value = json.loads(blob, object_pairs_hook=unique_object)
    if not isinstance(value, dict):
        raise ValueError("expected a JSON object")
    return value


def repo_path(value):
    return (isinstance(value, str) and value not in {"", "."}
            and all(char not in value for char in ("\0", "\n", "\r", "\\")) and not PurePosixPath(value).is_absolute()
            and str(PurePosixPath(value)) == value and ".." not in PurePosixPath(value).parts)


def location(value):
    return (isinstance(value, list) and len(value) == 3 and repo_path(value[0])
            and all(type(number) is int and number > 0 for number in value[1:]))

def source_site(record):
    return tuple(record["site"]) if record["site"] is not None else None


def milliseconds(value):
    return type(value) is int and 0 < value < 2**32


def valid_scope(scope):
    return (isinstance(scope, dict) and scope.keys() == {"title", "occurrence", "site", "caller"}
            and isinstance(scope["title"], str)
            and type(scope.get("occurrence")) is int and scope["occurrence"] > 0
            and (scope["site"] is None or location(scope["site"]))
            and (scope["caller"] is None or location(scope["caller"])))


def valid_row(row, entries):
    if not isinstance(row, dict) or row.keys() != {
        "entry", "kind", "name", "suite", "occurrence", "site", "caller", "operand", "default", "timeout", "preload",
    }:
        return False
    kind, name = row.get("kind"), row.get("name")
    operand, default = row.get("operand"), row.get("default")
    return (kind in ("row", "hook") and isinstance(name, str) and (kind == "row" or name in HOOKS)
            and repo_path(row["entry"]) and row["entry"] in entries
            and type(row["occurrence"]) is int and row["occurrence"] > 0
            and type(row["preload"]) is bool and (row["site"] is None or location(row["site"]))
            and (row["caller"] is None or location(row["caller"]))
            and isinstance(row.get("suite"), list) and all(map(valid_scope, row["suite"]))
            and milliseconds(default) and (operand is None or type(operand) is int and 0 <= operand < 2**32)
            and type(row["timeout"]) is int
            and row["timeout"] == (operand if operand is not None else default))


def valid_command(record):
    arguments = record["arguments"]
    return ((record["directory"] == "" or repo_path(record["directory"]))
            and isinstance(arguments, list)
            and all(isinstance(word, str) and "\0" not in word for word in arguments))


def valid_entries(entries):
    return (isinstance(entries, list) and bool(entries) and all(map(repo_path, entries))
            and entries == sorted(set(entries)))


def valid_defaults(defaults, entries, row_counts):
    if not isinstance(defaults, list) or len(defaults) != len(entries):
        return False
    for entry, record in zip(entries, defaults, strict=True):
        if (not isinstance(record, dict) or record.keys() != {"entry", "worker", "setters"}
                or record["entry"] != entry or type(record["worker"]) is not bool
                or not isinstance(record["setters"], list)):
            return False
        position = 0
        for event in record["setters"]:
            if (not isinstance(event, dict) or event.keys() != {"site", "preload", "timeout", "position"}
                    or not location(event["site"]) or not milliseconds(event["timeout"])
                    or type(event["preload"]) is not bool or type(event["position"]) is not int
                    or not position <= event["position"] <= row_counts[entry]):
                return False
            position = event["position"]
    return True


def valid_discovery(discovery, target):
    return (isinstance(discovery, dict)
            and discovery.keys() == {"format", "target", "bun", "directory", "arguments", "entries"}
            and type(discovery["format"]) is int and discovery["format"] == 1
            and discovery["target"] == target and discovery["bun"] == BUN_VERSION
            and valid_command(discovery) and valid_entries(discovery["entries"]))


def valid_receipt(receipt, target):
    if (not isinstance(receipt, dict) or type(receipt.get("format")) is not int
            or receipt["format"] not in (1, 2)
            or receipt.get("target") != target or receipt.get("bun") != BUN_VERSION):
        return False
    fields = {"format", "target", "bun", "entries", "scopes", "rows"}
    if receipt["format"] == 2:
        fields |= {"directory", "arguments", "defaults"}
    if receipt.keys() != fields or (receipt["format"] == 2 and not valid_command(receipt)):
        return False
    entries, recorded_scopes, rows = receipt["entries"], receipt["scopes"], receipt["rows"]
    if not valid_entries(entries) or not isinstance(recorded_scopes, list) or not isinstance(rows, list):
        return False
    selected = set(entries)
    ancestry = {}
    sibling_counts = Counter()
    last_entry = ""
    for descriptor in recorded_scopes:
        if (not isinstance(descriptor, dict) or descriptor.keys() != {"entry", "suite"}
                or not repo_path(descriptor["entry"]) or descriptor["entry"] not in selected):
            return False
        entry, suite = descriptor["entry"], descriptor["suite"]
        if (entry < last_entry or not isinstance(suite, list) or not suite or not all(map(valid_scope, suite))):
            return False
        last_entry = entry
        path = scope_path(descriptor)
        parent, (title, ordinal) = path[:-1], path[-1]
        if parent and ancestry.get((entry, parent)) != suite[:-1]:
            return False
        sibling_counts[entry, parent, title] += 1
        if ordinal != sibling_counts[entry, parent, title]:
            return False
        ancestry[entry, path] = suite

    occurrences = Counter()
    last_entry = ""
    for row in rows:
        if not valid_row(row, selected) or row["entry"] < last_entry:
            return False
        entry, path = row["entry"], scope_path(row)
        last_entry = entry
        if path and ancestry.get((entry, path)) != row["suite"]:
            return False
        identity = entry, path, row_name(row)
        occurrences[identity] += 1
        if row["occurrence"] != occurrences[identity]:
            return False
    return receipt["format"] == 1 or valid_defaults(receipt["defaults"], entries, Counter(row["entry"] for row in rows))


def workflow_identity():
    """Read the current workflow identity for a hosted registration replay."""
    from casecap.capture_bun_registrations import CaptureError, workflow_identity as current_workflow

    try:
        return current_workflow()
    except CaptureError as error:
        raise ValueError(f"UNKNOWN: {error}") from error


def read_bundle(root, head_side, before_tree, head_tree, before_targets, head_targets, *,
                recorder_digest, allow_empty=False, workflow=None, _verify_discovery=None):
    """Validate both snapshots and return their action receipts keyed by label."""
    try:
        manifest = json_object((root / "manifest.json").read_bytes())
    except (OSError, ValueError) as error:
        raise ValueError("UNKNOWN: invalid Bun registration receipt manifest") from error
    if (type(manifest.get("format")) is not int or manifest["format"] != 2
            or manifest.keys() != {"format", "base", "head"} or head_side not in ("base", "head")):
        raise ValueError("UNKNOWN: incompatible Bun registration receipt protocol")
    before_targets, head_targets = set(before_targets), set(head_targets)
    if not allow_empty and not (before_targets and head_targets):
        raise ValueError("UNKNOWN: no public Bun actions to compare")
    if head_side == "base" and (before_tree != head_tree or before_targets != head_targets):
        raise ValueError("UNKNOWN: base-only Bun registration replay requires identical trees and targets")

    invocations = set()

    def read_file(record, relative):
        if not isinstance(record, dict):
            raise ValueError("invalid evidence record")
        path = root / relative
        if record.get("file") != relative or path.resolve() != root.resolve() / relative:
            raise ValueError("evidence file path differs")
        blob = path.read_bytes()
        if hashlib.sha256(blob).hexdigest() != record.get("digest"):
            raise ValueError("evidence file digest differs")
        return json_object(blob)

    def read_side(side, tree, expected):
        binding = manifest.get(side)
        if (not isinstance(binding, dict)
                or binding.keys() != {"snapshot", "side", "invocation", "discovery_invocation", "recorder_digest", "targets"}
                or binding["snapshot"] != tree or binding["side"] != side):
            raise ValueError(f"UNKNOWN: invalid {side} Bun registration receipt binding")
        if binding.get("recorder_digest") != recorder_digest:
            raise ValueError(f"UNKNOWN: {side} Bun registration receipt does not identify the trusted recorder")
        invocation = binding.get("invocation")
        discovery_invocation = binding.get("discovery_invocation")
        if invocation is None and discovery_invocation is None and allow_empty and not expected and binding.get("targets") == {}:
            return {}
        for kind, identity in (("registration", invocation), ("discovery", discovery_invocation)):
            try:
                if not isinstance(identity, str) or str(UUID(identity, version=4)) != identity or identity in invocations:
                    raise ValueError("invalid or repeated invocation UUID")
            except ValueError as error:
                raise ValueError(f"UNKNOWN: invalid {side} Bun {kind} invocation") from error
            invocations.add(identity)
        targets = binding.get("targets")
        if not isinstance(targets, dict) or targets.keys() != expected:
            missing = sorted(expected - targets.keys()) if isinstance(targets, dict) else sorted(expected)
            detail = f" (missing {', '.join(missing)})" if missing else " (unexpected labels)"
            raise ValueError(f"UNKNOWN: {side} Bun registration receipt targets differ{detail}")
        receipts = {}
        for label, record in sorted(targets.items()):
            token = hashlib.sha256(label.encode()).hexdigest()
            try:
                receipt = read_file(record, f"{side}/{token}.json")
                if not valid_receipt(receipt, label) or receipt["format"] != 2:
                    raise ValueError("invalid registration receipt contents")
            except (OSError, ValueError) as error:
                raise ValueError(f"UNKNOWN: invalid {side} Bun registration receipt for {label}") from error
            try:
                discovery_binding = record["discovery"]
                if (discovery_binding["side"], discovery_binding["snapshot"], discovery_binding["invocation"]) != (
                    side, tree, discovery_invocation
                ):
                    raise ValueError("discovery names a different side, tree or invocation")
                discovery = read_file(discovery_binding, f"{side}/{token}.discovery.json")
                if not valid_discovery(discovery, label):
                    raise ValueError("invalid discovery contents")
                if any(discovery[key] != receipt[key] for key in ("directory", "arguments")):
                    raise ValueError("the resolved discovery and registration commands differ")
            except (KeyError, TypeError, OSError, ValueError) as error:
                raise ValueError(f"UNKNOWN: invalid {side} Bun discovery for {label}: {error}") from error
            recorded = set(receipt["entries"])
            selected = set(discovery["entries"])
            if recorded != selected:
                differences = [f"omitted selected Bun test entry {path}" for path in sorted(selected - recorded)]
                differences.extend(f"recorded undeclared Bun test entry {path}" for path in sorted(recorded - selected))
                raise ValueError(f"UNKNOWN: {side} {label}: " + "; ".join(differences))
            receipts[label] = receipt
        if expected:
            verify_discovery = _verify_discovery
            if verify_discovery is None:
                from casecap.capture_bun_registrations import verify_discovery_completion
                verify_discovery = verify_discovery_completion
            verify_discovery(root, side, binding, tree, expected, workflow)
        return receipts

    base_receipts = read_side("base", before_tree, before_targets)
    if head_side == "base":
        return base_receipts, base_receipts
    return base_receipts, read_side("head", head_tree, head_targets)


def scope_path(row):
    return tuple((scope["title"], scope["occurrence"]) for scope in row["suite"])


def row_name(row):
    return row["kind"], row["name"]


def hook_grant(row, grants):
    if row["kind"] != "hook" or row["preload"]:
        return None
    grant = grants.get(source_site(row))
    if grant is None:
        return None
    family, _, operand, parent = grant
    matches_operand = (row["operand"] == operand if operand is not None
                       else milliseconds(row["operand"]) and row["operand"] == row["timeout"])
    if not matches_operand or row["name"] != family[2][-1]:
        return None
    suite = row["suite"]
    if tuple(scope["title"] for scope in suite) != family[2][:-1]:
        return None
    if parent is None:
        return grant if not suite and row["entry"] == family[0] else None
    return grant if len(suite) == 1 and source_site(suite[0]) == parent else None


def ceiling(row):
    return row["timeout"] or 2**32


def add_positions(positions, records):
    for record in records:
        for frame in (record["site"], record["caller"]):
            if frame is not None:
                path, line, column = frame
                positions[path].add((line, column))


def source_positions(base_receipts, head_receipts):
    """Find the sources implicated in recorded defaults and fixture placements."""
    sides = defaultdict(set), defaultdict(set)
    for positions, receipts in zip(sides, (base_receipts, head_receipts), strict=True):
        for receipt in receipts.values():
            for entry in receipt["entries"]:
                positions.setdefault(entry, set())
            for evidence in receipt.get("defaults", ()):
                for setter in evidence["setters"]:
                    path, line, column = setter["site"]
                    positions[path].add((line, column))
            for descriptor in receipt["scopes"]:
                add_positions(positions, descriptor["suite"])
            for row in receipt["rows"]:
                add_positions(positions, [row, *row["suite"]])
    return sides


def case_key(target, row):
    return target, row["entry"], *(scope["title"] for scope in row["suite"]), row["name"]


def action_budgets(rows, threshold, *, target=None, hook_grants=None, case_caps=None, reserved=None):
    """Count the budgets of every registered case and its hooks.

    The receipt includes skipped, todo and filtered cases. Changing their execution
    status alone leaves the invocation budget unchanged.

    Apply each side's own exceptions first. A head exception reserves a matching
    base occurrence only when the base has no eligible exception for that key.
    """
    cases_per_scope = Counter()
    for row in rows:
        if row["kind"] == "row":
            path = scope_path(row)
            for depth in range(len(path) + 1):
                cases_per_scope[row["entry"], path[:depth]] += 1

    budgets = defaultdict(Counter)
    exemptions = {}
    reserved = reserved or {}
    case_caps = case_caps or {}
    for row in sorted(rows, key=ceiling, reverse=True):
        limit = ceiling(row)
        if limit <= threshold:
            break
        invocations = 1
        key, bound = None, 0
        if row["kind"] == "hook":
            scope = row["entry"], scope_path(row)
            if row["name"] in ("beforeEach", "afterEach"):
                invocations = cases_per_scope[scope]
                if not invocations:
                    continue
            grant = hook_grant(row, hook_grants) if hook_grants else None
            if grant is not None:
                key, bound = ("hook", *scope, grant[0]), grant[1]
        elif (case_caps or reserved) and not row["preload"]:
            case = case_key(target, row)
            key, bound = ("row", *case), max(case_caps.get(case, (0,)))
        if key is not None:
            occurrence = scope_path(row), row["occurrence"]
            uses_cap = limit <= bound
            prior = exemptions.get(key)
            if (uses_cap and (prior is None or not prior[0])) or (
                    prior is None and reserved.get(key) == occurrence):
                exemptions[key] = uses_cap, occurrence, row["kind"], limit, invocations
        budgets[row["kind"]][limit] += invocations
    for _, _, kind, limit, invocations in exemptions.values():
        budgets[kind][limit] -= invocations
    return budgets, {key: exemption[1] for key, exemption in exemptions.items()}


def display_timeout(value):
    return "unbounded" if value == 2**32 else f"{value} ms"


def budget_excess(before, after, threshold):
    """Find the first violation of the sorted budgets using cumulative invocation counts."""
    base_count, head_count = 0, 0
    for limit in sorted(before.keys() | after.keys(), reverse=True):
        base_count += before[limit]
        head_count += after[limit]
        if head_count > base_count:
            allowance = max((value for value in before if value < limit), default=threshold)
            return base_count + 1, limit, allowance
    return None


def compare_target(prior, head, threshold, *, hook_grants=None, case_caps=None,
                   prior_hook_grants=None, prior_case_caps=None):
    """Compare the case and hook budget multisets of one public Bazel action."""
    target = head.get("target") if isinstance(head, dict) else None
    if (not isinstance(target, str) or not valid_receipt(head, target)
            or (prior is not None and not valid_receipt(prior, target))):
        raise ValueError(f"UNKNOWN: invalid Bun registration receipt for {target}")
    old_rows = prior["rows"] if prior is not None else ()
    populated = {row["entry"] for row in head["rows"] if not row["preload"] and row["kind"] == "row"}
    problems = [f"{entry}: Bun selected an entry with no registrations in {target}"
                for entry in sorted(set(head["entries"]) - populated)]
    if prior is not None:
        base_populated = {row["entry"] for row in old_rows if not row["preload"] and row["kind"] == "row"}
        if not base_populated:
            return [*problems, f"UNKNOWN: zero base candidate registrations for {target}"]
        missing = (set(prior["entries"]) & set(head["entries"])) - base_populated
        if missing:
            return [*problems, f"UNKNOWN: missing base registrations for {target}: {', '.join(sorted(missing))}"]

    current, reserved = action_budgets(head["rows"], threshold, target=target,
                                       hook_grants=hook_grants, case_caps=case_caps)
    # An exempt head invocation still uses the prior budget at its own case or fixture site.
    previous, _ = action_budgets(old_rows, threshold, target=target, reserved=reserved,
                                 hook_grants=prior_hook_grants, case_caps=prior_case_caps)
    for kind, label in (("row", "case"), ("hook", "hook")):
        excess = budget_excess(previous[kind], current[kind], threshold)
        if excess is not None:
            index, limit, bound = excess
            problems.append(f"{target}: Bun {label} budget {index} is {display_timeout(limit)}, "
                            f"above the base allowance of {display_timeout(bound)} "
                            f"({current[kind].total()} head and {previous[kind].total()} base above {threshold} ms)")
    return problems
