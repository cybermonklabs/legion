import json
import os
import re
import subprocess
import sys
import tempfile
from collections import Counter, defaultdict
from dataclasses import dataclass, field
from pathlib import Path

MODES = ('amd64', 'arm64')
CENSUS = Path('bazel/casecap/census/main.go')
SHARD_PART = re.compile(r'_shard_[0-9]+$')
SHOWN = 10
SIDES = {'base': 'the change base', 'head': 'the head'}
CPUS = {
    'platforms//cpu:aarch64': 'arm64',
    'platforms//cpu:arm64': 'arm64',
    'platforms//cpu:x86_64': 'amd64',
    'platforms//cpu:amd64': 'amd64',
}
TEST_FLAGS = frozenset({'count', 'failfast', 'paniconexit0', 'parallel', 'run', 'short', 'shuffle', 'skip', 'timeout',
                        'v'})
VALUED_FLAGS = frozenset({'count', 'run', 'skip'})
RACE = {(): 'auto', ('auto',): 'auto', ('off',): 'off', ('on',): 'on'}
RACE_NAMES = {'auto': '', 'off': ' under race=off', 'on': ' under -race'}


def consume_move(moved, source, destination):
    previous = moved.get(source)
    if previous is None:
        moved[source] = destination
    return previous


def family(label):
    """The test that //pkg:name and each of its parts //pkg:name_shard_<n> belong to: //pkg:name."""
    return SHARD_PART.sub('', label)


def package(label):
    return label.removeprefix('//').partition(':')[0]


def joined(items):
    items = list(items)
    return ', '.join(items[:-1]) + ' and ' + items[-1] if len(items) > 1 else ''.join(items)


def counted(items):
    shown = sorted(items)
    more = f', and {len(shown) - SHOWN} more' if len(shown) > SHOWN else ''
    return f'{len(shown)} case{"s" if len(shown) != 1 else ""}', ', '.join(shown[:SHOWN]) + more


def shown_mode(mode):
    arch, config = mode
    return f'{arch} under --config={config}' if config else arch


@dataclass
class Splits:
    """What check_splits found: its problems; each member of a family whose split it proved, which several new
    rows may name as moved from; each target that runs such a family's cases at the head; and the target of each
    row that names a member of a family that splits, or whose split the check cannot rule out, proven or not."""

    problems: list = field(default_factory=list)
    members: set = field(default_factory=set)
    targets: set = field(default_factory=set)
    rows: set = field(default_factory=set)


@dataclass
class Family:
    """A family that new rows name: its name, each member that a row names with the targets of those rows, the
    members at the change base, whether one of them runs a Go test binary, and why the check cannot read it."""

    name: str
    sources: dict
    members: set = field(default_factory=set)
    go: bool = False
    unread: list = field(default_factory=list)

    @property
    def where(self):
        return f'the split of {self.name}'

    @property
    def rows(self):
        return set().union(*self.sources.values())


