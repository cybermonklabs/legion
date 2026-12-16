"""The comparison check, in a Job that jobs/launch.sh starts with --kind compare.

It runs the tool in zz-compare/ of the tools checkout ($RUNNER_TEMP/tools) against the checkout under
test (/work/src, JOB_HEAD merged with JOB_MERGE_WITH where that is set), one step after another;
the first step that does not answer as it must ends the run:

1. the install and Dispatch's contracts at the checkout under test;
2. the plan v157 ledger's bounded controls (zz-compare/preflight.ts), which must exit 0;
3. the exact e8f39140 and 3b38c073 reader-source references, fetched by SHA, and the raw-reading
   negative control, which must exit 1 with a real reading difference;
4. reader equivalence on the audit and generated texts, the known/current-reference cases and
   supplemental outlines, with positive non-growing whole-text read counts, which must exit 0;
5. the actual form/refusal census over every generated Enter, with copied-key output equality,
   which must exit 0; the same census over sets 1 and 2 runs in Jobs of its own (census.py), which
   can run at the same time as this one;
6. the tool's fixtures and classifier controls (zz-compare/fixtures.ts), which must exit 0;
7. the editor-oracle and native-edit controls (zz-compare/fixtures-oracle.ts), which must exit 0;
8. the classifier's controls of the readings the seed triage found missing
   (zz-compare/fixtures-classifier.ts), which must exit 0;
9. each negative control: a checkout of the control commit, its install, the tool's run on the
   control's texts with SHARDS=1, which must exit 1 (its observed exit is kept in run-job-exit
   beside its output), and the control's proof (lib/compare_proofs.py), which must find that
   exit, a failing gate with unnamed differing cases, and the failures the control is for;
10. the comparison of the checkout under test with SHARDS=JOB_SHARDS: over the whole generated set
    it must exit 0 (GATE: PASS); with JOB_TEXTS, over those texts alone, it must exit 3
    (GATE: PARTIAL with no failing case).

Each run's output is under /work/out/compare/<name>/ (head for step 10). lib/job.py says what else
the run writes and how it exits.
"""

import json
import shlex
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent / 'lib'))
import job as jobs  # noqa: E402

PROOFS = Path(__file__).resolve().parent / 'lib/compare_proofs.py'
TOOL = jobs.TOOLS / 'zz-compare'
# Each control: its name (also its proof's), the step names' stem, its commit, and its texts.
CONTROLS = [
    ('negative', 'control', '4dfd60d898e9d5ad1c4037985be1217127579091', '^(bullet/flat|bullet/empty-child-middle)$'),
    ('paths', 'control-paths', '10a030c2fe2187d7296169074bd14dbc889ad15a', '^[a-z]+/two-markers(-empty)?$'),
    ('blank', 'control-blank', '50d32843f4c13983c0836f815f4b9cf5de7b706f', '^[a-z]+/two-markers(-empty)?$'),
    ('r14', 'control-r14', '16fbb6d4e759aac7ab7208ad640914d0c5a5217a', '^[a-z]+/(two-markers-child|tester-two-markers-nested|blank-empty-child)$'),
    ('kept-task', 'control-kept-task', 'd464bd5699b536581dc8c89cd71acc308f0cc784',
     '^task/(empty-line-blank-box|empty-box-no-space(-unchecked|-nested|-quoted)?)$'),
    ('marker-padding', 'control-marker-padding', '634779c1727272e71e6ad8b5a02d2ace7c88df21',
     '^(numbered/dimensions/tab-after-nested-marker/newline-widens-indented-code|bullet/dimensions/tab-after-nested-marker/tab-sinks-indented-code)$'),
]


def run_job(root, out, shards, texts):
    """The shell text that runs zz-compare/run-job.sh on `root` into `out`."""
    prefix = ('TEXTS=' + shlex.quote(texts) + ' ' if texts else '') + 'SHARDS=' + str(shards)
    return prefix + ' bash ' + shlex.quote(str(TOOL / 'run-job.sh')) + ' ' + shlex.quote(str(root)) + ' ' + shlex.quote(str(out))


