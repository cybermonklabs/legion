"""Compare the registrations produced by the actual Bun test actions."""

import hashlib
import json
from collections import Counter, defaultdict
from pathlib import PurePosixPath
from typing import NamedTuple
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


class Unknown(str):
    """An UNKNOWN about the named targets. The action check decides whether it fails."""

    def __new__(cls, message, *targets):
        finding = super().__new__(cls, message)
        finding.targets = frozenset(targets)
        return finding


class UnresolvedCallbacks(Unknown):
    """An UNKNOWN for callbacks the check cannot resolve."""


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


def evidence_json(root, record, relative):
    """Read the JSON evidence file `relative` below `root` that `record` names by path and digest."""
    if not isinstance(record, dict):
        raise ValueError("invalid evidence record")
    path = root / relative
    if record.get("file") != relative or path.resolve() != root.resolve() / relative:
        raise ValueError("evidence file path differs")
    blob = path.read_bytes()
    if hashlib.sha256(blob).hexdigest() != record.get("digest"):
        raise ValueError("evidence file digest differs")
    return json_object(blob)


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
                receipt = evidence_json(root, record, f"{side}/{token}.json")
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
                discovery = evidence_json(root, discovery_binding, f"{side}/{token}.discovery.json")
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
    family, _, _, parent = grant
    if row["name"] != family[2][-1]:
        return None
    suite = row["suite"]
    if tuple(scope["title"] for scope in suite) != family[2][:-1]:
        return None
    if parent is None:
        return grant if not suite and row["entry"] == family[0] else None
    return grant if len(suite) == 1 and source_site(suite[0]) == parent else None


def matches_hook_operand(row, operand):
    if operand is not None:
        return row["operand"] == operand
    return milliseconds(row["operand"]) and row["operand"] == row["timeout"]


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


def base_case_budgets(root, before_tree, *, recorder_digest):
    """Map each case the base receipts of the artifact at `root` register, as its `case_key`, to the
    lowest budget among its registrations. Raise ValueError unless the base side is the trusted
    recorder's capture of `before_tree`."""
    manifest = json_object((root / "manifest.json").read_bytes())
    if type(manifest.get("format")) is not int or manifest["format"] != 2 or manifest.keys() != {"format", "base", "head"}:
        raise ValueError("incompatible Bun registration receipt protocol")
    binding = manifest["base"]
    if (not isinstance(binding, dict)
            or binding.keys() != {"snapshot", "side", "invocation", "discovery_invocation", "recorder_digest", "targets"}
            or binding["snapshot"] != before_tree or binding["side"] != "base"
            or not isinstance(binding["targets"], dict)):
        raise ValueError("the base receipts are not bound to the comparison base")
    if binding["recorder_digest"] != recorder_digest:
        raise ValueError("the base receipts do not identify the trusted recorder")
    budgets = {}
    for label, record in sorted(binding["targets"].items()):
        receipt = evidence_json(root, record, f"base/{hashlib.sha256(label.encode()).hexdigest()}.json")
        if not valid_receipt(receipt, label) or receipt["format"] != 2:
            raise ValueError(f"invalid base registration receipt for {label}")
        for row in receipt["rows"]:
            if row["kind"] == "row":
                key = case_key(label, row)
                budgets[key] = min(budgets.get(key, 2**32), ceiling(row))
    return budgets


class BudgetCandidate(NamedTuple):
    limit: int
    invocations: int
    origin: tuple | None
    eligible: bool


def case_origin(row, unchanged_sources):
    frames = tuple((source_site(frame), tuple(frame["caller"]) if frame["caller"] else None)
                   for frame in (*row["suite"], row))
    if any(site is None or site[0] not in unchanged_sources or
           (caller is not None and caller[0] not in unchanged_sources) for site, caller in frames):
        return None
    return frames


