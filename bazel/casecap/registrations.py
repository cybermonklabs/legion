"""Compare the registrations produced by the actual Bun test actions."""

import hashlib
import json
from collections import Counter, defaultdict, deque
from pathlib import PurePosixPath
from uuid import UUID

BUN_VERSION = "1.4.4"
PROCESS_ROW = "packages/activity/server/process-row.ts"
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


def valid_receipt(receipt, target):
    if (not isinstance(receipt, dict)
            or receipt.keys() != {"format", "target", "bun", "entries", "scopes", "rows"}
            or type(receipt["format"]) is not int or receipt["format"] != 1
            or receipt["target"] != target or receipt["bun"] != BUN_VERSION):
        return False
    entries, recorded_scopes, rows = receipt["entries"], receipt["scopes"], receipt["rows"]
    if (not isinstance(entries, list) or not entries or not all(map(repo_path, entries))
            or entries != sorted(set(entries)) or not isinstance(recorded_scopes, list) or not isinstance(rows, list)):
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
    return True


def read_bundle(root, head_side, before_tree, head_tree, before_targets, head_targets, *,
                recorder_digest, allow_empty=False):
    """Validate both snapshots and return their action receipts keyed by label."""
    try:
        manifest = json_object((root / "manifest.json").read_bytes())
    except (OSError, ValueError) as error:
        raise ValueError("UNKNOWN: invalid Bun registration receipt manifest") from error
    if (type(manifest.get("format")) is not int or manifest["format"] != 1
            or manifest.keys() != {"format", "base", "head"} or head_side not in ("base", "head")):
        raise ValueError("UNKNOWN: incompatible Bun registration receipt protocol")
    before_targets, head_targets = set(before_targets), set(head_targets)
    if not allow_empty and not (before_targets and head_targets):
        raise ValueError("UNKNOWN: no public Bun actions to compare")
    if head_side == "base" and (before_tree != head_tree or before_targets != head_targets):
        raise ValueError("UNKNOWN: base-only Bun registration replay requires identical trees and targets")

    def read_side(side, tree, expected):
        binding = manifest.get(side)
        if (not isinstance(binding, dict) or binding.get("snapshot") != tree
                or binding.get("side") != side):
            raise ValueError(f"UNKNOWN: invalid {side} Bun registration receipt binding")
        if binding.get("recorder_digest") != recorder_digest:
            raise ValueError(f"UNKNOWN: {side} Bun registration receipt does not identify the trusted recorder")
        invocation = binding.get("invocation")
        if invocation is None and allow_empty and not expected and binding.get("targets") == {}:
            return None, {}
        try:
            if not isinstance(invocation, str) or str(UUID(invocation, version=4)) != invocation:
                raise ValueError("invalid invocation UUID")
        except ValueError as error:
            raise ValueError(f"UNKNOWN: invalid {side} Bun registration invocation") from error
        targets = binding.get("targets")
        if not isinstance(targets, dict) or targets.keys() != expected:
            missing = sorted(expected - targets.keys()) if isinstance(targets, dict) else sorted(expected)
            detail = f" (missing {', '.join(missing)})" if missing else " (unexpected labels)"
            raise ValueError(f"UNKNOWN: {side} Bun registration receipt targets differ{detail}")
        receipts = {}
        for label, record in sorted(targets.items()):
            token = hashlib.sha256(label.encode()).hexdigest()
            relative = f"{side}/{token}.json"
            try:
                path = root / relative
                if (not isinstance(record, dict) or record.get("file") != relative
                        or path.resolve() != root.resolve() / relative):
                    raise ValueError("registration receipt path differs")
                blob = path.read_bytes()
                if hashlib.sha256(blob).hexdigest() != record.get("digest"):
                    raise ValueError("registration receipt digest differs")
                receipt = json_object(blob)
                if not valid_receipt(receipt, label):
                    raise ValueError("invalid registration receipt contents")
                receipts[label] = receipt
            except (OSError, ValueError) as error:
                raise ValueError(f"UNKNOWN: invalid {side} Bun registration receipt for {label}") from error
        return invocation, receipts

    prior, base_receipts = read_side("base", before_tree, before_targets)
    if head_side == "base":
        return base_receipts, base_receipts
    current, head_receipts = read_side(head_side, head_tree, head_targets)
    if prior is not None and prior == current:
        raise ValueError("UNKNOWN: Bun registration receipts have incompatible provenance")
    return base_receipts, head_receipts


