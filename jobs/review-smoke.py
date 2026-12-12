"""Checks browser.py's row verdict against real Playwright line and JSON reports.

Run it with an installed application checkout:
  python3 -B jobs/review-smoke.py --checkout <checkout>

The temporary specs need no Dispatch server and open no browser page. They check the verdict and
its reporter inputs, not the textarea behavior or a whole browser Job. Scratch files go under
TMPDIR.
"""

import argparse
import json
import os
import subprocess
import sys
import tempfile
from pathlib import Path

sys.dont_write_bytecode = True
import browser  # noqa: E402

SPEC = r"""const { test, expect } = require('@playwright/test');
const mode = process.env.REVIEW_SMOKE_CASE;
const required = 'required title @pr';

test.describe('nested reporter suite', () => {
  test('first passed title', () => {
    console.log(required);
    expect(1).toBe(1);
  });
  if (!['missing', 'log-only'].includes(mode)) {
    test(mode === 'renamed' ? 'renamed title @pr' : required, () => {
      test.skip(mode === 'skipped');
      if (mode === 'assertion') expect(1).toBe(2);
      if (mode === 'error') throw new Error(required);
      expect(1).toBe(1);
    });
  }
  if (mode === 'extra-skip') test.skip('unlisted skipped title', () => {});
  if (mode === 'unexpected') test('unlisted passed title', () => expect(1).toBe(1));
});
if (mode === 'duplicate') test.describe('second reporter suite', () => test(required, () => expect(1).toBe(1)));
"""
ROW = {'expect': 'pass', 'grep': None, 'titles': ['first passed title', 'required title @pr']}
# Each case: the spec's mode, whether the new verdict holds, and Playwright's exit.
CASES = [('complete', True, 0), ('missing', False, 0), ('renamed', False, 0), ('skipped', False, 0),
         ('log-only', False, 0), ('extra-skip', False, 0), ('duplicate', False, 0), ('unexpected', False, 0),
         ('assertion', False, 1), ('error', False, 1)]
# Cases the previous predicate (row_verdict of the line report alone) held, which must not hold now.
OLD_HELD = {'missing', 'renamed', 'skipped', 'log-only', 'extra-skip', 'duplicate', 'unexpected'}
# What each verdict must name beyond its hold: missing, unexpected and duplicate titles.
NAMED = {'duplicate': ([], ['required title @pr'], ['required title @pr']),
         'unexpected': ([], ['unlisted passed title'], []),
         'renamed': (['required title @pr'], ['renamed title @pr'], [])}


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def playwright(package, scratch, mode, report_path, *extra):
    command = ['node', str(package / 'cli.js'), 'test', '--config', str(scratch / 'playwright.config.cjs'), '--workers=1',
               '--retries=0', '--reporter=line,json', '--output=' + str(scratch / ('results-' + mode)), *extra]
    run = subprocess.run(command, cwd=scratch, capture_output=True, text=True,
                         env=dict(os.environ, REVIEW_SMOKE_CASE=mode, PLAYWRIGHT_JSON_OUTPUT_FILE=str(report_path)))
    log = run.stdout + run.stderr
    (scratch / (mode + '.log')).write_text(log)
    report = json.loads(report_path.read_text()) if report_path.is_file() else None
    return run.returncode, log, report


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--checkout', type=Path, required=True, help='an application checkout after bun install')
    checkout = parser.parse_args().checkout.resolve()
    package = checkout / 'packages/dispatch/node_modules/@playwright/test'
    require((package / 'cli.js').is_file(), str(package) + ' is not installed')
    browser.ROWS_PROGRAM = checkout / 'scripts/e2e/lib/dispatch-browser-rows-job.py'
    verdicts = browser.rows_program()
    with tempfile.TemporaryDirectory(prefix='jobs-review-smoke-', dir=os.environ.get('TMPDIR')) as directory:
        scratch = Path(directory)
        (scratch / 'node_modules/@playwright').mkdir(parents=True)
        (scratch / 'node_modules/@playwright/test').symlink_to(package.resolve(), target_is_directory=True)
        (scratch / 'playwright.config.cjs').write_text("module.exports = { testDir: '.', testMatch: '*.spec.cjs' };\n")
        (scratch / 'verdict.spec.cjs').write_text(SPEC)
        for mode, held, exit_code in CASES:
            code, log, report = playwright(package, scratch, mode, scratch / (mode + '.json'))
            require(code == exit_code, mode + ': Playwright exited ' + str(code) + '\n' + log)
            require(report is not None, mode + ': Playwright wrote no JSON report\n' + log)
            verdict = browser.row_verdict(verdicts, ROW, code, log, report)
            require(verdict['held'] is held, mode + ': ' + json.dumps(verdict) + '\n' + log)
            old = verdicts.row_verdict(ROW, code, log)['held']
            require(old is (mode in OLD_HELD or mode == 'complete'), mode + ': the previous predicate held=' + str(old))
            if mode in NAMED:
                named = (verdict['missing_titles'], verdict['unexpected_titles'], verdict['duplicate_titles'])
                require(named == NAMED[mode], mode + ': named ' + json.dumps(named))
            elif mode not in ('complete', 'extra-skip'):
                require(verdict['missing_titles'] == ['required title @pr'], mode + ': a title that did not pass counted')
            if mode in ('skipped', 'extra-skip'):
                require(verdict['skipped_tests'], mode + ': the skipped test was not recorded')
            if mode in ('assertion', 'error'):
                control = browser.row_verdict(verdicts, {'expect': 'fail', 'grep': 'required title'}, code, log, report)
                require(control['held'] is (mode == 'assertion'), mode + ': the negative-control verdict changed')
            if mode == 'complete':
                require(not browser.row_verdict(verdicts, ROW, code, log, None)['held'], 'a pass without its JSON report held')
            print('PASS ' + mode + ' held=' + str(held).lower() + ' previous=' + str(old).lower(), flush=True)
        code, log, report = playwright(package, scratch, 'no-tests', scratch / 'no-tests.json', '--grep', '^no such test$')
        control = browser.row_verdict(verdicts, {'expect': 'fail', 'grep': '^no such test$'}, code, log, report)
        require(code == 1 and not control['held'], 'a negative control whose grep matches no test held\n' + log)
        print('PASS no-tests held=false', flush=True)
    print('PASS review smoke: verdict only; no Dispatch server, browser page or Job ran', flush=True)


if __name__ == '__main__':
    main()
