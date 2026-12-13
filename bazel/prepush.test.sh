#!/usr/bin/env bash
# Real private-worktree consumer, selector, base writer, leg runtime and native follower.
# Bazel, downloads and the host identity probe are process fixtures, not native-target proof.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$@" <<'PY'
import fcntl
import json
import os
from pathlib import Path
import select
import shutil
import signal
import subprocess
import sys
import tempfile
import unittest

REPO = Path(sys.argv[1]).parent
FILES = ('bazel/prepush.sh', 'bazel/prepush.py', '.github/scripts/ci-targets/targets.py',
         '.github/scripts/ci-targets/impacted.sh', '.github/scripts/edited-migrations-base.sh',
         '.github/scripts/ci-leg.sh', '.github/scripts/ci-leg-native.py',
         '.github/scripts/fetch-depth-if-shallow.sh')
BOOTSTRAP = '''setup_bazel_install() {
  [ "$#" -eq 5 ] && [ ! -e "$1/PREPFAIL" ] || return 7
  mkdir -p "$2" "$3" || return 1
  cp "$1/stand-in-bazel" "$2/bazel" || return 1
  cp "$1/stand-in-diff" "$2/bazel-diff" || return 1
  chmod +x "$2/bazel" "$2/bazel-diff" || return 1
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=fixture-digest
}
'''
DIFF = '''#!/usr/bin/env python3
import json,os,signal,sys
from pathlib import Path
with open(os.environ['PROBE_AFFECTED'],'a') as output: output.write(' '.join(sys.argv[1:])+'\\n')
mode=Path('MODE').read_text().strip()
if mode == 'failed-affected': sys.exit(8)
if mode == 'interrupted-affected' and sys.argv[1] == 'generate-hashes':
    with open(os.environ['PROBE_AFFECTED_READY'],'w') as output:
        json.dump(dict(producer=os.getpid(),impacted=os.getppid(),
                       worktree=sys.argv[sys.argv.index('--workspacePath')+1],
                       temporary=os.environ['TMPDIR'],runner_temp=os.environ['RUNNER_TEMP']),output)
    signal.pause()
    sys.exit('the held comparison producer resumed without cancellation')
if sys.argv[1] == 'generate-hashes': Path(sys.argv[-1]).write_text('{}')
else:
    labels=['//checks:quality'] + ([] if mode=='push' else ['//later:quality'])
    if mode.startswith('same-leg-docker'): labels+=['//filler:one','//filler:two']
    Path(sys.argv[sys.argv.index('--output')+1]).write_text(''.join(label+'\\n' for label in labels))
'''
RUNTIME = '''#!/usr/bin/env python3
import json,os,sys
from pathlib import Path
assert sys.argv[1:] == ['runner']
values=json.loads(Path(os.environ.get('PROBE_CONTEXT','runtime-context.json')).read_text())
if values is None: sys.exit(9)
for key,value in values.items(): print(key+'='+value)
'''
EXECUTED = '''#!/usr/bin/env python3
import json
print(json.dumps(dict(Files=['.github/workflows/ci.yaml'],Data=[],Tools=[])))
'''
BAZEL = r'''#!/usr/bin/env python3
import base64,fcntl,json,os,select,shutil,signal,subprocess,sys,time,uuid
from pathlib import Path
from xml.sax.saxutils import quoteattr
args=sys.argv[1:]
i=next(i for i,word in enumerate(args) if word in ('query','build','cquery','info','clean','test','run'))
startup,command,flags=args[:i],args[i],args[i+1:]
def flag(name): return next((word.split('=',1)[1] for word in args if word.startswith(name+'=')),None)
root=Path.cwd(); mode=(root/'MODE').read_text().strip(); base=Path(flag('--output_base'))
base.mkdir(parents=True,exist_ok=True)
assert startup.count('--batch')==1 and sum(word.startswith('--output_base=') for word in startup)==1
assert '--nosystem_rc' in startup and '--nohome_rc' in startup
assert all('/bounded' not in entry for entry in os.environ['PATH'].split(os.pathsep))
requested=Path(flag('--target_pattern_file')).read_text().splitlines() if command=='test' else []
record=dict(command=command,argv=args,requested=requested,source=(root/'source.txt').read_text(),
            cwd=str(root),head=subprocess.check_output(['git','rev-parse','HEAD'],text=True).strip(),
            env={name:os.environ.get(name) for name in ('GITHUB_EVENT_NAME','GITHUB_ACTIONS','CI','LEGION_BASE_SHA',
                'CI_COMPARISON_KIND','LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS',
                'LEGION_RUN_FUZZ_ITERS','LEGION_KEPT_PROPERTY_RUNS')})
with open(os.environ['PROBE_LOG'],'a') as output: output.write(json.dumps(record)+'\n')
if command=='clean':
    if os.environ.get('PROBE_EXPUNGE_FAIL')==str(base): sys.exit(9)
    for directory,_,_ in os.walk(base): Path(directory).chmod(0o755)
    shutil.rmtree(base); sys.exit(0)
if command=='query':
    if mode=='failed-query': sys.exit(8)
    query=Path(flag('--query_file')).read_text()
    if '--output=xml' not in flags: sys.exit(0)
    labels=['//checks:quality'] if mode=='push' else ['//checks:quality','//later:quality']
    if mode.startswith('same-leg-docker'): labels+=['//filler:one','//filler:two']
    if 'tests(set(' in query:
        labels=[label for label in labels if '"'+label+'"' in query]
    print('<query>')
    for label in labels:
        tags=[] if mode=='untagged' else ['quality']
        if label=='//later:quality' and (mode in ('docker','docker-fail') or mode.startswith('same-leg-docker')): tags+=['requires-docker']
        inherited=['GOROOT'] if label=='//later:quality' and mode=='no-host-go' else []
        print('<rule class="sh_test" name='+quoteattr(label)+'>')
        for name,values in [('tags',tags),('env_inherit',inherited)]:
            print('<list name="'+name+'">'+''.join('<string value='+quoteattr(v)+'/>' for v in values)+'</list>')
        print('</rule>')
    print('</query>'); sys.exit(0)
if command=='info': print(base); sys.exit(0)
if command=='cquery': print('bin/'+flags[-1].rsplit('/',1)[-1]); sys.exit(0)
if command=='build':
    assert '--@rules_go//go/config:pure' in flags
    for target in (word for word in flags if word.startswith('//')):
        name=target.rsplit('/',1)[-1]
        if mode=='failed-reader' and name=='bazel-cache': sys.exit(9)
        destination=base/'bin'/name; destination.parent.mkdir(exist_ok=True)
        source=os.environ['PROBE_NATIVE'] if name=='bazel-cache' else root/('stand-in-runtime' if name=='runtime-inputs' else 'stand-in-executed')
        shutil.copy2(source,destination); destination.chmod(0o755)
    sys.exit(0)
if command=='run':
    target=next(word for word in flags if word.startswith('//'))
    forwarded=flags[flags.index('--')+1:] if '--' in flags else []
    if target=='//tools/bazelci/cmd/runtime-inputs':
        destination=Path(forwarded[forwarded.index('--bazelrc')+1])
        destination.write_text('test:ci --test_env=LEGION_SERVICE_IMAGES=fixture-images\n'
                               'test:ci --test_env=LEGION_SERVICE_SETTINGS=fixture-settings\n')
        sys.exit(0)
    if target=='//tools/bazelci/cmd/bazel-cache':
        os.execv(os.environ['PROBE_NATIVE'],[os.environ['PROBE_NATIVE'],*forwarded])
    sys.exit('unexpected setup run')
assert command=='test'
assert '--config=ci' in flags
assert os.environ.get('LEGION_RUNNER_TOOLS') is None
assert os.environ.get('GITHUB_EVENT_NAME') == ('pull_request' if os.environ.get('PROBE_CI') else None)
assert all(label in ('//checks:quality','//later:quality','//filler:one','//filler:two') for label in requested)
if mode in ('docker','docker-fail') or mode.startswith('same-leg-docker'): assert '//later:quality' not in requested
bep=Path(flag('--build_event_json_file')); first='//checks:quality' in requested
if os.environ.get('PREPUSH_STANDIN_LOG'):
    import tempfile
    log=Path(os.environ['PREPUSH_STANDIN_LOG'])
    (log/'sentinel').touch()
    recorded=Path(tempfile.mkdtemp(prefix='run.',dir=log))
    (recorded/'env').write_bytes(b''.join(f'{name}={value}'.encode()+b'\0' for name,value in os.environ.items()))
    for name,words in (('head',['rev-parse','HEAD']),('ref',['rev-parse','--symbolic-full-name','HEAD']),
                       ('common',['rev-parse','--path-format=absolute','--git-common-dir'])):
        (recorded/name).write_text(subprocess.check_output(['git',*words],text=True))
    (recorded/'pwd').write_text(str(root)+'\n')
    (recorded/'source').write_text(str(root)+'\n')
    (recorded/'requested').write_text(''.join(label+'\n' for label in requested))
    with (log/'runs').open('a') as output: output.write(str(recorded)+'\n')
if not first and mode=='incremental-evidence':
    previous=Path(os.environ['PROBE_EVIDENCE'])/'groups/1/ordinary'
    assert all((previous/name).is_file() and (previous/name).stat().st_size for name in
               ('bep.json','verdict.json','argv.json','status'))
    Path(os.environ['PROBE_INCREMENTAL']).write_text('first group published')
if not os.environ.get('PROBE_CI'):
    with (Path(os.environ['PREPUSH_CACHE'])/'runner-temp.lock').open('a') as lock:
        try: fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        except BlockingIOError: pass
        else: sys.exit('consumer released its cache lock before native work')
if mode.startswith('runtime-cache'):
    cache=Path(os.environ['PREPUSH_CACHE'])
    record={name:(cache/name/'synthetic-result').read_text() if (cache/name/'synthetic-result').exists() else None
            for name in ('disk-cache','output-base')}
    with open(os.environ['PROBE_RESULTS'],'a') as output: output.write(json.dumps(record)+'\n')
    for name in record:
        directory=cache/name; directory.mkdir(exist_ok=True); (directory/'synthetic-result').write_text('PASSED')
if not first and mode=='fail-then-incomplete': sys.exit(1)
if mode=='missing-terminal': sys.exit(0)
def wait_for_failure():
    import ctypes
    libc=ctypes.CDLL(None,use_errno=True)
    fd=libc.inotify_init1(os.O_NONBLOCK|os.O_CLOEXEC)
    assert fd>=0 and libc.inotify_add_watch(fd,os.fsencode(bep.parent.parent),0x2|0x8|0x80|0x100)>=0
    deadline=time.monotonic()+10; marker=bep.parent.parent/'native-failures'
    while not marker.exists() or not marker.stat().st_size:
        left=deadline-time.monotonic(); assert left>0 and select.select([fd],[],[],left)[0]
        os.read(fd,65536)
    os.close(fd)
def interrupt(wait_failure):
    if wait_failure: wait_for_failure()
    signal.pthread_sigmask(signal.SIG_BLOCK,{signal.SIGTERM})
    runner=os.getppid()
    parent=int(Path('/proc/'+str(runner)+'/stat').read_text().rsplit(')',1)[1].split()[1])
    os.kill(parent,signal.SIGTERM)
    assert signal.sigtimedwait({signal.SIGTERM},10)
    Path(os.environ['PROBE_INTERRUPT']).write_text('producer stopped')
    sys.exit(0)
if not first and mode in ('interrupted-evidence','fail-then-interrupted'): interrupt(False)
failing=(root/'FAIL').exists() or mode=='failed-check' or first and mode in ('fail-then-incomplete','docker-fail','same-leg-docker-fail','fail-then-interrupted','unrecordable-fail','runtime-guard-prior-fail','hard-stop-native-fail') or not first and mode=='interrupted-fail'
with bep.open('a') as output:
    def event(value): output.write(json.dumps(value)+'\n'); output.flush()
    event(dict(id={'started':{}},started=dict(uuid=str(uuid.uuid4()),command='test')))
    for label in requested:
        target=dict(label=label,configuration={'id':'native-config'}); result=dict(target,run=1,shard=1,attempt=1)
        status='FAILED' if failing else 'PASSED'
        event(dict(id={'targetConfigured':{'label':label}},children=[{'targetCompleted':target}],configured=dict(targetKind='sh_test rule',testSize='SMALL')))
        event(dict(id={'targetCompleted':target},children=[{'testResult':result},{'testSummary':target}],completed={'success':True}))
        event(dict(id={'testResult':result},testResult=dict(status=status,executionInfo={'exitCode':1 if failing else 0})))
        if not first and mode=='interrupted-fail': interrupt(True)
        if first and mode=='hard-stop-native-fail':
            wait_for_failure()
            def parent(pid): return int(Path('/proc/'+str(pid)+'/stat').read_text().rsplit(')',1)[1].split()[1])
            def argv(pid): return Path('/proc/'+str(pid)+'/cmdline').read_bytes().split(b'\0')[:-1]
            runner=os.getppid(); consumer=parent(runner)
            assert argv(runner)[1].endswith(b'/ci-leg-native.py')
            assert argv(consumer)[1].endswith(b'/bazel/prepush.py')
            if not os.environ.get('PROBE_HARD_STOP'):
                os.kill(consumer,signal.SIGKILL)
                sys.exit(3)
            timeout=parent(consumer); launcher=parent(timeout)
            assert argv(launcher)[1] == os.fsencode(Path(os.environ['PREPUSH_SCRATCH_PARENT'])/'prepush.sh')
            children=Path('/proc/'+str(runner)+'/task/'+str(runner)+'/children').read_text().split()
            candidates=[]
            for child in children:
                pid=int(child)
                try:
                    fields=dict(line.split(':',1) for line in Path('/proc/'+str(pid)+'/status').read_text().splitlines() if ':' in line)
                    words=argv(pid)
                except (FileNotFoundError,ProcessLookupError):
                    candidates.append(dict(pid=pid,error='ended'))
                    continue
                candidates.append(dict(pid=pid,tgid=int(fields['Tgid']),ppid=int(fields['PPid']),
                                       argv=[os.fsdecode(word) for word in words]))
            followers=[candidate['pid'] for candidate in candidates
                       if candidate.get('tgid')==candidate['pid'] and '--follow' in candidate['argv']]
            if len(followers)!=1:
                print('follower candidates: '+json.dumps(dict(runner=runner,candidates=candidates)),file=sys.stderr,flush=True)
            follower,=followers
            assert os.fsencode(bep.parent.parent/'native-failures') in argv(follower)
            Path(os.environ['PROBE_HARD_STOP']).write_text(json.dumps(dict(
                runner=runner,consumer=consumer,launcher=launcher,follower=follower,group=str(bep.parent.parent))))
            signal.pause()
            sys.exit('the held native producer resumed without cancellation')
        event(dict(id={'testSummary':target},testSummary=dict(overallStatus=status,totalRunCount=1,runCount=1,attemptCount=1,shardCount=1)))
    event(dict(id={'buildFinished':{}},finished={'exitCode':{'code':3 if failing else 0}},lastMessage=True))
if first and mode=='runtime-guard-prior-fail':
    Path(os.environ['PROBE_CONTEXT']).write_text('null')
sys.exit(3 if failing else 1 if mode=='exit-one-no-failure' else 0)
'''


