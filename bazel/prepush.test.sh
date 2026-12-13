#!/usr/bin/env bash
# Real immutable consumer, configured planner/list/run, placement evaluator and native follower.
# Only the boundary's Bazel/bootstrap/bazel-diff/runtime host are process fixtures. This is not
# native target proof. --fixture ROOT MODE writes the same source fixture for the real push rig.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
export PYTHONDONTWRITEBYTECODE=1
python3 - "$script_dir" "$@" <<'PY'
import fcntl
import json
import os
from pathlib import Path
import select
import shutil
import subprocess
import sys
import tempfile
import unittest
import yaml

REPO = Path(sys.argv[1]).parent
FILES = ("bazel/prepush.sh", "bazel/bazel_patterns.py", ".github/scripts/workflow_expressions.py",
         ".github/scripts/workflow_conditions.py", ".github/scripts/ci_ok_classes.py", ".github/scripts/ci-ok-classes.jq",
         ".github/actions/bazel-test/action.yml", ".github/actions/setup-bazel/action.yml")
BAZEL = r'''#!/usr/bin/env python3
import base64
import ctypes
import fcntl
import json
import os
from pathlib import Path
import select
import shlex
import shutil
import signal
import subprocess
import sys
import time
import uuid
import tempfile
args = sys.argv[1:]
index = next(i for i, word in enumerate(args) if word in ('query','build','cquery','info','clean','test'))
startup, command, flags = args[:index], args[index], args[index+1:]
def flag(name):
    return next((word.split('=',1)[1] for word in args if word.startswith(name+'=')), None)
root = Path.cwd()
mode = (root / 'case').read_text().strip()
base = Path(flag('--output_base'))
base.mkdir(parents=True, exist_ok=True)
outputs = base/'execroot/fixture/bazel-out/k8-fastbuild/testlogs/checks/quality/test.outputs'
assert startup.count('--batch') == 1 and sum(word.startswith('--output_base=') for word in startup) == 1
assert '--nosystem_rc' in startup and '--nohome_rc' in startup
assert all('/bounded' not in part for part in os.environ['PATH'].split(os.pathsep))
query = Path(flag('--query_file')).read_text() if command == 'query' else ''
requested = Path(flag('--target_pattern_file')).read_text().split() if command == 'test' else []
watched = ('PATH','TMPDIR','HEAD','BASE','NO_BASE_REASON','CI_BASE_SHA','CI_COMPARISON_KIND','PRECEDENCE','FORWARDED',
           'LEGION_TEST_RUNTIME_ID','LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS',
           'RUNNER_TEMP','GITHUB_EVENT_NAME','GITHUB_ACTIONS','CI','GITHUB_OUTPUT','GOCACHE','GIT_TEMPLATE_DIR')
record = dict(command=command, argv=args, cwd=str(root), query=query, requested=requested,
              head=subprocess.check_output(['git','rev-parse','HEAD'], text=True).strip(),
              source=(root/'source.txt').read_text().strip(), env={key:os.environ.get(key) for key in watched})
record['rc'] = Path(flag('--bazelrc')).read_text() if flag('--bazelrc') else None
record['read_only_outputs'] = outputs.is_dir() and outputs.stat().st_mode & 0o222 == 0
if mode.startswith('runtime-cache'):
    disk = Path(next(word.split('=',1)[1] for line in record['rc'].splitlines() for word in shlex.split(line)
                     if word.startswith('--disk_cache=')))
    disk_entry = disk/'cas/aa/synthetic-blob'
    record['read_only_disk_entry'] = disk_entry.is_file() and disk_entry.stat().st_mode & 0o222 == 0
    record['read_only_disk_directory'] = disk_entry.parent.is_dir() and disk_entry.parent.stat().st_mode & 0o222 == 0
record['git_context'] = {name:os.environ.get(name) for name in ('GIT_DIR','GIT_WORK_TREE','GIT_INDEX_FILE',
    'GIT_OBJECT_DIRECTORY','GIT_ALTERNATE_OBJECT_DIRECTORIES','GIT_COMMON_DIR','GIT_PREFIX','GIT_CONFIG_PARAMETERS')}
record['git_runtime'] = {name:os.environ.get(name) for name in ('GIT_CONFIG_COUNT','GIT_CONFIG_KEY_0','GIT_CONFIG_VALUE_0','GIT_TERMINAL_PROMPT')}
cached_results = {}
if command == 'test':
    if mode.startswith('runtime-cache'):
        for name, directory in (('disk-cache',disk),('output-base',base)):
            state = directory/'synthetic-result'
            cached_results[name] = state.read_text().strip() if state.exists() else None
            if not state.exists():
                directory.mkdir(parents=True, exist_ok=True)
                state.write_text('PASSED\n')
        record['cached_results'] = cached_results
        if not disk_entry.exists():
            disk_entry.parent.mkdir(parents=True, exist_ok=True)
            disk_entry.write_text('native fixture cache entry\n')
            disk_entry.chmod(0o444)
            disk_entry.parent.chmod(0o555)
        if not outputs.exists():
            outputs.mkdir(parents=True)
            (outputs/'sentinel').write_text('native fixture output\n')
            (outputs/'sentinel').chmod(0o444)
            outputs.chmod(0o555)
    if os.environ.get('PREPUSH_STANDIN_LOG'):
        log = Path(os.environ['PREPUSH_STANDIN_LOG'])
        (log/'sentinel').touch()
        run = Path(tempfile.mkdtemp(prefix='run.',dir=log))
        (run/'env').write_bytes(b''.join(f'{name}={value}'.encode()+b'\0' for name,value in os.environ.items()))
        for name,words in (('head',['rev-parse','HEAD']),('ref',['rev-parse','--symbolic-full-name','HEAD']),
                           ('common',['rev-parse','--path-format=absolute','--git-common-dir'])):
            (run/name).write_text(subprocess.check_output(['git',*words],text=True))
        (run/'pwd').write_text(str(root)+'\n'); (run/'source').write_text(str(root)+'\n')
        (run/'requested').write_text(''.join(label+'\n' for label in requested))
        with (log/'runs').open('a') as output: output.write(str(run)+'\n')
    rt = Path(os.environ['PROBE_RUNNER_TEMP'])
    record['planted'] = (rt/'planted').exists()
    record['receipt'] = (rt/'ci-unit-openapi/receipt').exists()
    with Path(str(rt)+'.lock').open('a') as lock:
        try:
            fcntl.flock(lock, fcntl.LOCK_EX|fcntl.LOCK_NB)
            record['locked'] = False
        except BlockingIOError:
            record['locked'] = True
    if os.environ.get('GOCACHE'):
        cache = Path(os.environ['GOCACHE'])
        record['go_cache_link'] = cache.is_symlink()
        sentinel = cache/'sentinel'
        record['sentinel'] = sentinel.read_text() if sentinel.exists() else None
        cache.mkdir(parents=True, exist_ok=True)
        if mode != 'runner-temp-outside':
            sentinel.write_text('written by the first run\n')
with open(os.environ['PROBE_LOG'],'a') as out:
    out.write(json.dumps(record)+'\n')
if command == 'clean':
    if os.environ.get('PROBE_EXPUNGE_FAIL') == str(base) and record['head'] == os.environ.get('HEAD'):
        sys.exit(9)
    for directory, _, _ in os.walk(base):
        Path(directory).chmod(0o755)
    shutil.rmtree(base)
    sys.exit(0)
if command == 'query':
    if mode == 'failed-query':
        sys.exit('ERROR: fixture: the query of the tags fails')
    label = '//checks:quality' if '//checks' in query else '//later:quality' if '//later' in query else '//slow:suite'
    tags = ['quality']
    if label in ('//checks:quality','//later:quality') and mode in ('untagged-output','untagged-admission') or label == '//later:quality' and mode == 'untagged':
        tags = []
    if label == '//later:quality' and mode in ('docker','docker-fail'):
        tags += ['requires-docker']
    print(json.dumps(dict(type='RULE',rule=dict(name=label,attribute=[dict(name='tags',stringListValue=tags)]))))
    sys.exit(0)
if command == 'info':
    assert flags[-1] == 'execution_root'
    print(base)
    sys.exit(0)
if command == 'cquery':
    name = flags[-1].rsplit('/',1)[-1]
    print('bin/'+name)
    sys.exit(0)
if command == 'build':
    for target in (word for word in flags if word.startswith('//')):
        name = target.rsplit('/',1)[-1]
        if mode == 'failed-reader' and name == 'bazel-cache':
            sys.exit(9)
        binary = base/'bin'/name
        binary.parent.mkdir(exist_ok=True)
        if name in ('bazel-shards','bazel-cache'):
            shutil.copy2(os.environ['PROBE_SHARDS' if name == 'bazel-shards' else 'PROBE_NATIVE'],binary)
        else:
            assert name == 'runtime-inputs'
            shutil.copy2(root/'stand-in-runtime',binary)
            binary.chmod(0o755)
    sys.exit(0)
assert command == 'test'
assert '--config=ci' in flags and '--config=quality' in flags and '--keep_going' in flags
assert set(requested) <= {'//checks:quality','//later:quality'}
assert not (mode in ('docker','docker-fail') and '//later:quality' in requested)
first = '//checks:quality' in requested
if not first and mode == 'incremental-evidence':
    previous = Path(os.environ['PREPUSH_TEST_EVIDENCE'])/'groups/1'
    assert all((previous/name).is_file() and (previous/name).stat().st_size for name in
               ('targets.txt','bep.json','profile.json.gz','execution-log.binpb.zst','verdict.json','argv'))
    Path(os.environ['PROBE_INCREMENTAL']).write_text('group 1 complete before group 2')
if not first and mode == 'fail-then-incomplete':
    sys.exit(1)
for name in ('--profile','--execution_log_compact_file'):
    if flag(name):
        Path(flag(name)).write_text('native fixture evidence\n')
bep = Path(flag('--build_event_json_file'))
def interrupt(wait_failure):
    if wait_failure:
        libc = ctypes.CDLL(None,use_errno=True)
        fd = libc.inotify_init1(os.O_NONBLOCK|os.O_CLOEXEC)
        assert fd >= 0
        assert libc.inotify_add_watch(fd,os.fsencode(bep.parent),0x2|0x8|0x80|0x100) >= 0
        deadline = time.monotonic()+10
        marker = bep.parent/'native-failures'
        while not marker.exists() or not marker.stat().st_size:
            left = deadline-time.monotonic()
            assert left > 0 and select.select([fd],[],[],left)[0], 'native failure was not recorded'
            os.read(fd,65536)
        os.close(fd)
    signal.pthread_sigmask(signal.SIG_BLOCK,{signal.SIGTERM})
    # Signal the consumer alone, not this producer, follower, runner or the test process.
    runner = os.getppid()
    fields = Path('/proc/'+str(runner)+'/stat').read_text().rsplit(')',1)[1].split()
    consumer = int(fields[1])
    os.kill(consumer,signal.SIGTERM)
    assert signal.sigtimedwait({signal.SIGTERM},10), 'the runner did not stop its producer'
    Path(os.environ['PROBE_INTERRUPT']).write_text('ended by the cleanup')
    sys.exit(0)
if not first and mode in ('interrupted-evidence','fail-then-interrupted'):
    interrupt(False)
failing = ('FAILED' in cached_results.values() or mode == 'action-fail' or (root/'FAIL').exists()
           or (first and mode in ('failed-check','fail-then-incomplete','docker-fail','fail-then-interrupted','repeated-failures'))
           or (not first and mode == 'interrupted-fail'))
with bep.open('a') as out:
    def event(data):
        out.write(json.dumps(data)+'\n')
        out.flush()
    event(dict(id={'started':{}},started=dict(uuid=str(uuid.uuid4()),command='test')))
    for label in requested:
        target = dict(label=label,configuration={'id':'native-config'})
        result = dict(target,run=1,shard=1,attempt=1)
        verdict = 'FAILED' if failing else 'PASSED'
        event(dict(id={'targetConfigured':{'label':label}},children=[{'targetCompleted':target}],configured=dict(targetKind='fixture_check_test rule',testSize='SMALL')))
        event(dict(id={'targetCompleted':target},children=[{'testResult':result},{'testSummary':target}],completed={'success':True}))
        outputs = ([dict(name='test.outputs_manifest__ANNOTATIONS',contents=base64.b64encode(b'INCOMPLETE: fixture missing setup\n').decode())]
                   if mode == 'action-annotation' else [])
        event(dict(id={'testResult':result},testResult=dict(status=verdict,executionInfo={'exitCode':1 if failing else 0},testActionOutput=outputs)))
        if mode == 'interrupted-fail' and failing:
            interrupt(True)
        event(dict(id={'testSummary':target},testSummary=dict(overallStatus=verdict,totalRunCount=1,runCount=1,attemptCount=1,shardCount=1)))
    event(dict(id={'buildFinished':{}},finished={'exitCode':{'code':3 if failing else 0}},lastMessage=True))
sys.exit(3 if failing else 1 if first and mode in ('exit-one-no-failure','action-exit-one') else 0)
'''
RUNTIME = r'''#!/usr/bin/env python3
import fcntl
import json
import os
from pathlib import Path
import shutil
import sys
assert sys.argv[1:] == ['runner']
bounded = os.path.realpath(Path(__file__).parent.parent/'bounded')
assert all(os.path.realpath(part) != bounded for part in os.environ['PATH'].split(os.pathsep))
record = {name:os.environ.get(name) for name in ('PATH','GIT_TEMPLATE_DIR')}
with Path(os.environ['PROBE_RUNNER_TEMP']+'.lock').open('a') as lock:
    try:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        record['locked'] = False
    except BlockingIOError:
        record['locked'] = True
if os.environ.get('PROBE_RUNTIME_LOG'):
    with Path(os.environ['PROBE_RUNTIME_LOG']).open('a') as output:
        output.write(json.dumps(record)+'\n')
projected = Path('case').read_text().strip().startswith('runtime-cache') and os.environ.get('GIT_TEMPLATE_DIR')
context = Path(projected)/'runtime-context.json' if projected else Path(os.environ.get('PROBE_RUNTIME_CONTEXT','runtime-context.json'))
values = json.loads(context.read_text())
if values is None:
    sys.exit(9)
if projected:
    values['LEGION_RUNNER_TOOLS'] += ':'+Path(shutil.which('ar')).read_bytes().hex()
for name, value in values.items():
    print(name+'='+value)
'''
BOOTSTRAP = r'''setup_bazel_install() {
  [ "$#" -eq 5 ] || return 2
  [ "$(cat "$1/case")" != failed-setup ] || return 7
  [ ! -e "$1/PREPFAIL" ] || return 7
  [ "$(cat "$1/.bazelversion")" = fixture-bazel-pin ] || return 8
  mkdir -p "$2" "$3"
  cp "$1/stand-in-bazel" "$2/bazel"
  cp "$1/stand-in-diff" "$2/bazel-diff"
  chmod +x "$2/bazel" "$2/bazel-diff"
  export PATH="$2:$PATH" BAZELISK_HOME="$3" BAZELISK_VERIFY_SHA256=fixture-digest
}
'''
DIFF = r'''#!/usr/bin/env python3
from pathlib import Path
import os
import sys
args = sys.argv[1:]
with open(os.environ['PROBE_AFFECTED'],'a') as out:
    out.write(' '.join(args)+'\n')
if Path('case').read_text().strip() == 'failed-affected':
    sys.exit(8)
if args[0] == 'generate-hashes':
    Path(args[-1]).write_text('{}')
else:
    Path(args[args.index('--output')+1]).write_text('//.github/ci/jobs:lint_steps\n//later:quality\n//slow:suite\n')
'''