def action_budgets(rows, threshold, target, case_keys, case_caps, hook_grants, unchanged_sources):
    """Count registered cases and the hooks they schedule, including skipped cases."""
    cases_per_scope = Counter()
    for row in rows:
        if row["kind"] == "row":
            path = scope_path(row)
            for depth in range(len(path) + 1):
                cases_per_scope[row["entry"], path[:depth]] += 1

    budgets = defaultdict(Counter)
    candidates = defaultdict(list)
    for row in rows:
        limit = ceiling(row)
        invocations, bound, origin = 1, 0, None
        key = None
        if row["kind"] == "hook":
            scope = row["entry"], scope_path(row)
            if row["name"] in ("beforeEach", "afterEach"):
                invocations = cases_per_scope[scope]
                if not invocations:
                    continue
            grant = hook_grant(row, hook_grants) if hook_grants else None
            if grant is not None:
                key = "hook", *scope, grant[0]
                if matches_hook_operand(row, grant[2]):
                    bound = grant[1]
        elif case_keys and not row["preload"]:
            case = case_key(target, row)
            if case in case_keys:
                key = "row", *case
                bound = max(case_caps.get(case, (0,)))
                origin = case_origin(row, unchanged_sources)
        if key is not None:
            candidates[key].append(BudgetCandidate(limit, invocations, origin, threshold < limit <= bound))
        if limit > threshold:
            budgets[row["kind"]][limit] += invocations
    return budgets, candidates


def strongest_hook_exemption(candidates):
    return max((row for row in candidates if row.eligible), key=lambda row: row.limit, default=None)


def reserve_budget(budget, row, threshold):
    if row.limit > threshold:
        budget[row.limit] -= row.invocations
        if budget[row.limit] == 0:
            del budget[row.limit]


def base_exemption_choices(eligible, counterpart):
    """For one counterpart, the smallest and largest extra removals bound all other choices."""
    if not eligible:
        return (None,)
    first, last = eligible[0], eligible[-1]
    if counterpart is None or len(eligible) == 1:
        return first, last
    if counterpart not in (first, last):
        return first, last, counterpart
    return (counterpart, eligible[1 if first == counterpart else 0], eligible[-2 if last == counterpart else -1])


def case_reservations(prior, head, threshold):
    """List the possible base and head budget removals for one case cap."""
    old_exempt = sorted((index for index, row in enumerate(prior) if row.eligible),
                        key=lambda index: prior[index].limit)
    new_exempt = {row for row in head if row.eligible}
    by_origin = defaultdict(list)
    for index, row in enumerate(prior):
        by_origin[row.origin].append(index)
    head_counts = Counter(row.origin for row in head)
    paired = {matches[0] for origin, matches in by_origin.items()
              if origin is not None and len(matches) == head_counts[origin] == 1}
    if new_exempt and len(paired) == len(prior) and Counter(prior) == Counter(head):
        limit = max(row.limit for row in new_exempt)
        return [((limit,), limit)]

    options = set()
    for row in new_exempt or (None,):
        if row is None or not prior:
            counterparts = [None]
        elif len(prior) == len(head) == 1:
            counterparts = [0]
        elif row.origin is None:
            counterparts = [None, *(index for index in range(len(prior)) if index not in paired)]
        else:
            counterparts = list(by_origin[row.origin])
            if head_counts[row.origin] > len(counterparts):
                counterparts.extend([None, *by_origin[None]])
        for counterpart in counterparts:
            eligible_counterpart = (counterpart if counterpart is not None and prior[counterpart].eligible else None)
            for index in base_exemption_choices(old_exempt, eligible_counterpart):
                removed = tuple(sorted(prior[i].limit for i in {index, counterpart}
                                       if i is not None and prior[i].limit > threshold))
                options.add((removed, row.limit if row is not None else 0))
    return sorted(options)


def remove_case_budgets(before, after, reservations):
    reserved_base, reserved_head = Counter(), Counter()
    for prior_limits, head_limit in reservations:
        reserved_base.update(prior_limits)
        if head_limit:
            reserved_head[head_limit] += 1
    return before - reserved_base, after - reserved_head


