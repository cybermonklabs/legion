import json
import os
import posixpath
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
RACE = {(): False, ('auto',): False, ('off',): False, ('on',): True}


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
    row that names a member of a family that splits, proven or not."""

    problems: list = field(default_factory=list)
    members: set = field(default_factory=set)
    targets: set = field(default_factory=set)
    rows: set = field(default_factory=set)


@dataclass
class Split:
    where: str
    members: set
    kept: set
    fixed: set


def check_splits(moves, base_tests, head_tests, head_rules, reader, ledger):
    """Check each split of a ledger: a family whose members two or more of the ledger's new rows name as moved from.

    moves maps the target of each new row to the target it names as moved from. A family is the tests of the
    change base, base_tests, in one Bazel package that build one Go test package, as reader.group('base', label)
    names it: a go_test, its _shard_<n> parts and its other parts. For a test that builds none, it is the test and
    its _shard_<n> parts. Each member that a row names is no rule of the head, head_rules. At the head, the
    family's cases are run by its members that stay, by the targets of the rows that name a member and each test
    of the head that builds their Go test packages, by each test that the change adds and that runs a case of the
    family, and by each test of both commits whose Go sources the change edits, as reader.touched(labels) says. In
    each mode, each case runs at the head as many times as the members ran it at the change base, and no other
    case runs. Of a target that the change base held and that is no member, the cases that it ran then and runs
    still are its own. reader.lists(side, labels), side 'base' or 'head', gives {label: {(arch, config): [case]}},
    None for a target that runs no Go test binary, or the reason the census cannot list it, and raises ValueError
    where it can list nothing. A list that is unread or empty fails the split: it is never proven on nothing."""
    base_tests, head_tests, head_rules = set(base_tests), set(head_tests), set(head_rules)
    found, groups, errors, pending = Splits(), {}, defaultdict(list), {}

    def group(side, label):
        if (side, label) not in groups:
            try:
                groups[side, label] = reader.group(side, label), None
            except ValueError as error:
                groups[side, label] = None, f'{label} at {SIDES[side]}: {error}'
        return groups[side, label]

    named = defaultdict(lambda: defaultdict(set))
    for target, source in sorted(moves.items()):
        if source in base_tests:
            built, error = group('base', source)
            key = (package(source), built) if built is not None else (None, family(source))
            if error:
                errors[key].append(error)
            named[key][source].add(target)
    for key, sources in sorted(named.items(), key=repr):
        rows = set().union(*sources.values())
        if len(rows) < 2:
            continue
        found.rows |= rows
        where = f'{ledger}: the split of {family(min(sources))}'
        unread = list(errors[key])
        if key[0] is None:
            members = {label for label in base_tests if family(label) == key[1]}
        else:
            members = set()
            for label in sorted(label for label in base_tests if package(label) == key[0]):
                built, error = group('base', label)
                if error:
                    unread.append(f'{error}; so the check cannot tell whether it is a member')
                elif built == key[1]:
                    members.add(label)
        problems = [
            f'{where}: {source}, the from of {joined(sorted(sources[source]))}, is still a rule at the head; each '
            "member that a split's rows name must be gone"
            for source in sorted(sources) if source in head_rules
        ]
        problems.extend(f'{where}: {target} names a member as moved from and is no test at the head'
                        for target in sorted(rows - head_tests))
        kept = members & head_tests
        ends, built_by = (rows & head_tests) | kept, set()
        for label in sorted(ends):
            built, error = group('head', label)
            if error:
                unread.append(error)
            elif built is not None:
                built_by.add((package(label), built))
        parts = {label for label in head_tests if family(label) in {family(end) for end in ends}}
        for label in sorted(label for label in head_tests if package(label) in {pkg for pkg, _ in built_by}):
            built, error = group('head', label)
            if error:
                unread.append(f"{error}; so the check cannot tell whether it builds a destination's Go test package")
            elif (package(label), built) in built_by:
                parts.add(label)
        found.problems.extend(problems)
        if unread:
            found.problems.append(f'{where} is UNKNOWN, so it is refused: {"; ".join(dict.fromkeys(unread))}')
        if not problems and not unread:
            pending[key] = Split(where, members, kept, (rows | parts) - kept)
    if not pending:
        return found
    added, earlier, edits, touched = head_tests - base_tests, head_tests & base_tests, None, set()
    try:
        touched = set(reader.touched(earlier))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        edits = f'the Go sources that the change edits cannot be read: {error}'
    older = {key: ((split.fixed & base_tests) | touched) - split.members for key, split in pending.items()}
    try:
        before = reader.lists('base', set().union(*(split.members for split in pending.values()), *older.values()))
        after = reader.lists('head', set().union(*(split.kept | split.fixed for split in pending.values()), added,
                                                 *older.values()))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        found.problems.extend(f'{split.where} is UNKNOWN, so it is refused: {error}' for split in pending.values())
        return found
    for key, split in pending.items():
        problems, holders = split_cases(split, older[key], added - split.fixed, before, after, edits)
        if problems:
            found.problems.extend(problems)
        else:
            found.members.update(split.members)
            found.targets.update(holders)
    return found


def names_in(listed, mode):
    arch, _ = mode
    return listed[mode] if mode in listed else listed.get((arch, ''), ())


def bare(listed):
    arches = sorted({arch for arch, _ in listed})
    if not arches:
        return 'runs in neither amd64 nor arm64'
    empty = [arch for arch in arches if not any(names for (each, _), names in listed.items() if each == arch)]
    return f'lists no case in {joined(empty)}' if empty else None


def split_cases(split, older, candidates, before, after, edits=None):
    """The problems of one split's case lists, and the targets that run the family's cases at the head."""
    unread, lists, seen = [edits] if edits else [], {}, {}

    def read(source, side, label, required=True):
        listed = source.get(label, 'the census gave no list of it')
        if listed is None and required:
            unread.append(f'{label} at {SIDES[side]} runs no Go test binary whose cases the census reads')
        elif isinstance(listed, str):
            unread.append(f'{label} at {SIDES[side]}: {listed}' + (
                '' if required else ', so the check cannot tell whether it runs a case of the family'))
            return None
        return listed

    for side, labels, source in (('base', split.members | older, before),
                                 ('head', split.kept | split.fixed | older, after)):
        for label in sorted(labels):
            if (listed := read(source, side, label)) is not None:
                lists[side, label] = listed
    for label in sorted(candidates):
        if (listed := read(after, 'head', label, required=False)) is not None:
            seen[label] = listed
    ran = {name for label in split.members for names in lists.get(('base', label), {}).values() for name in names}
    hits = {label for label, listed in seen.items() if any(ran.intersection(names) for names in listed.values())}
    lists.update((('head', label), seen[label]) for label in hits)
    unread.extend(f'{label} at {SIDES[side]} {empty}' for (side, label), listed in sorted(lists.items())
                  if (empty := bare(listed)))
    if unread:
        return [f'{split.where} is UNKNOWN, so it is refused: {"; ".join(unread)}'], set()
    holders = split.kept | split.fixed | older | hits
    findings = defaultdict(list)
    for mode in sorted({mode for listed in lists.values() for mode in listed}):
        want = Counter(name for label in split.members for name in names_in(lists['base', label], mode))
        runs = defaultdict(list)
        for label in sorted(holders):
            own = set(names_in(lists['base', label], mode)) if label in older else set()
            for name in names_in(lists['head', label], mode):
                if name in want or name not in own:
                    runs[name].append(label)
        lost = {name if not runs.get(name) else f'{name} ({len(runs[name])} of {count} runs, in '
                f'{joined(runs[name])})' for name, count in want.items() if len(runs.get(name, ())) < count}
        more = {f'{name} in {joined(labels)}' for name, labels in runs.items() if name in want and len(labels) > want[name]}
        added = {f'{name} in {joined(labels)}' for name, labels in runs.items() if name not in want}
        for kind, items in (('loses', lost), ('more', more), ('adds', added)):
            if items:
                findings[kind, counted(items)].append(shown_mode(mode))
    problems = []
    for (kind, (count, items)), modes in findings.items():
        if kind == 'loses':
            problems.append(f'{split.where} loses {count} in {joined(modes)}: {items}; the head runs each fewer times '
                            'than the members ran it at the change base')
        elif kind == 'more':
            problems.append(f'{split.where} runs {count} more times than the members ran it at the change base in '
                            f'{joined(modes)}: {items}; a test of the same name in an unrelated target counts too')
        else:
            problems.append(f'{split.where} adds {count} in {joined(modes)} that no member ran at the change base: '
                            f'{items}; a new case goes in a change of its own')
    return problems, holders if not problems else set()


@dataclass
class Plan:
    """How the census reads one target: the Go test package that it builds (the directories of its Go sources),
    those sources, a request for each mode that it runs in, and the reason the census cannot read it, if any."""

    group: frozenset | None
    files: tuple = ()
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

    def group(self, side, label):
        found = self.plan(side, label)
        if found is not None and found.group is None:
            raise ValueError(found.reason)
        return None if found is None else found.group

    def touched(self, labels):
        from bazel_patterns import path_of
        from casecap.graph import transitive_readers

        labels = {label for label in labels
                  if self.plan('head', label) is not None or self.plan('base', label) is not None}
        if not labels:
            return set()
        if not self.base:
            raise ValueError('no change base commit to compare the Go sources with')
        changed, readers = edited_go_files(self.base), set()
        for side in SIDES:
            graph = self.graphs[side]
            for source in list(graph.dependents):
                if path_of(source) in changed:
                    readers |= transitive_readers(graph, source)
        found = set()
        for label in sorted(labels & readers):
            head, base = self.plan('head', label), self.plan('base', label)
            if (head is None or base is None or head.reason or base.reason or set(head.files) != set(base.files)
                    or changed.intersection(head.files)):
                found.add(label)
        return found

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
                    del ready[label]
            lists.update(census_lists(root, ready))
        return lists


def plan(graph, label):
    """How the census reads label in graph: None for a target that runs no Go test binary."""
    from casecap.go_census import chain_args, go_binaries, go_request, test_binary, unsupported_inputs
    from casecap.graph import route
    from casecap.stale import runs_go_wrapper

    try:
        chain = route(graph, label)
        if graph.rules[label].kind != 'go_test' and not go_binaries(graph, chain):
            return None
        args = chain_args(graph, label, chain)
        executable = test_binary(graph, label, chain, args)
        request = go_request(graph, label, chain, MODES[0])
    except (KeyError, ValueError) as error:
        return Plan(None, reason=f'the census cannot follow it to its Go test binary: {error}')
    if executable is None or request is None:
        return Plan(None, reason='the census cannot name the Go test binary it runs')
    files = tuple(request['Files'])
    if not files:
        return Plan(None, reason='the census finds no Go source of it')
    arches, odd = platforms(graph, (*chain, executable))
    race = RACE.get(graph.values(executable, 'race'))
    unsupported = unsupported_inputs(graph, executable)
    reason = None
    if unsupported:
        reason = f'its Go sources come from {joined(unsupported)}, whose files the census does not read'
    elif not runs_go_wrapper(graph, chain):
        reason = 'it runs no //bazel/go:wrapper.sh, so the census cannot tell which of its cases run'
    elif problem := flag_problem(tuple(word for rule in chain for word in args[rule])):
        reason = problem
    elif race is None:
        reason = f'its race attribute reads {list(graph.values(executable, "race"))}, which the census cannot read'
    elif odd:
        reason = odd
    requests = {} if reason else {
        (arch, config): {**request, 'Arch': arch, 'Tags': tags, 'Race': race}
        for arch in arches for config, tags in tag_branches(graph.values(executable, 'gotags')).items()
    }
    return Plan(frozenset(posixpath.dirname(file) for file in files), files, requests, reason)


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
    """Why the census cannot read a test flag among words, the args of a target's chain; None where it can."""
    for index, word in enumerate(words):
        if not (match := re.fullmatch(r'--?test\.(\w+)(?:=(.*))?', word, re.S)):
            continue
        name, value = match.groups()
        if name not in TEST_FLAGS:
            return f'it passes {word}, a test flag whose effect on its cases the census does not read'
        if name == 'count':
            value = value if value is not None else (words[index + 1] if index + 1 < len(words) else '')
            if not re.fullmatch(r'[1-9][0-9]*', value):
                return f'it passes -test.count {value or "with no value"}; a count below 1 runs no case'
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
    mode, and each answer is matched by that key. A case that a target runs under -race is named so."""
    from casecap.graph import compact

    keys, requests = {}, []
    for label, found in sorted(plans.items()):
        for mode, request in sorted(found.requests.items()):
            key = f'{label} {shown_mode(mode)}'
            keys[key] = label, mode, request['Race']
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
        if key not in keys or key in answered:
            raise ValueError(f'the Go case census answered {shown_answer(line)}, which no request asked for once')
        answered.add(key)
        label, mode, race = keys[key]
        lists[label][mode] = [f'{name} under -race' if race else name for name in answer_names(answer)]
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