def write(root, name, text, executable=False):
    path = root / name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text)
    if executable:
        path.chmod(0o755)


def fixture(root, mode):
    for name in FILES:
        destination = root / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPO / name, destination)
    for name, text in (('stand-in-bazel', BAZEL), ('stand-in-diff', DIFF),
                       ('stand-in-runtime', RUNTIME), ('stand-in-executed', EXECUTED)):
        write(root, name, text, True)
    write(root, '.github/actions/setup-bazel/bootstrap.sh', BOOTSTRAP)
    write(root, '.github/workflows/ci.yaml', 'name: CI\n')
    write(root, '.github/ci-tools.yaml', '# fixture pins\n')
    write(root, 'MODULE.bazel', 'module(name="fixture")\n')
    write(root, '.bazelversion', 'fixture-pin\n')
    write(root, 'MODE', mode)
    if mode == 'failed-setup':
        write(root, 'PREPFAIL', 'setup fails')
    write(root, 'source.txt', 'base-source')
    write(root, 'runtime-context.json', json.dumps(dict(LEGION_RUNNER_TOOLS='fixture-runner',
          LEGION_SERVICE_IMAGES='fixture-images', LEGION_SERVICE_SETTINGS='fixture-settings')))


if len(sys.argv) == 5 and sys.argv[2] == '--fixture':
    fixture(Path(sys.argv[3]), sys.argv[4])
    raise SystemExit(0)