def reserve_exemptions(previous, current, prior_candidates, head_candidates, threshold):
    fixed, ambiguous = [], {}
    for key in prior_candidates.keys() | head_candidates.keys():
        old = prior_candidates.get(key, ())
        new = head_candidates.get(key, ())
        if key[0] == "row":
            options = case_reservations(old, new, threshold)
            if len(options) == 1:
                fixed.extend(options)
            else:
                ambiguous[key[1:]] = options
            continue
        old_exempt = strongest_hook_exemption(old)
        new_exempt = strongest_hook_exemption(new)
        if old_exempt:
            reserve_budget(previous["hook"], old_exempt, threshold)
        if new_exempt:
            reserve_budget(current["hook"], new_exempt, threshold)
            if old and not old_exempt:
                reserve_budget(previous["hook"], max(old, key=lambda row: row.limit), threshold)
    before, after = remove_case_budgets(previous["row"], current["row"], fixed)
    return before, after, ambiguous


def pressure(reservation, cutoff):
    prior, head = reservation
    return sum(limit >= cutoff for limit in prior) - (head >= cutoff)


def fits_some_case_assignment(options, slack, cutoffs):
    vectors = [{tuple(pressure(choice, cutoff) for cutoff in cutoffs) for choice in choices} for choices in options]
    floor = [tuple(0 for _ in cutoffs)]
    for choices in reversed(vectors):
        floor.append(tuple(remaining + min(profile[index] for profile in choices)
                           for index, remaining in enumerate(floor[-1])))
    pending = [(0, slack)]
    seen = set()
    while pending:
        index, remaining = pending.pop()
        if any(value < bound for value, bound in zip(remaining, floor[-index - 1], strict=True)):
            continue
        if index == len(vectors):
            return True
        state = index, remaining
        if state not in seen:
            seen.add(state)
            pending.extend((index + 1, tuple(value - used for value, used in zip(remaining, profile, strict=True)))
                           for profile in vectors[index])
    return False


def compare_case_reservations(before, after, ambiguous):
    """Use one ownership choice per cap across all deadlines."""
    if not ambiguous:
        return before, after, []
    keys = sorted(ambiguous)
    options = [ambiguous[key] for key in keys]
    cutoffs = sorted(after, reverse=True)
    slack = tuple(sum(count for limit, count in before.items() if limit >= cutoff) -
                  sum(count for limit, count in after.items() if limit >= cutoff) for cutoff in cutoffs)
    for cutoff, available in zip(cutoffs, slack, strict=True):
        worst = [max(choices, key=lambda choice: pressure(choice, cutoff)) for choices in options]
        if sum(pressure(choice, cutoff) for choice in worst) > available:
            if fits_some_case_assignment(options, slack, cutoffs):
                return before, after, keys
            return (*remove_case_budgets(before, after, worst), [])
    return (*remove_case_budgets(before, after, [choices[0] for choices in options]), [])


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


def registration_groups(rows):
    groups = defaultdict(list)
    for row in rows:
        titles = tuple(scope["title"] for scope in row["suite"])
        groups[row["entry"], row["kind"], titles, row["name"]].append(row)
    return groups


def literal_candidates(rows, sites):
    if not sites:
        return {}
    candidates = defaultdict(list)
    counts = Counter(source_site(row) for row in rows)
    for index, row in enumerate(rows):
        site = source_site(row)
        if (site not in sites or counts[site] != 1 or site[0] != row["entry"]
                or row["preload"] or row["caller"] is not None):
            continue
        kind, titles, name, scopes, _, lexical_path = sites[site]
        if ((kind, name) != row_name(row)
                or tuple(scope["title"] for scope in row["suite"]) != titles
                or tuple(source_site(scope) for scope in row["suite"]) != scopes
                or any(scope["caller"] is not None for scope in row["suite"])):
            continue
        candidates[site[0], lexical_path].append(index)
    return {identity: indices[0] for identity, indices in candidates.items() if len(indices) == 1}


