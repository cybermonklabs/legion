"""The web check, in a Job that jobs/launch.sh starts with --kind web.

At the checkout under test (/work/src, JOB_HEAD merged with JOB_MERGE_WITH where that is set), one
step after another, each of which must exit 0, and the first that does not ends the run: the
install and Dispatch's contracts; Dispatch's lint, harness metadata tests and typecheck; the
textarea list helper's unit files and the agent-view files, one file per step; the browser-rows
driver's own tests; Dispatch's web build; the Proof editor's typecheck, list files, copies check
and parser performance-parity smoke with its self-comparison control; pmdoc's writer tests and
fixture check; and pmdoc's writer comparison against a checkout of JOB_BASE.
lib/job.py says what the run writes and how it exits; this script also copies the
contracts and web builds to /work/out/web/.
"""

import json
import shutil
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent / 'lib'))
import job as jobs  # noqa: E402

HELPER_FILES = [
    'textarea-list-tab', 'textarea-list-tab-selection', 'textarea-list-tab-selection-ends', 'textarea-list-tab-structure',
    'textarea-list-tab-lift', 'textarea-list-typing', 'textarea-list-readback', 'list-item-writers', 'textarea-list-newline',
    'textarea-list-newline-empty', 'textarea-list-newline-sublist', 'textarea-list-newline-flow', 'textarea-list-newline-markers',
    'textarea-list-newline-marks', 'textarea-list-newline-blanks', 'textarea-list-newline-units', 'textarea-list-newline-kept-task',
]
AGENT_VIEW_FILES = [
    'AgentConversationPage.test.tsx', 'AgentConversationPage.boundary.test.tsx', 'AgentThread.boundary.test.tsx',
    'AgentThread.refs.test.tsx', 'MountedLiveViews.test.tsx',
]
PROOF_FILES = ['task-enter.test.ts', 'list-tab.test.ts', 'list-tab-exit.test.ts', 'empty-list-paragraph.test.ts']
WRITER_TESTS = '^(TestTheProofWriterKeepsEveryListItemWhereTheTreeHasIt|TestRenderMatchesMilkdownForFixtures|TestBrowserListSpacingRefusesWhatItCannotRead)$'


def body(job):
    src = jobs.SRC
    dispatch = src / 'packages/dispatch'
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    job.run('contracts', ['bun', 'run', 'build:contracts'], dispatch)
    job.run('lint', ['bun', 'run', 'lint'], dispatch)
    job.run('harness-metadata', ['bun', 'run', 'test:harness', 'e2e/__tests__/zero-wait-probes.test.ts', 'e2e/__tests__/row-map.test.ts'], dispatch)
    job.run('typecheck', ['bun', 'run', 'typecheck'], dispatch)
    for name in HELPER_FILES:
        job.run('helper-' + name, ['bun', 'run', 'test:web', 'web/src/features/conversation/' + name + '.test.ts'], dispatch)
    for name in AGENT_VIEW_FILES:
        job.run('agent-view-' + name, ['bun', 'run', 'test:web', 'web/src/features/agent-view/' + name], dispatch)
    job.run('rows-driver-tests', ['bun', 'test', 'scripts/e2e/lib/dispatch-browser-rows-job.test.ts', 'scripts/e2e/lib/start-settings.test.ts'], src)
    job.run('web-build', ['bun', 'run', 'build:web'], dispatch)
    proof = src / 'packages/proof-editor'
    job.run('proof-typecheck', ['bun', 'run', 'typecheck'], proof)
    for name in PROOF_FILES:
        job.run('proof-' + name, ['bun', 'test', 'tests/' + name], proof)
    job.run('proof-copies', ['bun', 'run', 'check:copies'], proof)
    oracle = jobs.WORK / 'tmp/parity-reference'
    parity_args = ['bun', 'run', 'parity-fuzz', '--phase', 'patches', '--documents', '0',
                   '--deep', '0', '--lazy', '0', '--oracle']
    job.run('proof-parser-parity', [*parity_args, str(oracle)], proof)
    control = jobs.WORK / 'tmp/parity-self-control'
    shutil.copytree(oracle, control, symlinks=True)
    job.run('proof-parity-control-source', ['bun', '-e', '''
const fs = require("node:fs");
const {dirname, join, sep} = require("node:path");
const root = fs.realpathSync(CONTROL) + sep;
const reference = dirname(Bun.resolveSync("micromark", CONTROL));
const remark = dirname(Bun.resolveSync("remark-parse", PACKAGE));
const mdast = dirname(Bun.resolveSync("mdast-util-from-markdown", remark));
const optimized = dirname(Bun.resolveSync("micromark", mdast));
for (const file of ["lib/initialize/document.js", "dev/lib/initialize/document.js"]) {
  const target = fs.realpathSync(join(reference, file));
  if (!target.startsWith(root)) throw new Error("control source is outside its private copy");
  const temporary = target + ".self-control";
  fs.writeFileSync(temporary, fs.readFileSync(join(optimized, file)));
  fs.renameSync(temporary, target);
}
'''.replace('CONTROL', json.dumps(str(control))).replace('PACKAGE', json.dumps(str(proof)))], proof)
    job.run('proof-parity-self-control', ['python3', '-c', '''
import subprocess, sys
result = subprocess.run(ARGS, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
sys.stdout.write(result.stdout)
assert result.returncode not in (0, 124), result.returncode
assert "micromark in the oracle carries its optimization patch" in result.stdout
print("NEGATIVE_CONTROL: optimized reference rejected before comparison")
'''.replace('ARGS', repr([*parity_args, str(control)]))], proof)
    pmdoc = src / 'packages/envoy/internal/dispatch/pmdoc'
    job.run('writer-rows', ['go', 'test', '-count=1', '-run', WRITER_TESTS, '.'], pmdoc)
    job.run('fixture-check', ['bun', 'run', 'gen.ts', '--check'], pmdoc / 'gen')
    base = jobs.WORK / 'tmp/checkouts/base'
    job.checkout('checkout-base', job.inputs['base'], base)
    job.run('install-base', ['bun', 'install', '--frozen-lockfile'], base)
    job.run('compare-writers', ['bun', 'run', 'gen/compare-writers.ts', '--base', base, '--head', src], pmdoc)


def collect(job):
    for built, name in [('packages/contracts/dist', 'contracts-dist'), ('packages/dispatch/web/dist', 'web-dist')]:
        if (jobs.SRC / built).is_dir():
            shutil.copytree(jobs.SRC / built, jobs.OUT / 'web' / name)


if __name__ == '__main__':
    jobs.main('web', body, collect)