def check_splits(moves, base_tests, head_tests, head_rules, reader, ledger):
    """Check each split of a ledger: a family that the ledger's new rows name.

    moves maps the target of each new row to the target that it names as moved from. A family is the tests of the
    change base, base_tests, that run one Go test binary, as reader.family('base', label) names it: the test whose
    inner the binary is, without _shard_<n>, so a go_test, its _shard_<n> parts and each part that runs its binary.
    A test that runs no Go test binary (reader.family gives None) is a family with its _shard_<n> parts. The check
    finds members among the tests of the Bazel packages of the members that rows name. Where it cannot name the
    family of a member that a row names, or of another test of that member's package, the move is UNKNOWN and
    refused, however many rows name the family.

    A family is a split where two or more rows name its members, or where one row names a member and a test of the
    head other than that row's target runs a case that a member gone from the head ran at the change base. Each
    member that a split's rows name is no rule of the head, head_rules, and each row's target is a test of the
    head, head_tests. A family of one row that no other test shares is a move, which this check leaves alone.

    The check finds the targets that run each split's cases at the head once for all families, then compares each
    family alone. A member that stays and the target of each row belong to the family that the row names, and so
    does each test of the head that runs the Go test binary of one of them. Each other test that the change adds,
    and each test of both commits whose Go sources or configured request (args, sources, shards, tags, race) the
    change edits, as reader.touched(labels) says, belongs to the family whose cases it runs. A target that runs
    the cases of two families that split is refused. A target that runs no case of a family that splits, as a new
    test of new cases does, is no part of the check. A target of both commits keeps the cases that it ran at the
    change base as its own, case for case where its Go package, reader.package(side, label), is the same: only the
    cases it runs beyond those count for a family.

    In each mode, each case runs at the head as many times as the members ran it at the change base, and no other
    case runs; a case is counted by its name, since a move into a new package changes its package. Of a target that
    runs the cases of two families, each family counts only its own. reader.lists(side, labels), side 'base' or
    'head', gives {label: {(arch, config): [case]}}, None for a target that runs no Go test binary, or the reason
    the census cannot list it, and raises ValueError where it can list nothing. A list that the check reads and
    that is unread, names no mode or is empty in a mode, fails the split: it is never proven on nothing. So does a
    list read in a configuration that it does not hold, where reader.configured(side, label) says that the tags of
    each configuration build the target."""
    base_tests, head_tests, head_rules = set(base_tests), set(head_tests), set(head_rules)
    found, known = Splits(), {}

    def identify(side, label):
        """label's family at side, whether it runs a Go test binary, and the reason the check cannot tell."""
        if (side, label) not in known:
            try:
                identity = reader.family(side, label)
                known[side, label] = identity or family(label), identity is not None, None
            except ValueError as error:
                known[side, label] = None, False, f'{label} at {SIDES[side]}: {error}'
        return known[side, label]

    def refuse(split, reasons):
        found.rows.update(split.rows)
        found.problems.append(f'{ledger}: {split.where} is UNKNOWN, so it is refused: {"; ".join(dict.fromkeys(reasons))}')

    named, unknown = defaultdict(lambda: defaultdict(set)), defaultdict(set)
    for target, source in sorted(moves.items()):
        if source in base_tests:
            identity, _, error = identify('base', source)
            (unknown[source] if error else named[identity][source]).add(target)
    for source, targets in sorted(unknown.items()):
        found.rows.update(targets)
        found.problems.append(f'{ledger}: the family of {source}, the from of {joined(sorted(targets))}, is UNKNOWN, '
                              f'so the move is refused: {identify("base", source)[2]}')
    pending = {}
    for identity, sources in sorted(named.items()):
        split = Family(family(min(sources)), {source: set(targets) for source, targets in sources.items()})
        near = {package(source) for source in sources}
        for label in sorted(label for label in base_tests if package(label) in near):
            member, go, error = identify('base', label)
            if error:
                split.unread.append(f'{error}; so the check cannot tell whether it is a member')
            elif member == identity:
                split.members.add(label)
                split.go = split.go or go
        problems = [
            f'{ledger}: {split.where}: {source}, the from of {joined(sorted(targets))}, is still a rule at the head; '
            "each member that a split's rows name must be gone"
            for source, targets in sorted(split.sources.items()) if source in head_rules
        ]
        problems.extend(f'{ledger}: {split.where}: {target} names a member as moved from and is no test at the head'
                        for target in sorted(split.rows - head_tests))
        several = len(split.rows) > 1
        if several:
            found.rows.update(split.rows)
            found.problems.extend(problems)
        if split.unread:
            refuse(split, split.unread)
        elif (several or split.go) and not problems:
            pending[identity] = split
    if not pending:
        return found
    try:
        touched = set(reader.touched(head_tests & base_tests))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        for split in pending.values():
            refuse(split, [f'the Go sources that the change edits cannot be read: {error}'])
        return found
    owners, roots, near = defaultdict(set), defaultdict(set), defaultdict(set)
    for identity, split in pending.items():
        for label in (split.members | split.rows) & head_tests:
            owners[label].add(identity)
    for label, identities in sorted(owners.items()):
        near[package(label)].update(identities)
        root, _, error = identify('head', label)
        for identity in identities:
            if error:
                pending[identity].unread.append(error)
            else:
                roots[root].add(identity)
    for label in sorted(label for label in head_tests - owners.keys() if package(label) in near):
        root, _, error = identify('head', label)
        if error:
            for identity in near[package(label)]:
                pending[identity].unread.append(f'{error}; so the check cannot tell whether it runs the Go test binary '
                                                'of a target of the split')
        elif root in roots:
            owners[label].update(roots[root])
    for identity, split in list(pending.items()):
        if split.unread:
            refuse(split, split.unread)
            del pending[identity]
    candidates = ((head_tests - base_tests) | touched) - owners.keys()
    for identity, split in list(pending.items()):
        shared = {label for label, identities in owners.items() if identity in identities}
        if len(split.rows) == 1 and not candidates and not shared - split.rows - (split.members - touched):
            del pending[identity]
    if not pending:
        return found
    holders = {label for label, identities in owners.items() if identities & pending.keys()}
    try:
        before = reader.lists('base', set().union(*(split.members for split in pending.values()))
                              | ((holders | candidates) & base_tests))
        after = reader.lists('head', holders | candidates)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        for split in pending.values():
            refuse(split, [str(error)])
        return found
    lists = Lists(before, after, base_tests, reader)
    blind = []
    for label in sorted(candidates):
        if lists.go('head', label):
            blind.extend(f'{problem}, so the check cannot tell whether it runs a case of the family'
                         for problem in lists.problems(label))
    for identity, split in list(pending.items()):
        rows = split.rows if len(split.rows) == 1 else set()
        split.unread.extend(problem for label in sorted(split.members) if (problem := lists.problem('base', label)))
        for label in sorted(label for label in holders - rows if identity in owners[label]):
            split.unread.extend(lists.problems(label, label in split.members))
        if split.unread or blind:
            refuse(split, split.unread + blind)
            del pending[identity]
    if not pending:
        return found
    readable = {label for label in holders | candidates if lists.go('head', label) and not lists.problems(label)}
    nets = {label: lists.net(label) for label in readable}
    names = {identity: lists.names(split.members) for identity, split in pending.items()}
    gone = {identity: lists.names(split.members - head_tests) for identity, split in pending.items()}
    hits = {label: {identity for identity in pending if names[identity] & every(nets[label])} for label in nets}
    loose = defaultdict(list)
    for identity, split in list(pending.items()):
        if len(split.rows) > 1 or any(gone[identity] & every(nets[label]) for label in nets if label not in split.rows):
            continue
        del pending[identity]
        for label in sorted(split.rows & (holders - readable)):
            loose[identity].extend(f'{problem}, so the check cannot tell whether it runs a case of the family'
                                   for problem in lists.problems(label))
    for identity, split in list(pending.items()):
        reasons = [problem for other, problems in loose.items() if other != identity for problem in problems]
        if len(split.rows) == 1:
            reasons = [problem for label in sorted(split.rows & holders) for problem in lists.problems(label)] + reasons
        if reasons:
            refuse(split, reasons)
            del pending[identity]
    for identity, split in pending.items():
        found.rows.update(split.rows)
    claims = {label: (owners.get(label, set()) | hits[label]) & pending.keys() for label in nets}
    for identity, split in pending.items():
        holding = {label for label, owning in claims.items() if identity in owning}
        problems = compare_family(ledger, split, identity, holding, claims, lists, pending, names[identity])
        found.problems.extend(problems)
        if not problems:
            found.members.update(split.members)
            found.targets.update(holding)
    return found


