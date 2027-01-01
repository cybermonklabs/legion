import re
import subprocess
import sys
from collections import Counter, defaultdict
from pathlib import Path


def consume_move(moved, source, destination):
    previous = moved.get(source)
    if previous is None:
        moved[source] = destination
    return previous


def take_shard(taken, source, destination, shards, earlier_shards):
    """Why destination may not take one shard that source gives up, or None.

    shards and earlier_shards give the shard_count of each runnable test in the tree and at the change
    base, where 0 and 1 both mean one shard. Source runs at both and its count drops; destination is
    new, and takes one shard while the drop is above the number of earlier destinations that taken
    holds for source.
    """
    if source not in shards or source not in earlier_shards:
        return 'it is no runnable test both at the change base and in this tree'
    if destination in earlier_shards:
        return f'{destination} runs at the change base: only a new test takes a shard its source gives up'
    before, after = max(1, earlier_shards[source]), max(1, shards[source])
    given = before - after
    if given < 1:
        return f'its shard_count did not drop ({before} at the change base, {after} in this tree)'
    takers = taken.setdefault(source, [])
    if len(takers) >= given:
        return (f'it gave up {given} shard{"s" if given != 1 else ""}, which {", ".join(takers)} '
                f'take{"s" if len(takers) == 1 else ""}')
    takers.append(destination)
    return None


def split_parts(graph):
    """{name: each test <name>_shard_<n>}"""
    parts = defaultdict(set)
    for label in graph.tests():
        if match := re.fullmatch(r'(.+)_shard_[0-9]+', label):
            parts[match[1]].add(label)
    return parts


def split_suites(graph, earlier=None):
    """{name: its parts} of each test_suite <name> of exactly the tests <name>_shard_1 to <name>_shard_<n>.

    Where <name> was itself a test in earlier, the graph of the change base, it was the first part. Then
    the suite counts only if its other parts are exactly those that stood beside <name> there.
    """
    tests = set(earlier.tests()) if earlier is not None else set()
    before = split_parts(earlier) if earlier is not None else {}
    found = {}
    for name, parts in split_parts(graph).items():
        rule = graph.rules.get(name)
        if (rule is not None and rule.kind == 'test_suite' and set(graph.values(name, 'tags')) <= {'manual'}
                and len(parts) > 1 and parts == set(graph.dependencies[name])
                and parts == {f'{name}_shard_{number}' for number in range(1, len(parts) + 1)}
                and (name not in tests or parts - {f'{name}_shard_1'} == before.get(name))):
            found[name] = parts
    return found


def part_owners(graph):
    """{test <name>_shard_<n>: its owner}, which is <name>, where that is a test beside it or the suite of
    exactly its parts, or else the test itself."""
    tests, suites = set(graph.tests()), split_suites(graph)
    return {part: name if name in tests or name in suites else part
            for name, parts in split_parts(graph).items() for part in parts}


def moved_parts(graph, earlier):
    """A problem for each part that both sides run under another owner.

    The label of a part's rows and limits depends on its owner. So a part that gets another owner
    could raise a limit unseen.
    """
    owners, old_owners = part_owners(graph), part_owners(earlier)
    return [f'{part}: this part belongs to {old_owners[part]} at the change base and to {owners[part]} in this tree; '
            'a test that both of them run keeps its owner, so that each limit is compared'
            for part in sorted(owners.keys() & old_owners.keys()) if owners[part] != old_owners[part]]


def compared_tests(now, before, suites, old_suites):
    """{test of now: the test of before that its limits are held to}: itself where both sides run it.

    A suite that takes the name of the first part renames that part, and so does one that gives the
    name back: what only one side runs is held to <name> or <name>_shard_1 of the other.
    """
    found = {label: label for label in now.keys() & before.keys()}
    renames = {f'{name}_shard_1': name for name in suites} | {name: f'{name}_shard_1' for name in old_suites}
    found.update((label, old) for label, old in renames.items()
                 if label in now.keys() - before.keys() and old in before.keys() - now.keys())
    return found


def by_row(found, suites):
    """found, a value for each test, with the first part of each split suite under the suite's name: its row's label."""
    names = {f'{name}_shard_1': name for name in suites}
    return {names.get(label, label): value for label, value in found.items()}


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
                  and rows[source].budget == row.budget and notes.get(label) == f'moved from {source}'):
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
