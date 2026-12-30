"""ce-controls.py c|e|d-cut-off|d-process-held|d-loss PRODUCT_SHA DRIVER_SHA WORKFLOW --patches DIR [--proof FILE|@PATH]... --prepare-only|--start

One commit for each negative control: the product with the driver's host-records files, less one rule of the product.
DRIVER_SHA is the commit that driver.sh qualified for this product. WORKFLOW is a wf.yaml that sched.sh rendered.
--proof names the product's proof patches in their order; @PATH reads one from the product's own commit.
--prepare-only writes ce-controls/<part>-<product>-<driver>/ and pushes nothing. --start pushes exactly what was prepared.
Exit 2: a control could not be made. That is no result of any control.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess

W = '/legion/workspaces/cybermonklabs/legion/infra-8612'
T = Path('/legion/scratch/tmp/tester/later')
RUNS = Path('/legion/scratch/tmp/infra8612.qSP3vY/dueproofs.qNx4q0/runs')
CENSUS = Path('/legion/scratch/tmp/infra8612.qSP3vY/parts/c-driver-proof-notes.md')
BASE = 'a42a01bc43a6fd2a63a8c226335e6c8e3605a841'
PINNED, NEWER = '2.1.311', '2.1.358'
TRAILERS = '\n\nLegion-Role: tester\nOmp-Session: 01a2bbc0-4be7-7b53-8a6f-e776d3cfb65d'

LISTS = {
    'c': (RUNS / 'c-controls-pi.runs', RUNS / 'closed-controls-pi.runs', RUNS / 'c-next.runs', CENSUS),
    'e': (RUNS / 'e-controls.runs',),
    'd-cut-off': (),
    'd-process-held': (),
    'd-loss': (),
}
POSITIVES = {
    'c': ('c-file-plain.txt', 'c-file-held.txt', 'c-sql-plain.txt', 'c-sql-held.txt'),
    'e': tuple(f'e-{version}-{kind}.txt' for version in (PINNED, NEWER) for kind in ('plain', 'held')),
    'd-cut-off': ('d-plain.txt',),
    'd-process-held': ('d-held.txt',),
    'd-loss': ('d-plain.txt',),
}
PROOFS = {'c': ['@scripts/e2e/controls/host-records/pi.patch']}
# Where each Pi control runs. ce-controls.md has the reasons.
FILE, SQL, BOTH = ('file',), ('sql',), ('file', 'sql')
STORES = {
    'pi-cut-command-no-mark': BOTH,
    'pi-no-result-kept': BOTH,
    'pi-notice-at-each-try': BOTH,
    'pi-notice-for-an-outage': BOTH,
    'pi-kill-rows-not-read': BOTH,
    'pi-kill-answer-first': BOTH,
    'pi-retry-killed-takes-the-first-line': BOTH,
    'pi-record-before-notice': FILE,
    'pi-sign-in-untold': FILE,
    'pi-line-cuts-the-turn': FILE,
    'pi-line-starts-a-turn': FILE,
    'pi-line-said-twice': FILE,
    'pi-records-told-twice': FILE,
    'pi-left-follows-come-back': FILE,
    'pi-hidden-retry-untold': FILE,
    'pi-repeat-line-never': FILE,
    'pi-cannot-tell-nothing-remembered': FILE,
    'pi-gap-not-told': FILE,
    'pi-loss-not-said': FILE,
    'new-cut-command-said-to-have-run': FILE,
    'new-late-stop-unanswered': FILE,
    'new-oldest-record-forgotten': FILE,
    'pi-stall-nothing-remembered': SQL,
    'pi-answers-before-the-save': SQL,
    'pi-killed-answers-before-the-save': SQL,
    'pi-no-note-of-the-hand-over': SQL,
    'pi-repeat-line-always': SQL,
}
# The listed wording also fits a failure of the base release, which the mutation does not touch.
NARROWED = {'pi-gap-not-told': r'the notice of missing mail \(head'}
# These controls bring the run without the mutation, because no list of the tester has it.
COMPANIONS = {'pi-sign-in-untold'}
# The texts that the code-mode cases have for a message that left its hook, but only from the two functions that look
# while the hook stands still. After the hook's end the same texts come from another function, and do not count.
HELD = (r'(The plugin [^\n]*(its hook had|from its hook while the hook still ran)|The message was given while the process of the hook that took it still ran)'
        r'[\s\S]*\n\s+at (async )?(requireHeldAlone|stopAtTheTake)\b')
# The cut-off case loses the message that waited, once for each starter. The plugin took it out of its inbox (its file is in `queued`),
# and never called `codex queue` for it: no attempt in `sent`, no process. A message that Codex lost has an attempt, also when the look
# for processes missed a short one. The starter's own attempt and run show that both counts work. A starter that was refused, or that
# failed in another way, does not fit.
LOST_AT_THE_CUT = '^AggregateError: ' + ' ## '.join(
    f'{starter} starter failed: DeadlineError: Timed out waiting for a later model request to carry the still-queued interrupted message '
    rf'HOST-RECORDS-cut-off-waits-{waits}-[0-9a-f-]{{36}} \([^#]*; '
    r'\{"inPlugin":false,"queuedFile":true,"queueAttempts":0,"queueRuns":0,"inQueue":false,"lines":0,'
    r'"starter":\{"queueAttempts":[1-9][0-9]*,"queueRuns":[1-9][0-9]*\}\}'
    for starter, waits in (('agent', 'person'), ('person', 'agent'))) + r'(\n|$)'
# label, host, Claude Code, environment, schedule, mutation, red. A proof patch comes first, as in the lists.
OWN = {
    'c': [(f'pi-start-limit-{kind}-{store}', 'pi', '', f'HOST_RECORDS_PI_STORAGE={store}', f'handled/command-delay-{kind}',
           'command-start-limit', f'{kind}-long: the command ran the wrong number of times')
          for kind, store in (('restart', 'file'), ('store', 'sql'))],
    'e': [(f'claude-start-limit-{kind}', 'claude', PINNED, '', f'handled/command-delay-{kind}',
           'command-start-limit', f'{kind}-long: the command ran the wrong number of times')
          for kind in ('restart', 'store')]
         + [(label, 'claude', version, '', 'handled/cut-off-turn', 'cut-off-row-counts-as-standing', 'whose turn was cut off early')
            for label, version in (('claude-cut-off-row-standing', PINNED), ('cc358-cut-off-row-standing', NEWER))]
         + [(label, 'claude', version, '', 'expiry/unread-losses', 'loss-not-said', 'the first loss to be told')
            for label, version in (('claude-loss-not-said', PINNED), ('cc358-loss-not-said', NEWER))],
    'd-loss': [('codex-loss-not-said', 'codex', '', '', 'expiry/unread-losses', 'loss-not-said', 'the first loss to be told')],
    'd-cut-off': [('codex-cut-off-mail-not-queued', 'codex', '', '', 'handled/cut-off-turn', 'cut-off-mail-not-queued', LOST_AT_THE_CUT)],
    'd-process-held': [(f'codex-process-ended-{name}', 'codex', '', extra, f'handled/code-mode-{name}',
                        'codex-host-records-proof+hook-process-ended', HELD)
                       for name, extra in (('first-output', 'HOST_RECORDS_CODE_MODE=1'), ('turn-end', 'HOST_RECORDS_CODE_MODE=1'),
                                           ('escape', 'HOST_RECORDS_CODE_MODE=1 HOST_RECORDS_CODE_MODE_INTERRUPT=0'))],
}
OWN["d-process-held"] += runpy.run_path(
    str(Path(__file__).with_name("code-mode-controls-extra.py"))
)["CONTROL_ENTRIES"]
ELSEWHERE = {
    'c': {
        'old-host-fence': 'HOST_RECORDS_OLD_HOST_RECLAIMS=1 on outage/old-host-fence; the proof is the fixture with two containers',
        'fork': 'the Pi fork fixture brings its own control',
    },
    'e': {'receipt-periodic-save': 'final-receipts.sh for claude sql with --negative-control'},
    'd-cut-off': {'the 29 other Codex controls': 'd-launch-controls.py'},
    'd-process-held': {'the 29 other Codex controls': 'd-launch-controls.py'},
    'd-loss': {'the 29 other Codex controls': 'd-launch-controls.py'},
}
CUT_OFF_FIXTURE = 'scripts/e2e/lib/host-records-codex-cut-off.ts'
HOOK_FIXTURE = 'scripts/e2e/lib/host-records-codex-dropped-hook.ts'
STACK = 'scripts/e2e/lib/host-records-stack.sh'

ENV = {name: value for name, value in os.environ.items() if name not in ('GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE')}


def refuse(*problems):
    print(*(f'REFUSED {problem}' for problem in problems), sep='\n')
    raise SystemExit(2)


def git(*args, stdin=None, check=True, **env):
    done = subprocess.run(['git', '-C', W, *args], text=True, input=stdin, capture_output=True, env={**ENV, **env})
    if check and done.returncode != 0:
        refuse(f'git {" ".join(args[:3])}: {done.stderr.strip()}')
    return done


def word(*args, **more):
    return git(*args, **more).stdout.strip()


def sha256(text):
    return hashlib.sha256(text.encode()).hexdigest()


def lines_of(source):
    text = source.read_text()
    if source == CENSUS:
        return re.findall(r"^(?:echo ')?((?:pi|new)-[a-z-]+\|pi\|[^'\n]+)", text, re.M)
    return [line for line in text.splitlines() if line and not line.startswith('#')]


def listed(part):
    """The negative pairings of the part's lists, each once, with every list and every wording of its red."""
    found = {}
    for source in LISTS[part]:
        for line in lines_of(source):
            label, host, case, schedule, base, combination, red = line.split('|', 6)
            if combination == '-':
                continue
            *proof, mutation = combination.split('+')
            if not all(each.endswith('-proof') for each in proof):
                refuse(f'{source.name}: {label} has more than one mutation: {combination}')
            row = found.setdefault((host, f'{case}/{schedule}', base, mutation), {
                'label': label, 'host': host.split('@')[0], 'version': host.partition('@')[2], 'extra': '', 'case': f'{case}/{schedule}',
                'base': (base if re.fullmatch(r'[0-9a-f]{40}', base) else BASE) if base != '0' else '',
                'mutation': mutation, 'proof': False, 'listed': {}})
            if row['label'] != label:
                refuse(f'{source.name}: {label} and {row["label"]} are the same pairing')
            row['proof'] |= bool(proof)
            row['listed'][source.name] = f'{combination}|{red}'
    for row in found.values():
        reds = dict.fromkeys(each.split('|', 1)[1] for each in row['listed'].values())
        row['expected'] = NARROWED.get(row['label'], '|'.join(reds))
    return list(found.values())