def every(listed):
    return {name for names in listed.values() for name in names}


def names_in(listed, mode):
    arch, _ = mode
    return listed[mode] if mode in listed else listed.get((arch, ''), ())


def less(names, others):
    """names without one of each name of others, case for case."""
    spare, kept = Counter(others), []
    for name in names:
        if spare[name]:
            spare[name] -= 1
        else:
            kept.append(name)
    return kept


def list_problem(listed):
    """Why a target's lists prove nothing: the census's reason, no mode, or a mode that lists no case; None where
    each mode lists a case."""
    if isinstance(listed, str):
        return f': {listed}'
    if not listed:
        return ' runs in neither amd64 nor arm64'
    empty = [shown_mode(mode) for mode, names in sorted(listed.items()) if not names]
    return f' lists no case in {joined(empty)}' if empty else None


class Lists:
    """The lists that check_splits read at each side, and what it reads from them."""

    def __init__(self, before, after, base_tests, reader):
        self.sides, self.base_tests, self.reader = {'base': before, 'head': after}, base_tests, reader

    def raw(self, side, label):
        return self.sides[side].get(label, 'the census gave no list of it')

    def go(self, side, label):
        return self.raw(side, label) is not None

    def problem(self, side, label):
        """Why the lists of label at side prove nothing, where a list is required of it."""
        listed = self.raw(side, label)
        if listed is None:
            return f'{label} at {SIDES[side]} runs no Go test binary whose cases the census reads'
        problem = list_problem(listed)
        return problem and f'{label} at {SIDES[side]}{problem}'

    def problems(self, label, member=False):
        """Why the lists of label, a target of the head, cannot give the cases it runs: its own at the head, and
        for a target of both commits that is no member, those of the change base where it ran a Go test binary."""
        found = [problem] if (problem := self.problem('head', label)) else []
        if not member and label in self.base_tests and self.go('base', label) and (old := self.problem('base', label)):
            found.append(f'{old}, so the check cannot tell which of its cases are its own')
        return found

    def listed(self, side, label):
        listed = self.raw(side, label)
        return listed if isinstance(listed, dict) else {}

    def names(self, labels):
        return {name for label in labels for name in every(self.listed('base', label))}

    def net(self, label):
        """The cases that label runs at the head beyond those it ran at the change base, by mode."""
        head = self.listed('head', label)
        old = self.listed('base', label) if label in self.base_tests else {}
        if not old or self.reader.package('head', label) != self.reader.package('base', label):
            return head
        return {mode: less(names, names_in(old, mode)) for mode, names in head.items()}


