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


def consume_move(moved, source, destination):
    previous = moved.get(source)
    if previous is None:
        moved[source] = destination
    return previous


def family(label):
    """The test that //pkg:name and each of its parts //pkg:name_shard_<n> belong to: //pkg:name."""
    return SHARD_PART.sub('', label)


def joined(items):
    items = list(items)
    return ', '.join(items[:-1]) + ' and ' + items[-1] if len(items) > 1 else ''.join(items)


def counted(items):
    shown = sorted(items)
    more = f', and {len(shown) - SHOWN} more' if len(shown) > SHOWN else ''
    return f'{len(shown)} case{"s" if len(shown) != 1 else ""}', ', '.join(shown[:SHOWN]) + more


@dataclass
class Splits:
    """What check_splits found: its problems; each member of a family whose split it proved, which several new
    rows may name as moved from; and each target that runs such a family's cases at the head."""

    problems: list = field(default_factory=list)
    members: set = field(default_factory=set)
    targets: set = field(default_factory=set)


def check_splits(moves, base_tests, head_tests, cases, ledger):
    """Check each split of a ledger: a source that several of its new rows name as moved from.

    moves maps the target of each new row to the target it names as moved from. A split's family is the source's
    test and that test's _shard_<n> parts among base_tests, the tests of the change base. Each member that a new row
    names is gone from head_tests. The family's cases are run at the head by the targets of the rows that name a
    member, by its members that stay, and by each other new target that runs one of its cases unless a row names
    another source for that target's test. In each mode, the case lists of those targets are disjoint and together
    equal the members' lists at the change base. cases(side, labels), side 'base' or 'head', gives {label: {mode:
    set of case names}}, None for a label that runs no Go test binary, and raises ValueError where it cannot list
    them. A list that is unread or empty fails the split: it is never proven on nothing."""
    named = defaultdict(set)
    for target, source in moves.items():
        named[source].add(target)
    found, pending = Splits(), {}
    for owner in sorted({family(source) for source, targets in named.items() if len(targets) > 1}):
        where = f'{ledger}: the split of {owner}'
        members = {label for label in base_tests if family(label) == owner}
        sources = sorted(source for source in named if family(source) == owner)
        rows = {target for source in sources for target in named[source]}
        problems = []
        for source in sources:
            which = f'{where}: {source}, the from of {joined(sorted(named[source]))},'
            if source not in members:
                problems.append(f'{which} is no test at the change base')
            elif source in head_tests:
                problems.append(f"{which} still runs at the head; each member that a split's rows name must be gone")
        problems.extend(f'{where}: {target} names a member as moved from and is no test at the head'
                        for target in sorted(rows - set(head_tests)))
        if problems:
            found.problems.extend(problems)
            continue
        claimed = {family(target) for target, source in moves.items() if family(source) != owner}
        kept = members & set(head_tests)
        new = {label for label in set(head_tests) - set(base_tests) - rows - kept if family(label) not in claimed}
        pending[owner] = where, members, rows | kept, new
    if not pending:
        return found
    try:
        before = cases('base', set().union(*(members for _, members, _, _ in pending.values())))
        after = cases('head', set().union(*(targets | new for _, _, targets, new in pending.values())))
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        found.problems.extend(f'{where} is UNKNOWN, so it is refused: {error}' for where, *_ in pending.values())
        return found
    for where, members, targets, new in pending.values():
        problems, holders = split_cases(where, members, targets, new, before, after)
        if problems:
            found.problems.extend(problems)
        else:
            found.members.update(members)
            found.targets.update(holders)
    return found