def selected(part):
    rows = listed(part)
    if part == 'c':
        labels = [row['label'] for row in rows]
        if sorted(labels) != sorted(STORES):
            refuse(f'the lists and STORES do not name the same controls: {sorted(set(labels) ^ set(STORES))}')
        rows = [{**row, 'label': f'{row["label"]}-{store}', 'extra': f'HOST_RECORDS_PI_STORAGE={store}', 'companion': row['label'] in COMPANIONS}
                for row in rows for store in STORES[row['label']]]
    for label, host, version, extra, case, combination, red in OWN[part]:
        *proof, mutation = combination.split('+')
        rows.append({'label': label, 'host': host, 'version': version, 'extra': extra, 'case': case, 'base': '',
                     'mutation': mutation, 'proof': bool(proof), 'listed': {}, 'expected': red})
    for row in rows:
        if row['host'] == 'claude':
            row['version'] = row['version'] or PINNED
        re.compile(row['expected'])
    return rows


def with_positives(part, rows):
    """Gives each control the run that must be green without the mutation, and that run's listener."""
    lists = {}
    for name in POSITIVES[part]:
        for line in (T / name).read_text().splitlines():
            label, host, base, version, extra, cases, bridge = line.split('|')
            for case in cases.split():
                lists['-held.' in name, host, base, version, extra, case] = (f'{name}:{label}', bridge)
    companions, missing = [], []
    for row in rows:
        brings = row.pop('companion', False)
        found = lists.get((row['proof'], row['host'], row['base'], row['version'], row['extra'], row['case']))
        if found is None and brings and not row['proof']:
            found = (f'positive-{row["label"]}', '')
            companions.append({**row, 'label': found[0], 'mutation': '', 'listed': {}, 'expected': '', 'positive': '', 'bridge': ''})
        if found is None:
            missing.append(f'{row["label"]}: no {"held" if row["proof"] else "plain"} list runs {row["case"]} there without the mutation')
        else:
            row['positive'], row['bridge'] = found
    if missing:
        refuse(*missing)
    return rows + companions