def compare_family(ledger, split, identity, holding, claims, lists, pending, own):
    """The problems of one split: a target that it shares with another split, a list that the check reads in a
    configuration that it does not hold, and each case that the holding targets run fewer or more times than the
    members ran it at the change base, or that no member ran."""
    where, problems, unread = f'{ledger}: {split.where}', [], []
    for label in sorted(label for label in holding if len(claims[label]) > 1):
        others = sorted(pending[other].name for other in claims[label] - {identity})
        problems.append(f'{where}: {label} runs cases of this family and of the split of {joined(others)}; a target '
                        'runs the cases of one family alone')
    runs_of = {}
    for label in holding:
        listed = lists.listed('head', label) if label in split.members else lists.net(label)
        if len(claims[label]) > 1:
            listed = {mode: [name for name in names if name in own] for mode, names in listed.items()}
        runs_of[label] = listed
    modes = sorted({mode for label in split.members for mode in lists.listed('base', label)}
                   | {mode for listed in runs_of.values() for mode in listed})
    for side, sources in (('base', {label: lists.listed('base', label) for label in split.members}), ('head', runs_of)):
        for label, listed in sorted(sources.items()):
            missing = [mode for mode in modes if mode[1] and mode not in listed and any(arch == mode[0] for arch, _ in listed)]
            if missing and lists.reader.configured(side, label):
                unread.append(f'{label} at {SIDES[side]} sets no build tags of its own, so --config={missing[0][1]} '
                              "builds it with that configuration's tags, which the census does not read")
    if unread:
        return [*problems, f'{where} is UNKNOWN, so it is refused: {"; ".join(unread)}']
    findings = defaultdict(list)
    for mode in modes:
        want = Counter(name for label in sorted(split.members) for name in names_in(lists.listed('base', label), mode))
        runs = defaultdict(list)
        for label in sorted(holding):
            for name in names_in(runs_of[label], mode):
                runs[name].append(label)
        lost = {name if not runs.get(name) else f'{name} ({len(runs[name])} of {count} runs, in '
                f'{joined(runs[name])})' for name, count in want.items() if len(runs.get(name, ())) < count}
        more = {f'{name} in {joined(labels)}' for name, labels in runs.items() if name in want and len(labels) > want[name]}
        added = {f'{name} in {joined(labels)}' for name, labels in runs.items() if name not in want}
        for kind, items in (('loses', lost), ('more', more), ('adds', added)):
            if items:
                findings[kind, counted(items)].append(shown_mode(mode))
    for (kind, (count, items)), modes in findings.items():
        if kind == 'loses':
            problems.append(f'{where} loses {count} in {joined(modes)}: {items}; the head runs each fewer times than '
                            'the members ran it at the change base')
        elif kind == 'more':
            problems.append(f'{where} runs {count} more times than the members ran it at the change base in '
                            f'{joined(modes)}: {items}; a test of the same name in a target that the change adds or '
                            'edits counts too')
        else:
            problems.append(f'{where} adds {count} in {joined(modes)} that no member ran at the change base: '
                            f'{items}; a new case goes in a change of its own')
    return problems


