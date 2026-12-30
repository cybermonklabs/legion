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
    if row["kind"] != "hook" or row["preload"]:
        return None
    grant = grants.get(source_site(row))
    if grant is None:
        return None
    family, _, operand, parent = grant
    if row["operand"] != operand or row["name"] != family[2][-1]:
        return None
    suite = row["suite"]
    if tuple(scope["title"] for scope in suite) != family[2][:-1]:
        return None
    if parent is None:
        return grant if not suite and row["entry"] == family[0] else None
    return grant if len(suite) == 1 and source_site(suite[0]) == parent else None


def evidence_key(row, hooks, phase_evidence):
    observed = phase_evidence.get(id(row))
    if observed is not None:
        return observed
    site = source_site(row) if row["kind"] == "hook" else None
    return None, hooks.get(site, site)


def registration_key(row, path, hooks, phase_evidence):
    return row["entry"], row["preload"], path, row_name(row), evidence_key(row, hooks, phase_evidence)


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
    """Find source positions needed to match callbacks and scopes."""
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


def registration_families(previous, groups):
    families = defaultdict(lambda: ([], []))
    for side, registrations in enumerate((previous, groups)):
        for key in registrations:
            families[key[:-1]][side].append(key)
    return families.values()


def prior_budget_unknown(row, target):
    site = source_site(row) or (row["entry"], 0, 0)
    kind = "case" if row["kind"] == "row" else "hook"
    return (f"UNKNOWN: head {target}: {site[0]}:{site[1]}:{site[2]}: cannot prove prior budget for Bun {kind} "
            f"{row['name']!r} in {row['entry']} (suite {scope_path(row)}, occurrence {row['occurrence']})")


def common_budget(donors):
    limits = set(map(ceiling, donors))
    return min(limits), len(limits) > 1



def proved_budget_pairs(old, current, same_inputs):
    """Reserve each proved registration no more than once."""
    old_by_callback, new_by_callback = defaultdict(list), defaultdict(list)
    for rows, by_callback in ((old, old_by_callback), (current, new_by_callback)):
        for key, row, proof in rows:
            if proof is not None:
                by_callback[proof].append((key, row))
    for proof in old_by_callback.keys() & new_by_callback.keys():
        old_phases, old_sites = defaultdict(deque), defaultdict(list)
        for key, row in old_by_callback[proof]:
            old_phases[key[-1][0]].append(row)
            old_sites[source_site(row)].append(row)
        site_budgets = {site: common_budget(rows) for site, rows in old_sites.items()}
        unmatched = []
        for key, row in new_by_callback[proof]:
            phase = key[-1][0]
            if old_phases[phase]:
                donor = old_phases[phase].popleft()
                limit, ambiguous = site_budgets[source_site(donor)]
                yield donor, row, ceiling(donor) if same_inputs else limit, ambiguous and not same_inputs
            else:
                unmatched.append(row)
        donors = [row for phase in old_phases.values() for row in phase]
        if unmatched and len(unmatched) == len(donors):
            floor = min(site_budgets[source_site(row)][0] for row in donors)
            ambiguous = any(ceiling(row) != floor for row in donors)
            for donor, row in zip(donors, unmatched, strict=True):
                yield donor, row, floor, ambiguous


def allowlisted_findings(previous, groups, proofs, fallback_limits, target, same_inputs):
    before, head = proofs
    for old_keys, new_keys in registration_families(previous, groups):
        old = [(key, row, before.get(source_site(row))) for key in old_keys for row in previous[key]]
        current = [(key, row, head.get(source_site(row))) for key in new_keys for row in groups[key]]
        pairs = {id(row): (donor, limit, ambiguous) for donor, row, limit, ambiguous in
                 proved_budget_pairs(old, current, same_inputs)}
        used = {id(donor) for donor, _, _ in pairs.values()}
        unmatched = [(key, row, proof) for key, row, proof in old if id(row) not in used]
        old_counts = Counter(key[-1][0] for key, _, _ in unmatched)
        new_counts = Counter(key[-1][0] for key, row, _ in current if id(row) not in pairs)
        competing = old_counts - new_counts
        one_phase = len({key[-1][0] for key in (*old_keys, *new_keys)}) == 1
        for key, row, proof in current:
            paired = pairs.get(id(row))
            if paired is not None:
                _, limit, ambiguous = paired
                possible = [ceiling(prior) for old_key, prior, anchor in unmatched
                            if anchor == proof or (anchor is None and old_key[-1][0] in competing)]
                if ceiling(row) > limit:
                    yield prior_budget_unknown(row, target) if ambiguous else finding(row, target, limit)
                elif possible and ceiling(row) > min(possible):
                    yield prior_budget_unknown(row, target)
                continue
            baseline = fallback_limits[id(row)]
            possible = [ceiling(prior) for _, prior, _ in unmatched]
            if one_phase and row["kind"] == "hook":
                declaration = [ceiling(prior) for old_key, prior, _ in unmatched if old_key == key]
                possible = declaration or possible
            if possible and ceiling(row) > min([baseline, *possible]):
                yield prior_budget_unknown(row, target)
            elif ceiling(row) > baseline:
                yield finding(row, target, baseline)