def kept_patches(product, proofs, directory, rows, out):
    """Copies each patch that is used, so that the manifest's digests name bytes that stay."""
    sources = {f'proof-{number}': proof for number, proof in enumerate(proofs, 1)}
    if any(row['proof'] for row in rows) and not proofs:
        refuse(f'{", ".join(row["label"] for row in rows if row["proof"])}: name the product\'s proof patches with --proof')
    sources.update({row['mutation']: str(directory / f'{row["mutation"]}.patch') for row in rows if row['mutation']})
    kept, missing = {}, []
    for name, source in sources.items():
        if source.startswith('@'):
            data = git('show', f'{product}:{source[1:]}', check=False).stdout
        else:
            data = Path(source).read_text() if Path(source).is_file() else ''
        if not data:
            missing.append(f'no patch {name}: {source}')
            continue
        (out / 'patches' / f'{name}.patch').write_text(data)
        kept[name] = {'source': source, 'sha256': sha256(data)}
    if missing:
        refuse(*missing)
    return kept, [name for name in kept if name.startswith('proof-')]


def driven(product, driver, dates, index):
    """The product with the driver's host-records files, as sched.sh makes it for the runs without a mutation."""
    chosen = re.compile('(^|/)host-records[^/]*(/|$)')
    git('read-tree', product, **index)
    gone = [f'0 {"0" * 40}\t{file}' for file in word('ls-files', '--', 'scripts/e2e', **index).splitlines() if chosen.search(file)]
    taken = []
    for line in word('ls-tree', '-r', driver, '--', 'scripts/e2e').splitlines():
        (mode, _, blob), file = line.split('\t')[0].split(), line.split('\t')[1]
        if chosen.search(file):
            taken.append(f'{mode} {blob}\t{file}')
    git('update-index', '--index-info', stdin='\n'.join(gone + taken) + '\n', **index)
    stack = git('show', f':{STACK}', **index).stdout
    old = '    ln -s "../../../skills/$name" "$skill"\n'
    new = '    [ ! -L "$source/packages/claude-envoy/skills/$name" ] || ln -s "../../../skills/$name" "$skill"\n'
    if new not in stack:
        if stack.count(old) != 1:
            refuse(f'{STACK} links the skills in another way than sched.sh knows')
        stack = stack.replace(old, new)
    git('update-index', '--cacheinfo', f'100755,{word("hash-object", "-w", "--stdin", stdin=stack)},{STACK}', **index)
    tree = word('write-tree', **index)
    return tree, word('commit-tree', tree, '-p', product, '-m', f'scratch: the driver of {driver[:8]} on {product[:8]}{TRAILERS}', **dates)