def scope_path(row):
    return tuple((scope["title"], scope["occurrence"]) for scope in row["suite"])


def site_anchor(record, anchors):
    site = anchors.get(source_site(record))
    if record.get("caller") is None:
        return site
    caller = anchors.get(tuple(record["caller"]))
    return (site, caller) if site is not None and caller is not None else site


def row_name(row):
    return row["kind"], row["name"]


def row_branch(row, depth):
    return tuple(scope["title"] for scope in row["suite"][depth:]), row_name(row), row["preload"]


class Scopes:
    def __init__(self, receipt, anchors):
        self.anchors = anchors
        self.children = defaultdict(dict)
        self.descendants = defaultdict(list)
        self.contents = defaultdict(list)
        if receipt is None:
            return
        for descriptor in receipt["scopes"]:
            entry, path = descriptor["entry"], scope_path(descriptor)
            title, ordinal = path[-1]
            marker = descriptor["suite"][-1]
            self.children[entry, path[:-1], title][ordinal] = marker
            for depth in range(1, len(path) + 1):
                self.descendants[entry, path[:depth]].append((path, marker))
        for row in receipt["rows"]:
            path = scope_path(row)
            for depth in range(1, len(path) + 1):
                self.contents[row["entry"], path[:depth]].append(row)

    def profiles(self, entry, parent, title, siblings):
        ordered, budgets = [], defaultdict(list)
        for ordinal in siblings:
            path = parent + ((title, ordinal),)
            scopes = tuple((descendant[len(path):], site_anchor(marker, self.anchors))
                           for descendant, marker in self.descendants[entry, path])
            rows = [(scope_path(row)[len(path):], row_name(row), row["preload"],
                     site_anchor(row, self.anchors), ceiling(row)) for row in self.contents[entry, path]]
            if all(origin is not None for _, origin in scopes) and all(item[-2] is not None for item in rows):
                ordered.append((scopes, tuple(item[:-1] for item in rows)))
            budgets[scopes, frozenset(Counter(rows).items())].append(ordinal)
        return ordered if len(ordered) == len(siblings) else None, budgets

    def matching_siblings(self, entry, parent, title, siblings, branch, suite_origin, row_origin):
        suite_matches, row_matches, relevant = set(), set(), []
        for ordinal, marker in siblings.items():
            if suite_origin is not None and site_anchor(marker, self.anchors) == suite_origin:
                suite_matches.add(ordinal)
            rows = [prior for prior in self.contents[entry, parent + ((title, ordinal),)]
                    if row_branch(prior, len(parent) + 1) == branch]
            relevant.append(rows)
            if row_origin is not None and any(site_anchor(prior, self.anchors) == row_origin for prior in rows):
                row_matches.add(ordinal)
        return suite_matches, row_matches, relevant


def align_scopes(row, before, after):
    """Return the prior suite path, or the repeated-group candidates if ambiguous."""
    prior_path, head_path = (), ()
    entry = row["entry"]
    for index, marker in enumerate(row["suite"]):
        title, ordinal = marker["title"], marker["occurrence"]
        old = before.children[entry, prior_path, title]
        new = after.children[entry, head_path, title]
        if not old:
            return None, None
        if len(old) == len(new) == 1:
            match = next(iter(old))
        else:
            branch = row_branch(row, index + 1)
            suite_origin = site_anchor(marker, after.anchors)
            row_origin = site_anchor(row, after.anchors)
            suite_matches, row_matches, relevant = before.matching_siblings(
                entry, prior_path, title, old, branch, suite_origin, row_origin,
            )
            head_suites, head_rows, _ = after.matching_siblings(
                entry, head_path, title, new, branch, suite_origin, row_origin,
            )
            if len(suite_matches) == 1 and suite_matches == row_matches and head_suites == head_rows == {ordinal}:
                match = next(iter(suite_matches))
            else:
                old_order, old_budgets = before.profiles(entry, prior_path, title, old)
                new_order, new_budgets = after.profiles(entry, head_path, title, new)
                if (old_order is not None and new_order is not None
                        and {key: len(siblings) for key, siblings in old_budgets.items()}
                        == {key: len(siblings) for key, siblings in new_budgets.items()}):
                    signature, siblings = next((key, group) for key, group in new_budgets.items() if ordinal in group)
                    match = old_budgets[signature][siblings.index(ordinal)]
                elif old_order is not None and old_order == new_order:
                    match = ordinal
                else:
                    return None, (relevant, not row_matches or len(new) > len(old))
        prior_path += ((title, match),)
        head_path += ((title, ordinal),)
    return prior_path, None