class ConsumerBoundary(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.work = tempfile.TemporaryDirectory(prefix='prepush-test.')
        cls.addClassCleanup(cls.work.cleanup)
        cls.root = Path(cls.work.name)
        supplied = os.environ.get('PREPUSH_TEST_BAZEL_CACHE')
        cls.reader = Path(supplied) if supplied else REPO / 'tools/bazelci/cmd/bazel-cache/bazel-cache_/bazel-cache'
        if not cls.reader.is_absolute():
            cls.reader = REPO / cls.reader
        if not cls.reader.is_file():
            raise RuntimeError('PREPUSH_TEST_BAZEL_CACHE must name the built native verdict reader')

    def repo(self, mode, *, incomparable=False):
        root = self.root / (self.id().split('.')[-1] + '-' + mode)
        root.mkdir()
        fixture(root, mode)
        (root / 'home').mkdir()
        (root / 'scratch').mkdir()
        self.current = root
        self.env = dict(PATH=os.environ['PATH'], HOME=str(root / 'home'), TMPDIR=str(root),
            GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL='/dev/null', GIT_ALLOW_PROTOCOL='file', GIT_TERMINAL_PROMPT='0',
            GIT_AUTHOR_NAME='Fixture', GIT_AUTHOR_EMAIL='fixture@example.invalid',
            GIT_COMMITTER_NAME='Fixture', GIT_COMMITTER_EMAIL='fixture@example.invalid',
            PREPUSH_CACHE=str(root / 'cache'), PREPUSH_SCRATCH_PARENT=str(root / 'scratch'),
            PREPUSH_EVIDENCE_DIR=str(root / 'evidence'), PREPUSH_FAILURE_MARKER=str(root / 'failures'),
            PROBE_LOG=str(root / 'bazel.jsonl'), PROBE_AFFECTED=str(root / 'affected.log'),
            PROBE_CONTEXT=str(root / 'runtime-context.json'), PROBE_NATIVE=str(self.reader.resolve()),
            PROBE_INTERRUPT=str(root / 'interrupted'), PROBE_RESULTS=str(root / 'results.jsonl'))
        if incomparable:
            write(root, '.bazelversion', 'another-fixture-pin\n')
        self.git('init', '-q')
        self.git('add', '.')
        self.git('commit', '-qm', 'base')
        self.git('tag', 'base')
        self.base = self.git('rev-parse', 'HEAD')
        write(root, 'tip.txt', 'tip')
        self.git('add', 'tip.txt')
        self.git('commit', '-qm', 'tip')
        self.git('tag', 'tip')
        self.git('checkout', '-q', '--detach', 'base')
        write(root, 'source.txt', 'committed-head')
        if incomparable:
            write(root, '.bazelversion', 'fixture-pin\n')
        self.git('add', 'source.txt', '.bazelversion')
        self.git('commit', '-qm', 'head')
        self.head = self.git('rev-parse', 'HEAD')
        return root

    def git(self, *args):
        return subprocess.check_output(['git', '-C', str(self.current), *args], env=self.env, text=True,
                                       stderr=subprocess.DEVNULL).strip()

    def run_consumer(self, ref='tip', **extra):
        root = self.current
        for name in ('bazel.jsonl', 'affected.log', 'results.jsonl', 'failures'):
            (root / name).unlink(missing_ok=True)
        if (root / 'evidence').exists():
            shutil.rmtree(root / 'evidence')
        done = subprocess.run(['bash', str(REPO / 'bazel/prepush.sh'), self.head, ref], cwd=root,
                              env={**self.env, **extra}, capture_output=True, text=True, timeout=40)
        self.assertEqual(done.stdout, '')
        self.out = done.stderr
        self.rows = [json.loads(line) for line in (root / 'bazel.jsonl').read_text().splitlines()] if (root / 'bazel.jsonl').exists() else []
        self.tests = [row for row in self.rows if row['command'] == 'test']
        return done.returncode

    def test_isolation_and_exact_head(self):
        root = self.repo('pass')
        unrelated = root / 'unrelated-worktree'
        self.git('worktree', 'add', '--quiet', '--detach', str(unrelated), 'base')
        write(unrelated, 'sentinel', 'an unrelated worktree')
        unrelated_git = (unrelated / '.git').read_bytes()
        write(root, 'source.txt', 'dirty-index')
        self.git('add', 'source.txt')
        write(root, 'source.txt', 'dirty-worktree')
        for name in ('bazel/prepush.sh', '.github/actions/setup-bazel/bootstrap.sh', '.github/workflows/ci.yaml'):
            write(root, name, 'caller noise')
        before = self.git('diff', '--binary', 'HEAD')
        index = self.git('write-tree')
        contexts = {name: str(root / 'foreign') for name in (
            'GIT_DIR', 'GIT_WORK_TREE', 'GIT_INDEX_FILE', 'GIT_OBJECT_DIRECTORY',
            'GIT_ALTERNATE_OBJECT_DIRECTORIES', 'GIT_COMMON_DIR', 'GIT_PREFIX', 'GIT_CONFIG_PARAMETERS')}
        self.assertEqual(self.run_consumer(**contexts, GITHUB_EVENT_NAME='merge_group',
                                         GITHUB_ACTIONS='true', CI='true'), 0, self.out)
        self.assertEqual([row['requested'] for row in self.tests], [['//checks:quality'], ['//later:quality']])
        self.assertTrue(all(row['source'] == 'committed-head' and row['head'] == self.head and row['cwd'] != str(root)
                            for row in self.rows if row['command'] != 'clean'))
        self.assertTrue(all(row['env']['LEGION_BASE_SHA'] == self.base for row in self.tests))
        self.assertTrue(all(row['env'][name] is None for row in self.tests for name in
                            ('GITHUB_EVENT_NAME', 'GITHUB_ACTIONS', 'CI', 'LEGION_RUNNER_TOOLS')))
        self.assertEqual(self.git('diff', '--binary', 'HEAD'), before)
        self.assertEqual(self.git('write-tree'), index)
        self.assertFalse(list((root / 'scratch').iterdir()))
        self.assertTrue((root / 'evidence/select/selection.json').is_file())
        self.assertEqual((unrelated / '.git').read_bytes(), unrelated_git)
        self.assertEqual((unrelated / 'sentinel').read_text(), 'an unrelated worktree')

    def test_faulty_head_and_preparation_controls(self):
        for mode, expected in (('failed-check', 1), ('failed-affected', 3), ('failed-query', 3),
                               ('failed-reader', 3), ('missing-terminal', 3), ('exit-one-no-failure', 3),
                               ('failed-setup', 3)):
            with self.subTest(mode=mode):
                self.repo(mode)
                self.assertEqual(self.run_consumer(), expected, self.out)
                if mode in ('failed-affected', 'failed-query', 'failed-reader'):
                    self.assertFalse(self.tests)
        root = self.repo('missing-bootstrap')
        (root / '.github/actions/setup-bazel/bootstrap.sh').unlink()
        self.git('add', '-A')
        self.git('commit', '-qm', 'missing setup')
        self.head = self.git('rev-parse', 'HEAD')
        self.assertEqual(self.run_consumer(), 3, self.out)
        self.assertFalse(self.rows)

    def test_no_ref_missing_ref_orphan(self):
        for mode in ('no-ref', 'missing-ref', 'orphan'):
            with self.subTest(mode=mode):
                root = self.repo(mode)
                ref = '' if mode == 'no-ref' else 'missing'
                if mode == 'orphan':
                    tree = self.git('rev-parse', 'HEAD^{tree}')
                    ref = self.git('commit-tree', tree, '-m', 'orphan')
                self.assertEqual(self.run_consumer(ref), 3, self.out)
                self.assertTrue(self.tests)
                self.assertTrue(all(row['env']['CI_COMPARISON_KIND'] == 'none' and row['env']['LEGION_BASE_SHA'] is None
                                    for row in self.tests))
                self.assertFalse((root / 'affected.log').exists())
                self.assertEqual((root / 'evidence/select/base.txt').read_text(), 'CI_COMPARISON_KIND=none\n')
                self.assertFalse(any('CI_COMPARISON_KIND=none' in word for row in self.rows for word in row['argv']))

    def test_docker_and_known_failure_precedence(self):
        for mode, expected in (('docker', 3), ('docker-fail', 1), ('fail-then-incomplete', 1),
                               ('unrecordable-fail', 1)):
            with self.subTest(mode=mode):
                root = self.repo(mode)
                if mode == 'unrecordable-fail':
                    wrapper = root / 'unrecordable-reader'
                    write(root, wrapper.name, '#!/usr/bin/env python3\n'
                          'import os,sys\n'
                          'args=sys.argv[1:]\n'
                          'if "--follow" in args:\n'
                          ' args[args.index("--failure-marker")+1]="/dev/full"\n'
                          'os.execv(' + repr(str(self.reader.resolve())) + ', [' +
                          repr(str(self.reader.resolve())) + ', *args])\n', True)
                    self.env['PROBE_NATIVE'] = str(wrapper)
                self.assertEqual(self.run_consumer(), expected, self.out)
                if mode.startswith('docker'):
                    self.assertEqual([row['requested'] for row in self.tests], [['//checks:quality']])
                    self.assertIn('needs Docker', self.out)

    def test_same_leg_docker_exclusion_keeps_runnable_checks(self):
        for mode, expected in (('same-leg-docker', 3), ('same-leg-docker-fail', 1)):
            with self.subTest(mode=mode):
                root = self.repo(mode)
                self.assertEqual(self.run_consumer(), expected, self.out)
                selection = root / 'evidence/select'
                manifest = json.loads((selection / 'selection.json').read_text())
                unavailable = [(job, leg, entry) for job, legs in manifest['legs'].items()
                               for leg, entry in legs.items() if entry.get('unavailable')]
                self.assertEqual(len(unavailable), 1)
                job, leg, entry = unavailable[0]
                self.assertEqual(entry['labels'], ['//checks:quality'])
                self.assertEqual(entry['unavailable'], [{'label': '//later:quality', 'reason': 'needs Docker'}])
                self.assertEqual((selection / 'parts' / f'{job}-{leg}.txt').read_text(), '//checks:quality\n')
                self.assertEqual([row['requested'] for row in self.tests],
                                 [['//checks:quality'], ['//filler:one'], ['//filler:two']])
                self.assertIn('//later:quality: needs Docker', self.out)
                self.assertNotIn('Traceback', self.out)

    def test_interrupted_native_failure_and_evidence(self):
        for mode, expected in (('interrupted-evidence', 3), ('interrupted-fail', 1), ('fail-then-interrupted', 1)):
            with self.subTest(mode=mode):
                root = self.repo(mode)
                self.assertEqual(self.run_consumer(), expected, self.out)
                self.assertEqual((root / 'interrupted').read_text(), 'producer stopped')
                self.assertIn('recovery scratch retained:', self.out)
                self.assertTrue(list((root / 'evidence/groups').glob('*/ordinary/bep.json')))
                if expected == 1:
                    self.assertIn('prepush: FAIL', self.out)

    def test_hard_stopped_consumer_keeps_the_live_native_failure(self):
        root = self.repo('hard-stop-native-fail')
        self.assertEqual(self.run_consumer(), 1, self.out)
        self.assertEqual([row['requested'] for row in self.tests], [['//checks:quality']])
        self.assertFalse((root / 'failures').exists())
        records = list((root / 'scratch').glob('prepush.*/groups/*/native-failures'))
        self.assertEqual(len(records), 1)
        self.assertIn('//checks:quality', records[0].read_text())
        self.assertFalse(list((root / 'scratch').glob('prepush.*/aggregation-complete')))

    def test_interrupted_comparison_removes_only_owned_worktrees(self):
        root = self.repo('interrupted-affected')
        unrelated = root / 'unrelated-worktree'
        self.git('worktree', 'add', '--quiet', '--detach', str(unrelated), 'base')
        write(unrelated, 'sentinel', 'unrelated worktree')
        unrelated_git = (unrelated / '.git').read_bytes()
        ready = root / 'comparison-ready'
        os.mkfifo(ready)
        environment = {**self.env, 'PROBE_AFFECTED_READY': str(ready)}
        observed = os.open(ready, os.O_RDONLY | os.O_NONBLOCK)
        process = subprocess.Popen(['bash', str(REPO / 'bazel/prepush.sh'), self.head, 'tip'],
                                   cwd=root, env=environment, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        held = {}
        try:
            self.assertTrue(select.select([observed], [], [], 20)[0], 'the real comparison did not register its base worktree')
            held = json.loads(os.read(observed, 65536))
            worktree = Path(held['worktree'])
            self.assertTrue(worktree.is_dir())
            self.assertIn(str(worktree), self.git('worktree', 'list', '--porcelain'))
            for name in ('impacted', 'producer'):
                self.assertGreater(held[name], 1)
                environ = Path('/proc', str(held[name]), 'environ').read_bytes().split(b'\0')
                self.assertIn(os.fsencode('PROBE_AFFECTED_READY=' + str(ready)), environ)
            # SIGKILL prevents impacted.sh's EXIT trap from hiding a leaked registration.
            os.kill(held['impacted'], signal.SIGKILL)
            os.kill(held['producer'], signal.SIGTERM)
            stdout, stderr = process.communicate(timeout=40)
            self.assertEqual(process.returncode, 3, stderr)
            self.assertEqual(stdout, b'')
            self.assertEqual(held['temporary'], held['runner_temp'])
            self.assertEqual(worktree.parent.parent, Path(held['temporary']))
            self.assertIn(root / 'scratch', Path(held['temporary']).parents)
            self.assertFalse(worktree.exists())
            worktrees = {line.removeprefix('worktree ') for line in
                         self.git('worktree', 'list', '--porcelain').splitlines() if line.startswith('worktree ')}
            self.assertEqual(worktrees, {str(root.resolve()), str(unrelated.resolve())})
            self.assertEqual((unrelated / '.git').read_bytes(), unrelated_git)
            self.assertEqual((unrelated / 'sentinel').read_text(), 'unrelated worktree')
            self.assertFalse((root / 'failures').exists())
        finally:
            os.close(observed)
            for name in ('impacted', 'producer'):
                pid = held.get(name)
                if pid:
                    try:
                        environ = Path('/proc', str(pid), 'environ').read_bytes().split(b'\0')
                        if os.fsencode('PROBE_AFFECTED_READY=' + str(ready)) in environ:
                            os.kill(pid, signal.SIGKILL)
                    except (FileNotFoundError, ProcessLookupError):
                        pass
            if process.poll() is None:
                process.terminate()
                process.communicate(timeout=10)

    def test_repeated_signal_during_consumer_unwind_preserves_the_verdict(self):
        for mode, expected in (('interrupted-evidence', 3), ('fail-then-interrupted', 1)):
            with self.subTest(mode=mode):
                root = self.repo(mode)
                ready, release = root / 'unwind-ready', root / 'unwind-release'
                os.mkfifo(ready)
                os.mkfifo(release)
                write(root, 'unwind/sitecustomize.py',
                      'import os,sys\n'
                      'def unwind(frame,event,arg):\n'
                      ' if event=="call" and frame.f_code.co_filename.endswith("/bazel/prepush.py") and '
                      'frame.f_code.co_name=="missing":\n'
                      '  sys.settrace(None)\n'
                      '  with open(os.environ["PROBE_UNWIND_READY"],"wb",buffering=0) as ready: ready.write(str(os.getpid()).encode())\n'
                      '  with open(os.environ["PROBE_UNWIND_RELEASE"],"rb",buffering=0) as release: release.read(1)\n'
                      ' return unwind\n'
                      'sys.settrace(unwind)\n')
                environment = {**self.env, 'PYTHONPATH': str(root / 'unwind'),
                               'PROBE_UNWIND_READY': str(ready), 'PROBE_UNWIND_RELEASE': str(release)}
                observed = os.open(ready, os.O_RDONLY | os.O_NONBLOCK)
                process = subprocess.Popen(['bash', str(REPO / 'bazel/prepush.sh'), self.head, 'tip'],
                                           cwd=root, env=environment, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
                try:
                    self.assertTrue(select.select([observed], [], [], 20)[0], 'the first signal never reached consumer unwind')
                    pid = int(os.read(observed, 64))
                    self.assertGreater(pid, 1)
                    environ = Path('/proc', str(pid), 'environ').read_bytes().split(b'\0')
                    self.assertIn(os.fsencode('PROBE_UNWIND_READY=' + str(ready)), environ)
                    os.kill(pid, signal.SIGINT)
                    with os.fdopen(os.open(release, os.O_RDWR | os.O_CLOEXEC), 'wb', buffering=0) as gate:
                        gate.write(b'1')
                        stdout, stderr = process.communicate(timeout=40)
                    self.assertEqual(process.returncode, expected, stderr)
                    self.assertEqual(stdout, b'')
                    self.assertNotIn(b'Traceback', stderr)
                    self.assertEqual((root / 'interrupted').read_text(), 'producer stopped')
                    self.assertEqual((root / 'failures').exists(), expected == 1)
                    if expected == 1:
                        self.assertTrue((root / 'failures').stat().st_size)
                finally:
                    os.close(observed)
                    if process.poll() is None:
                        process.terminate()
                        process.communicate(timeout=10)

    def assert_cache_results(self, first, resets):
        root = self.current
        self.assertEqual(self.git('merge-base', self.head, 'tip'), self.base)
        self.assertEqual((root / 'evidence/select/base.txt').read_text(), self.base + '\n')
        self.assertEqual((root / 'evidence/select/impacted.txt').read_text(), '//...\n')
        self.assertFalse((root / 'affected.log').exists())
        self.assertEqual([row['requested'] for row in self.tests], [['//checks:quality'], ['//later:quality']])
        self.assertTrue(all(row['env']['LEGION_BASE_SHA'] == self.base and
                            row['env']['CI_COMPARISON_KIND'] is None for row in self.tests))
        clean = [row for row in self.rows if row['command'] == 'clean']
        self.assertEqual(len(clean), resets)
        self.assertTrue(all(row['cwd'] == self.tests[0]['cwd'] and
                            '--expunge' in row['argv'] for row in clean))
        rows = [json.loads(line) for line in (root / 'results.jsonl').read_text().splitlines()]
        self.assertEqual(rows, [first, {'disk-cache': 'PASSED', 'output-base': 'PASSED'}])

    def test_cache_binding_reuse_change_missing_and_failed_probe(self):
        root = self.repo('runtime-cache', incomparable=True)
        context = root / 'runtime-context.json'
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': 'PASSED', 'output-base': 'PASSED'}, 0)
        values = json.loads(context.read_text())
        values['LEGION_RUNNER_TOOLS'] = 'changed-runner'
        context.write_text(json.dumps(values))
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        (root / 'cache/runner-inputs').unlink()
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        context.write_text('null')
        self.assertEqual(self.run_consumer(), 3, self.out)
        self.assertFalse(self.tests)
        self.assertFalse((root / 'cache/runner-inputs').exists())

    def test_checked_reset_and_outside_symlink_preservation(self):
        root = self.repo('runtime-cache-reset', incomparable=True)
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        outside = root / 'outside'
        outside.mkdir()
        (outside / 'sentinel').write_text('outside')
        (outside / 'sentinel').chmod(0o444)
        outside.chmod(0o555)
        state = {path: path.stat().st_mode for path in (outside, outside / 'sentinel')}
        disk = root / 'cache/disk-cache'
        (disk / 'outside').symlink_to(outside, target_is_directory=True)
        disk.chmod(0o555)
        (root / 'cache/runner-inputs').unlink()
        self.assertEqual(self.run_consumer(PROBE_EXPUNGE_FAIL=str(root / 'cache/output-base')), 3, self.out)
        self.assertFalse(self.tests)
        self.assertFalse((root / 'affected.log').exists())
        self.assertEqual({row['head'] for row in self.rows if row['command'] == 'clean'}, {self.head})
        self.assertFalse((root / 'cache/runner-inputs').exists())
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        self.assertEqual((outside / 'sentinel').read_text(), 'outside')
        self.assertEqual({path: path.stat().st_mode for path in state}, state)

    def test_cache_lock_precedes_bazel(self):
        root = self.repo('lock')
        (root / 'cache').mkdir()
        with (root / 'cache/runner-temp.lock').open('a') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            process = subprocess.Popen(['bash', str(REPO / 'bazel/prepush.sh'), self.head, 'tip'],
                cwd=root, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            self.addCleanup(lambda: process.poll() is not None or process.kill())
            seen = b''
            while b'waiting for ' not in seen:
                self.assertTrue(select.select([process.stderr], [], [], 20)[0])
                chunk = os.read(process.stderr.fileno(), 65536)
                self.assertTrue(chunk)
                seen += chunk
            self.assertFalse((root / 'bazel.jsonl').exists())
            fcntl.flock(lock, fcntl.LOCK_UN)
            stdout, stderr = process.communicate(timeout=40)
        self.assertEqual(process.returncode, 0, stderr)
        self.assertEqual(stdout, b'')


    def test_no_host_go_and_validated_empty_selection(self):
        root = self.repo('no-host-go')
        write(root, 'no-go/go', '#!/bin/sh\nexit 127\n', True)
        self.assertEqual(self.run_consumer(PATH=str(root / 'no-go') + os.pathsep + self.env['PATH']), 3, self.out)
        self.assertFalse(self.tests)
        self.assertTrue(any(row['command'] == 'build' and '--@rules_go//go/config:pure' in row['argv']
                            for row in self.rows))
        root = self.repo('untagged')
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assertFalse(self.tests)
        self.assertFalse(any(row['command'] == 'build' and any(target in row['argv'] for target in
                             ('//tools/bazelci/cmd/bazel-cache', '//tools/bazelci/cmd/runtime-inputs'))
                             for row in self.rows))
        self.assertEqual(len(list((root / 'evidence/empty-parts').glob('*/empty-part'))), 7)

    def test_incremental_evidence_and_marker_append_failure_keep_native_failure(self):
        root = self.repo('incremental-evidence')
        self.assertEqual(self.run_consumer(PROBE_EVIDENCE=str(root / 'evidence'),
                                         PROBE_INCREMENTAL=str(root / 'incremental')), 0, self.out)
        self.assertEqual((root / 'incremental').read_text(), 'first group published')
        root = self.repo('failed-check')
        (root / 'bad-marker').mkdir()
        self.assertEqual(self.run_consumer(PREPUSH_FAILURE_MARKER=str(root / 'bad-marker')), 1, self.out)
        self.assertIn('native failure aggregation failed', self.out)
        self.assertIn('recovery scratch retained:', self.out)

    def test_failed_guard_keeps_an_earlier_native_failure(self):
        self.repo('runtime-guard-prior-fail', incomparable=True)
        self.assertEqual(self.run_consumer(), 1, self.out)
        self.assertEqual([row['requested'] for row in self.tests], [['//checks:quality']])
        self.assertFalse((self.current / 'cache/runner-inputs').exists())

    def test_disk_reset_failure_starts_no_native_work(self):
        root = self.repo('runtime-cache-disk-reset', incomparable=True)
        self.assertEqual(self.run_consumer(), 0, self.out)
        self.assert_cache_results({'disk-cache': None, 'output-base': None}, 1)
        (root / 'cache/runner-inputs').unlink()
        write(root, 'reset-fault/sitecustomize.py',
              'import os,shutil\noriginal=shutil.rmtree\n'
              'def refuse(path,*args,**kwargs):\n'
              ' if os.fspath(path)==os.environ.get("PROBE_RESET_FAIL"):\n'
              '  raise OSError("reset refused")\n'
              ' return original(path,*args,**kwargs)\n'
              'shutil.rmtree=refuse\n')
        self.assertEqual(self.run_consumer(PYTHONPATH=str(root / 'reset-fault'),
            PROBE_RESET_FAIL=str(root / 'cache/disk-cache')), 3, self.out)
        self.assertFalse(self.tests)
        self.assertFalse((root / 'cache/runner-inputs').exists())
        self.assertFalse((root / 'affected.log').exists())
        self.assertEqual({row['head'] for row in self.rows if row['command'] == 'clean'}, {self.head})

    def test_graph_entry_is_not_run_before_the_source_timing_gate(self):
        root = self.repo('graph-held')
        write(root, '.github/scripts/graph-checks.sh',
              '#!/bin/sh\nprintf called > "$PROBE_GRAPH"\nexit 71\n', True)
        self.git('add', '.github/scripts/graph-checks.sh')
        self.git('commit', '-qm', 'graph entry')
        self.head = self.git('rev-parse', 'HEAD')
        self.assertEqual(self.run_consumer(PROBE_GRAPH=str(root / 'graph-called'),
                                         PREPUSH_RUN_GRAPH_CHECKS='true'), 3, self.out)
        self.assertFalse((root / 'graph-called').exists())
        self.assertIn('.github/scripts/graph-checks.sh: not run', self.out)
        self.assertTrue(self.tests)
        self.assertTrue(all(row['requested'] for row in self.tests))

    def test_local_and_pull_request_share_base_selection_argv_and_environment(self):
        root = self.repo('route-agreement')
        self.assertEqual(self.run_consumer(), 0, self.out)
        local_tests = self.tests
        origin = root / 'origin.git'
        self.git('clone', '-q', '--bare', str(root), str(origin))
        self.git('remote', 'add', 'origin', origin.as_uri())
        ci = root / 'ci'
        (ci / 'bin').mkdir(parents=True)
        write(ci, 'bin/bazel', '#!/bin/sh\nexec "' + str(root / 'stand-in-bazel') +
              '" --nosystem_rc --nohome_rc --batch --output_base="' + str(ci / 'output-base') + '" "$@"\n', True)
        write(ci, 'bin/bun', '#!/bin/sh\nexit 0\n', True)
        environment = {**self.env, 'PATH': str(ci / 'bin') + os.pathsep + self.env['PATH'],
            'BAZEL': str(ci / 'bin/bazel'), 'BAZEL_DIFF': str(root / 'stand-in-diff'),
            'RUNNER_TEMP': str(ci), 'GITHUB_EVENT_NAME': 'pull_request', 'GITHUB_REF': 'refs/pull/7/merge',
            'GITHUB_RUN_ID': '4711', 'GITHUB_RUN_ATTEMPT': '2', 'GITHUB_SHA': self.head,
            'CI': 'true', 'GITHUB_ACTIONS': 'true', 'PROBE_CI': 'true', 'PROBE_LOG': str(ci / 'bazel.jsonl')}
        def command(*argv):
            done = subprocess.run([str(word) for word in argv], cwd=root, env=environment,
                                  capture_output=True, text=True, timeout=20)
            self.assertEqual(done.returncode, 0, done.stderr)
            return done.stdout
        base = command('bash', root / '.github/scripts/edited-migrations-base.sh').strip()
        self.assertEqual(base, (root / 'evidence/select/base.txt').read_text().strip())
        command('bash', root / '.github/scripts/ci-targets/impacted.sh', base, ci / 'impacted.txt')
        self.assertEqual((ci / 'impacted.txt').read_bytes(), (root / 'evidence/select/impacted.txt').read_bytes())
        execution = ci / 'execution.json'
        execution.write_text(command(root / 'stand-in-executed', '--workspace', root))
        selection = ci / 'selection'
        command('python3', root / '.github/scripts/ci-targets/targets.py', 'select', '--route', 'pull_request',
                '--base', base, '--impacted', ci / 'impacted.txt', '--execution', execution, '--out', selection)
        (selection / 'base.txt').write_text(base + '\n')
        manifest = json.loads((selection / 'selection.json').read_text())
        for job, legs in manifest['legs'].items():
            for leg, entry in legs.items():
                if not entry['labels']:
                    continue
                runner = ci / f'{job}-{leg}'
                shutil.copytree(selection, runner / 'ci-targets')
                environment['RUNNER_TEMP'] = str(runner)
                for step in ('validate', 'prepare', 'service', 'ordinary', 'verdict'):
                    command('bash', root / '.github/scripts/ci-leg.sh', step, job, leg)
        ci_tests = [row for row in map(json.loads, (ci / 'bazel.jsonl').read_text().splitlines())
                    if row['command'] == 'test']
        self.assertEqual([row['requested'] for row in ci_tests], [row['requested'] for row in local_tests])
        def arguments(row):
            words = row['argv'][row['argv'].index('test'):]
            return [word.split('=', 1)[0] + '=<owned-path>' if word.startswith(
                    ('--build_event_json_file=', '--target_pattern_file=')) else word for word in words]
        self.assertEqual([arguments(row) for row in ci_tests], [arguments(row) for row in local_tests])
        for ci_row, local_row in zip(ci_tests, local_tests):
            for name in ('LEGION_BASE_SHA', 'LEGION_RUN_FUZZ_ITERS', 'LEGION_KEPT_PROPERTY_RUNS'):
                self.assertEqual(ci_row['env'][name], local_row['env'][name])
            self.assertEqual(ci_row['env']['GITHUB_EVENT_NAME'], 'pull_request')
            self.assertIsNone(local_row['env']['GITHUB_EVENT_NAME'])

    def test_faulty_named_head_with_a_clean_caller(self):
        root = self.repo('faulty-head')
        write(root, 'FAIL', 'a committed check fault')
        self.git('add', 'FAIL')
        self.git('commit', '-qm', 'faulty head')
        self.head = self.git('rev-parse', 'HEAD')
        self.git('checkout', '-q', '--detach', 'base')
        self.assertFalse((root / 'FAIL').exists())
        self.assertEqual(self.run_consumer(), 1, self.out)
        self.assertTrue(all(row['head'] == self.head for row in self.tests))
        self.assertEqual(self.git('rev-parse', 'HEAD'), self.base)

    def test_invalid_host_identity_and_store_symlinks_start_no_native_work(self):
        for kind in ('missing', 'empty', 'malformed', 'failed'):
            with self.subTest(identity=kind):
                root = self.repo('identity-' + kind)
                values = json.loads((root / 'runtime-context.json').read_text())
                if kind == 'missing':
                    del values['LEGION_RUNNER_TOOLS']
                elif kind == 'empty':
                    values['LEGION_RUNNER_TOOLS'] = ''
                elif kind == 'malformed':
                    values['LEGION_RUNNER_TOOLS'] = 'runner\nmalformed'
                else:
                    values = None
                (root / 'runtime-context.json').write_text(json.dumps(values))
                self.assertEqual(self.run_consumer(), 3, self.out)
                self.assertFalse(self.tests)
                self.assertFalse((root / 'cache/runner-inputs').exists())
        for store in ('cache', 'cache/disk-cache', 'cache/output-base'):
            with self.subTest(symlink=store):
                root = self.repo('symlink-' + store.replace('/', '-'))
                outside = root / 'outside'
                outside.mkdir()
                (outside / 'sentinel').write_text('outside')
                target = root / store
                target.parent.mkdir(parents=True, exist_ok=True)
                target.symlink_to(outside, target_is_directory=True)
                self.assertEqual(self.run_consumer(), 3, self.out)
                self.assertFalse(self.rows)
                self.assertEqual((outside / 'sentinel').read_text(), 'outside')

    def test_successful_follower_drain_has_no_independent_completion_deadline(self):
        root = self.repo('follower-drain')
        ready, release = root / 'drain-ready', root / 'drain-release'
        os.mkfifo(ready)
        os.mkfifo(release)
        wrapper = root / 'held-reader'
        write(root, wrapper.name, '#!/usr/bin/env python3\n'
              'import os,subprocess,sys\nfrom pathlib import Path\n'
              'status=subprocess.run([' + repr(str(self.reader.resolve())) + ', *sys.argv[1:]]).returncode\n'
              'done=Path(os.environ["PROBE_DRAIN_DONE"])\n'
              'if status==0 and "--follow" in sys.argv and not done.exists():\n'
              ' with open(os.environ["PROBE_DRAIN_READY"],"wb",buffering=0) as signal: signal.write(b"1")\n'
              ' with open(os.environ["PROBE_DRAIN_RELEASE"],"rb",buffering=0) as gate: gate.read(1)\n'
              ' done.touch()\n'
              'sys.exit(status)\n', True)
        environment = {**self.env, 'PROBE_NATIVE': str(wrapper), 'PROBE_DRAIN_READY': str(ready),
                       'PROBE_DRAIN_RELEASE': str(release), 'PROBE_DRAIN_DONE': str(root / 'drain-done')}
        observed = os.open(ready, os.O_RDONLY | os.O_NONBLOCK)
        process = subprocess.Popen(['bash', str(REPO / 'bazel/prepush.sh'), self.head, 'tip'],
                                   cwd=root, env=environment, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        try:
            self.assertTrue(select.select([observed], [], [], 20)[0], 'the real follower did not finish its report')
            self.assertEqual(os.read(observed, 1), b'1')
            with self.assertRaises(subprocess.TimeoutExpired):
                process.wait(timeout=3)
            # A vanished reader must fail the control, not block opening its gate.
            with os.fdopen(os.open(release, os.O_RDWR | os.O_CLOEXEC), 'wb', buffering=0) as gate:
                gate.write(b'1')
                stdout, stderr = process.communicate(timeout=40)
            self.assertEqual(process.returncode, 0, stderr)
            self.assertEqual(stdout, b'')
        finally:
            os.close(observed)
            if process.poll() is None:
                process.terminate()
                process.communicate(timeout=10)

unittest.main(argv=[sys.argv[0], *sys.argv[2:]], verbosity=2)
PY