def composed(base, tree, rows, proofs, dates, start, index, out):
    """Makes the commit of each composition from the driven product. Every patch has to apply in its order."""
    made, unfitted = {(): {'commit': base, 'tree': tree}}, []

    def compose(names, label):
        if names in made:
            return made[names]
        shutil.copyfile(start, index['GIT_INDEX_FILE'])
        for name in names:
            applied = git('apply', '--cached', str(out / 'patches' / f'{name}.patch'), check=False, **index)
            if applied.returncode != 0:
                unfitted.append(f'{label}: {name} does not apply: {applied.stderr.strip().splitlines()[0]}')
                return {}
        tree = word('write-tree', **index)
        commit = word('commit-tree', tree, '-p', base, '-m', f'scratch: the driven product with {", ".join(names)}{TRAILERS}', **dates)
        diff = git('diff', base, commit).stdout
        files = word('diff', '--name-only', base, commit).splitlines()
        if not files or not all(file.startswith('packages/') for file in files):
            refuse(f'{label}: {names} does not change the product alone: {files}')
        (out / 'diffs' / f'{"+".join(names)}.diff').write_text(diff)
        made[names] = {'commit': commit, 'tree': tree, 'patches': list(names), 'files': files, 'diffSha256': sha256(diff)}
        return made[names]

    for row in rows:
        before = tuple(proofs) if row['proof'] else ()
        row['positiveTree'] = compose(before, row['label']).get('tree')
        row.update(compose((*before, row['mutation']) if row['mutation'] else before, row['label']))
    if unfitted:
        refuse(*unfitted)