def hook_grant(row, grants):
    if row["kind"] == "hook":
        grant = grants.get(source_site(row))
        if grant is not None and row["operand"] == grant[2]:
            return grant
    return None


def evidence_key(row, hooks):
    if row["kind"] == "hook":
        site = source_site(row)
        return hooks.get(site, site)
    return None


def registration_key(row, path, hooks):
    return row["entry"], row["preload"], path, row_name(row), evidence_key(row, hooks)


def process_wrapper_donors(row, candidates, before_anchors, head_anchors):
    scope = row["suite"]
    if (row["kind"] != "row" or len(scope) != 1 or scope[0]["title"] != ""
            or not row["site"] or row["site"][0] != PROCESS_ROW):
        return []
    wrapper = head_anchors.get(source_site(scope[0]))
    if not wrapper or json.loads(wrapper)[:3] != [PROCESS_ROW, [["processRowWithSetup", 1]], ["describe"]]:
        return []
    anchor = head_anchors.get(source_site(row))
    if anchor is None:
        return []
    path, context, callee, arguments = json.loads(anchor)
    if [path, context, callee] != [PROCESS_ROW, [["processRow", 1]], ["test"]]:
        return []
    donors = []
    for prior in candidates:
        declaration = before_anchors.get(source_site(prior))
        if declaration is None:
            continue
        old_path, old_context, old_callee, old_arguments = json.loads(declaration)
        if (old_path, old_context, old_callee) != (path, context, callee):
            continue
        rebound_guard = [["startGuard" if token == "useRowGuard" else token for token in argument]
                         for argument in old_arguments]
        if arguments == old_arguments or arguments == rebound_guard:
            donors.append(prior)
    return sorted(donors, key=ceiling)


def ceiling(row):
    return row["timeout"] or 2**32


def finding(row, target, limit, ambiguous=False):
    site = row["site"]
    where = f"{site[0]}:{site[1]}" if site else row["entry"]
    title = " > ".join([scope["title"] for scope in row["suite"]] + [row["name"]])
    suffix = " with ambiguous suite identity" if ambiguous else ""
    kind = "case" if row["kind"] == "row" else "hook"
    old = "unbounded" if limit == 2**32 else str(limit)
    new = "unbounded" if row["timeout"] == 0 else f"{row['timeout']} ms"
    return f"{where}: Bun {kind} {title} in {target}: timeout rose from {old} to {new}{suffix}"


def add_positions(positions, records):
    for record in records:
        for frame in (record["site"], record["caller"]):
            if frame is not None:
                path, line, column = frame
                positions[path].add((line, column))


def source_positions(base_receipts, head_receipts):
    """Find source positions for hook declarations, repeated suites and the retained Process row."""
    sides = defaultdict(set), defaultdict(set)
    for target in base_receipts.keys() | head_receipts.keys():
        receipts = base_receipts.get(target), head_receipts.get(target)
        repeated = set()
        for receipt in receipts:
            if receipt is not None:
                counts = Counter((scope["entry"], scope_path(scope)[:-1], scope["suite"][-1]["title"])
                                 for scope in receipt["scopes"])
                repeated.update((entry, title) for (entry, _, title), count in counts.items() if count > 1)
        for positions, receipt in zip(sides, receipts, strict=True):
            if receipt is None:
                continue
            for descriptor in receipt["scopes"]:
                if any((descriptor["entry"], scope["title"]) in repeated for scope in descriptor["suite"]):
                    add_positions(positions, descriptor["suite"])
            for row in receipt["rows"]:
                if (row["kind"] == "hook" or (row["site"] and row["site"][0] == PROCESS_ROW)
                        or any((row["entry"], scope["title"]) in repeated for scope in row["suite"])):
                    add_positions(positions, [row, *row["suite"]])
    return sides


def reserve_budget(index, candidates, owners):
    """Reassign an ambiguous match if that frees a suitable budget for this row."""
    pending = deque([(index, None)])
    reached = {}
    while pending:
        claimant, previous = pending.popleft()
        for donor in candidates[claimant][1]:
            if donor in reached:
                continue
            reached[donor] = claimant, previous
            if donor in owners:
                pending.append((owners[donor], donor))
                continue
            while donor is not None:
                claimant, previous = reached[donor]
                owners[donor] = claimant
                donor = previous
            return True
    return False


