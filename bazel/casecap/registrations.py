"""Compare the registrations produced by the actual Bun test actions."""

import hashlib
import json
from collections import Counter, defaultdict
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


def valid_registrations(rows, entries):
    occurrences = Counter()
    scopes = {}
    for row in rows:
        if not valid_row(row, entries):
            return False
        identity = row["entry"], scope_path(row), row_name(row)
        occurrences[identity] += 1
        if row["occurrence"] != occurrences[identity]:
            return False
        path = scope_path(row)
        for index, scope in enumerate(row["suite"], 1):
            identity = row["entry"], path[:index]
            if scopes.setdefault(identity, scope) != scope:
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
                entries, rows = receipt.get("entries"), receipt.get("rows")
                if (receipt.keys() != {"format", "target", "bun", "entries", "rows"}
                        or type(receipt["format"]) is not int or receipt["format"] != 1 or receipt["target"] != label
                        or receipt.get("bun") != BUN_VERSION or not isinstance(entries, list)
                        or not entries or not all(map(repo_path, entries))
                        or not isinstance(rows, list)):
                    raise ValueError("invalid registration receipt contents")
                selected = set(entries)
                if len(entries) != len(selected) or not valid_registrations(rows, selected):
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
    return (site, caller) if site is not None and caller is not None else None


def row_name(row):
    return row["kind"], row["name"]


class Scopes:
    def __init__(self, rows, anchors):
        self.anchors = anchors
        self.children = defaultdict(dict)
        self.contents = defaultdict(list)
        for row in rows:
            path = scope_path(row)
            for index, scope in enumerate(row["suite"]):
                parent, title, ordinal = path[:index], *path[index]
                self.children[row["entry"], parent, title][ordinal] = scope
                self.contents[row["entry"], path[:index + 1]].append(row)

    def signatures(self, entry, parent, title, children):
        signatures = []
        for ordinal, scope in sorted(children.items()):
            anchor = site_anchor(scope, self.anchors)
            rows = self.contents[entry, parent + ((title, ordinal),)]
            descendants = [(row_name(row), site_anchor(row, self.anchors)) for row in rows]
            if anchor is None or any(origin is None for _, origin in descendants):
                return None
            signatures.append((anchor, descendants))
        return signatures

    def ceilings(self, entry, parent, title, children):
        start = len(parent) + 1
        groups = defaultdict(list)
        for ordinal in sorted(children):
            rows = self.contents[entry, parent + ((title, ordinal),)]
            signature = tuple(sorted((scope_path(row)[start:], row_name(row), row["preload"], row["timeout"])
                                     for row in rows))
            groups[signature].append(ordinal)
        return groups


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
        candidates = {key: before.contents[entry, prior_path + ((title, key),)] for key in old}
        if len(old) == len(new) == 1:
            match = next(iter(old))
        else:
            prior_signatures = before.signatures(entry, prior_path, title, old)
            current_signatures = after.signatures(entry, head_path, title, new)
            if prior_signatures is not None and prior_signatures == current_signatures:
                match = sorted(old)[sorted(new).index(ordinal)]
            else:
                suite_origin = site_anchor(marker, after.anchors)
                row_origin = site_anchor(row, after.anchors)
                suite_matches = {key for key, scope in old.items()
                                 if suite_origin is not None and site_anchor(scope, before.anchors) == suite_origin}
                tail = tuple(scope["title"] for scope in row["suite"][index + 1:])
                relevant = {key: [prior for prior in rows if row_name(prior) == row_name(row)
                                  and tuple(scope["title"] for scope in prior["suite"][index + 1:]) == tail]
                            for key, rows in candidates.items()}
                row_matches = {key for key, rows in relevant.items()
                               if row_origin is not None
                               and any(site_anchor(prior, before.anchors) == row_origin for prior in rows)}
                if (prior_signatures is None or current_signatures is None) and not (suite_matches and row_matches
                                                                                    and suite_matches.isdisjoint(row_matches)):
                    old_ceilings = before.ceilings(entry, prior_path, title, old)
                    new_ceilings = after.ceilings(entry, head_path, title, new)
                    if {key: len(value) for key, value in old_ceilings.items()} == {
                        key: len(value) for key, value in new_ceilings.items()
                    }:
                        signature, siblings = next((key, value) for key, value in new_ceilings.items() if ordinal in value)
                        match = old_ceilings[signature][siblings.index(ordinal)]
                        prior_path += ((title, match),)
                        head_path += ((title, ordinal),)
                        continue
                if len(suite_matches) != 1 or suite_matches != row_matches:
                    plausible = [prior for rows in relevant.values() for prior in rows]
                    may_be_new = not row_matches or len(new) > len(old) or any(not rows for rows in relevant.values())
                    return None, (plausible, may_be_new)
                match = next(iter(row_matches))
        prior_path += ((title, match),)
        head_path += ((title, ordinal),)
    return prior_path, None


def hook_phase(row):
    return row["entry"], tuple(scope["title"] for scope in row["suite"]), row_name(row)


def evidence_key(row, grants, hooks, order_only):
    if row["kind"] == "row":
        return None
    site = source_site(row)
    grant = grants.get(site)
    if grant is not None:
        return ("grant", grant[0])
    if hook_phase(row) in order_only:
        return ("hook-order", row["occurrence"])
    return ("hook", hooks.get(site, site))