def source_budget_key(row, sites):
    frames = []
    for record in (row, *row["suite"]):
        origin = sites.get(source_site(record))
        caller = record["caller"]
        caller_proof = sites.get(tuple(caller)) if caller is not None else None
        if origin is None or (caller is not None and caller_proof is None):
            return None
        frames.append((origin, caller_proof))
    return row["entry"], row["preload"], row["kind"], row["name"], tuple(
        scope["title"] for scope in row["suite"]
    ), tuple(frames)


def source_budget_pairs(old_rows, new_rows, source_proofs, grants, same_inputs):
    """Reserve exact source occurrences before considering callback carryover."""
    old, new = defaultdict(list), defaultdict(list)
    for rows, sites, allowance, groups in zip(
            (old_rows, new_rows), source_proofs, grants, (old, new), strict=True):
        for row in rows:
            if hook_grant(row, allowance) is None and (key := source_budget_key(row, sites)) is not None:
                groups[key].append(row)
    for key, current in new.items():
        prior = old.get(key, ())
        if len(prior) != len(current):
            continue
        limit, mixed = common_budget(prior)
        ambiguous = mixed and not same_inputs and any(
            len({source_site(row) for row in rows}) < len(rows) for rows in (prior, current)
        )
        for donor, row in zip(prior, current, strict=True):
            yield donor, row, limit if ambiguous else ceiling(donor), ambiguous