def registration_allowance(row, group, target, threshold, case_caps, hook_grants):
    if row["kind"] == "hook":
        grant = hook_grant(row, hook_grants) if hook_grants else None
        return grant[1] if grant and matches_hook_operand(row, grant[2]) else threshold
    if row["preload"]:
        return threshold
    cap = max(case_caps.get(case_key(target, row), (threshold,)))
    eligible = sum(not member["preload"] and threshold < ceiling(member) <= cap for member in group)
    return cap if eligible == 1 else threshold


def ownership_findings(target, old_rows, head_rows, threshold, literal_sites, case_caps, hook_grants, affected):
    """Check callback ownership before registrations are reduced to invocation counts."""
    prior_groups, current_groups = registration_groups(old_rows), registration_groups(head_rows)
    reported_entries = set()
    unresolved_budgets = defaultdict(set)
    def inputs(row, side):
        return affected(row, side) if affected is not None else {""}

    def body(sites, row):
        return sites[source_site(row)][4]

    def body_inputs_changed(sites, row, side):
        # A changed entry matters when the callback names an import, which the entry's other
        # statements can reconfigure. Its own text and fixed local functions are in its body token.
        token = body(sites, row)
        names_import = token[0] != "body" or bool(token[2])
        return any(path != row["entry"] or names_import for path in inputs(row, side))

    removed = [key for key in sorted(prior_groups.keys() - current_groups.keys())
               if len(prior_groups[key]) > 1
               and any(ceiling(row) > threshold and inputs(row, 0) for row in prior_groups[key])]
    if removed:
        def elevated(rows):
            return Counter(limit for row in rows if (limit := ceiling(row)) > threshold)

        raised_kinds = {key[1] for key, rows in current_groups.items()
                        if budget_excess(elevated(prior_groups.get(key, ())), elevated(rows), threshold)}
        for entry, kind, titles, name in removed:
            if kind in raised_kinds:
                reported_entries.add(entry)
                display = " > ".join((*titles, name))
                yield Unknown(f"UNKNOWN: {target}: cannot match the above-default Bun timeouts from removed "
                              f"repeated registrations for {display!r} in {entry} to higher deadlines under other "
                              "titles.", target)
    for (entry, kind, titles, name), current in sorted(current_groups.items()):
        prior = prior_groups.get((entry, kind, titles, name), ())
        old_sites, new_sites = literal_sites
        old, new = (literal_candidates(rows, sites)
                    for rows, sites in zip((prior, current), literal_sites, strict=True))
        matched = old.keys() & new.keys()
        old_matched = {old[identity] for identity in matched}
        new_matched = {new[identity] for identity in matched}
        display = " > ".join((*titles, name))
        label = "hook" if kind == "hook" else "case"
        for identity in sorted(matched):
            before, after = prior[old[identity]], current[new[identity]]
            allowed = max(ceiling(before), threshold,
                          registration_allowance(after, current, target, threshold, case_caps, hook_grants))
            if ceiling(after) > allowed:
                path, line, column = source_site(after)
                yield (f"{path}:{line}:{column}: {target}: Bun {label} {display!r} timeout rose "
                       f"from {display_timeout(allowed)} to {display_timeout(ceiling(after))}")
        # Literal sites that share a title and carry unequal budgets keep them only while every
        # callback runs what it ran before. A body edit or move among them could move work between
        # the budgets without changing any site.
        literal_rows = [(old_sites, prior[index], 0) for index in old.values()]
        literal_rows += [(new_sites, current[index], 1) for index in new.values()]
        body_unknown = (max(len(old), len(new)) > 1
                        and len({ceiling(row) for _, row, _ in literal_rows}) > 1
                        and (any(body(old_sites, prior[old[identity]]) != body(new_sites, current[new[identity]])
                                 for identity in matched)
                             or any(body_inputs_changed(sites, row, side) for sites, row, side in literal_rows)))
        if body_unknown:
            reported_entries.add(entry)
            yield Unknown(f"UNKNOWN: {target}: indistinguishable Bun {label} registrations for {display!r} in {entry} "
                          "share a title and unequal timeouts, and what a callback runs changed. "
                          "Give the cases distinct titles.", target)
        remaining = defaultdict(set)
        for index, row in enumerate(current):
            if index not in new_matched:
                for path in inputs(row, 1):
                    remaining[path].add(ceiling(row))
                    unresolved_budgets[entry, path].add(ceiling(row))
        if not remaining:
            continue
        if max(len(prior), len(current)) < 2:
            continue
        for index, row in enumerate(prior):
            if index not in old_matched:
                for path in inputs(row, 0):
                    if path in remaining:
                        remaining[path].add(ceiling(row))
        if not body_unknown and any(len(budgets) > 1 or max(budgets) > threshold for budgets in remaining.values()):
            reported_entries.add(entry)
            yield UnresolvedCallbacks(
                f"UNKNOWN: {target}: indistinguishable Bun {label} registrations for {display!r} in {entry} "
                "have unequal or above-default timeouts and their inputs changed. "
                "Use direct literal callbacks whose inputs can be verified.", target)

    for entry, path in sorted(unresolved_budgets):
        budgets = unresolved_budgets[entry, path]
        if entry not in reported_entries and (len(budgets) > 1 or max(budgets) > threshold):
            reported_entries.add(entry)
            yield UnresolvedCallbacks(
                f"UNKNOWN: {target}: indistinguishable Bun callbacks in {entry} have unequal or "
                "above-default timeouts and their inputs changed. Use direct literal callbacks whose "
                "inputs can be verified.", target)