@dataclass
class Plan:
    """How the census reads one target: the Go test binary that it runs, the family of that binary (the test whose
    inner it is, without _shard_<n>), its Go sources, its race setting, whether the tags of each configuration
    build it (it sets none of its own), a request for each mode that it runs in, and the reason the census cannot
    read it, if any. binary None: the census cannot tell which Go test binary it runs."""

    binary: str | None
    family: str | None = None
    files: tuple = ()
    race: str = ''
    configured: bool = False
    requests: dict = field(default_factory=dict)
    reason: str | None = None


class Census:
    """check_splits' reader of the Go case census of bazel/casecap: the head's cases from this tree and
    head_graph, the change base's from base_graph and the files that bazel/change-base.sh stages from its commit,
    base."""

    def __init__(self, head_graph, base_graph, base):
        self.graphs, self.base, self.plans = {'head': head_graph, 'base': base_graph}, base, {}

    def plan(self, side, label):
        if self.graphs[side] is None:
            raise ValueError('no rule graph of the change base')
        if (side, label) not in self.plans:
            self.plans[side, label] = plan(self.graphs[side], label)
        return self.plans[side, label]

    def family(self, side, label):
        found = self.plan(side, label)
        if found is not None and found.binary is None:
            raise ValueError(found.reason)
        return None if found is None else found.family

    def package(self, side, label):
        found = self.plan(side, label)
        return package(found.binary) if found is not None and found.binary else None

    def configured(self, side, label):
        found = self.plan(side, label)
        return found is not None and found.configured

    def touched(self, labels):
        """The labels whose plan differs between the commits, in its Go test binary, sources, race, tags, requests
        or reason, and those whose Go sources the change edits."""
        plans = {label: (self.plan('head', label), self.plan('base', label)) for label in sorted(labels)}
        plans = {label: pair for label, pair in plans.items() if pair != (None, None)}
        if not plans:
            return set()
        if not self.base:
            raise ValueError('no change base commit to compare the Go sources with')
        changed = edited_go_files(self.base)
        return {label for label, (head, base) in plans.items()
                if head != base or changed.intersection(head.files if head else ())}

    def lists(self, side, labels):
        lists, ready = {}, {}
        for label in sorted(labels):
            found = self.plan(side, label)
            if found is None or found.reason:
                lists[label] = found and found.reason
            else:
                ready[label] = found
        if not ready:
            return lists
        with tempfile.TemporaryDirectory() as scratch:
            root = Path('.')
            if side == 'base':
                root = staged(self.base, Path(scratch), sorted({file for found in ready.values() for file in found.files}))
            for label, found in sorted(ready.items()):
                absent = [file for file in found.files if not (root / file).is_file()]
                if absent:
                    lists[label] = f'its Go source {absent[0]} is no file at {SIDES[side]}'
                elif found.race == 'auto' and (file := race_constraint(root, found.files)):
                    lists[label] = (f'its Go source {file} has a build constraint on race, and race = "auto" follows '
                                    '--config=race, which the census does not read')
                else:
                    continue
                del ready[label]
            lists.update(census_lists(root, ready))
        return lists


def plan(graph, label):
    """How the census reads label in graph: None for a target that runs no Go test binary. The go_test macro names
    a wrapper's inner <name>_inner, so the binary //pkg:<name>_inner gives the family //pkg:<name>."""
    from casecap.go_census import chain_args, go_binaries, go_request, test_binary, unsupported_inputs
    from casecap.graph import route
    from casecap.stale import runs_go_wrapper

    try:
        chain = route(graph, label)
        if graph.rules[label].kind != 'go_test' and not go_binaries(graph, chain):
            return None
        args = chain_args(graph, label, chain)
        executable = test_binary(graph, label, chain, args)
    except (KeyError, ValueError) as error:
        return Plan(None, reason=f'the census cannot follow it to its Go test binary: {error}')
    if executable is None:
        return Plan(None, reason='the census cannot name the Go test binary it runs')
    found = Plan(executable, family(label if executable == label else executable.removesuffix('_inner')))
    try:
        request = go_request(graph, label, chain, MODES[0])
    except (KeyError, ValueError) as error:
        found.reason = f'the census cannot read its request: {error}'
        return found
    found.files = tuple(request['Files'])
    found.race = RACE.get(graph.values(executable, 'race'))
    found.configured = not graph.values(executable, 'gotags')
    arches, odd = platforms(graph, (*chain, executable))
    unsupported = unsupported_inputs(graph, executable)
    if not found.files:
        found.reason = 'the census finds no Go source of it'
    elif unsupported:
        found.reason = f'its Go sources come from {joined(unsupported)}, whose files the census does not read'
    elif not runs_go_wrapper(graph, chain):
        found.reason = 'it runs no //bazel/go:wrapper.sh, so the census cannot tell which of its cases run'
    elif problem := flag_problem(tuple(word for rule in chain for word in args[rule])):
        found.reason = problem
    elif found.race is None:
        found.reason = f'its race attribute reads {list(graph.values(executable, "race"))}, which the census cannot read'
    elif odd:
        found.reason = odd
    else:
        found.requests = {
            (arch, config): {**request, 'Arch': arch, 'Tags': tags, 'Race': found.race == 'on'}
            for arch in arches for config, tags in tag_branches(graph.values(executable, 'gotags')).items()
        }
    return found


