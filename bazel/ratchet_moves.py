"""Moves of a test's budget between the rows of bazel/test-size-exceptions.tsv and bazel/slow-tests.tsv.

check_splits, which bazel/size_ratchet.py and bazel/slow_tests.py run, lets several new rows of a ledger name one
test as moved from where the change removes that test and each alias of it. It reads no case. Which cases each new
target runs is a report for the pull request, which its reviewer reads: `python3 bazel/ratchet_moves.py report
BASE HEAD` prints it and never fails. For each family that it prints as UNKNOWN, the pull request shows the
`-test.list` output of the old and the new test binaries. repeated_moves, prepare and verify_intermediates trace one
budget through a chain of moves on the first-parent history."""

import argparse
import contextlib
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
DIFFERENCES = ('lost', 'doubled', 'added', 'moved')
REPORT_LIMITS = '''\
The report never fails: it exits 0, a family that it cannot read prints UNKNOWN and each reason, and a count of
no case prints UNKNOWN, never 0. A usage error, such as a missing BASE or HEAD, exits 2. For each family that
prints UNKNOWN, the split pull request shows the `-test.list` output of the old and the new test binaries. Its open
limits:
  - A target whose args, with those of each rule that it starts, give --shard more than once is UNKNOWN. A timed
    service test and its service both give the wrapper's words, so each sharded one is UNKNOWN.
  - A family, and the Go package of a target's cases, are named by Bazel directory, not by Go import path: a change
    that keeps a package's directory and moves its import path reads as the same package.
  - A case is named by its function name alone: tests of one name in two packages are one case, so two families
    that hold a test of one name both claim a target that runs it, and the report names that target as shared.
  - race = "auto" follows --config=race, which the census does not read: a target with race auto is read as built
    without -race, and one whose Go sources hold a build constraint on race is UNKNOWN.
  - A select() on srcs prints the sources of every branch, and the census reads them all, so a list may hold
    cases that no build runs.
'''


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


def shown_mode(mode):
    arch, config = mode
    return f'{arch} under --config={config}' if config else arch


@dataclass
class Splits:
    """What check_splits found: its problems, each source that several new rows of the ledger may name, and the
    target of each of those rows."""

    problems: list = field(default_factory=list)
    sources: set = field(default_factory=set)
    rows: set = field(default_factory=set)


def check_splits(moves, base_tests, head_rules, base_graph, ledger, base_holds=None):
    """Let several new rows of a ledger name one source as moved from, a split, where the change removes the source.

    moves maps the target of each new row to the label that it names. A label that two or more rows name, and that
    is a test of the change base (base_tests), is a split's source where neither it nor an alias of it at the change
    base is a rule of the head (head_rules): an alias that the head keeps still runs the source under a label of the
    change base, so the source is not gone. An alias of a label is an alias rule of base_graph whose actual is that
    label or an alias of it; a query prints an alias's actual among its inputs, each branch of a select() of it, so
    an alias that may name the source counts. base_holds(path) says whether the change base's tree holds a file at
    path, for an input that names no rule (aliases). The graph holds the main repository's rules alone, so an alias
    of another repository that names the source is not seen. Where the check cannot read the aliases of the change
    base, each split is UNKNOWN and refused. A label that one row names, or that is no test of the change base, the
    ledger's own rules judge. The check reads no case: which cases each new target runs is split_report's, for the
    pull request."""
    found, named = Splits(), defaultdict(set)
    for target, source in moves.items():
        named[source].add(target)
    splits = {source: targets for source, targets in sorted(named.items()) if len(targets) > 1 and source in base_tests}
    if not splits:
        return found
    try:
        held, error = aliases(base_graph, base_holds), None
    except ValueError as reason:
        held, error = {}, str(reason)
    head_rules = set(head_rules)
    for source, targets in splits.items():
        where = f'{ledger}: {source}, the from of {joined(sorted(targets))},'
        if error:
            found.problems.append(f'{where} is UNKNOWN as the source of a split, so the split is refused: the aliases '
                                  f'of the change base cannot be read: {error}')
            continue
        alive = sorted(({source} | aliases_of(source, held)) & head_rules)
        if alive:
            shown = joined(label if label == source else f'{label}, an alias of it at the change base,' for label in alive)
            found.problems.append(f"{where} is no source of a split while the head keeps {shown} as a rule; a split's "
                                  'source is gone from the head, with each alias of it')
            continue
        found.sources.add(source)
        found.rows.update(targets)
    return found


