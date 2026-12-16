"""What web.py, browser.py, compare.py, census.py and old-new.py share inside a Job that jobs/launch.sh starts.

The deployment's runner checks out JOB_HEAD at /work/src and runs launch.sh's command there, as the
test user. That command fetches JOB_TOOLS into $RUNNER_TEMP/tools, refuses to go on unless that is
the exact commit, and runs one kind script from it. This module reads the inputs, checks that
/work/src is JOB_HEAD, merges JOB_MERGE_WITH into it where that is set, runs each step with its own
log, and keeps /work/out/results.json, which the runner stores with the rest of /work/out
(--artifacts). The run writes only where the runner gives the test user a directory: /work/src,
/work/tmp, /work/cache, /work/out and RUNNER_TEMP; /work itself is root's.

Inputs, from the environment that launch.sh's command sets:
  JOB_KIND        web, browser, compare, census or old-new: the kind script that runs
  JOB_HEAD        the commit the runner checked out at /work/src (40 hex)
  JOB_BASE        the base commit (40 hex): web.py compares the writers against it, and old-new.py
                  takes it as the old commit
  JOB_TOOLS       the tools commit at $RUNNER_TEMP/tools, which holds this file (40 hex)
  JOB_MERGE_WITH  a commit merged into JOB_HEAD before the first step, or empty
  JOB_SHARDS      compare.py: the collect processes of the head comparison
  JOB_TEXTS       compare.py: a --texts regex that narrows the head comparison, or empty
  JOB_SHARD       browser.py, census.py and old-new.py: I/N, the shard of the rows or texts that
                  runs, with 1 <= I <= N; empty is 1/1, every row or text
  JOB_SET         census.py: the census set that runs, 1 or 2; old-new.py: the set of texts,
                  generated, census1 or census2
  JOB_ROWS        browser.py: a Python regex; of the shard's rows, only those whose label it finds
                  run; empty runs them all
  RUNNER_TEMP     the runner's directory of the test user (/work/runner-temp), set for every step

Each step prints `RUN <name>: <command>` and `EXIT <name>: <code>` and writes its output to
/work/out/logs/<name>.log. results.json holds the inputs, the commit and tree under test, each
step's name, command, directory, log and exit, and the kind script's verdicts. The last line the
script prints is `RESULT <json>`.

Exit statuses: 0 when every step passed and every control answered as expected; 1 when a step
failed, a control answered otherwise or the script itself failed (results.json's `failure` says
which); 2 when an input is missing or malformed; 92 when /work/src is not JOB_HEAD; 93 when the
merge of JOB_MERGE_WITH failed.
"""

import functools
import json
import os
import re
import shlex
import subprocess
import sys
import time
import traceback
from pathlib import Path

WORK = Path('/work')
SRC = WORK / 'src'
TOOLS = Path(__file__).resolve().parents[2]
OUT = WORK / 'out'
LOGS = OUT / 'logs'
SHA = re.compile(r'[0-9a-f]{40}')
FAILED_STEP, BAD_INPUT, NOT_HEAD, MERGE_FAILED = 1, 2, 92, 93


class Failure(Exception):
    """The run ends with `code`; results.json's `failure` is the message."""

    def __init__(self, message, code=FAILED_STEP):
        super().__init__(message)
        self.code = code


def git(*args, cwd=None):
    return subprocess.run(['git', *args], cwd=SRC if cwd is None else cwd, check=True, capture_output=True, text=True).stdout.strip()


@functools.cache
def origin():
    """The repository the runner cloned /work/src from: every commit the run fetches comes from it.
    Only git's transport receives this URL (`set_origin`); what the run prints and keeps names the
    repository alone (`redacted`), since a URL can carry a user or a password."""
    return git('remote', 'get-url', 'origin', cwd=SRC)


@functools.cache
def origin_spellings():
    """The origin URL, its repository's name (`owner/repo`), a pattern of each spelling of the URL
    git writes in its messages, with or without its scheme, user, password, `.git` and closing
    slash, and a pattern of its host alone, with or without a port. A local path is no URL: it
    raises ValueError."""
    url = origin()
    bare = re.sub(r'(?:\.git)?/?$', '', url)
    scheme = re.match(r'[A-Za-z][A-Za-z0-9+.-]*://', bare)
    rest = re.sub(r'^[^@/]*@', '', bare[scheme.end():] if scheme else bare)
    host, name = rest.split('/', 1) if scheme else rest.split(':', 1)
    host_name = host.split(':', 1)[0]
    spelling = re.compile(r'(?:[A-Za-z][A-Za-z0-9+.-]*://)?(?:[^\s@\'"/]+@)?' + re.escape(host) + '[:/]' + re.escape(name)
                          + r'(?:\.git)?/?')
    # curl and git also name the origin's host alone after a failed connection or lookup.
    host_spelling = re.compile(r'(?<![A-Za-z0-9.-])' + re.escape(host_name) + r'(?::\d+)?(?![A-Za-z0-9.-])')
    return url, name, spelling, host_spelling