def split_cases(where, members, targets, new, before, after):
    """The problems of one split's case lists, and the targets that run the family's cases at the head."""
    unread = []
    for side, labels, lists in (('the change base', members, before), ('the head', targets, after)):
        for label in sorted(labels):
            listed = lists.get(label)
            empty = [mode for mode in MODES if listed is not None and not listed.get(mode)]
            if listed is None:
                unread.append(f'{label} at {side} runs no Go test binary whose cases the census reads')
            elif empty:
                unread.append(f'{label} at {side} lists no case in {joined(empty)}')
    if unread:
        return [f'{where} is UNKNOWN, so it is refused: {"; ".join(unread)}'], set()
    ran = {mode: set().union(*(before[label][mode] for label in members)) for mode in MODES}
    holders = targets | {label for label in new if after.get(label) and any(
        after[label].get(mode, set()) & ran[mode] for mode in MODES)}
    findings = defaultdict(list)
    for mode in MODES:
        runs = defaultdict(list)
        for label in sorted(holders):
            for name in after[label].get(mode, ()):
                runs[name].append(label)
        lost = ran[mode] - runs.keys()
        twice = {f'{name} in {joined(labels)}' for name, labels in runs.items() if len(labels) > 1}
        added = {f'{name} in {joined(labels)}' for name, labels in runs.items() if name not in ran[mode]}
        for kind, items in (('loses', lost), ('twice', twice), ('adds', added)):
            if items:
                findings[kind, counted(items)].append(mode)
    problems = []
    for (kind, (count, items)), modes in findings.items():
        if kind == 'loses':
            problems.append(f'{where} loses {count} in {joined(modes)}: {items}; a member ran each at the change '
                            'base, and no target of the split runs it at the head')
        elif kind == 'twice':
            problems.append(f'{where} runs {count} in more than one target in {joined(modes)}: {items}')
        else:
            problems.append(f'{where} adds {count} in {joined(modes)} that no member ran at the change base: {items}')
    return problems, holders if not problems else set()


def census(head_graph, base_graph, base):
    """cases() for check_splits from the Go case census of bazel/casecap: the head's from this tree, and the change
    base's from the files that base holds."""
    def cases(side, labels):
        if side == 'head':
            return go_cases(head_graph, Path('.'), labels)
        if base_graph is None:
            raise ValueError('no rule graph of the change base to read the family from')
        with tempfile.TemporaryDirectory() as scratch:
            return go_cases(base_graph, Path(scratch), labels, base or '')
    return cases


def go_cases(graph, root, labels, base=None):
    """{label: {mode: set of case names}} of the Go test cases each label runs, as the census of bazel/casecap
    reads them from its sources, the build tags, -test.run, -test.skip and shard it runs; None for a label that runs
    no Go test binary. With base, the commit of the change base, root first receives the labels' sources as that
    commit holds them. ValueError where it cannot list a label's cases."""
    from casecap.go_census import go_binaries, go_request
    from casecap.graph import compact, route
    from casecap.stale import go_census_request

    lists, go = {}, []
    for label in sorted(labels):
        try:
            chain = route(graph, label)
            if graph.rules[label].kind == 'go_test' or go_binaries(graph, chain):
                go.append((label, go_request(graph, label, chain, MODES[0])))
            else:
                lists[label] = None
        except (KeyError, ValueError) as error:
            raise ValueError(f'{label}: {error}') from error
    if not go:
        return lists
    census_main = str(CENSUS.resolve())
    if base is not None:
        if not base:
            raise ValueError('no change base commit to read the Go sources of the family from')
        files = sorted({file for _, request in go for file in (request or {}).get('Files', ()) if file})
        staged = subprocess.run(['bash', 'bazel/change-base.sh', '.', base, str(root), *files],
                                capture_output=True, text=True, check=False) if files else None
        if staged is not None and staged.returncode:
            raise ValueError(f'cannot read the Go sources at {base}: {staged.stderr.strip()}')
        root = root / 'files'
    requests = []
    for label, _ in go:
        request = go_census_request(graph, root, label)
        if request is None:
            raise ValueError(f'{label} runs a Go test binary whose cases the census cannot read: it runs no '
                             '//bazel/go:wrapper.sh, or a source of it is generated or absent')
        requests.extend({**request, 'Arch': mode} for mode in MODES)
    result = subprocess.run(['go', 'run', census_main], input=''.join(compact(request) + '\n' for request in requests),
                            env={**os.environ, 'GOWORK': 'off', 'GO111MODULE': 'off'}, cwd=root,
                            capture_output=True, text=True, check=False)
    if result.returncode:
        raise ValueError(f'the Go case census failed: {result.stderr.strip()}')
    answers = result.stdout.splitlines()
    if len(answers) != len(requests):
        raise ValueError(f'the Go case census answered {len(answers)} of {len(requests)} requests')
    for request, line in zip(requests, answers):
        answer = json.loads(line)
        if (not isinstance(answer, dict) or answer.get('Label') != request['Label']
                or not isinstance(answer.get('Names'), list)):
            raise ValueError(f'the Go case census answered {shown_answer(line)} for {request["Label"]}')
        lists.setdefault(request['Label'], {})[request['Arch']] = set(answer['Names'])
    return lists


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