DEFAULT_CONDITION = '//conditions:default'


def aliases(graph, holds=None):
    """{label: the labels that its actual may name} of each alias rule of graph, from the inputs that a query prints
    for it: its actual, each branch of a select() of it, and the select()'s keys. An input of another repository, a
    file that the change base holds (holds(path)), or DEFAULT_CONDITION, the key of a select()'s default branch, is no
    test, so it is left out: no split's source is one. The graph holds only the main repository's rules, so an alias of
    another repository that names a test of this one back is not seen. A key of the main repository is a rule of the
    graph, as an actual may be.

    ValueError where there is no graph, where an alias gives no list of inputs (an alias always names one actual, so
    an empty list, or none, which a graph reads as empty, is one that the check cannot read), and where an input is
    no label of the narrow form that bazel_patterns.label_parts reads, or a label of the main repository that is no
    rule of the graph, no file that one makes, and no file that the change base holds, as a deleted or misspelled
    target is. Without holds, a label of the main repository that names no rule and no file that a rule makes is such
    a label."""
    from bazel_patterns import label_parts, path_of

    if graph is None:
        raise ValueError('no rule graph of the change base')
    found = {}
    for label, rule in graph.rules.items():
        if rule.kind != 'alias':
            continue
        inputs = graph.dependencies.get(label)
        if not isinstance(inputs, list) or not inputs:
            raise ValueError(f'the alias {label} gives its inputs as {shown_answer(json.dumps(inputs))}, which is no '
                             'list of labels that names its actual')
        found[label] = []
        for each in inputs:
            parts = label_parts(each)
            if parts is None:
                raise ValueError(f'the alias {label} names {shown_answer(json.dumps(each))} among its inputs, which is '
                                 'no label of the form that the check reads')
            repository, package, name = parts
            named = f'//{package}:{name}'
            if repository or named == DEFAULT_CONDITION:
                continue
            if named in graph.dependencies:
                found[label].append(named)
            elif holds is None or not holds(path_of(named)):
                raise ValueError(f'the alias {label} names {named} among its inputs, which is no rule of the graph, no '
                                 'file that one makes, and no file that the change base holds')
    return found


def aliases_of(label, held):
    """Each alias among held, {alias: the labels it may name}, that names label or an alias of it."""
    found, frontier = set(), {label}
    while frontier:
        frontier = {alias for alias, names in held.items() if alias not in found and frontier.intersection(names)}
        found |= frontier
    return found


@dataclass
class Family:
    """A family that new rows name: its name, each member that a row names with the targets of those rows, the
    members at the change base, and why the report cannot read it."""

    name: str
    sources: dict
    members: set = field(default_factory=set)
    unread: list = field(default_factory=list)

    @property
    def where(self):
        return f'the family of {self.name}'

    @property
    def rows(self):
        return set().union(*self.sources.values())