def compare_target(prior, head, prior_default, head_default, before_anchors, head_anchors,
                   before_grants=None, head_grants=None, *, before_hooks=None, head_hooks=None):
    """Compare one public Bazel action, applying each prior registration at most once."""
    before_grants, head_grants = before_grants or {}, head_grants or {}
    before_hooks, head_hooks = before_hooks or {}, head_hooks or {}
    target = head.get("target") if isinstance(head, dict) else None
    if (not isinstance(target, str) or not valid_receipt(head, target)
            or (prior is not None and not valid_receipt(prior, target))):
        raise ValueError(f"UNKNOWN: invalid Bun registration receipt for {target}")
    old_rows = prior["rows"] if prior is not None else ()
    new_rows = head["rows"]
    before, after = Scopes(prior, before_anchors), Scopes(head, head_anchors)
    default = prior_default if prior is not None else head_default
    populated = {row["entry"] for row in new_rows if not row["preload"]}
    problems = [f"{entry}: Bun selected an entry with no registrations in {target}"
                for entry in sorted(set(head["entries"]) - populated)]
    previous = defaultdict(list)
    prior_granted = {}
    for row in old_rows:
        grant = hook_grant(row, before_grants)
        if grant is None:
            previous[registration_key(row, scope_path(row), before_hooks)].append(row)
        else:
            family, maximum, _ = grant
            prior_granted[family] = min(prior_granted.get(family, maximum), ceiling(row))
    groups = defaultdict(list)
    process_moves = defaultdict(list)
    ambiguous_rows = []
    for row in new_rows:
        grant = hook_grant(row, head_grants)
        if grant is not None:
            family, maximum, _ = grant
            limit = min(maximum, prior_granted.get(family, maximum))
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit))
            continue
        path, ambiguous = align_scopes(row, before, after)
        if ambiguous is not None:
            plausible, may_be_new = ambiguous
            evidence = evidence_key(row, head_hooks)
            matching = [[old for old in siblings if hook_grant(old, before_grants) is None
                         and evidence_key(old, before_hooks) == evidence] for siblings in plausible]
            donors = [old for siblings in matching for old in siblings]
            possible = [ceiling(old) for old in donors]
            if may_be_new or any(not siblings for siblings in matching):
                possible.append(default)
            limit = min(possible)
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit, ambiguous=True))
                continue
            if ceiling(row) > default:
                ambiguous_rows.append((row, [id(old) for old in donors]))
            continue
        if path is None:
            root = registration_key(row, (), head_hooks)
            donors = process_wrapper_donors(row, previous.get(root, ()), before_anchors, head_anchors)
            if donors:
                process_moves[root].append((row, donors))
                continue
        key = registration_key(row, path if path is not None else (None, scope_path(row)), head_hooks)
        groups[key].append(row)
    consumed = set()
    # Reserve the least sufficient declaration budget for each move before matching root rows.
    for root, moves in process_moves.items():
        surplus = len(moves) + len(groups.get(root, ())) - len(previous[root])
        for row, donors in sorted(moves, key=lambda move: ceiling(move[0]), reverse=True):
            requested = ceiling(row)
            available = [donor for donor in donors if id(donor) not in consumed]
            donor = next((old for old in available if ceiling(old) >= requested), available[-1] if available else None)
            limit = ceiling(donor) if donor is not None else default
            if donor is None or (surplus > 0 and requested <= default < limit):
                surplus -= 1
                limit = default
            else:
                consumed.add(id(donor))
            if requested > limit:
                problems.append(finding(row, target, limit))

    for key, records in groups.items():
        budgets = [(ceiling(row), id(row)) for row in previous.get(key, ()) if id(row) not in consumed]
        budgets.extend([(default, None)] * (len(records) - len(budgets)))
        ordered = sorted(records, key=ceiling, reverse=True)
        for row, (limit, donor) in zip(ordered, sorted(budgets, key=lambda budget: budget[0], reverse=True)):
            if donor is not None:
                consumed.add(donor)
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit))

    candidates = [(row, [donor for donor in donors if donor not in consumed])
                  for row, donors in ambiguous_rows]
    owners = {}
    for index, (row, _) in enumerate(candidates):
        if not reserve_budget(index, candidates, owners):
            problems.append(finding(row, target, default, ambiguous=True))
    return sorted(set(problems))