def race_constraint(root, files):
    """The first of files, under root, whose build constraint names race; None where none does."""
    for file in files:
        text = (root / file).read_text(errors='replace')
        clause = re.search(r'^package\s', text, re.M)
        if re.search(r'^//(?:go:build|\s*\+build)\s.*\brace\b', text[:clause.start()] if clause else text, re.M):
            return file
    return None


def platforms(graph, rules):
    """The architectures, of MODES, that the rules' target_compatible_with lets them run on, and the reason the
    census cannot read it, or None."""
    cpus, odd = set(), []
    for rule in dict.fromkeys(rules):
        for value in graph.values(rule, 'target_compatible_with'):
            constraint = value.lstrip('@')
            if constraint in CPUS:
                cpus.add(CPUS[constraint])
            elif constraint != 'platforms//os:linux':
                odd.append(value)
    if odd:
        return (), f'its target_compatible_with names {joined(odd)}, which the census cannot read'
    if len(cpus) > 1:
        return (), f'its target_compatible_with names more than one CPU ({joined(sorted(cpus))}), as a select() prints them'
    return tuple(sorted(cpus)) or MODES, None


def flag_problem(words):
    """Why the census cannot read a test flag among words, the args of a target's chain; None where it can. The census
    reads each case as run once, and a select() of the args prints the words of every branch, so a count other than
    1, or a -test.run or -test.skip given twice with two values, is refused, not read."""
    given = {}
    for index, word in enumerate(words):
        if not (match := re.fullmatch(r'--?test\.(\w+)(?:=(.*))?', word, re.S)):
            continue
        name, value = match.groups()
        if name not in TEST_FLAGS:
            return f'it passes {word}, a test flag whose effect on its cases the census does not read'
        if name in VALUED_FLAGS and value is None:
            value = words[index + 1] if index + 1 < len(words) else ''
        if name == 'count' and value != '1':
            return (f'it passes -test.count {value or "with no value"}; the census reads each case as run once, so '
                    'the check refuses any other count')
        if name in VALUED_FLAGS and given.setdefault(name, value) != value:
            return (f'it passes -test.{name} twice, {given[name]!r} and {value!r}, as a select() prints both '
                    'branches, so the census cannot tell which one it runs')
    return None


def tag_branches(gotags):
    """{configuration: build tags} of a go_test's gotags as a flattened query prints them. A tag that it prints more
    than once is one that a select() adds in each branch, beside one configuration's tag in each branch but the
    default (''), as bazel/go/defs.bzl's _module_gotags writes it. Other tags are the same in every
    configuration."""
    gotags = tuple(gotags)
    counts, tags = Counter(gotags), list(dict.fromkeys(gotags))
    if all(count == 1 for count in counts.values()):
        return {'': tags}
    added = [tag for tag in tags if counts[tag] > 1]
    return {'': added, **{tag: [tag, *added] for tag in tags if counts[tag] == 1}}


def edited_go_files(base):
    """The paths of the Go files that differ between base and this tree, untracked ones included."""
    listed = []
    for args in (('diff', '--no-renames', '--name-only', '-z', base, '--'),
                 ('ls-files', '--others', '--exclude-standard', '-z')):
        result = subprocess.run(['git', *args], capture_output=True, text=True, check=False)
        if result.returncode:
            raise ValueError(f'git {args[0]} failed: {result.stderr.strip()}')
        listed.extend(result.stdout.split('\0'))
    return {path for path in listed if path.endswith('.go')}