def split_report(moves, base_tests, head_tests, reader):
    """The lines of the case report of each family that new rows name: in each mode, how many cases its tests ran at
    the change base and at the head, and each case lost, doubled, added or moved between targets.

    moves holds (target, source) for each new row that names a source as moved from. A family is the tests of the
    change base, base_tests, that run one Go test binary, as reader.family('base', label) names it: the test whose
    inner the binary is, without _shard_<n>, so a go_test, its _shard_<n> parts and each part that runs its binary.
    A test that runs no Go test binary (reader.family gives None) is a family with its _shard_<n> parts. The report
    finds members among the tests of the Bazel packages of the sources; a source that is no test of the change base
    has none.

    The targets of a family at the head are each member that stays, the target of each row that names a member, each
    test of the head that runs the Go test binary of one of them, and each other test that the change adds, or whose
    Go sources or configured request (args, sources, shards, tags, race) it edits (reader.touched), that runs a case
    of the family. A target of both commits keeps the cases that it ran at the change base as its own, case for case
    where its Go package, reader.package(side, label), is the same: only the cases it runs beyond those count. A
    target that runs cases of two families counts for each family only the cases of no other one, and the report
    names it as shared.

    reader.lists(side, labels), side 'base' or 'head', gives {label: {(arch, config): [case]}}, None for a target
    that runs no Go test binary, or the reason the census cannot list it, and raises ValueError where it can list
    nothing. A family that the report cannot read is UNKNOWN with each reason: one whose list is unread, names no mode
    or is empty in a mode, one read in a configuration that it does not hold (reader.configured(side, label) says
    that the tags of each configuration build the target), and one whose family or targets it cannot tell."""
    base_tests, head_tests = set(base_tests), set(head_tests)
    lines, known = [], {}

    def identify(side, label):
        """label's family at side, whether it runs a Go test binary, and the reason the report cannot tell."""
        if (side, label) not in known:
            try:
                identity = reader.family(side, label)
                known[side, label] = identity or family(label), identity is not None, None
            except ValueError as error:
                known[side, label] = None, False, f'{label} at {SIDES[side]}: {error}'
        return known[side, label]

    named, unknown, strangers = defaultdict(lambda: defaultdict(set)), defaultdict(set), defaultdict(set)
    for target, source in sorted(set(moves)):
        if source not in base_tests:
            strangers[source].add(target)
            continue
        identity, _, error = identify('base', source)
        (unknown[source] if error else named[identity][source]).add(target)
    for source, targets in sorted(strangers.items()):
        lines.append(f'{source}, the from of {joined(sorted(targets))}, is no test of the change base, so no family '
                     'holds its cases')
    for source, targets in sorted(unknown.items()):
        lines.append(f'the family of {source}, the from of {joined(sorted(targets))}: UNKNOWN: '
                     f'{identify("base", source)[2]}')
    families = {}
    for identity, sources in sorted(named.items()):
        split = Family(family(min(sources)), {source: set(targets) for source, targets in sources.items()})
        near = {package(source) for source in sources}
        for label in sorted(label for label in base_tests if package(label) in near):
            member, _, error = identify('base', label)
            if error:
                split.unread.append(f'{error}; so the report cannot tell whether it is a member')
            elif member == identity:
                split.members.add(label)
        families[identity] = split
    if not families:
        return lines
    try:
        touched = set(reader.touched(head_tests & base_tests))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        touched = set()
        for split in families.values():
            split.unread.append(f'the Go sources that the change edits cannot be read: {error}')
    owners, roots, near = defaultdict(set), defaultdict(set), defaultdict(set)
    for identity, split in families.items():
        for label in (split.members | split.rows) & head_tests:
            owners[label].add(identity)
    for label, identities in sorted(owners.items()):
        near[package(label)].update(identities)
        root, _, error = identify('head', label)
        for identity in identities:
            if error:
                families[identity].unread.append(error)
            else:
                roots[root].add(identity)
    for label in sorted(label for label in head_tests - owners.keys() if package(label) in near):
        root, _, error = identify('head', label)
        if error:
            for identity in near[package(label)]:
                families[identity].unread.append(f'{error}; so the report cannot tell whether it runs the Go test '
                                                 'binary of a target of the family')
        elif root in roots:
            owners[label].update(roots[root])
    candidates, holders = ((head_tests - base_tests) | touched) - owners.keys(), set(owners)
    try:
        before = reader.lists('base', set().union(*(split.members for split in families.values()))
                              | ((holders | candidates) & base_tests))
        after = reader.lists('head', holders | candidates)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        for split in families.values():
            split.unread.append(str(error))
        return lines + [f'{split.where}: UNKNOWN: {"; ".join(dict.fromkeys(split.unread))}' for split in families.values()]
    lists = Lists(before, after, base_tests, reader)
    blind = [f'{problem}, so the report cannot tell whether it runs a case of the family'
             for label in sorted(candidates) if lists.go('head', label) for problem in lists.problems(label)]
    for identity, split in families.items():
        split.unread.extend(problem for label in sorted(split.members) if (problem := lists.problem('base', label)))
        for label in sorted(label for label in holders if identity in owners[label]):
            split.unread.extend(lists.problems(label, label in split.members))
        split.unread.extend(blind)
    readable = {label for label in holders | candidates if lists.go('head', label) and not lists.problems(label)}
    nets = {label: lists.net(label) for label in readable}
    names = {identity: lists.names(split.members) for identity, split in families.items()}
    claims = {label: owners.get(label, set()) | {identity for identity in families if names[identity] & every(nets[label])}
              for label in nets}
    for identity, split in families.items():
        if split.unread:
            lines.append(f'{split.where}: UNKNOWN: {"; ".join(dict.fromkeys(split.unread))}')
        else:
            lines.extend(family_report(split, identity, claims, lists, families, names))
    return lines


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
    """The lists that split_report read at each side, and what it reads from them."""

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


