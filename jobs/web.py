"""The web check, in a Job that jobs/launch.sh starts with --kind web.

At the checkout under test (/work/src, JOB_HEAD merged with JOB_MERGE_WITH where that is set), one
step after another, each of which must exit 0, and the first that does not ends the run: the
install and Dispatch's contracts; Dispatch's lint, harness metadata tests and typecheck; the
textarea list helper's unit files and the agent-view files, one file per step; the browser-rows
driver's own tests; Dispatch's web build; the Proof editor's list files and its copies check;
pmdoc's writer tests and fixture check; and pmdoc's writer comparison against a checkout of
JOB_BASE. lib/job.py says what the run writes and how it exits; this script also copies the
contracts and web builds to /work/out/web/.
"""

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
    'textarea-list-newline-intent',
    'textarea-list-source-reading',
]
AGENT_VIEW_FILES = [
    'AgentConversationPage.test.tsx', 'AgentConversationPage.boundary.test.tsx', 'AgentThread.boundary.test.tsx',
    'AgentThread.refs.test.tsx', 'MountedLiveViews.test.tsx',
]
PROOF_FILES = [
    'task-enter.test.ts', 'list-tab.test.ts', 'list-tab-exit.test.ts', 'empty-list-paragraph.test.ts',
    'emptied-task-before-a-block.test.ts', 'hard-break-before-html.test.ts', 'trailing-hard-break-run.test.ts',
    'typing-over-task-words.test.ts', 'span-escape.test.ts',
]
WRITER_CHANGE_FILES = {'emptied-task-before-a-block.test.ts', 'trailing-hard-break-run.test.ts'}
WRITER_TESTS = '^(TestTheProofWriterKeepsEveryListItemWhereTheTreeHasIt|TestRenderMatchesMilkdownForFixtures|TestBrowserListSpacingRefusesWhatItCannotRead)$'


def body(job):
    src = jobs.SRC
    dispatch = src / 'packages/dispatch'
    job.run('install-head', ['bun', 'install', '--frozen-lockfile'], src)
    job.run('contracts', ['bun', 'run', 'build:contracts'], dispatch)
    job.run('lint', ['bun', 'run', 'lint'], dispatch)
    job.run('harness-metadata', ['bun', 'run', 'test:harness', 'e2e/__tests__/zero-wait-probes.test.ts', 'e2e/__tests__/row-map.test.ts'], dispatch)
    shutil.copy2(Path(__file__).resolve().parent / 'browser-probes/container-boundaries.e2e.ts',
                 dispatch / 'e2e/container-boundaries.e2e.ts')
    job.run('typecheck', ['bun', 'run', 'typecheck'], dispatch)
    for name in HELPER_FILES:
        job.run('helper-' + name, ['bun', 'run', 'test:web', 'web/src/features/conversation/' + name + '.test.ts'], dispatch)
    for name in AGENT_VIEW_FILES:
        job.run('agent-view-' + name, ['bun', 'run', 'test:web', 'web/src/features/agent-view/' + name], dispatch)
    for name in ['conversation/MentionComposer.test.tsx', 'issue-page/IssueComposer.test.tsx', 'issue-page/threads/MessageBox.test.tsx']:
        job.run('merged-composer-' + Path(name).stem, ['bun', 'run', 'test:web', 'web/src/features/' + name], dispatch)
    job.run('rows-driver-tests', ['bun', 'test', 'scripts/e2e/lib/dispatch-browser-rows-job.test.ts', 'scripts/e2e/lib/start-settings.test.ts'], src)
    job.run('web-build', ['bun', 'run', 'build:web'], dispatch)
    proof = src / 'packages/proof-editor'
    job.run('proof-typecheck', ['bun', 'run', 'typecheck'], proof)
    for name in PROOF_FILES:
        # These two test a Markdown writer change that a checkout of main may not hold, and such a
        # checkout has neither file; every other named file must exist and pass.
        if name in WRITER_CHANGE_FILES and not (proof / 'tests' / name).exists():
            print('ABSENT proof-' + name + ': no such file at the checkout', flush=True)
            continue
        job.run('proof-' + name, ['bun', 'test', '--timeout', '47000', '--preload',
                                 '@legion/test-fixtures/row-deadline', 'tests/' + name], proof)
    job.run('proof-copies', ['bun', 'run', 'check:copies'], proof)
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