def workflow_of(template, part, driver, branch, rows):
    text = template.read_text()
    branches = re.findall(r"^      - '(scratch/INFRA-8612-tester-[^']+)'$", text, re.M)
    if len(branches) != 1 or '\n  mutants:' in text or 'if: matrix.bridge !=' not in text:
        refuse(f'{template} is no wf.yaml of sched.sh')
    earlier = set(re.findall(r"ref: '([0-9a-f]{40})'", text))
    text = text.replace(branches[0], branch)
    text = re.sub(r'^run-name: .*$', f"run-name: 'Negative controls of INFRA-8612, {part}, driver {driver[:8]}'", text, count=1, flags=re.M)
    begin = text.index('        include:\n') + len('        include:\n')
    end = text.index('    env:\n      BASE:', begin)
    fields = ('label', 'commit', 'host', 'base', 'version', 'extra', 'case', 'bridge')
    include = ''.join("          - { name: '%s', ref: '%s', host: %s, base: '%s', version: '%s', extra: '%s', cases: '%s', bridge: '%s' }\n" %
                      tuple(row[field] for field in fields) for row in rows)
    if any(commit in text[:begin] + text[end:] for commit in earlier):
        refuse(f'{template} names its own commit outside the matrix')
    return text[:begin] + include + text[end:]


def requires_readable_fixtures(part, driver):
    """Refuses a driver whose verdicts could not show that the control's red is the intended one."""
    if part == 'd-cut-off' and git('show', f'{driver}:{CUT_OFF_FIXTURE}').stdout != (T / Path(CUT_OFF_FIXTURE).name).read_text():
        refuse(f'{CUT_OFF_FIXTURE}: the driver has another version than {T}, so its reason could not show what this control expects')
    if part == 'd-process-held':
        for file in (HOOK_FIXTURE, 'scripts/e2e/lib/host-records-codex-code-mode-cases.ts'):
            if git('show', f'{driver}:{file}').stdout != (T / Path(file).name).read_text():
                refuse(f'{file}: the driver has another version than {T}, so its reason could not show what this control expects')
        stop = re.search(r'\nexport async function stopAtTheTake\(.*?\n}\n', git('show', f'{driver}:{HOOK_FIXTURE}').stdout, re.S)
        before, looks, _ = stop[0].partition('requireGivenByTheHookAlone(') if stop else ('', '', '')
        if not looks or not all(each in before for each in ('hook-stands-still-in-its-take', 'state === "T"', 'finished === undefined')):
            refuse(f'{HOOK_FIXTURE}: stopAtTheTake looks at the message before it requires a stopped hook with no finished note, so a red could not show that')