def family_report(split, identity, claims, lists, families, names):
    """The report of one family that split_report reads: its moves, members and targets at the head; how many cases
    they ran in each mode at the change base and at the head; and each difference by case. A difference is a case lost
    (the head runs it fewer times than the members ran it), doubled (more times), added (no member ran it) or moved
    (as many times, in other targets). UNKNOWN for a list read in a configuration that it does not hold, and for a
    count of no case."""
    holding = sorted(label for label, owning in claims.items() if identity in owning)
    runs_of, shared = {}, []
    for label in holding:
        listed = lists.listed('head', label) if label in split.members else lists.net(label)
        others = claims[label] - {identity}
        if others:
            theirs = set().union(*(names[other] for other in others)) - names[identity]
            listed = {mode: [name for name in found if name not in theirs] for mode, found in listed.items()}
            shared.append(f'  shared: {label} runs cases of this family and of '
                          f'{joined(sorted(families[other].where for other in others))}; here it counts each case of '
                          'no other family')
        runs_of[label] = listed
    modes = sorted({mode for label in split.members for mode in lists.listed('base', label)}
                   | {mode for listed in runs_of.values() for mode in listed})
    unread = []
    for side, sources in (('base', {label: lists.listed('base', label) for label in split.members}), ('head', runs_of)):
        for label, listed in sorted(sources.items()):
            missing = [mode for mode in modes
                       if mode[1] and mode not in listed and any(arch == mode[0] for arch, _ in listed)]
            if missing and lists.reader.configured(side, label):
                unread.append(f'{label} at {SIDES[side]} sets no build tags of its own, so --config={missing[0][1]} '
                              "builds it with that configuration's tags, which the census does not read")
    if unread:
        return [f'{split.where}: UNKNOWN: {"; ".join(unread)}']
    lines = [f'{split.where}:']
    lines.extend(f'  {source} moved to {joined(sorted(targets))}' for source, targets in sorted(split.sources.items()))
    lines.append(f'  members at the change base: {joined(sorted(split.members))}')
    lines.append(f'  targets at the head: {joined(holding) or "none"}')
    lines.extend(shared)
    differences = defaultdict(list)
    for mode in modes:
        was, now = defaultdict(list), defaultdict(list)
        for label in sorted(split.members):
            for name in names_in(lists.listed('base', label), mode):
                was[name].append(label)
        for label in holding:
            for name in names_in(runs_of[label], mode):
                now[name].append(label)
        counts = [sum(map(len, found.values())) for found in (was, now)]
        shown = [f'{count} case{"s" if count != 1 else ""}' if count else 'UNKNOWN (no case read)' for count in counts]
        lines.append(f'  {shown_mode(mode)}: {shown[0]} at the change base, {shown[1]} at the head')
        for name in sorted(was.keys() | now.keys()):
            before, after = was.get(name, []), now.get(name, [])
            if not before:
                difference = 'added', f'{name} in {joined(after)}'
            elif len(after) < len(before):
                difference = 'lost', (f'{name}: {len(after)} of {len(before)} runs; the members ran it in '
                                      f'{joined(before)}' + (f', and the head runs it in {joined(after)}' if after else ''))
            elif len(after) > len(before):
                difference = 'doubled', (f'{name}: {len(after)} runs, {len(before)} at the change base; the head runs '
                                         f'it in {joined(after)}')
            elif sorted(after) != sorted(before):
                difference = 'moved', f'{name}: from {joined(before)} to {joined(after)}'
            else:
                continue
            differences[difference].append(shown_mode(mode))
    for (kind, item), where in sorted(differences.items(), key=lambda pair: (DIFFERENCES.index(pair[0][0]), pair[0][1])):
        lines.append(f'  {kind} in {joined(where)}: {item}')
    if not differences:
        lines.append('  no case lost, doubled, added or moved')
    return lines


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
    """split_report's reader of the Go case census of bazel/casecap at two commits. graphs, roots and commits give,
    for each side, 'base' and 'head', its rule graph, the directory that holds its files, and its commit."""

    def __init__(self, graphs, roots, commits):
        self.graphs, self.roots, self.commits, self.plans = graphs, roots, commits, {}

    def plan(self, side, label):
        if self.graphs.get(side) is None:
            raise ValueError(f'no rule graph of {SIDES[side]}')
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
        or reason, and those whose Go sources differ between the commits."""
        plans = {label: (self.plan('head', label), self.plan('base', label)) for label in sorted(labels)}
        plans = {label: pair for label, pair in plans.items() if pair != (None, None)}
        if not plans:
            return set()
        if not self.commits.get('base') or not self.commits.get('head'):
            raise ValueError('no commits to compare the Go sources of')
        changed = edited_go_files(self.commits['base'], self.commits['head'])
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
        root = Path(self.roots[side])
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
        if ready:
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
        text = (root / file).read_text(errors='replace').removeprefix('\ufeff')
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


def edited_go_files(base, head):
    """The paths of the Go files that differ between commits base and head."""
    result = subprocess.run(['git', 'diff', '--no-renames', '--name-only', '-z', base, head, '--'],
                            capture_output=True, text=True, check=False)
    if result.returncode:
        raise ValueError(f'git diff failed: {result.stderr.strip()}')
    return {path for path in result.stdout.split('\0') if path.endswith('.go')}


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


def tree_entry(commit, path):
    """The type of the entry that the tree of commit has at path, as git names it (blob for a file or a symbolic link,
    tree for a directory), or None where it has none. The path is a literal path from the top of the tree. ValueError
    where git cannot read the tree."""
    listed = subprocess.run(['git', '--no-replace-objects', '--literal-pathspecs', 'ls-tree', '--full-tree', '-z', commit,
                             '--', str(path)], capture_output=True, check=False)
    if listed.returncode:
        raise ValueError(f'git ls-tree cannot read the tree of {commit}: {listed.stderr.decode(errors="replace").strip()}')
    return listed.stdout.split(b' ', 2)[1].decode() if listed.stdout else None


def ledger_moves(base, head):
    """Each (target, source) of a row of the ledgers at commit head that names source as moved from, where the ledger
    at commit base holds no such row: a row of bazel/test-size-exceptions.tsv with a from, and a target row of
    bazel/slow-tests.tsv with the note `moved from <label>`. A ledger that a commit does not hold (its tree has no
    entry at the path) has no row. ValueError where a commit is no commit, where a ledger cannot be read, and where the
    tree has the path but git cannot read its object."""
    import size_ratchet as size
    import slow_tests as slow

    for commit in (base, head):
        if subprocess.run(['git', 'rev-parse', '--verify', '--quiet', f'{commit}^{{commit}}'], capture_output=True,
                          check=False).returncode:
            raise ValueError(f'{commit} is no commit of this repository')

    def held(commit, path):
        if tree_entry(commit, path) is None:
            return None
        result = subprocess.run(['git', '--no-replace-objects', 'show', f'{commit}:{path}'], capture_output=True,
                                check=False)
        if result.returncode:
            raise ValueError(f'{commit} holds {path}, and git cannot read it: '
                             f'{result.stderr.decode(errors="replace").strip()}')
        return result.stdout

    moves = set()
    rows = {commit: held(commit, size.EXCEPTIONS) for commit in (base, head)}
    if rows[head] is not None:
        new = size.read_exceptions(rows[head], f'{head}:{size.EXCEPTIONS}')
        old = size.read_exceptions(rows[base], f'{base}:{size.EXCEPTIONS}') if rows[base] is not None else {}
        moves.update((label, row.moved_from) for label, row in new.items() if row.moved_from and label not in old)
    rows = {commit: held(commit, slow.EXCEPTIONS) for commit in (base, head)}
    if rows[head] is not None:
        new = slow.read_rows(rows[head].decode(), f'{head}:{slow.EXCEPTIONS}')
        old = slow.read_rows(rows[base].decode(), f'{base}:{slow.EXCEPTIONS}') if rows[base] is not None else {}
        moves.update((label, match[1]) for (label, case), (_, note) in new.items()
                     if case == slow.TARGET and (label, case) not in old
                     and (match := slow.MOVED.fullmatch(note)) and not match[2])
    return moves


@contextlib.contextmanager
def checkout(commit, tree):
    """A worktree of commit at tree, removed afterwards."""
    result = subprocess.run(['git', 'worktree', 'add', '--quiet', '--detach', str(tree), commit],
                            capture_output=True, text=True, check=False)
    if result.returncode:
        raise ValueError(f'cannot check out {commit}: {result.stderr.strip()}')
    try:
        yield tree.resolve()
    finally:
        subprocess.run(['git', 'worktree', 'remove', '--force', str(tree)], capture_output=True, check=False)


def report(base, head, scratch):
    """The lines of the case report of the change from commit base to commit head: split_report of the new rows of
    its ledgers over the public tests of each side (the tests that the ratchets judge, not the inner tests that they
    run), each side read from a worktree of its commit under scratch, with the rule graph that a query of the worktree
    gives."""
    from bazel_patterns import QueryFailed, RuleGraph
    from size_ratchet import public_tests

    try:
        moves = ledger_moves(base, head)
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        return [f'UNKNOWN: the ledgers cannot be read: {error}']
    if not moves:
        return ['no new row of the ledgers names a test as moved from, so no family moved its cases']
    graphs, roots, commits = {}, {}, {'base': base, 'head': head}
    with contextlib.ExitStack() as trees:
        for side, commit in commits.items():
            try:
                roots[side] = trees.enter_context(checkout(commit, scratch / side))
                with contextlib.chdir(roots[side]):
                    graphs[side] = RuleGraph.load(startup_flags=('--batch', f'--output_base={scratch / f"{side}-output"}'))
            except (OSError, ValueError, KeyError, TypeError, QueryFailed, subprocess.SubprocessError) as error:
                return [f'UNKNOWN: the rule graph of {SIDES[side]}, {commit}, cannot be read: {error}']
        tests = {side: public_tests(graph) for side, graph in graphs.items()}
        return split_report(moves, tests['base'], tests['head'], Census(graphs, roots, commits))


def report_main(argv):
    """Print the report of BASE and HEAD that argv gives, and give 0: a report that stops, its scratch directory too,
    prints UNKNOWN. A usage error, such as a missing BASE or HEAD, exits 2, as argparse does."""
    parser = argparse.ArgumentParser(
        prog='bazel/ratchet_moves.py report',
        description='Print the case report of the splits and moves that the change from BASE to HEAD makes in the '
                    'ledgers, for the pull request: for each family that a new row names, how many cases it ran in '
                    'each mode at BASE and at HEAD, and each case lost, doubled, added or moved between targets.',
        epilog=REPORT_LIMITS,
        formatter_class=argparse.RawDescriptionHelpFormatter,
    )
    parser.add_argument('base', metavar='BASE', help='the change base commit')
    parser.add_argument('head', metavar='HEAD', help='the head commit')
    args = parser.parse_args(argv)
    try:
        with tempfile.TemporaryDirectory(prefix='ratchet-report-', ignore_cleanup_errors=True) as scratch:
            lines = report(args.base, args.head, Path(scratch))
    except Exception as error:
        lines = [f'UNKNOWN: the report stopped: {type(error).__name__}: {error}']
    for line in lines:
        print(line)
    return 0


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
    if sys.argv[1:2] == ['report']:
        sys.exit(report_main(sys.argv[2:]))
    elif sys.argv[1] == '--verify':
        verify_intermediates(Path(sys.argv[2]))
    else:
        prepare(sys.argv[1], sys.argv[2], Path(sys.argv[3]))