def staged(base, scratch, files):
    """The directory that bazel/change-base.sh stages the files into, as the commit base holds them."""
    if not base:
        raise ValueError('no change base commit to read the Go sources from')
    result = subprocess.run(['bash', 'bazel/change-base.sh', '.', base, str(scratch), *files],
                            capture_output=True, text=True, check=False)
    if result.returncode:
        raise ValueError(f'cannot read the Go sources at {base}: {result.stderr.strip()}')
    return scratch / 'files'


def census_lists(root, plans):
    """{label: {mode: [case]}, or the reason that the census cannot list it} of the plans' targets, the census run
    from root: once for all of them, and where that fails, once for each, so that one target it cannot read leaves
    the others read."""
    try:
        return run_census(root, plans)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        if len(plans) == 1:
            return {label: str(error) for label in plans}
    found = {}
    for label, one in sorted(plans.items()):
        found.update(census_lists(root, {label: one}))
    return found


def run_census(root, plans):
    """{label: {mode: [case]}} of the plans' targets: each request goes to the census under a key of its label and
    mode, and each answer is matched by that key. A case that a target runs with race = "on" is named `<case> under
    -race`, and one with race = "off" `<case> under race=off`, so that a case moved between two race settings,
    which differ in some configuration, is a case lost and one added."""
    from casecap.graph import compact

    keys, requests = {}, []
    for label, found in sorted(plans.items()):
        for mode, request in sorted(found.requests.items()):
            key = f'{label} {shown_mode(mode)}'
            keys[key] = label, mode, found.race
            requests.append({**request, 'Label': key})
    result = subprocess.run(['go', 'run', str(CENSUS.resolve())],
                            input=''.join(compact(request) + '\n' for request in requests),
                            env={**os.environ, 'GOWORK': 'off', 'GO111MODULE': 'off'}, cwd=root,
                            capture_output=True, text=True, check=False)
    if result.returncode:
        raise ValueError(f'the Go case census failed: {result.stderr.strip()}')
    lists, answered = {label: {} for label in plans}, set()
    for line in result.stdout.splitlines():
        answer = json.loads(line)
        key = answer.get('Label') if isinstance(answer, dict) else None
        if not isinstance(key, str) or key not in keys or key in answered:
            raise ValueError(f'the Go case census answered {shown_answer(line)}, which no request asked for once')
        answered.add(key)
        label, mode, race = keys[key]
        lists[label][mode] = [name + RACE_NAMES[race] for name in answer_names(answer)]
    if answered != keys.keys():
        raise ValueError(f'the Go case census gave no answer to {joined(sorted(keys.keys() - answered)[:SHOWN])}')
    return lists


def answer_names(answer):
    """The names of a census answer, its Names, once its Absent records are read: every other case of its files,
    with the reason that the target does not run it. ValueError for an answer of another shape, or one that names
    a case both run and absent."""
    names, absent, key = answer.get('Names'), answer.get('Absent'), answer.get('Label')
    if not isinstance(names, list) or not all(isinstance(name, str) and name for name in names):
        raise ValueError(f'the Go case census answered {key} with Names {shown_answer(json.dumps(names))}, which is '
                         'no list of names')
    if not isinstance(absent, list) or not all(
        isinstance(record, dict) and isinstance(record.get('Name'), str) and record['Name']
        and isinstance(record.get('Reason'), str) and record['Reason'] and isinstance(record.get('OtherShard'), bool)
        for record in absent
    ):
        raise ValueError(f'the Go case census answered {key} with Absent {shown_answer(json.dumps(absent))}, which is '
                         'no list of cases with the reason each does not run')
    if both := set(names) & {record['Name'] for record in absent}:
        raise ValueError(f'the Go case census answered {key} with {joined(sorted(both))} both run and absent')
    return names


def shown_answer(line):
    return repr(line) if len(line) <= 80 else f'{line[:80]!r}...'


def git(*args):
    return subprocess.check_output(['git', '--no-replace-objects', *args])