def redacted(text):
    """`text` with each spelling of the origin URL and its host written as the repository's name."""
    try:
        url, name, spelling, host = origin_spellings()
    except (OSError, ValueError, subprocess.CalledProcessError):
        return text
    return host.sub(name, spelling.sub(name, text.replace(url, name)))


def set_origin(*where):
    """Points the remote `origin` of `where` (git's `-C <dir>` or `--git-dir <dir>`) at origin(),
    outside any step, so no command record holds the URL; a failure names the repository alone."""
    try:
        git(*where, 'config', 'remote.origin.url', origin(), cwd=WORK)
    except subprocess.CalledProcessError as error:
        raise Failure(redacted('cannot set origin at ' + where[-1] + ': ' + (error.stderr or '').strip()))


class Job:
    def __init__(self, kind):
        self.kind = kind
        self.state = {'kind': kind, 'complete': False, 'steps': []}
        self.inputs = self.read_inputs(kind)
        self.state['inputs'] = self.inputs

    @staticmethod
    def read_inputs(kind):
        env = os.environ
        inputs = {name: env.get('JOB_' + name.upper(), '')
                  for name in ['kind', 'head', 'base', 'tools', 'merge_with', 'shards', 'texts', 'shard', 'set', 'rows']}
        if inputs['kind'] != kind:
            raise Failure('JOB_KIND is ' + repr(inputs['kind']) + ', but this script runs ' + kind, BAD_INPUT)
        for name in ['head', 'base', 'tools']:
            if not SHA.fullmatch(inputs[name]):
                raise Failure('JOB_' + name.upper() + ' ' + repr(inputs[name]) + ' is no 40-character lower-case commit', BAD_INPUT)
        if inputs['merge_with'] and not SHA.fullmatch(inputs['merge_with']):
            raise Failure('JOB_MERGE_WITH ' + repr(inputs['merge_with']) + ' is no 40-character lower-case commit', BAD_INPUT)
        if kind == 'compare' and not re.fullmatch(r'[1-9][0-9]*', inputs['shards']):
            raise Failure('JOB_SHARDS ' + repr(inputs['shards']) + ' is no positive whole number', BAD_INPUT)
        if kind in ('browser', 'census', 'old-new'):
            inputs['shard'] = inputs['shard'] or '1/1'
            shard = re.fullmatch(r'([1-9][0-9]*)/([1-9][0-9]*)', inputs['shard'])
            if not shard or int(shard[1]) > int(shard[2]):
                raise Failure('JOB_SHARD ' + repr(inputs['shard']) + ' is no I/N with 1 <= I <= N', BAD_INPUT)
        if kind == 'census' and inputs['set'] not in ('1', '2'):
            raise Failure('JOB_SET ' + repr(inputs['set']) + ' is not 1 or 2', BAD_INPUT)
        if kind == 'old-new' and inputs['set'] not in ('generated', 'census1', 'census2'):
            raise Failure('JOB_SET ' + repr(inputs['set']) + ' is not generated, census1 or census2', BAD_INPUT)
        if inputs['rows'] and kind != 'browser':
            raise Failure('JOB_ROWS is for browser.py', BAD_INPUT)
        if inputs['rows']:
            try:
                re.compile(inputs['rows'])
            except re.error as error:
                raise Failure('JOB_ROWS ' + repr(inputs['rows']) + ' is no Python regex: ' + str(error), BAD_INPUT)
        inputs['runner_temp'] = env.get('RUNNER_TEMP', '')
        if not inputs['runner_temp'] or not Path(inputs['runner_temp']).is_dir():
            raise Failure('RUNNER_TEMP, the test user directory the runner sets, is unset or no directory', BAD_INPUT)
        return inputs

    def persist(self):
        OUT.mkdir(parents=True, exist_ok=True)
        partial = OUT / 'results.json.partial'
        partial.write_text(json.dumps(self.state, indent=2) + '\n')
        partial.replace(OUT / 'results.json')

    def run(self, name, command, cwd, env=None, ok=(0,), quiet=False):
        """Runs `command` in `cwd` as step `name`, its output in logs/<name>.log and, unless
        `quiet`, on stdout. Raises Failure when its exit is not in `ok`; `ok=None` takes any exit."""
        if any(step['name'] == name for step in self.state['steps']):
            raise Failure('step ' + name + ' runs twice')
        command = [str(part) for part in command]
        entry = {'name': name, 'command': shlex.join(command), 'cwd': str(cwd), 'log': 'logs/' + name + '.log', 'exit': None}
        if ok != (0,):
            entry['expected_exit'] = 'any' if ok is None else list(ok)
        self.state['steps'].append(entry)
        self.persist()
        print('RUN ' + name + ': ' + entry['command'], flush=True)
        started = time.time()
        LOGS.mkdir(parents=True, exist_ok=True)
        with (LOGS / (name + '.log')).open('w') as log:
            child = subprocess.Popen(command, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                     errors='replace')
            for line in child.stdout:
                line = redacted(line)
                log.write(line)
                log.flush()
                if not quiet:
                    print(line, end='', flush=True)
            code = child.wait()
        entry['exit'] = code
        entry['seconds'] = round(time.time() - started, 1)
        self.persist()
        print('EXIT ' + name + ': ' + str(code), flush=True)
        if ok is not None and code not in ok:
            raise Failure(name + ' exited ' + str(code))
        return code

    def checkout(self, step, commit, directory):
        """Step `step`: a checkout of `commit` at `directory`, fetched by its SHA from origin(),
        which must be that exact commit."""
        directory.parent.mkdir(parents=True, exist_ok=True)
        git('init', '-q', str(directory), cwd=WORK)
        set_origin('-C', str(directory))
        self.run(step, ['bash', '-c', 'git fetch -q --depth 1 origin "$1" && git -c advice.detachedHead=false checkout -q --detach FETCH_HEAD',
                        '_', commit], directory)
        actual = git('rev-parse', 'HEAD', cwd=directory)
        if actual != commit:
            raise Failure('the checkout at ' + str(directory) + ' is ' + actual + ', not ' + commit)
        print('Verified exact commit ' + actual + ' at ' + str(directory), flush=True)

    def _fetch_commit(self, step, commit):
        """Step `step` fetches and verifies `commit` by its SHA; returns its bare store."""
        store = WORK / 'cache/commits.git'
        if not store.is_dir():
            git('init', '-q', '--bare', str(store), cwd=WORK)
        set_origin('--git-dir', str(store))
        self.run(step, ['git', '--git-dir', store, 'fetch', '-q', '--depth', '1', 'origin', commit], WORK)
        if git('--git-dir', str(store), 'rev-parse', '--verify', commit + '^{commit}', cwd=WORK) != commit:
            raise Failure('the fetched ' + commit + ' is another commit')
        return store

    def file_at(self, step, commit, path):
        """Step `step` fetches `commit` by its SHA from origin(); returns the bytes of its `path`."""
        store = self._fetch_commit(step, commit)
        return subprocess.run(['git', '--git-dir', str(store), 'show', commit + ':' + path], cwd=WORK, check=True,
                              capture_output=True).stdout

    def files_at(self, step, commit, directory):
        """Step `step` fetches `commit` once; returns its paths and bytes under `directory`."""
        store = self._fetch_commit(step, commit)
        paths = subprocess.run(['git', '--git-dir', str(store), 'ls-tree', '-r', '-z', '--name-only', commit, '--', directory],
                               cwd=WORK, check=True, capture_output=True).stdout.split(b'\0')
        files = {}
        for name in paths:
            if name:
                path = os.fsdecode(name)
                files[path] = subprocess.run(['git', '--git-dir', str(store), 'show', commit + ':' + path], cwd=WORK,
                                             check=True, capture_output=True).stdout
        return files

    def setup_env(self):
        for directory in ['tmp', 'cache']:
            (WORK / directory).mkdir(parents=True, exist_ok=True)
        os.environ.update({
            'TMPDIR': str(WORK / 'tmp'), 'GOMAXPROCS': '2', 'GOFLAGS': '-p=2', 'CGO_ENABLED': '0',
            'NODE_OPTIONS': '--max-old-space-size=6144', 'CI': '1', 'GIT_TERMINAL_PROMPT': '0',
        })

    def prepare_checkout(self):
        """Checks that /work/src is JOB_HEAD and merges JOB_MERGE_WITH into it where that is set."""
        head, merge_with = self.inputs['head'], self.inputs['merge_with']
        actual = git('rev-parse', 'HEAD')
        if actual != head:
            raise Failure('/work/src is ' + actual + ', not JOB_HEAD ' + head, NOT_HEAD)
        print('Verified exact Git head ' + actual, flush=True)
        if merge_with:
            try:
                self.merge(head, merge_with)
            except (Failure, subprocess.CalledProcessError) as error:
                raise Failure('the merge of ' + merge_with + ' into ' + head + ' failed: ' + str(error), MERGE_FAILED)
        tested = {'commit': git('rev-parse', 'HEAD'), 'tree': git('rev-parse', 'HEAD^{tree}'),
                  'parents': git('log', '-1', '--format=%P').split()}
        self.state['tested'] = tested
        os.environ['GITHUB_SHA'] = tested['commit']
        print('TESTED ' + json.dumps(tested), flush=True)
        self.persist()

    def merge(self, head, merge_with):
        # The runner's checkout is one commit deep. Commits and trees come now, each blob when the
        # merge reads it; the history deepens until the two commits share an ancestor.
        for key, value in [('remote.origin.promisor', 'true'), ('remote.origin.partialclonefilter', 'blob:none'),
                           ('extensions.partialClone', 'origin')]:
            git('config', key, value)
        wanted = [head, merge_with]
        self.run('merge-fetch', ['git', 'fetch', '--quiet', '--filter=blob:none', '--depth=200', 'origin', *wanted], SRC)
        for attempt in range(10):
            if subprocess.run(['git', 'merge-base', head, merge_with], cwd=SRC, capture_output=True).returncode == 0:
                break
            self.run('merge-deepen-' + str(attempt + 1), ['git', 'fetch', '--quiet', '--filter=blob:none', '--deepen=1000', 'origin', *wanted], SRC)
        else:
            raise Failure('no common ancestor of ' + head + ' and ' + merge_with + ' within the fetched history')
        if git('rev-parse', '--verify', merge_with + '^{commit}') != merge_with:
            raise Failure('the fetched ' + merge_with + ' is another commit')
        # The same two commits give the same merge commit: a fixed name and message, and the later
        # parent's committer time.
        when = '@' + str(max(int(git('show', '-s', '--format=%ct', commit)) for commit in wanted)) + ' +0000'
        env = dict(os.environ, GIT_AUTHOR_NAME='jobs', GIT_AUTHOR_EMAIL='jobs@localhost', GIT_COMMITTER_NAME='jobs',
                   GIT_COMMITTER_EMAIL='jobs@localhost', GIT_AUTHOR_DATE=when, GIT_COMMITTER_DATE=when)
        self.run('merge', ['git', 'merge', '--no-ff', '--no-edit', '-m', 'Merge ' + merge_with + ' into ' + head, merge_with], SRC, env)
        print('MERGED ' + json.dumps({'head': head, 'merge_with': merge_with, 'commit': git('rev-parse', 'HEAD'),
                                      'tree': git('rev-parse', 'HEAD^{tree}')}), flush=True)