def compare_target(prior, head, threshold, *, hook_grants=None, case_caps=None,
                   prior_hook_grants=None, prior_case_caps=None, unchanged_sources=(),
                   literal_sites=None, affected=None):
    """Compare registration ownership when inputs changed and count the invocation budgets.

    Each UNKNOWN in the result is an `Unknown` about the head's target. Every other finding is definite."""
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
            return [*problems, Unknown(f"UNKNOWN: zero base candidate registrations for {target}", target)]
        missing = (set(prior["entries"]) & set(head["entries"])) - base_populated
        if missing:
            return [*problems, Unknown(f"UNKNOWN: missing base registrations for {target}: "
                                       f"{', '.join(sorted(missing))}", target)]

    case_caps, prior_case_caps = case_caps or {}, prior_case_caps or {}
    if literal_sites is not None:
        problems.extend(ownership_findings(target, old_rows, head["rows"], threshold, literal_sites, case_caps,
                                           hook_grants, affected))
    case_keys = case_caps.keys() | prior_case_caps.keys()
    current, head_candidates = action_budgets(head["rows"], threshold, target, case_keys, case_caps, hook_grants,
                                               unchanged_sources)
    previous, prior_candidates = action_budgets(old_rows, threshold, target, case_keys, prior_case_caps,
                                                  prior_hook_grants, unchanged_sources)
    before, after, ambiguous = reserve_exemptions(previous, current, prior_candidates, head_candidates, threshold)
    before, after, unresolved = compare_case_reservations(before, after, ambiguous)
    for _, entry, *titles in unresolved:
        problems.append(Unknown(f"UNKNOWN: {target}: Bun case exception for {' > '.join(titles)!r} in {entry} "
                                "could match multiple registrations. Give the duplicate tests distinct titles "
                                "or keep the cap at its original registration.", target))
    for label, base, proposal in (("case", before, after), ("hook", previous["hook"], current["hook"])):
        if label == "case" and unresolved:
            continue
        excess = budget_excess(base, proposal, threshold)
        if excess is not None:
            index, limit, bound = excess
            problems.append(f"{target}: Bun {label} budget {index} is {display_timeout(limit)}, "
                            f"above the base allowance of {display_timeout(bound)} "
                            f"({proposal.total()} head and {base.total()} base above {threshold} ms)")
    return problems