def write(root, name, body, executable=False):
    path = root/name
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(body)
    if executable:
        path.chmod(0o755)


def fixture(root, mode):
    for name in FILES:
        path = root/name
        path.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPO/name,path)
    for name, body in (('stand-in-bazel',BAZEL),('stand-in-diff',DIFF),('stand-in-runtime',RUNTIME)):
        write(root,name,body,True)
    write(root,'.github/actions/setup-bazel/bootstrap.sh',BOOTSTRAP)
    write(root,'MODULE.bazel','module(name = "fixture")\n')
    write(root,'.bazelversion','fixture-bazel-pin\n')
    write(root,'.github/ci-tools.yaml','# fixture tools\n')
    write(root,'.github/ci-images.yaml','# fixture images\n')
    write(root,'runtime-context.json',json.dumps(dict(LEGION_RUNNER_TOOLS='fixture-runner',
        LEGION_SERVICE_IMAGES='fixture-empty-images',LEGION_SERVICE_SETTINGS='fixture-empty-settings')))
    write(root,'source.txt','base-source\n')
    write(root,'case',mode+'\n')
    write(root,'.github/ci/pull-request-held-back.json',json.dumps({} if mode=='push' else {'slow':None}))
    router = dict(name='CI',jobs={
        'changes':dict(**{'runs-on':'ubuntu-24.04'},outputs={
            'text_checks':'${{ steps.select.outputs.text_checks }}','slow':'${{ steps.select.outputs.slow }}',
            'bazel_units':'${{ steps.select.outputs.bazel_units }}','planner_failed':'${{ steps.select.outputs.planner_failed }}'}),
        'lint':dict(needs='changes',uses='./.github/workflows/ci-job-lint.yaml',
                    **{'if':"!cancelled() && !github.event.pull_request.draft",'with':{'ci-ok-changes':'${{ toJSON(needs.changes) }}'}}),
        'text-checks':dict(needs='changes',uses='./.github/workflows/ci-job-text-checks.yaml',
                    **{'if':"needs.changes.outputs.text_checks == 'true'",'with':{'ci-ok-changes':'${{ toJSON(needs.changes) }}'}}),
        'slow':dict(needs='changes',uses='./.github/workflows/ci-job-slow.yaml',
                    **{'if':"needs.changes.outputs.slow == 'true' && github.event_name != 'pull_request'",'with':{'ci-ok-changes':'${{ toJSON(needs.changes) }}'}})})
    configs = []
    for caller, prefix in ((('lint','checks'),) if mode=='push' else (('lint','checks'),('text-checks','later'),('slow','slow'))):
        setup = dict(uses='./.github/actions/setup-bazel',**{'with':{}})
        if mode == 'no-host-go' and caller == 'text-checks':
            setup['with']['export-go-env'] = 'true'
        step = dict(uses='./.github/actions/bazel-test',**{'with':{'job':caller,'unit':caller,'workflow':'${{ job.workflow_file_path }}','changes':'${{ inputs.ci-ok-changes }}'}})
        if caller == 'lint':
            step['env'] = dict(PRECEDENCE='step',FORWARDED='step-value')
        if caller == 'text-checks' and mode in ('quality-output','untagged-output'):
            step['env'] = dict(NEEDED='${{ steps.other.outputs.filter }}')
        if caller == 'text-checks' and mode == 'untagged-admission':
            step['if'] = "steps.file-store.outcome == 'success'"
        if caller == 'text-checks' and mode.startswith('runner-temp'):
            path = '${{ runner.temp }}/go-build-darwin' if mode != 'runner-temp-outside' else str(root/'cache/runner-temp-outside')
            step['env'] = dict(GOCACHE=path)
        steps = [setup]
        if mode == 'plain-step':
            steps += [dict(name='Preparation',run='echo install'),dict(name='Check the '+caller+' fixture',env={'CHECK_CLASS':'quality'},run='echo check')]
        if caller == 'text-checks' and mode in ('runner-temp-restored','runner-temp-outside','runner-temp-skipped-restore'):
            steps.append(dict(uses='actions/cache/restore@fixture',**{'with':{'path':path+'\n${{ runner.temp }}/ci-unit-openapi'}}))
            if mode == 'runner-temp-skipped-restore':
                steps[-1]['if'] = False
        steps.append(step)
        if caller == 'lint' and mode == 'repeated-failures':
            steps.append(json.loads(json.dumps(step)))
        if caller == 'text-checks' and mode == 'runner-temp-late-restore':
            steps.append(dict(uses='actions/cache/restore@fixture',**{'with':{'path':path}}))
        job = {'runs-on':'ubuntu-24.04','timeout-minutes':10,'env':{'CONFIGURED_GROUP':caller+'/'+caller},'steps':steps}
        document = {'on':{'workflow_call':{'inputs':{'ci-ok-changes':{'type':'string'}}}},'jobs':{caller:job}}
        if caller == 'lint':
            document['env'] = dict(PRECEDENCE='workflow',FORWARDED='workflow-value')
            job['env']['PRECEDENCE'] = 'job'
        write(root,'.github/workflows/ci-job-'+caller+'.yaml',yaml.safe_dump(document,sort_keys=False))
        flags = ['--config=workflow-quality','--test_env=FORWARDED',r'--test_arg=\literal'] if caller == 'lint' else ['--config=later','--test_env=CI_BASE_SHA']
        if mode.startswith('action-'):
            flags.extend(['--config=quality','--keep_going'])
        configs.append(dict(name=caller,architecture='x86-64',execution='bazel',command='test',flags=flags,
            startup_flags=['--host_jvm_args=-Xmx1g'] if caller == 'lint' else [],
            executor=dict(workflow='.github/workflows/ci-job-'+caller+'.yaml',job=caller,matrix=[{}],deadline_minutes=10,runner='ubuntu-24.04'),
            pattern_sets=[dict(**{'from':caller+'/'+caller},patterns=['//'+prefix+'/...'])]))
    if mode=='push':
        router['jobs']={name:value for name,value in router['jobs'].items() if name in ('changes','lint')}
    write(root,'.github/workflows/ci.yaml',yaml.safe_dump(router,sort_keys=False))
    write(root,'.github/ci/configurations.json',json.dumps(dict(configurations=configs)))