def body(job):
    src = jobs.SRC
    results = jobs.OUT / 'compare'
    results.mkdir(parents=True, exist_ok=True)
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    job.run('contracts', ['bun', 'run', 'build:contracts'], src / 'packages/dispatch')
    job.run('preflight', ['bun', TOOL / 'preflight.ts', src, TOOL / 'reviewer-contracts-v44.json'], src / 'packages/proof-editor')
    references = jobs.WORK / 'tmp/reader-references'
    references.mkdir(parents=True, exist_ok=True)
    for name, commit in [
        ('sequential', 'e8f39140b364326075a801a3c4406358cf9fbea8'),
        ('current', '3b38c0733bad81450ac7569ea781d99db5e4c17a'),
    ]:
        (references / (name + '.ts')).write_bytes(job.file_at(
            'fetch-reader-' + name, commit,
            'packages/dispatch/web/src/features/conversation/textarea-list-source.ts',
        ))
    reader = [
        'bun', TOOL / 'reader-equivalence.ts', '--root', src,
        '--reference-sequential', references / 'sequential.ts',
        '--reference-current', references / 'current.ts',
    ]
    control = results / 'reader-control.json'
    job.run('reader-equivalence-control', [*reader, '--out', control, '--control', 'raw'], src / 'packages/proof-editor', ok=(1,))
    difference = json.loads(control.read_text()).get('firstDifference')
    if not isinstance(difference, dict) or not {'expected', 'actual'} <= difference.keys() or difference['expected'] == difference['actual']:
        raise jobs.Failure('the raw-reading control did not report a real reading difference')
    # Each moved pin must differ from the reading before line 12, so the pins are no copy of it.
    line12 = results / 'reader-line12-control.json'
    job.run('reader-equivalence-line12-control', [*reader, '--out', line12, '--control', 'line12'], src / 'packages/proof-editor', ok=(1,))
    pinned = json.loads(line12.read_text()).get('line12', {}).get('pinned')
    if not isinstance(pinned, int) or pinned == 0:
        raise jobs.Failure('the line-12 control read no pinned text')
    job.run('reader-equivalence', [*reader, '--out', results / 'reader-equivalence.json'], src / 'packages/proof-editor')
    job.run('reader-steps', ['bun', TOOL / 'reader-steps.ts', src, results / 'reader-steps.json'], src / 'packages/proof-editor')
    job.run('fixtures', ['bun', TOOL / 'fixtures.ts', src], src / 'packages/proof-editor')
    job.run('fixtures-oracle', ['bun', TOOL / 'fixtures-oracle.ts', src], src / 'packages/proof-editor')
    job.run('fixtures-classifier', ['bun', TOOL / 'fixtures-classifier.ts', src], src / 'packages/proof-editor')
    controls = {}
    job.state.setdefault('verdicts', {})['controls'] = controls
    for name, stem, commit, texts in CONTROLS:
        checkout = jobs.WORK / 'tmp/checkouts' / name
        job.checkout('checkout-' + stem, commit, checkout)
        job.run('install-' + stem, ['bun', 'install', '--frozen-lockfile'], checkout)
        out = results / name
        job.run(stem + '-expected-failure', ['bash', '-c', run_job(checkout, out, 1, texts)
                                             + '; status=$?; echo "$status" > ' + shlex.quote(str(out / 'run-job-exit'))
                                             + '; echo "run-job.sh exited $status"; test "$status" -eq 1'], src)
        job.run(stem + '-proof', ['python3', PROOFS, name, out], src)
        controls[name] = 'failed as it must'
        job.persist()
    texts = job.inputs['texts']
    job.state['verdicts']['comparison'] = 'texts ' + texts if texts else 'whole set'
    job.run('compare', ['bash', '-c', run_job(src, results / 'head', job.inputs['shards'], texts)], src, ok=(3,) if texts else (0,))


if __name__ == '__main__':
    jobs.main('compare', body)