def registration_key(row, path, grants, hooks, order_only):
    return row["entry"], row["preload"], path, row_name(row), evidence_key(row, grants, hooks, order_only)


def process_wrapper_move(row, candidates, before_anchors, head_anchors):
    scope = row["suite"]
    if (row["kind"] != "row" or len(scope) != 1 or scope[0]["title"] != ""
            or not row["site"] or row["site"][0] != PROCESS_ROW):
        return False
    wrapper = head_anchors.get(source_site(scope[0]))
    if not wrapper or json.loads(wrapper)[:3] != [PROCESS_ROW, [["processRowWithSetup", 1]], ["describe"]]:
        return False
    anchor = head_anchors.get(source_site(row))
    if anchor is None:
        return False
    path, context, callee, arguments = json.loads(anchor)
    if [path, context, callee] != [PROCESS_ROW, [["processRow", 1]], ["test"]]:
        return False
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
            return True
    return False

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


def source_positions(base_receipts, head_receipts):
    """Find source positions for hook declarations, repeated suites and the retained Process row."""
    sides = defaultdict(set), defaultdict(set)
    for target in base_receipts.keys() | head_receipts.keys():
        receipts = base_receipts.get(target), head_receipts.get(target)
        rows_by_side = [receipt["rows"] if receipt else () for receipt in receipts]
        repeated = set()
        for rows in rows_by_side:
            scopes = Scopes(rows, {})
            repeated.update((entry, title) for (entry, _, title), children in scopes.children.items()
                            if len(children) > 1)
        for positions, rows in zip(sides, rows_by_side, strict=True):
            for row in rows:
                if (row["kind"] != "hook" and (not row["site"] or row["site"][0] != PROCESS_ROW)
                        and not any((row["entry"], scope["title"]) in repeated for scope in row["suite"])):
                    continue
                for record in [row, *row["suite"]]:
                    for frame in (record["site"], record.get("caller")):
                        if frame is not None:
                            path, line, column = frame
                            positions[path].add((line, column))
    return sides


def compare_target(prior, head, prior_default, head_default, before_anchors, head_anchors,
                   before_grants=None, head_grants=None, *, before_hooks=None, head_hooks=None):
    """Compare one public Bazel action, applying each prior registration at most once."""
    before_grants, head_grants = before_grants or {}, head_grants or {}
    before_hooks, head_hooks = before_hooks or {}, head_hooks or {}
    target = head["target"]
    old_rows = prior["rows"] if prior is not None else ()
    new_rows = head["rows"]
    order_only = {hook_phase(row) for row in (*old_rows, *new_rows)
                  if row["kind"] == "hook" and row["site"] is None}
    before, after = Scopes(old_rows, before_anchors), Scopes(new_rows, head_anchors)
    default = prior_default if prior is not None else head_default
    populated = {row["entry"] for row in new_rows if not row["preload"]}
    problems = [f"{entry}: Bun selected an entry with no registrations in {target}"
                for entry in sorted(set(head["entries"]) - populated)]
    previous = defaultdict(list)
    prior_granted = {}
    for row in old_rows:
        previous[registration_key(row, scope_path(row), before_grants, before_hooks, order_only)].append(row)
        grant = before_grants.get(source_site(row))
        if grant is not None:
            prior_granted[grant[0]] = min(prior_granted.get(grant[0], grant[1]), ceiling(row))
    groups = defaultdict(list)
    for row in new_rows:
        grant = head_grants.get(source_site(row))
        absolute = min(grant[1], prior_granted.get(grant[0], grant[1])) if grant else None
        path, ambiguous = align_scopes(row, before, after)
        if ambiguous is not None and grant is None:
            plausible, may_be_new = ambiguous
            hook = evidence_key(row, head_grants, head_hooks, order_only)
            possible = [ceiling(old) for old in plausible if old["preload"] == row["preload"]
                        and evidence_key(old, before_grants, before_hooks, order_only) == hook]
            if may_be_new or not possible:
                possible.append(default)
            limit = min(possible)
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit, ambiguous=True))
            continue
        if absolute is not None and ceiling(row) > absolute:
            problems.append(finding(row, target, absolute))
            continue
        if path is None and ambiguous is None:
            root = registration_key(row, (), head_grants, head_hooks, order_only)
            if process_wrapper_move(row, previous.get(root, ()), before_anchors, head_anchors):
                path = ()
        key = registration_key(row, path if path is not None else (None, scope_path(row)),
                               head_grants, head_hooks, order_only)
        groups[key].append((row, absolute if absolute is not None else default))
    for key, records in groups.items():
        ceilings = [ceiling(row) for row in previous.get(key, ())]
        surplus = len(records) - len(ceilings)
        if surplus > 0:
            ceilings.extend([min(limit for _, limit in records)] * surplus)
        ordered = sorted(records, key=lambda record: ceiling(record[0]), reverse=True)
        for (row, absolute), previous_limit in zip(ordered, sorted(ceilings, reverse=True)):
            limit = min(absolute, previous_limit) if head_grants.get(source_site(row)) else previous_limit
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit))
    return sorted(set(problems))