if len(sys.argv) == 5 and sys.argv[2] == '--fixture':
    fixture(Path(sys.argv[3]),sys.argv[4])
    raise SystemExit(0)


class ConsumerBoundary(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.work = tempfile.TemporaryDirectory(prefix='prepush test.')
        cls.addClassCleanup(cls.work.cleanup)
        cls.root = Path(cls.work.name)
        cls.tools = {}
        for name, variable in (('bazel-shards','PREPUSH_TEST_BAZEL_SHARDS'),('bazel-cache','PREPUSH_TEST_BAZEL_CACHE')):
            supplied = os.environ.get(variable)
            path = Path(supplied) if supplied else REPO/f'tools/bazelci/cmd/{name}/{name}_/{name}'
            if not path.is_file():
                path = cls.root/name
                subprocess.run(['go','-C',str(REPO/'tools'),'build','-o',str(path),'./bazelci/cmd/'+name],check=True)
            cls.tools[name] = str(path.resolve())

    def repo(self, mode):
        root = self.root/(self.id().split('.')[-1]+'-'+mode)
        root.mkdir()
        fixture(root,mode)
        home, scratch = root/'home',root/'scratch-parent'
        home.mkdir(); scratch.mkdir()
        self.env = dict(PATH=os.environ['PATH'],HOME=str(home),TMPDIR=str(root),GIT_CONFIG_NOSYSTEM='1',
            GIT_CONFIG_GLOBAL='/dev/null',GIT_ALLOW_PROTOCOL='file',GIT_TERMINAL_PROMPT='0',
            GIT_AUTHOR_NAME='Fixture',GIT_AUTHOR_EMAIL='fixture@example.invalid',
            GIT_COMMITTER_NAME='Fixture',GIT_COMMITTER_EMAIL='fixture@example.invalid',
            PREPUSH_CACHE=str(root/'cache'),PREPUSH_SCRATCH_PARENT=str(scratch),PREPUSH_FAILURE_MARKER=str(root/'failures'),
            PROBE_LOG=str(root/'bazel.jsonl'),PROBE_AFFECTED=str(root/'affected.log'),PROBE_RUNTIME_LOG=str(root/'runtime.jsonl'),
            PROBE_SHARDS=self.tools['bazel-shards'],PROBE_NATIVE=self.tools['bazel-cache'],
            PROBE_RUNNER_TEMP=str(root/'cache/runner-temp'),PREPUSH_TEST_EVIDENCE=str(root/'evidence'),
            PREPUSH_EVIDENCE_DIR=str(root/'evidence'),PROBE_INCREMENTAL=str(root/'incremental'),PROBE_INTERRUPT=str(root/'interrupt'))
        self.current = root
        self.git('init','-q'); self.git('add','-A'); self.git('commit','-qm','base'); self.git('tag','base')
        self.base = self.git('rev-parse','HEAD')
        write(root,'tip.txt','default branch moved on\n')
        self.git('add','tip.txt'); self.git('commit','-qm','tip'); self.git('tag','tip')
        self.tip = self.git('rev-parse','HEAD')
        self.git('reset','-q','--hard','base')
        write(root,'source.txt','committed-head\n')
        self.git('add','source.txt'); self.git('commit','-qm','head')
        self.head = self.git('rev-parse','HEAD')
        return root

    def git(self,*args):
        return subprocess.check_output(['git','-C',str(self.current),*args],env=self.env,text=True,stderr=subprocess.DEVNULL).strip()

    def run_consumer(self,ref='tip',**extra):
        root = self.current
        for name in ('failures','bazel.jsonl','affected.log','runtime.jsonl'):
            (root/name).unlink(missing_ok=True)
        evidence = Path(self.env['PREPUSH_EVIDENCE_DIR'])
        if evidence.exists():
            shutil.rmtree(evidence)
        result = subprocess.run(['bash',str(REPO/'bazel/prepush.sh'),self.head,ref],cwd=root,
                                env={**self.env,**extra},capture_output=True,text=True,timeout=40)
        self.assertEqual(result.stdout,'',result.stdout)
        self.rows = [json.loads(line) for line in (root/'bazel.jsonl').read_text().splitlines()] if (root/'bazel.jsonl').exists() else []
        self.tests = [row for row in self.rows if row['command']=='test']
        self.probes = [json.loads(line) for line in (root/'runtime.jsonl').read_text().splitlines()] if (root/'runtime.jsonl').exists() else []
        self.out = result.stderr
        return result.returncode

    def runtime_context(self,name,runner,tool='same-tool'):
        root=self.current
        directory=root/'host'/name
        response=json.loads((root/'runtime-context.json').read_text())
        response['LEGION_RUNNER_TOOLS']=runner
        write(root,'host/'+name+'/templates/runtime-context.json',json.dumps(response))
        write(root,'host/'+name+'/bin/ar','#!/bin/sh\n# '+tool+'\nexit 0\n',True)
        return dict(PATH=str(directory/'bin')+os.pathsep+self.env['PATH'],GIT_TEMPLATE_DIR=str(directory/'templates'))

    def project_runtime(self,first,later):
        for caller,context in zip(('lint','text-checks'),(first,later)):
            workflow='.github/workflows/ci-job-'+caller+'.yaml'
            document=yaml.safe_load((self.current/workflow).read_text())
            document['jobs'][caller]['steps'][-1].setdefault('env',{}).update(context)
            write(self.current,workflow,yaml.safe_dump(document,sort_keys=False))
            self.git('add',workflow)
        self.git('commit','-qm','projected runtime context')
        self.head=self.git('rev-parse','HEAD')

    def reset_failure(self,store='output-base'):
        if store=='output-base':
            return dict(PROBE_EXPUNGE_FAIL=str(self.current/'cache/output-base'))
        root=self.current
        write(root,'fail-reset/sitecustomize.py',
              "import os,shutil\noriginal=shutil.rmtree\n"
              "def refuse(path,*args,**kwargs):\n"
              " if os.fspath(path)==os.environ.get('PROBE_RESET_FAIL'):\n"
              "  raise OSError('fixture reset refused')\n"
              " return original(path,*args,**kwargs)\n"
              "shutil.rmtree=refuse\n")
        return dict(PYTHONPATH=str(root/'fail-reset'),PROBE_RESET_FAIL=str(root/'cache'/store))

    def test_isolation_and_exact_invocations(self):
        root = self.repo('pass')
        write(root,'source.txt','dirty-index\n'); self.git('add','source.txt')
        for name in ('bazel/prepush.sh','.github/actions/setup-bazel/bootstrap.sh','.github/workflows/ci.yaml','.bazelversion'):
            write(root,name,'caller noise\n')
        contexts = dict(GIT_DIR=str(root/'foreign'),GIT_WORK_TREE=str(root/'foreign'),GIT_INDEX_FILE=str(root/'foreign/index'),
            GIT_OBJECT_DIRECTORY=str(root/'foreign/objects'),GIT_ALTERNATE_OBJECT_DIRECTORIES=str(root/'foreign/objects'),
            GIT_COMMON_DIR=str(root/'foreign'),GIT_PREFIX='foreign/',GIT_CONFIG_PARAMETERS='invalid-context')
        caller_temp=root/'caller-runner-temp'; caller_temp.mkdir()
        (caller_temp/'sentinel').write_text('caller scratch stays untouched\n')
        caller_output=root/'caller-output'
        self.assertEqual(self.run_consumer(**contexts,GIT_CONFIG_COUNT='1',GIT_CONFIG_KEY_0='fixture.kept',GIT_CONFIG_VALUE_0='kept',
            GITHUB_EVENT_NAME='merge_group',GITHUB_ACTIONS='true',CI='true',GITHUB_EVENT_PATH='/nonexistent',
            RUNNER_TEMP=str(caller_temp),GITHUB_OUTPUT=str(caller_output)),0,self.out)
        self.assertEqual((caller_temp/'sentinel').read_text(),'caller scratch stays untouched\n')
        self.assertEqual(list(caller_temp.iterdir()),[caller_temp/'sentinel'])
        self.assertFalse(caller_output.exists())
        self.assertEqual([row['requested'] for row in self.tests],[['//checks:quality'],['//later:quality']])
        self.assertTrue(all(row['env'][name] is None for row in self.tests for name in
                            ('LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS')))
        self.assertTrue(all(row['head']==self.head and row['source']=='committed-head' and row['cwd']!=str(root)
                            for row in self.rows if row['command']!='clean'))
        self.assertEqual([row['head'] for row in self.rows if row['command']=='clean'],[self.base,self.head])
        self.assertTrue(all(all(value is None for value in row['git_context'].values()) for row in self.rows))
        self.assertTrue(all(row['git_runtime']==dict(GIT_CONFIG_COUNT='1',GIT_CONFIG_KEY_0='fixture.kept',
                            GIT_CONFIG_VALUE_0='kept',GIT_TERMINAL_PROMPT='0') for row in self.rows))
        import shlex
        for row in self.rows:
            rc=[shlex.split(line) for line in row['rc'].splitlines()]
            self.assertEqual(rc,[['common','--disk_cache='+str(root/'cache/disk-cache')],
                                 ['common','--repository_cache='+str(root/'cache/repository-cache')]])
        first, later = self.tests
        self.assertEqual(first['env']['PRECEDENCE'],'step'); self.assertEqual(first['env']['FORWARDED'],'step-value')
        self.assertEqual(later['env']['CI_BASE_SHA'],self.base); self.assertNotEqual(self.base,self.tip)
        self.assertTrue(all(row['env'][name] is None for row in self.tests for name in ('RUNNER_TEMP','GITHUB_EVENT_NAME','GITHUB_ACTIONS','CI','GITHUB_OUTPUT')))
        self.assertTrue(all(row['locked'] for row in self.tests))
        self.assertTrue(all('--config=quality' in row['argv'] and '--keep_going' in row['argv'] for row in self.tests))
        self.assertEqual(len({word for row in self.rows for word in row['argv'] if word.startswith('--output_base=')}),1)
        for row in self.tests:
            for flag in ('--execution_log_compact_file=','--profile=','--build_event_json_file=','--target_pattern_file='):
                self.assertEqual(sum(word.startswith(flag) for word in row['argv']),1)
            self.assertTrue(all(row['env'][name] == value for name,value in (('HEAD',self.head),('BASE',self.base))))
        sys.path.insert(0,str(REPO/'bazel'))
        from bazel_patterns import workflow_runtime_id
        for row,caller in zip(self.tests,('lint','text-checks')):
            workflow='.github/workflows/ci-job-'+caller+'.yaml'
            self.assertEqual(row['env']['LEGION_TEST_RUNTIME_ID'],workflow_runtime_id(root,workflow))
        plan=json.loads((root/'evidence/select/configured-plan.json').read_text())
        self.assertEqual((plan['head'],plan['ci_base_sha'],plan['event'],plan['registry_mode']),(self.head,self.base,'','head'))
        self.assertTrue(all((root/'evidence/groups'/str(number)/name).stat().st_size
                            for number in (1,2) for name in ('targets.txt','bep.json','profile.json.gz','execution-log.binpb.zst','verdict.json','argv')))
        self.assertEqual(len(self.git('worktree','list','--porcelain').split('worktree '))-1,1)
        self.assertFalse(list((root/'scratch-parent').iterdir()))

    def test_final_launcher_context_guards_both_result_stores(self):
        for axis in ('path','templates'):
            with self.subTest(axis=axis):
                root=self.repo('runtime-cache-'+axis)
                initial=self.runtime_context('initial','initial-runner','initial-tool')
                first=self.runtime_context('first','runner-a','tool-a')
                later=self.runtime_context('later','runner-a' if axis=='path' else 'runner-b',
                                           'tool-b' if axis=='path' else 'tool-a')
                self.project_runtime(first,later)
                self.env.update(initial)
                for name in ('disk-cache','output-base'):
                    write(root,'cache/'+name+'/synthetic-result','FAILED\n')
                disk_entry=root/'cache/disk-cache/cas/aa/synthetic-blob'
                disk_entry.parent.mkdir(parents=True)
                disk_entry.write_text('stale cache entry\n')
                disk_entry.chmod(0o444)
                disk_entry.parent.chmod(0o555)
                outside=root/'caller-cache'
                outside.mkdir()
                (outside/'sentinel').write_text('unowned cache stays read-only\n')
                (outside/'sentinel').chmod(0o444)
                outside.chmod(0o555)
                outside_state={path:(path.stat().st_dev,path.stat().st_ino,path.stat().st_mode)
                               for path in (outside,outside/'sentinel')}
                (root/'cache/disk-cache/unowned').symlink_to(outside,target_is_directory=True)
                (root/'cache/disk-cache/unowned-file').symlink_to(outside/'sentinel')
                outputs=root/'cache/output-base/execroot/fixture/bazel-out/k8-fastbuild/testlogs/checks/quality/test.outputs'
                outputs.mkdir(parents=True)
                (outputs/'sentinel').write_text('stale output\n')
                (outputs/'sentinel').chmod(0o444)
                outputs.chmod(0o555)
                # No-base planning cannot expunge the output-base sentinel before the guard.
                self.assertEqual(self.run_consumer(''),3,self.out)
                self.assertEqual([row['requested'] for row in self.tests],[['//checks:quality'],['//later:quality']])
                self.assertTrue(all(row['cached_results']=={'disk-cache':None,'output-base':None} for row in self.tests))
                self.assertTrue(all(not row['read_only_outputs'] and not row['read_only_disk_entry']
                                    and not row['read_only_disk_directory'] for row in self.tests))
                self.assertEqual([{name:probe[name] for name in ('PATH','GIT_TEMPLATE_DIR')} for probe in self.probes],
                                 [{name:row['env'][name] for name in ('PATH','GIT_TEMPLATE_DIR')} for row in self.tests])
                self.assertTrue(all(probe['locked'] for probe in self.probes))
                self.assertTrue(all(row['env']['PATH']!=self.env['PATH'] for row in self.tests))
                resets=[row for row in self.rows if row['command']=='clean']
                self.assertEqual([row['head'] for row in resets],[self.head,self.head])
                self.assertTrue(all(row['read_only_outputs'] and row['read_only_disk_entry']
                                    and row['read_only_disk_directory'] for row in resets))
                self.assertEqual((outside/'sentinel').read_text(),'unowned cache stays read-only\n')
                self.assertEqual({path:(path.stat().st_dev,path.stat().st_ino,path.stat().st_mode)
                                  for path in outside_state},outside_state)
                self.assertEqual(len({word for row in self.rows for word in row['argv'] if word.startswith('--output_base=')}),1)

    def test_unchanged_runtime_identity_adds_no_result_store_reset(self):
        root=self.repo('runtime-cache-same')
        initial=self.runtime_context('initial','initial-runner','initial-tool')
        context=self.runtime_context('selected','selected-runner')
        self.project_runtime(context,context)
        self.env.update(initial)
        stores=('disk-cache','output-base')
        protected=('cache/runner-temp.lock','cache/repository-cache/sentinel','cache/tools/sentinel',
                   'cache/evidence/retained/sentinel','cache/go-caches/go-build/sentinel',
                   'cache/runner-temp-outside/sentinel','caller-cache/sentinel')
        for name in protected:
            write(root,name,'preserved\n')
        identities={name:((root/name).stat().st_dev,(root/name).stat().st_ino) for name in protected}
        cache_identity=((root/'cache').stat().st_dev,(root/'cache').stat().st_ino)
        rows=[]
        for cached,status in ((None,3),('FAILED',1)):
            with self.subTest(cached=cached):
                for name in stores:
                    write(root,'cache/'+name+'/synthetic-result','FAILED\n')
                self.assertEqual(self.run_consumer(''),status,self.out)
                self.assertEqual([row['requested'] for row in self.tests],[['//checks:quality'],['//later:quality']])
                self.assertEqual(self.tests[0]['cached_results'],dict.fromkeys(stores,cached))
                self.assertEqual(self.tests[1]['cached_results'],dict.fromkeys(stores,cached or 'PASSED'))
                self.assertTrue(all(probe['locked'] for probe in self.probes))
                self.assertEqual([row['head'] for row in self.rows if row['command']=='clean'],
                                 [self.head] if cached is None else [])
                rows.extend(self.rows)
        self.assertEqual(self.run_consumer(),1,self.out)
        self.assertEqual([row['head'] for row in self.rows if row['command']=='clean'],[self.base])
        self.assertEqual(self.tests[0]['cached_results'],{'disk-cache':'FAILED','output-base':None})
        self.assertEqual(self.tests[1]['cached_results'],{'disk-cache':'FAILED','output-base':'PASSED'})
        rows.extend(self.rows)
        for name in protected:
            self.assertEqual((root/name).read_text(),'preserved\n')
            self.assertEqual(((root/name).stat().st_dev,(root/name).stat().st_ino),identities[name])
        self.assertEqual(((root/'cache').stat().st_dev,(root/'cache').stat().st_ino),cache_identity)
        self.assertEqual(len({word for row in rows for word in row['argv'] if word.startswith('--output_base=')}),1)
        self.assertTrue(all(row['env'][name] is None for row in rows if row['command']=='test' for name in
                            ('LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS')))

    def test_incomplete_runtime_identity_cannot_bind_results(self):
        for mode in ('missing','empty','malformed','failed'):
            with self.subTest(mode=mode):
                root=self.repo('runtime-cache-'+mode)
                response=json.loads((root/'runtime-context.json').read_text())
                context=root/'host-context.json'
                context.write_text(json.dumps(response))
                self.env['PROBE_RUNTIME_CONTEXT']=str(context)
                self.assertEqual(self.run_consumer(''),3,self.out)
                stores=('disk-cache','output-base')
                for name in stores:
                    write(root,'cache/'+name+'/synthetic-result','FAILED\n')
                invalid=dict(response)
                if mode=='missing':
                    del invalid['LEGION_RUNNER_TOOLS']
                elif mode=='empty':
                    invalid['LEGION_RUNNER_TOOLS']=''
                elif mode=='malformed':
                    invalid['LEGION_RUNNER_TOOLS']='fixture-runner\nmalformed'
                elif mode=='failed':
                    invalid=None
                context.write_text(json.dumps(invalid))
                self.assertEqual(self.run_consumer(''),3,self.out)
                self.assertFalse(self.tests)
                self.assertFalse((root/'cache/runner-inputs').exists())
                context.write_text(json.dumps(response))
                self.assertEqual(self.run_consumer(''),3,self.out)
                self.assertEqual([row['requested'] for row in self.tests],[['//checks:quality'],['//later:quality']])
                self.assertEqual(self.tests[0]['cached_results'],dict.fromkeys(stores,None))
                self.assertEqual(self.tests[1]['cached_results'],dict.fromkeys(stores,'PASSED'))

    def test_runtime_reset_failure_cannot_start_native_work(self):
        for store in ('output-base','disk-cache'):
            with self.subTest(store=store):
                root=self.repo('runtime-cache-reset-failure-'+store)
                context=root/'host-context.json'
                response=json.loads((root/'runtime-context.json').read_text())
                context.write_text(json.dumps(response))
                self.env['PROBE_RUNTIME_CONTEXT']=str(context)
                self.assertEqual(self.run_consumer(''),3,self.out)
                stores=('disk-cache','output-base')
                for name in stores:
                    write(root,'cache/'+name+'/synthetic-result','FAILED\n')
                response['LEGION_RUNNER_TOOLS']='changed-runner'
                context.write_text(json.dumps(response))
                self.assertEqual(self.run_consumer(**self.reset_failure(store)),3,self.out)
                self.assertFalse(self.tests)
                self.assertFalse((root/'cache/runner-inputs').exists())
                self.assertIn('prepush: group 1: INCOMPLETE',self.out)
                self.assertNotIn('prepush: group 1: PASS',self.out)
                self.assertNotIn('prepush: PASS',self.out)
                self.assertEqual(self.run_consumer(''),3,self.out)
                self.assertEqual(self.tests[0]['cached_results'],dict.fromkeys(stores,None))
                self.assertEqual(self.tests[1]['cached_results'],dict.fromkeys(stores,'PASSED'))

    def test_runtime_guard_failure_preserves_earlier_native_failure(self):
        for failure in ('probe','output-base','disk-cache'):
            with self.subTest(failure=failure):
                root=self.repo('runtime-cache-prior-fail-'+failure)
                first=self.runtime_context('first','runner-a')
                later=self.runtime_context('later','runner-b')
                self.project_runtime(first,first)
                self.assertEqual(self.run_consumer(''),3,self.out)
                for name in ('disk-cache','output-base'):
                    write(root,'cache/'+name+'/synthetic-result','FAILED\n')
                if failure=='probe':
                    (Path(later['GIT_TEMPLATE_DIR'])/'runtime-context.json').write_text('null')
                self.project_runtime(first,later)
                extra={} if failure=='probe' else self.reset_failure(failure)
                self.assertEqual(self.run_consumer('',**extra),1,self.out)
                self.assertEqual([row['requested'] for row in self.tests],[['//checks:quality']])
                records=[json.loads(line) for line in (root/'failures').read_text().splitlines()]
                self.assertEqual({record['label'] for record in records},{'//checks:quality'})

    def test_no_ref_missing_ref_orphan(self):
        for mode in ('no-ref','missing-ref','orphan'):
            with self.subTest(mode=mode):
                root=self.repo(mode)
                ref='' if mode=='no-ref' else 'missing'
                if mode=='orphan':
                    tree=self.git('rev-parse','HEAD^{tree}')
                    oid=subprocess.check_output(['git','-C',str(root),'commit-tree',tree,'-m','orphan'],env=self.env,text=True).strip()
                    self.git('update-ref','refs/tags/orphan',oid); ref='orphan'
                self.assertEqual(self.run_consumer(ref),3,self.out)
                self.assertTrue(self.tests)
                self.assertTrue(all(row['env']['CI_COMPARISON_KIND']=='none' and row['env']['CI_BASE_SHA'] is None for row in self.tests))
                self.assertIn('prepush: no B:',self.out)
                self.assertTrue(all(row['env']['BASE']=='' and row['env']['NO_BASE_REASON'] for row in self.tests))
                plan=json.loads((root/'evidence/select/configured-plan.json').read_text())
                self.assertEqual(plan['comparison']['kind'],'none')
                self.assertFalse(plan.get('ci_base_sha'))
                self.assertFalse((root/'affected.log').exists())

    def test_preparation_and_missing_evidence(self):
        for mode in ('failed-setup','failed-reader','failed-affected','failed-query','exit-one-no-failure'):
            with self.subTest(mode=mode):
                self.repo(mode)
                self.assertEqual(self.run_consumer(),3,self.out)
                self.assertNotIn('prepush: FAIL',self.out)
                if mode!='exit-one-no-failure': self.assertFalse(self.tests)
        root=self.repo('cache-file')
        write(root,'cache','not a directory')
        self.assertEqual(self.run_consumer(),3,self.out); self.assertFalse(self.rows)
        for name in ('cache','cache/disk-cache','cache/output-base'):
            with self.subTest(symlink=name):
                root=self.repo('symlink-'+name.replace('/','-'))
                outside=root/'unowned'
                outside.mkdir()
                (outside/'sentinel').write_text('unowned tree stays unchanged\n')
                (outside/'sentinel').chmod(0o444)
                outside.chmod(0o555)
                before={path:(path.stat().st_dev,path.stat().st_ino,path.stat().st_mode)
                        for path in (outside,outside/'sentinel')}
                target=root/name
                if name!='cache':
                    write(root,'cache/runner-inputs','previous-binding\n')
                target.parent.mkdir(parents=True,exist_ok=True)
                target.symlink_to(outside,target_is_directory=True)
                self.assertEqual(self.run_consumer(),3,self.out)
                self.assertFalse(self.rows)
                self.assertFalse(self.probes)
                self.assertEqual(list(outside.iterdir()),[outside/'sentinel'])
                if name!='cache':
                    self.assertFalse((root/'cache/runner-inputs').exists())
                self.assertEqual((outside/'sentinel').read_text(),'unowned tree stays unchanged\n')
                self.assertEqual({path:(path.stat().st_dev,path.stat().st_ino,path.stat().st_mode)
                                  for path in before},before)

    def test_native_failure_and_failure_over_incomplete(self):
        for mode in ('failed-check','fail-then-incomplete','docker-fail'):
            with self.subTest(mode=mode):
                root=self.repo(mode)
                self.assertEqual(self.run_consumer(),1,self.out)
                self.assertIn('prepush: FAIL',self.out)
                records=[json.loads(line) for line in (root/'failures').read_text().splitlines()]
                self.assertEqual({record['label'] for record in records},{'//checks:quality'})
                self.assertIn('prepush: //checks:quality: FAIL;',self.out)

    def test_repeated_invocations_preserve_and_aggregate_native_records_once(self):
        root=self.repo('repeated-failures')
        self.assertEqual(self.run_consumer(),1,self.out)
        self.assertEqual([row['requested'] for row in self.tests],
                         [['//checks:quality'],['//checks:quality'],['//later:quality']])
        records=[json.loads(line) for line in (root/'failures').read_text().splitlines()]
        self.assertEqual(len(records),2,records)
        self.assertEqual({record['label'] for record in records},{'//checks:quality'})
        group=root/'evidence/groups/1'
        self.assertTrue((group/'native-failures').stat().st_size)
        self.assertTrue(all((group/('invocation-'+str(number))/'native-failures').stat().st_size for number in (1,2)))

    def test_nonlocal_unknown_and_docker_controls(self):
        for mode, status, count in (('untagged',0,1),('untagged-output',0,0),('untagged-admission',0,0),
                                    ('quality-output',3,1),('no-host-go',3,1),('docker',3,1),('plain-step',3,2)):
            with self.subTest(mode=mode):
                root=self.repo(mode)
                extra={}
                if mode=='no-host-go':
                    bin=root/'no-go'; bin.mkdir()
                    for part in os.environ['PATH'].split(os.pathsep):
                        directory=Path(part)
                        if directory.is_dir():
                            for source in directory.iterdir():
                                target=bin/source.name
                                if source.name!='go' and source.is_file() and os.access(source,os.X_OK) and not target.exists():
                                    target.symlink_to(source.resolve())
                    extra['PATH']=str(bin)
                self.assertEqual(self.run_consumer(**extra),status,self.out)
                self.assertEqual(len(self.tests),count,self.out)
                if mode.startswith('untagged'): self.assertIn('CI/builds work: //later:quality',self.out)
                if mode in ('untagged-output','untagged-admission'):
                    self.assertIn('CI/builds work: //checks:quality',self.out)
                    self.assertNotIn('INCOMPLETE',self.out)
                    self.assertFalse(self.probes)
                    self.assertFalse(any(row['command']=='build' and target in row['argv']
                                         for row in self.rows for target in
                                         ('//tools/bazelci/cmd/bazel-cache','//tools/bazelci/cmd/runtime-inputs')))
                if mode=='quality-output': self.assertIn('steps.other.outputs.filter',self.out)
                if mode=='docker': self.assertIn('needs Docker',self.out)
                if mode=='plain-step':
                    self.assertIn('not run here: lint/Check the lint fixture',self.out)
                    self.assertNotIn('not run here: slow/Check',self.out)

    def test_runner_temp_and_restore_position(self):
        for mode in ('runner-temp','runner-temp-restored','runner-temp-late-restore','runner-temp-outside','runner-temp-skipped-restore'):
            with self.subTest(mode=mode):
                root=self.repo(mode)
                rt=root/'cache/runner-temp'; rt.mkdir(parents=True)
                write(root,'cache/runner-temp/ci-unit-openapi/receipt','not a Go cache\n')
                outside=root/'cache/runner-temp-outside'
                if mode=='runner-temp-outside':
                    outside.mkdir()
                    (outside/'sentinel').write_text('outside cache stays untouched\n')
                    outside_inode=(outside.stat().st_dev,outside.stat().st_ino)
                write(root,'cache/runner-temp/planted','stale')
                self.assertEqual(self.run_consumer(),0,self.out)
                later=self.tests[1]
                self.assertFalse(later['planted']); self.assertTrue(later['locked']); self.assertFalse(later['receipt'])
                self.assertEqual(later['go_cache_link'],mode=='runner-temp-restored')
                self.assertEqual(later['sentinel'],'outside cache stays untouched\n' if mode=='runner-temp-outside' else None)
                if mode=='runner-temp-outside':
                    self.assertEqual((outside.stat().st_dev,outside.stat().st_ino),outside_inode)
                self.assertFalse((root/'cache/go-caches/ci-unit-openapi').exists())
                previous=later['env']['GOCACHE']
                self.assertEqual(self.run_consumer(PREPUSH_SCRATCH_PARENT=str(root)),0,self.out)
                self.assertEqual(self.tests[1]['env']['GOCACHE'],previous)
                self.assertEqual(self.tests[1]['sentinel'],
                    'outside cache stays untouched\n' if mode=='runner-temp-outside' else
                    'written by the first run\n' if mode=='runner-temp-restored' else None)

    def test_runner_temp_lock_precedes_bazel(self):
        root=self.repo('lock')
        cache=root/'cache'; cache.mkdir()
        lock=(cache/'runner-temp.lock').open('a')
        self.addCleanup(lock.close)
        fcntl.flock(lock,fcntl.LOCK_EX)
        process=subprocess.Popen(['bash',str(REPO/'bazel/prepush.sh'),self.head,'tip'],cwd=root,env=self.env,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
        self.addCleanup(lambda: process.poll() is not None or process.kill())
        seen=b''
        while b'waiting for ' not in seen:
            self.assertTrue(select.select([process.stderr],[],[],20)[0],'no lock-wait diagnostic')
            chunk=os.read(process.stderr.fileno(),65536)
            self.assertTrue(chunk,'consumer ended before waiting')
            seen+=chunk
        self.assertFalse((root/'bazel.jsonl').exists(),'Bazel ran before the whole-run lock')
        fcntl.flock(lock,fcntl.LOCK_UN)
        stdout,stderr=process.communicate(timeout=40)
        self.assertEqual(process.returncode,0,stderr)
        self.assertEqual(stdout,b'')

    def test_incremental_and_interrupted_evidence(self):
        for mode,status in (('incremental-evidence',0),('interrupted-evidence',3),('interrupted-fail',1),('fail-then-interrupted',1)):
            with self.subTest(mode=mode):
                root=self.repo(mode)
                self.assertEqual(self.run_consumer(),status,self.out)
                self.assertTrue((root/'evidence/groups/1/bep.json').is_file())
                self.assertTrue((root/'evidence/groups/2/bep.json').is_file())
                if mode=='incremental-evidence':
                    self.assertEqual((root/'incremental').read_text(),'group 1 complete before group 2')
                else:
                    self.assertEqual((root/'interrupt').read_text(),'ended by the cleanup')
                    self.assertNotIn('prepush: group 2: PASS',self.out)
                    self.assertIn('recovery scratch retained:',self.out)
                if status==1:
                    self.assertTrue((root/'failures').stat().st_size)
                    self.assertIn('prepush: FAIL',self.out)
                    records=[json.loads(line) for line in (root/'failures').read_text().splitlines()]
                    self.assertEqual({record['label'] for record in records},{'//later:quality' if mode=='interrupted-fail' else '//checks:quality'})
                if mode=='interrupted-fail':
                    directory=root/'evidence/groups/2'
                    report=json.loads(subprocess.check_output([self.tools['bazel-cache'],'verdict','--command','test',
                        '--requested',str(directory/'targets.txt'),str(directory/'bep.json')],text=True))
                    self.assertEqual((report['outcome'],report['complete']),('FAIL',False))

    def test_missing_home_and_missing_bootstrap_are_incomplete(self):
        root=self.repo('no-home')
        site=root/'no-home-python'; site.mkdir()
        (site/'sitecustomize.py').write_text("import os,pwd\nos.environ.pop('HOME',None)\ndef absent(uid):\n raise KeyError(uid)\npwd.getpwuid=absent\n")
        self.assertEqual(self.run_consumer(PREPUSH_CACHE='',XDG_CACHE_HOME='',PYTHONPATH=str(site)),3,self.out)
        self.assertIn('INCOMPLETE: RuntimeError:',self.out)
        self.assertFalse(self.rows)
        root=self.repo('missing-bootstrap')
        (root/'.github/actions/setup-bazel/bootstrap.sh').unlink()
        self.git('add','-A'); self.git('commit','-qm','missing setup')
        self.head=self.git('rev-parse','HEAD')
        self.assertEqual(self.run_consumer(),3,self.out)
        self.assertFalse(self.rows)

    def test_shared_setup_exports_and_action_environment_facts(self):
        root=self.repo('facts')
        sys.path.insert(0,str(REPO/'bazel'))
        from bazel_patterns import InvocationProjection
        workflow='.github/workflows/ci-job-lint.yaml'
        document=yaml.safe_load((root/workflow).read_text())
        setup=document['jobs']['lint']['steps'][0]
        setup['with']['export-go-env']='true'
        setup['env']={'GO_HINT':'setup-value'}
        (root/workflow).write_text(yaml.safe_dump(document,sort_keys=False))
        bin=root/'fake-go'; bin.mkdir()
        go=bin/'go'
        go.write_text('#!/bin/sh\n[ "$*" = "env -json GOCACHE GOMODCACHE GOROOT" ] && [ "$GO_HINT" = setup-value ] || exit 2\nprintf \'{"GOCACHE":"/export/cache","GOMODCACHE":"/export/mod","GOROOT":"/export/root"}\\n\'\n')
        go.chmod(0o755)
        runtime=root/'runtime-inputs'
        runtime.write_text('#!/bin/sh\n[ "$*" = runner ] || exit 2\nprintf "%s\\n" runner >> "$RUNTIME_CALLS"\necho LEGION_RUNNER_TOOLS=known-runner\necho LEGION_SERVICE_IMAGES=known-images\necho LEGION_SERVICE_SETTINGS=known-settings\n')
        runtime.chmod(0o755)
        entry=dict(entry='lint-1',caller='lint',unit='lint',leg=1,workflow=workflow,job='lint',matrix={})
        plan=dict(head=self.head,ci_base_sha=self.base,registry_mode='head',entries=[entry],
            outputs=dict(text_checks='false',slow='false',bazel_units='{"lint":{"lint":[1]}}',planner_failed='false'))
        env=dict(self.env,PATH=str(bin)+os.pathsep+self.env['PATH'],BAZEL=str(root/'bounded/bazel'),RUNTIME_CALLS=str(root/'runtime-calls'))
        calls=InvocationProjection(root,plan,env,str(root/'runner-temp')).invocations(entry)
        self.assertEqual(len(calls),1,calls); self.assertNotIn('error',calls[0])
        started=calls[0]['env']
        self.assertEqual([started[name] for name in ('GOCACHE','GOMODCACHE','GOROOT')],['/export/cache','/export/mod','/export/root'])
        self.assertNotIn('GO_HINT',started,'setup step env leaked into later steps')
        self.assertEqual((started['PRECEDENCE'],started['FORWARDED']),('step','step-value'))
        self.assertEqual((started['JOB'],started['UNIT'],started['LEG'],started['LIST_ONLY']),('lint','lint','1','false'))
        self.assertEqual(started['CI_BASE_SHA'],self.base)
        for name in ('LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS'):
            self.assertNotIn(name,started)
        native_hash=subprocess.check_output(['bash','-c','sha256sum -- "$1" .github/ci-images.yaml .github/ci-tools.yaml | sha256sum','_',workflow],cwd=root,text=True).split()[0]
        self.assertEqual(started['LEGION_TEST_RUNTIME_ID'],native_hash)
        for values in ({'cache-bucket':'fixture-bucket','cache-region':'fixture-region','cache-role':'fixture-role'},
                       {'cache-bucket':'fixture-bucket','cache-region':'fixture-region','cache-role':'fixture-role','restore-cache':'false'},
                       {'cache-bucket':'${{ inputs.unresolved_cache }}','cache-region':'fixture-region','cache-role':'fixture-role'},
                       {'cache-bucket':'${{ inputs.unresolved_cache }}','cache-region':'','cache-role':'fixture-role'}):
            with self.subTest(cache_inputs=values):
                setup['with']={'export-go-env':'true',**values}
                (root/workflow).write_text(yaml.safe_dump(document,sort_keys=False))
                projected=InvocationProjection(root,plan,env,str(root/'runner-temp')).invocations(entry)
                self.assertEqual(len(projected),1,projected)
                self.assertNotIn('error',projected[0],projected)
                self.assertEqual(projected[0]['env']['GOCACHE'],'/export/cache')
                self.assertTrue(all(name not in projected[0]['env'] for name in
                                    ('LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS')))
        setup['with']={'export-go-env':'true'}
        setup['id']='bazel-setup'
        check=document['jobs']['lint']['steps'][-1]
        check['env']['NEEDED_CACHE']='${{ steps.bazel-setup.outputs.remote-cache }}'
        (root/workflow).write_text(yaml.safe_dump(document,sort_keys=False))
        required=InvocationProjection(root,plan,env,str(root/'runner-temp')).invocations(entry)
        self.assertEqual(len(required),1,required)
        self.assertIn('error',required[0],required)
        del check['env']['NEEDED_CACHE']
        (root/workflow).write_text(yaml.safe_dump(document,sort_keys=False))
        observed=InvocationProjection(root,plan,env,str(root/'runner-temp'),str(runtime))
        evaluator=observed.evaluator({})
        observed_step={**setup,'with':{**setup['with'],'cache-bucket':'fixture-bucket','cache-region':'fixture-region','cache-role':'fixture-role'}}
        for cache_step in (observed.expressions.Skipped(),{'outcome':'success','outputs':{'use':'false'}}):
            exported=observed.setup_bazel(observed_step,evaluator,env,cache_step=cache_step)
            self.assertEqual(exported['GOCACHE'],'/export/cache')
            self.assertTrue(all(name not in exported for name in
                                ('LEGION_RUNNER_TOOLS','LEGION_SERVICE_IMAGES','LEGION_SERVICE_SETTINGS')))
        with self.assertRaises(observed.expressions.Refused):
            observed.setup_bazel(observed_step,evaluator,env,cache_step=observed.expressions.Unknown('cache startup was not observed'))
        self.assertFalse((root/'runtime-calls').exists())
        exported=observed.setup_bazel(observed_step,evaluator,env,cache_step={'outcome':'success','outputs':{'use':'true'}})
        self.assertEqual(exported['GOCACHE'],'/export/cache')
        self.assertEqual(exported['LEGION_RUNNER_TOOLS'],'known-runner')
        self.assertEqual((root/'runtime-calls').read_text().splitlines(),['runner'])
        go.write_text('#!/bin/sh\nexit 1\n')
        calls=InvocationProjection(root,plan,env,str(root/'runner-temp')).invocations(entry)
        self.assertIn('no host go answers here',calls[0]['error'])
        self.assertEqual((root/'runtime-calls').read_text().splitlines(),['runner'])

    def actual_action(self, mode):
        root=self.repo(mode)
        action=yaml.safe_load((REPO/'.github/actions/bazel-test/action.yml').read_text())
        body=next(step['run'] for step in action['runs']['steps'] if step.get('id')=='run')
        action_bin=root/'action-bin'; action_bin.mkdir()
        wrapper=action_bin/'bazel'
        import shlex
        wrapper.write_text('#!/bin/sh\nexec '+shlex.quote(str(root/'stand-in-bazel'))+
            ' --nosystem_rc --nohome_rc --batch --output_base='+shlex.quote(str(root/'action-base'))+' "$@"\n')
        wrapper.chmod(0o755)
        runner=root/'action-runner'
        plan=runner/'configured-plan/configured-plan.json'; plan.parent.mkdir(parents=True)
        (root/'cache/runner-temp').mkdir(parents=True)
        event=root/'event.json'; event.write_text('{}')
        environment={**self.env,'PATH':str(action_bin)+os.pathsep+self.env['PATH'],'GITHUB_RUN_ID':'42',
            'BAZEL_DIFF':str(root/'stand-in-diff'),
            'GITHUB_RUN_ATTEMPT':'1','RUNNER_TEMP':str(runner),'GITHUB_WORKSPACE':str(root),
            'GITHUB_OUTPUT':str(root/'github-output'),'JOB':'lint','UNIT':'lint','LEG':'1',
            'WORKFLOW_FILE':'.github/workflows/ci-job-lint.yaml','CHANGES':'','LIST_ONLY':'false',
            'PRECEDENCE':'step','FORWARDED':'step-value'}
        done=subprocess.run([self.tools['bazel-shards'],'plan','--configurations',str(root/'.github/ci/configurations.json'),
            '--workflow',str(root/'.github/workflows/ci.yaml'),'--out',str(plan),'--registry-mode','head',
            '--base',self.base,'--root',str(root),'--bazel',str(wrapper),'--event-name','pull_request',
            '--event-path',str(event)],cwd=root,env=environment,capture_output=True,text=True,timeout=30)
        self.assertEqual(done.returncode,0,done.stderr)
        return root,body,environment,plan

    def test_actual_action_native_outcomes_and_base_forwarding(self):
        for mode,status in (('action-pass',0),('action-fail',1),('action-exit-one',3),('action-annotation',3)):
            with self.subTest(mode=mode):
                root,body,environment,plan=self.actual_action(mode)
                done=subprocess.run(['bash','-c',body],cwd=root,env=environment,capture_output=True,text=True,timeout=30)
                self.assertEqual(done.returncode,status,done.stdout+done.stderr)
                identity=json.loads((Path(environment['RUNNER_TEMP'])/'bazel-test/lint-lint-1/invocation.json').read_text())
                self.assertEqual((identity['run_id'],identity['plan_run_attempt'],identity['run_attempt']),('42','1','1'))
                if mode=='action-pass':
                    environment.update(JOB='text-checks',UNIT='text-checks',WORKFLOW_FILE='.github/workflows/ci-job-text-checks.yaml')
                    done=subprocess.run(['bash','-c',body],cwd=root,env=environment,capture_output=True,text=True,timeout=30)
                    self.assertEqual(done.returncode,0,done.stdout+done.stderr)
                    rows=[json.loads(line) for line in (root/'bazel.jsonl').read_text().splitlines()]
                    later=next(row for row in rows if row['command']=='test' and row['requested']==['//later:quality'])
                    self.assertEqual(later['env']['CI_BASE_SHA'],self.base)
                    self.assertIn('--test_env=CI_BASE_SHA',later['argv'])

    def test_actual_action_list_run_digest_cannot_drift(self):
        root,body,environment,plan=self.actual_action('action-digest')
        environment['LIST_ONLY']='true'
        done=subprocess.run(['bash','-c',body],cwd=root,env=environment,capture_output=True,text=True,timeout=30)
        self.assertEqual(done.returncode,0,done.stdout+done.stderr)
        plan.chmod(0o644); plan.write_bytes(plan.read_bytes()+b'\n')
        environment['LIST_ONLY']='false'
        done=subprocess.run(['bash','-c',body],cwd=root,env=environment,capture_output=True,text=True,timeout=30)
        self.assertNotEqual(done.returncode,0)
        self.assertIn('configured selection changed after list-only',done.stderr)
        self.assertFalse(any(json.loads(line)['command']=='test' for line in (root/'bazel.jsonl').read_text().splitlines()))


unittest.main(argv=[sys.argv[0],*sys.argv[2:]],verbosity=2)
PY