def main(kind, body, collect=None):
    """Runs `body(job)` after the checkout is ready, then `collect(job)` whatever happened, and
    exits with the run's status."""
    try:
        job = Job(kind)
    except Failure as error:
        failure = redacted(str(error))
        print('JOB_INPUT_REFUSED ' + failure, flush=True)
        state = {'kind': kind, 'complete': True, 'exit': error.code, 'failure': failure, 'steps': []}
        OUT.mkdir(parents=True, exist_ok=True)
        (OUT / 'results.json').write_text(json.dumps(state, indent=2) + '\n')
        print('RESULT ' + json.dumps({'kind': kind, 'exit': error.code, 'failure': failure}), flush=True)
        sys.exit(error.code)
    rc = FAILED_STEP
    try:
        job.setup_env()
        job.persist()
        job.prepare_checkout()
        body(job)
        rc = 0
    except Failure as error:
        rc = error.code
        job.state['failure'] = redacted(str(error))
        print('FAILED: ' + job.state['failure'], flush=True)
    except Exception as error:
        job.state['failure'] = 'the script failed: ' + redacted(repr(error))
        # The whole stack stays for the reader, with the origin URL written as the repository's name.
        sys.stderr.write(redacted(traceback.format_exc()))
        sys.stderr.flush()
        print('FAILED: ' + job.state['failure'], flush=True)
    finally:
        if collect is not None:
            try:
                collect(job)
            except Exception as error:
                job.state['collect_failure'] = redacted(repr(error))
                print('COLLECT FAILED: ' + job.state['collect_failure'], flush=True)
        job.state['exit'] = rc
        job.state['complete'] = True
        job.persist()
        summary = {'kind': kind, 'exit': rc, 'tested': job.state.get('tested'), 'failure': job.state.get('failure'),
                   **job.state.get('verdicts', {})}
        print('RESULT ' + json.dumps(summary), flush=True)
    sys.exit(rc)