def prepare(args, out):
    for commit in (args.product, args.driver):
        if not re.fullmatch('[0-9a-f]{40}', commit) or word('rev-parse', '--verify', f'{commit}^{{commit}}') != commit:
            refuse(f'{commit} is no full commit')
    other = word('diff', '--name-only', args.product, args.driver, '--', 'packages').splitlines()
    if other:
        refuse(f'the driver was qualified on another product: {len(other)} files of packages differ, {other[:3]}')
    requires_readable_fixtures(args.part, args.driver)
    rows = with_positives(args.part, selected(args.part))
    for name in ('patches', 'diffs'):
        shutil.rmtree(out / name, ignore_errors=True)
        (out / name).mkdir(parents=True)
    kept, proofs = kept_patches(args.product, args.proof or PROOFS.get(args.part, []), args.patches, rows, out)
    when = word('show', '-s', '--format=%cI', args.driver)
    dates = {'GIT_AUTHOR_DATE': when, 'GIT_COMMITTER_DATE': when}
    start, index = out / 'index.driven', {'GIT_INDEX_FILE': str(out / 'index')}
    pair = f'{args.product[:8]}-{args.driver[:8]}'
    branch = f'scratch/INFRA-8612-tester-{args.part}-controls-{pair}'
    try:
        tree, base = driven(args.product, args.driver, dates, index)
        shutil.copyfile(index['GIT_INDEX_FILE'], start)
        composed(base, tree, rows, proofs, dates, start, index, out)
        for row in rows:
            row['branch'] = f'scratch/INFRA-8612-tester-{args.part}-control-{pair}-{row["label"]}' if row['mutation'] else ''
        workflow = workflow_of(args.template, args.part, args.driver, branch, rows)
        (out / 'workflow.yaml').write_text(workflow)
        shutil.copyfile(start, index['GIT_INDEX_FILE'])
        blob = word('hash-object', '-w', '--stdin', stdin=workflow)
        git('update-index', '--add', '--cacheinfo', f'100644,{blob},.github/workflows/tester-schedules.yaml', **index)
        started = word('commit-tree', word('write-tree', **index), '-p', base, '-m', f'scratch: the negative controls, {args.part}{TRAILERS}', **dates)
    finally:
        for file in (start, out / 'index'):
            file.unlink(missing_ok=True)
    fields = ('label', 'host', 'base', 'version', 'extra', 'case', 'bridge')
    (out / 'matrix.txt').write_text(''.join('|'.join(row[field] for field in fields) + '\n' for row in rows))
    return {
        'part': args.part, 'product': args.product, 'driver': args.driver, 'driven': base, 'drivenTree': tree,
        'lists': {source.name: sha256('\n'.join(lines_of(source))) for source in LISTS[args.part]},
        'template': {'source': str(args.template), 'sha256': sha256(args.template.read_text())},
        'patches': kept, 'workflow': started, 'branch': branch,
        'counts': 'A control counts only when its positive is green on the tree positiveTree, its own verdict is "fail", and `expected` finds its reason. '
                  'Everything else is unqualified: "refused", no verdict, another reason. "pass" means that the schedule did not see the fault.',
        'controls': rows, 'elsewhere': ELSEWHERE[args.part],
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('part', choices=LISTS)
    parser.add_argument('product')
    parser.add_argument('driver')
    parser.add_argument('template', type=Path)
    parser.add_argument('--patches', type=Path, required=True)
    parser.add_argument('--proof', action='append')
    parser.add_argument('--base', help='Exact killed base for E controls; never inferred from old lists')
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument('--prepare-only', action='store_true')
    mode.add_argument('--start', action='store_true')
    args = parser.parse_args()
    if args.part == 'e':
        if not args.base or not re.fullmatch(r'[0-9a-f]{40}', args.base):
            refuse('E controls require --base with the final D commit')
        global BASE
        BASE = args.base
    elif args.base:
        refuse('--base is only for E; C and D keep their existing list bindings')
    out = T / 'ce-controls' / f'{args.part}-{args.product[:8]}-{args.driver[:8]}'
    prepared, launched = out / 'prepared.json', out / 'launched.json'
    if launched.exists():
        refuse(f'{launched} exists: these controls were started')
    if args.start and not prepared.exists():
        refuse(f'nothing is prepared in {out}: use --prepare-only first')
    before = prepared.read_text() if args.start else None
    prepared.unlink(missing_ok=True)
    manifest = prepare(args, out)
    text = json.dumps(manifest, indent=2) + '\n'
    if args.start and text != before:
        refuse(f'an input changed since the preparation in {out}: prepare and read it again')
    prepared.write_text(text)
    controls = [row for row in manifest['controls'] if row['mutation']]
    print(f'prepared {len(controls)} controls and {len(manifest["controls"]) - len(controls)} positive runs in {out}, workflow {manifest["workflow"]}')
    if not args.start:
        return
    refs = [f'{row["commit"]}:refs/heads/{row["branch"]}' for row in controls] + [f'{manifest["workflow"]}:refs/heads/{manifest["branch"]}']
    if subprocess.run(['git', '-C', W, 'push', '--atomic', 'origin', *refs], env=ENV).returncode != 0:
        refuse('the push failed: nothing was started, and no launched.json was written')
    launched.write_text(text)
    print(f'started {manifest["branch"]}')


if __name__ == '__main__':
    main()