def compare_target(prior, head, prior_default, head_default, before_anchors, head_anchors,
                   before_grants=None, head_grants=None, *, before_hooks=None, head_hooks=None,
                   fallback_limits=None, before_evidence=None, head_evidence=None, phase_anchors=None,
                   source_proofs=None, same_inputs=False):
    """Compare one public Bazel action, applying each prior registration at most once."""
    before_grants, head_grants = before_grants or {}, head_grants or {}
    before_hooks, head_hooks = before_hooks or {}, head_hooks or {}
    before_evidence, head_evidence = before_evidence or {}, head_evidence or {}
    target = head.get("target") if isinstance(head, dict) else None
    if (not isinstance(target, str) or not valid_receipt(head, target)
            or (prior is not None and not valid_receipt(prior, target))):
        raise ValueError(f"UNKNOWN: invalid Bun registration receipt for {target}")
    old_rows = prior["rows"] if prior is not None else ()
    new_rows = head["rows"]
    populated = {row["entry"] for row in new_rows if not row["preload"]}
    problems = [f"{entry}: Bun selected an entry with no registrations in {target}"
                for entry in sorted(set(head["entries"]) - populated)]
    if prior is not None:
        base_populated = {row["entry"] for row in old_rows if not row["preload"]}
        if not base_populated:
            return [*problems, f"UNKNOWN: zero base candidate registrations for {target}"]
        missing = (set(prior["entries"]) & set(head["entries"])) - base_populated
        if missing:
            return [*problems, f"UNKNOWN: missing base registrations for {target}: {', '.join(sorted(missing))}"]
    same_inputs = same_inputs and old_rows == new_rows
    if source_proofs is not None and all(source_proofs):
        consumed, matched = set(), set()
        grants = before_grants, head_grants
        for earlier, current, limit, ambiguous in source_budget_pairs(
                old_rows, new_rows, source_proofs, grants, same_inputs):
            consumed.add(id(earlier))
            matched.add(id(current))
            if ceiling(current) > limit:
                problems.append(prior_budget_unknown(current, target) if ambiguous else finding(current, target, limit))
        old_rows = [row for row in old_rows if id(row) not in consumed]
        new_rows = [row for row in new_rows if id(row) not in matched]
    before, after = Scopes(prior, before_anchors), Scopes(head, head_anchors)
    if fallback_limits is None:
        default = prior_default if prior is not None else head_default
        fallback_limits = dict.fromkeys(map(id, new_rows), default)
    previous = defaultdict(list)
    prior_granted = {}
    for row in old_rows:
        grant = hook_grant(row, before_grants)
        if grant is None:
            previous[registration_key(row, scope_path(row), before_hooks, before_evidence)].append(row)
        else:
            family, maximum, _, _ = grant
            prior_granted[family] = min(prior_granted.get(family, maximum), ceiling(row))
    groups = defaultdict(list)
    process_moves = defaultdict(list)
    ambiguous_rows = []
    for row in new_rows:
        grant = hook_grant(row, head_grants)
        if grant is not None:
            family, maximum, _, _ = grant
            limit = min(maximum, prior_granted.get(family, maximum))
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit))
            continue
        path, ambiguous = align_scopes(row, before, after)
        if ambiguous is not None and phase_anchors is not None:
            plausible, _ = ambiguous
            bounds = [fallback_limits[id(row)]]
            bounds.extend(ceiling(old) for siblings in plausible for old in siblings
                          if hook_grant(old, before_grants) is None)
            if ceiling(row) > min(bounds):
                problems.append(prior_budget_unknown(row, target))
            continue
        if ambiguous is not None:
            plausible, may_be_new = ambiguous
            evidence = evidence_key(row, head_hooks, head_evidence)
            matching = [[old for old in siblings if hook_grant(old, before_grants) is None
                         and evidence_key(old, before_hooks, before_evidence) == evidence] for siblings in plausible]
            donors = [old for siblings in matching for old in siblings]
            possible = [ceiling(old) for old in donors]
            if may_be_new or any(not siblings for siblings in matching):
                possible.append(fallback_limits[id(row)])
            limit = min(possible)
            if ceiling(row) > limit:
                problems.append(finding(row, target, limit, ambiguous=True))
                continue
            if ceiling(row) > fallback_limits[id(row)]:
                ambiguous_rows.append((row, [id(old) for old in donors]))
            continue
        if path is None:
            root = registration_key(row, (), head_hooks, head_evidence)
            donors = process_wrapper_donors(row, previous.get(root, ()), before_anchors, head_anchors)
            if donors:
                if phase_anchors is not None:
                    limit = min(fallback_limits[id(row)], *(ceiling(donor) for donor in donors))
                    if ceiling(row) > limit:
                        problems.append(prior_budget_unknown(row, target))
                    continue
                process_moves[root].append((row, donors))
                continue
        key = registration_key(row, path if path is not None else (None, scope_path(row)), head_hooks, head_evidence)
        groups[key].append(row)
    if phase_anchors is not None:
        problems.extend(allowlisted_findings(previous, groups, phase_anchors, fallback_limits, target, same_inputs))
        return sorted(set(problems))
    consumed = set()
    # Reserve the least sufficient declaration budget for each move before matching root rows.
    for root, moves in process_moves.items():
        surplus = len(moves) + len(groups.get(root, ())) - len(previous[root])
        for row, donors in sorted(moves, key=lambda move: ceiling(move[0]), reverse=True):
            requested = ceiling(row)
            row_default = fallback_limits[id(row)]
            available = [donor for donor in donors if id(donor) not in consumed]
            donor = next((old for old in available if ceiling(old) >= requested), available[-1] if available else None)
            limit = ceiling(donor) if donor is not None else row_default
            if donor is None or (surplus > 0 and requested <= row_default < limit):
                surplus -= 1
                limit = row_default
            else:
                consumed.add(id(donor))
            if requested > limit:
                problems.append(finding(row, target, limit))

    for key, records in groups.items():
        budgets = [(ceiling(row), id(row)) for row in previous.get(key, ()) if id(row) not in consumed]
        surplus = len(records) - len(budgets)
        row_defaults = {fallback_limits[id(row)] for row in records}
        if surplus > 0 and len(row_defaults) > 1:
            slots = tuple(range(-surplus, 0))
            limits = {donor: limit for limit, donor in budgets}
            candidates = [
                (row, [donor for limit, donor in budgets if ceiling(row) <= limit]
                 + (list(slots) if ceiling(row) <= fallback_limits[id(row)] else []))
                for row in sorted(records, key=ceiling, reverse=True)
            ]
            owners = {}
            missed = [row for index, (row, _) in enumerate(candidates) if not reserve_budget(index, candidates, owners)]
            consumed.update(owners.keys() & limits.keys())
            for row in missed:
                remaining = [limit for donor, limit in limits.items() if donor not in owners]
                if any(slot not in owners for slot in slots):
                    remaining.append(fallback_limits[id(row)])
                problems.append(finding(row, target, max(remaining, default=fallback_limits[id(row)])))
            continue
        budgets.extend([(min(row_defaults), None)] * surplus)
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
            problems.append(finding(row, target, fallback_limits[id(row)], ambiguous=True))
    return sorted(set(problems))