def repeated_moves(base, head):
    """Trace unchanged pairs of target budgets through consecutive first-parent transfers."""
    import size_ratchet as size
    import slow_tests as slow

    span = f'{base}..{head}'
    chain = git('rev-list', '--first-parent', '--parents', span).decode().splitlines()
    if not chain or chain[-1].split()[1:2] != [base]:
        return {}
    changes = git('rev-list', '--first-parent', '--reverse', span, '--', size.EXCEPTIONS, slow.EXCEPTIONS).decode().splitlines()
    if len(changes) < 2:
        return {}

    def snapshot(commit):
        rows = size.read_exceptions(git('show', f'{commit}:{size.EXCEPTIONS}'), commit)
        times = slow.read_rows(git('show', f'{commit}:{slow.EXCEPTIONS}').decode(), commit)
        return rows, {label: note for (label, case), (_, note) in times.items() if case == slow.TARGET}

    rows, times = snapshot(base)
    paths = {label: (label,) for label in rows}
    seen = rows.keys() | times.keys()
    for commit in changes:
        new, notes = snapshot(commit)
        targets = new.keys() | notes.keys()
        uses = Counter(row.moved_from for row in new.values())
        mentions = Counter(match[1] for note in notes.values() if (match := slow.MOVED.fullmatch(note)))
        following = {}
        for label, row in new.items():
            source = row.moved_from
            if label in paths and row == rows[label] and notes.get(label) == times.get(label):
                path = paths[label]
            elif source in paths and label in paths[source]:
                cycle = ' -> '.join((*paths[source], label))
                sys.exit(f'test budget transfer cycle at {commit}: {cycle}')
            elif (label not in seen and source in paths and source not in targets
                  and rows[source].budget == row.budget and notes.get(label) == f'moved from {source}'
                  and not size.native_refill_row_problem(label, source)):
                path = (*paths[source], label)
            else:
                continue
            if not set(path[:-1]) & targets and all(
                uses[prior] == mentions[prior] == (1 if prior == source else 0) for prior in path[:-1]
            ):
                following[label] = path
        paths = following
        seen.update(targets)
        rows, times = new, notes
    return {label: path for label, path in paths.items() if len(path) > 2}


def verify_intermediates(directory):
    """An intermediate must be new since the base and have no remaining exceptional budget."""
    from bazel_patterns import RuleGraph
    from size_ratchet import graph_budgets

    problems = []
    with (directory / 'comparison.rules').open() as earlier:
        previous = set(RuleGraph(earlier).tests())
    with (directory / 'candidate.rules').open() as current:
        budgets = graph_budgets(RuleGraph(current), problems)
    for label in (directory / 'intermediates').read_text().splitlines():
        if label in previous or (label in budgets and budgets[label].exceptional()):
            problems.append(f'intermediate test {label} existed at the base or still has an exceptional budget')
    if problems:
        sys.exit('\n'.join(problems))


def prepare(base, head, directory):
    """Write only the two comparison copies, leaving all non-source fields intact."""
    paths = repeated_moves(base, head)
    if not paths:
        return
    moves = {label: path[0] for label, path in paths.items()}
    (directory / 'intermediates').write_text(''.join(f'{step}\n' for path in paths.values() for step in path[1:-1]))
    for name in ('test-size-exceptions.tsv', 'slow-tests.tsv'):
        path = Path('bazel') / name
        original = git('show', f'{head}:{path}')
        if path.is_symlink() or path.read_bytes() != original:
            sys.exit(f'{path} differs from the committed ledger')
        resolved = set()
        output = []
        for line in original.decode().splitlines(keepends=True):
            fields = line.rstrip('\r\n').split('\t')
            if fields[0] in moves and (name == 'test-size-exceptions.tsv' or fields[1] == '-'):
                label = fields[0]
                prefix = '' if name == 'test-size-exceptions.tsv' else 'moved from '
                line = line.rsplit('\t', 1)[0] + '\t' + prefix + moves[label] + line[len(line.rstrip('\r\n')):]
                resolved.add(label)
            output.append(line)
        if resolved != moves.keys():
            sys.exit(f'incomplete move history for {path}')
        (directory / name).write_bytes(''.join(output).encode())
    for label, source in sorted(moves.items()):
        print(f'test inventory: {label} traces back to {source} at {base}')


if __name__ == '__main__':
    sys.path.insert(0, str(Path(__file__).resolve().parent))
    if sys.argv[1] == '--verify':
        verify_intermediates(Path(sys.argv[2]))
    else:
        prepare(sys.argv[1], sys.argv[2], Path(sys.argv[3]))
