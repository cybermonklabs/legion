"""Checks that no spelling of the origin URL reaches what a Job prints or keeps when a fetch fails.

Run it with git and bash:
  python3 -B jobs/origin-smoke.py

The origin is an HTTPS URL with a user on 127.0.0.1 port 9, where nothing listens, so every fetch
fails at once and no outside service is contacted. git's own error repeats that URL in its own
spelling (the check first proves it does). Then lib/job.py's checkout and file fetch, and
launch.sh's tools fetch, each run and fail; their console, logs, results.json and failure text must
name the repository (`owner/repo`) and hold no spelling of the URL or its user.
So must jobs.main where the script raises an unexpected exception that holds the URL, and its
collect step another: its whole traceback stays, the URL written as the repository's name (the
check first proves a raw traceback holds the URL).
Scratch goes under TMPDIR.
"""

import contextlib
import io
import json
import os
import re
import subprocess
import sys
import tempfile
import traceback
from pathlib import Path

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE / 'lib'))
import job as jobs  # noqa: E402

URL = 'https://smoke-user@127.0.0.1:9/owner/repo.git'
LEAKS = re.compile(r'smoke-user|127\.0\.0\.1:9/owner|://127\.0\.0\.1')
COMMIT = 'a' * 40


def require(condition, message):
    if not condition:
        raise AssertionError(message)


def main():
    with tempfile.TemporaryDirectory(prefix='jobs-origin-smoke-', dir=os.environ.get('TMPDIR')) as directory:
        scratch = Path(directory)
        src = scratch / 'src'
        subprocess.run(['git', 'init', '-q', str(src)], check=True)
        subprocess.run(['git', '-C', str(src), 'remote', 'add', 'origin', URL], check=True)
        env = {'JOB_KIND': 'compare', 'JOB_HEAD': COMMIT, 'JOB_BASE': 'b' * 40, 'JOB_TOOLS': 'c' * 40, 'JOB_MERGE_WITH': '',
               'JOB_SHARDS': '1', 'JOB_TEXTS': '', 'GIT_TERMINAL_PROMPT': '0'}
        os.environ.update(env)

        # The control: git's raw failure repeats the URL, so the scrubbed outputs below are not
        # clean only because git said nothing about it.
        probe = scratch / 'probe'
        subprocess.run(['git', 'init', '-q', str(probe)], check=True)
        subprocess.run(['git', '-C', str(probe), 'remote', 'add', 'origin', URL], check=True)
        raw = subprocess.run(['git', '-C', str(probe), 'fetch', '-q', '--depth', '1', 'origin', COMMIT], capture_output=True, text=True)
        require(raw.returncode != 0 and LEAKS.search(raw.stderr), 'git did not repeat the URL in its failure: ' + raw.stderr)
        print('PASS control: git failure names ' + LEAKS.search(raw.stderr).group(0), flush=True)

        jobs.WORK, jobs.SRC, jobs.OUT = scratch / 'work', src, scratch / 'out'
        jobs.LOGS = jobs.OUT / 'logs'
        jobs.WORK.mkdir()
        (scratch / 'runner-temp').mkdir()
        os.environ['RUNNER_TEMP'] = str(scratch / 'runner-temp')
        console, failures = io.StringIO(), []
        with contextlib.redirect_stdout(console):
            job = jobs.Job('compare')
            for name, step in [('checkout', lambda: job.checkout('checkout-smoke', COMMIT, jobs.WORK / 'tmp/checkouts/smoke')),
                               ('file fetch', lambda: job.file_at('fetch-smoke', COMMIT, 'README.md'))]:
                try:
                    step()
                except jobs.Failure as error:
                    failures.append(str(error))
                else:
                    raise AssertionError(name + ' from 127.0.0.1 port 9 succeeded')
        kept = console.getvalue() + '\n'.join(failures) + (jobs.OUT / 'results.json').read_text()
        kept += ''.join(log.read_text() for log in sorted(jobs.LOGS.glob('*.log')))
        leak = LEAKS.search(kept)
        require(leak is None, 'lib/job.py kept a spelling of the URL: ' + (leak.group(0) if leak else ''))
        require('owner/repo' in ''.join(log.read_text() for log in jobs.LOGS.glob('*.log')), 'git failures in the logs do not name owner/repo')
        print('PASS lib/job.py: ' + json.dumps(failures), flush=True)

        # The control: an unexpected exception's raw traceback repeats the URL.
        try:
            raise RuntimeError('unexpected failure fetching ' + URL)
        except RuntimeError:
            raw_trace = traceback.format_exc()
        require(LEAKS.search(raw_trace), 'the raw traceback does not hold the URL: ' + raw_trace)
        print('PASS control: a raw traceback names ' + LEAKS.search(raw_trace).group(0), flush=True)
        subprocess.run(['git', '-C', str(src), '-c', 'user.name=smoke', '-c', 'user.email=smoke@localhost', 'commit', '-q',
                        '--allow-empty', '-m', 'smoke'], check=True)
        os.environ['JOB_HEAD'] = subprocess.run(['git', '-C', str(src), 'rev-parse', 'HEAD'], check=True, capture_output=True,
                                                text=True).stdout.strip()

        def explode(job):
            raise RuntimeError('unexpected failure fetching ' + URL)

        def collect(job):
            raise RuntimeError('collect could not read smoke-user@127.0.0.1:9/owner/repo')

        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            try:
                jobs.main('compare', explode, collect)
            except SystemExit as stop:
                code = stop.code
            else:
                raise AssertionError('jobs.main returned without exiting')
        results = (jobs.OUT / 'results.json').read_text()
        leak = LEAKS.search(out.getvalue() + err.getvalue() + results)
        require(code == jobs.FAILED_STEP, 'jobs.main exited ' + str(code) + '\n' + out.getvalue() + err.getvalue())
        require(leak is None, 'jobs.main kept a spelling of the URL: ' + (leak.group(0) if leak else ''))
        trace = err.getvalue()
        require('Traceback (most recent call last)' in trace and 'in explode' in trace
                and 'RuntimeError: unexpected failure fetching owner/repo' in trace, 'the redacted traceback lost its stack:\n' + trace)
        state = json.loads(results)
        require('owner/repo' in state['failure'] and 'owner/repo' in state['collect_failure'], results)
        print('PASS jobs.main: ' + state['failure'] + '; ' + state['collect_failure'], flush=True)

        launch = (HERE / 'launch.sh').read_text()
        bootstrap = launch.split("read -r -d '' bootstrap <<'EOF'\n", 1)[1].split('\nEOF\n', 1)[0]
        (scratch / 'launch-temp').mkdir()
        run = subprocess.run(['bash', '-c', bootstrap.replace('/work/src', str(src))], capture_output=True, text=True,
                             env=dict(os.environ, RUNNER_TEMP=str(scratch / 'launch-temp')))
        output = run.stdout + run.stderr
        require(run.returncode == 90, 'launch.sh tools fetch exited ' + str(run.returncode) + '\n' + output)
        require(not LEAKS.search(output), 'launch.sh printed a spelling of the URL:\n' + output)
        require('JOB_STAGE_FAILED tools-fetch: cannot check out ' + 'c' * 40 + ' of owner/repo' in output, output)
        print('PASS launch.sh tools fetch: ' + output.strip().splitlines()[-1], flush=True)
    print('PASS origin smoke: no outside service contacted', flush=True)


if __name__ == '__main__':
    main()
