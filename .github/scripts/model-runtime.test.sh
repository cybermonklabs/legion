#!/usr/bin/env bash
# Real process, filesystem, baseline and runtime-credit transitions. No checker is mocked.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
export MODEL_SCRIPT_DIR="$script_dir"
export PYTHONDONTWRITEBYTECODE=1
python3 - <<'PY'
import importlib.util
import base64
import copy
import http.server
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time
import unittest
from types import SimpleNamespace
from unittest.mock import patch

import yaml

here = Path(os.environ['MODEL_SCRIPT_DIR'])
sys.path.insert(0, str(here))
def module(name, filename):
    spec = importlib.util.spec_from_file_location(name, here / filename)
    value = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(value)
    return value
runtime = module('runtime', 'model-process.py')
results = module('results', 'model-results.py')
jobs = module('jobs', 'model-jobs.py')
records = module('records', 'model_job_records.py')

class NativeRuntime(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.git_env = {key:value for key,value in os.environ.items() if not key.startswith('GIT_')}
        self.git_env.update(GIT_CONFIG_GLOBAL='/dev/null', GIT_CONFIG_NOSYSTEM='1')

    def test_abandoned_credit_is_charged_in_the_next_job(self):
        ledger = runtime.Credit(self.root / 'ledger', 5, beat=10, slice_seconds=2)
        ledger.open()
        ledger.stopped.set()
        recovered = runtime.Credit(self.root / 'ledger', 5)
        self.assertEqual(recovered.charged, 2)
        self.assertEqual(recovered.remaining, 3)
        self.assertEqual(recovered.measured, 0)

    def test_closed_epoch_wins_over_a_late_credit(self):
        ledger = runtime.Credit(self.root / 'ledger', 5, beat=10, slice_seconds=2)
        ledger.open()
        elapsed = ledger.close()
        runtime.atomic(ledger.epoch / 'credit.json', {'Credit': 5000000000})
        recovered = runtime.Credit(self.root / 'ledger', 5)
        self.assertAlmostEqual(recovered.charged, elapsed, places=6)
        self.assertAlmostEqual(recovered.measured, elapsed, places=6)

    def test_late_acknowledgement_cannot_revive_expired_credit(self):
        original = runtime.atomic
        waiting = threading.Event()
        release = threading.Event()
        writes = [0]
        def delayed(path, value):
            if Path(path).name == 'credit.json':
                writes[0] += 1
                if writes[0] == 2:
                    waiting.set()
                    release.wait(5)
            original(path, value)
        runtime.atomic = delayed
        ledger = runtime.Credit(self.root / 'ledger', 5, beat=0.02, slice_seconds=0.3)
        try:
            ledger.open()
            self.assertTrue(waiting.wait(2))
            time.sleep(0.35)
            release.set()
            ledger.renewal.join(2)
            self.assertTrue(ledger.expired)
            self.assertEqual(ledger.ack, 0.3)
        finally:
            release.set()
            ledger.stopped.set()
            runtime.atomic = original

    def test_actual_process_completion_is_replayed_only_for_the_same_source(self):
        output = self.root / 'output.json'
        counter = self.root / 'counter'
        env = dict(os.environ, MODEL_CHECKPOINT_DIR=str(self.root / 'store'), MODEL_STEP_ID='check-a', MODEL_SOURCE_KEY='source-a')
        program = 'from pathlib import Path; p=Path(' + repr(str(counter)) + '); p.write_text(p.read_text()+"x" if p.exists() else "x")'
        command = [sys.executable, str(here / 'model-process.py'), '--timeout', '5', '--result', str(output), '--', sys.executable, '-c', program]
        self.assertEqual(subprocess.run(command, env=env).returncode, 0)
        self.assertEqual(subprocess.run(command, env=env).returncode, 0)
        self.assertEqual(counter.read_text(), 'x')
        env['MODEL_SOURCE_KEY'] = 'source-b'
        self.assertEqual(subprocess.run(command, env=env).returncode, 0)
        self.assertEqual(counter.read_text(), 'xx')

    def test_deadline_does_not_start_an_unresumable_process(self):
        output = self.root / 'output.json'
        sentinel = self.root / 'started'
        env = dict(os.environ, MODEL_CHECKPOINT_DIR=str(self.root / 'store'), MODEL_STEP_ID='check-b', MODEL_DEADLINE=str(time.time()+1))
        command = [sys.executable, str(here / 'model-process.py'), '--timeout', '5', '--result', str(output), '--', sys.executable, '-c', 'from pathlib import Path; Path('+repr(str(sentinel))+').touch()']
        self.assertNotEqual(subprocess.run(command, env=env).returncode, 0)
        self.assertEqual(json.loads(output.read_text())['reason'], 'continues')
        self.assertFalse(sentinel.exists())

    def test_actual_timeout_is_not_a_checker_result(self):
        output = self.root / 'output.json'
        command = [sys.executable, str(here / 'model-process.py'), '--timeout', '0.2', '--result', str(output), '--', sys.executable, '-c', 'import time; time.sleep(30)']
        self.assertEqual(subprocess.run(command).returncode, 124)
        self.assertEqual(json.loads(output.read_text())['reason'], 'timeout')

    def test_fault_waits_for_its_own_passing_baseline(self):
        base = self.root / 'baseline.json'
        source = self.root / 'value'
        source.write_text('sound\n')
        patch = self.root / 'fault.patch'
        patch.write_text('--- a/value\n+++ b/value\n@@ -1 +1 @@\n-sound\n+fault\n')
        subprocess.run(['git', 'init', '-q', str(self.root)], env=self.git_env, check=True)
        sentinel = self.root / 'observed'
        cookie = dict(MODEL_RUN='run-a', MODEL_COMMIT='commit-a', MODEL_ROW='row-a')
        env = dict(self.git_env, **cookie, MODEL_RESULT=str(self.root/'result.json'), MODEL_BASELINES=json.dumps([str(base)]))
        command = [sys.executable, str(here/'model-results.py'), 'patched', str(patch), '--', sys.executable, '-c', 'from pathlib import Path; Path("observed").write_text(Path("value").read_text())']
        runtime.atomic(base, dict(cookie, verdict='none'))
        self.assertNotEqual(subprocess.run(command, cwd=self.root, env=env).returncode, 0)
        self.assertFalse(sentinel.exists())
        self.assertEqual(source.read_text(), 'sound\n')
        runtime.atomic(base, dict(cookie, verdict='pass', MODEL_ROW='sibling'))
        self.assertNotEqual(subprocess.run(command, cwd=self.root, env=env).returncode, 0)
        self.assertFalse(sentinel.exists())
        runtime.atomic(base, dict(cookie, verdict='pass'))
        self.assertEqual(subprocess.run(command, cwd=self.root, env=env).returncode, 0)
        self.assertEqual(sentinel.read_text(), 'fault\n')
        self.assertEqual(source.read_text(), 'sound\n')

    def test_bounded_decoder_requires_the_named_complete_counterexample(self):
        complete = {'stage':'verifying','invariants':['safe'],'status':'violation','message':'found a counterexample','trace':[{},{}]}
        self.assertEqual(results.decode_apalache(complete, 1, 'safe', 1)[0], 'violation')
        self.assertEqual(results.decode_apalache(complete, 1, 'other', 1)[0], 'none')
        self.assertEqual(results.decode_apalache(complete, 1, 'safe', 0)[0], 'none')
        self.assertEqual(results.decode_apalache(dict(complete, message='reached a deadlock'), 1, 'safe', 1)[0], 'none')
        self.assertEqual(results.decode_apalache({}, 1, 'safe', 1)[0], 'none')

    def test_invocation_order_uses_nanoseconds_not_textual_timestamp_shape(self):
        self.assertLess(jobs.timestamp('2026-12-08T00:00:00Z'), jobs.timestamp('2026-12-08T00:00:00.000000001Z'))
        self.assertFalse(jobs.active({'status':{'conditions':[{'type':'Complete','status':'True'}]}}))
        self.assertTrue(jobs.active({'spec':{'suspend':True}}))

    def test_checkpoint_publication_keeps_the_previous_generation_after_a_partial_copy(self):
        source = self.root/'meta'/'run-1'
        source.mkdir(parents=True)
        (source/'states').write_text('first generation')
        store = self.root/'checkpoint'
        state = {}
        runtime.publish_checkpoint(store, source, state, 10)
        (source/'states').write_text('second generation')
        def partial_copy(src, target):
            Path(target).mkdir(parents=True)
            (Path(target)/'states').write_text('partial')
            raise OSError('injected copy interruption')
        with patch.object(runtime.shutil,'copytree',side_effect=partial_copy):
            with self.assertRaises(OSError):
                runtime.publish_checkpoint(store, source, state, 20)
        self.assertEqual(json.loads((store/'checkpoint.json').read_text())['Generation'], 1)
        self.assertEqual((store/'g1'/'run-1'/'states').read_text(), 'first generation')
        runtime.publish_checkpoint(store, source, state, 20)
        self.assertFalse((store/'g1').exists())
        meta = self.root/'recovered'
        meta.mkdir()
        args = runtime.recover_checkpoint(store, meta, state)
        self.assertEqual(args, ['-recover', str(meta/'run-1')])
        self.assertEqual((meta/'run-1'/'states').read_text(), 'second generation')
        self.assertEqual(state['States'], 20)

    def test_a_completed_process_keeps_done_and_manifest_but_removes_checkpoint_generations(self):
        store = self.root/'store'
        output = self.root/'process.json'
        program = ('from pathlib import Path; import json; '
                   'd=next((Path('+repr(str(store))+')/\"checks\").iterdir()); '
                   '(d/\"g1\").mkdir(); (d/\"g1\"/\"state\").write_text(\"checkpoint\"); '
                   '(d/\"checkpoint.json\").write_text(json.dumps({\"Generation\":1,\"Run\":\"run-1\"}))')
        env = dict(os.environ, MODEL_CHECKPOINT_DIR=str(store), MODEL_STEP_ID='complete-check', MODEL_SOURCE_KEY='source')
        command = [sys.executable,str(here/'model-process.py'),'--timeout','5','--result',str(output),'--',sys.executable,'-c',program]
        self.assertEqual(subprocess.run(command,env=env).returncode, 0)
        directory = next((store/'checks').iterdir())
        self.assertTrue((directory/'done.json').exists())
        self.assertTrue((directory/'checkpoint.json').exists())
        self.assertFalse((directory/'g1').exists())

    def test_one_fault_tree_stays_patched_through_its_observations(self):
        source = self.root/'value'
        source.write_text('sound\n')
        fault = self.root/'fault.patch'
        fault.write_text('--- a/value\n+++ b/value\n@@ -1 +1 @@\n-sound\n+fault\n')
        subprocess.run(['git','init','-q',str(self.root)],env=self.git_env,check=True)
        cookie = dict(MODEL_RUN='same-run',MODEL_COMMIT='same-commit',MODEL_ROW='same-row')
        baseline = self.root/'baseline.json'
        runtime.atomic(baseline, dict(cookie, verdict='pass'))
        env = dict(self.git_env,**cookie,MODEL_FAULT='fault-a',MODEL_PATCH=str(fault),MODEL_BASELINES=json.dumps([str(baseline)]))
        with patch.object(jobs,'ROOT',self.root):
            group = jobs.NativePatches()
            try:
                group.prepare(env)
                self.assertEqual(source.read_text(),'fault\n')
                group.prepare(env)  # A second git apply would fail on this already-patched tree.
                self.assertEqual(source.read_text(),'fault\n')
                self.assertEqual(env['MODEL_PATCH_APPLIED'],str(fault))
            finally:
                group.close()
        self.assertEqual(source.read_text(),'sound\n')

    def test_a_checker_that_never_starts_spends_only_its_measured_credit(self):
        store = self.root/'store'
        output = self.root/'start.json'
        env = dict(os.environ, MODEL_CHECKPOINT_DIR=str(store), MODEL_STEP_ID='never-starts', MODEL_SOURCE_KEY='source')
        command = [sys.executable, str(here/'model-process.py'), '--timeout', '900', '--result', str(output), '--', str(self.root/'missing-checker')]
        self.assertEqual(subprocess.run(command, env=env).returncode, 125)
        self.assertEqual(json.loads(output.read_text())['reason'], 'infrastructure')
        directory = next((store/'checks').iterdir())
        self.assertTrue((directory/'ledger'/'e1'/'closed.json').exists())
        self.assertFalse((directory/'done.json').exists())
        recovered = runtime.Credit(directory/'ledger', 900)
        self.assertLess(recovered.charged, 60)  # Its unclosed prepaid credit would have been 600 seconds.
        self.assertGreater(recovered.remaining, 840)

    def test_a_stalled_credit_store_continues_with_its_unused_bound(self):
        store = self.root/'store'
        output = self.root/'ledger.json'
        original_atomic, original_credit = runtime.atomic, runtime.Credit
        release = threading.Event()
        writes = [0]
        credits = []
        def stalled(path, value):
            if Path(path).name == 'credit.json':
                writes[0] += 1
                if writes[0] > 1:
                    release.wait(5)
            original_atomic(path, value)
        options = SimpleNamespace(timeout=30.0, result=str(output), save=[], tlc_meta=None, tlc_main=None,
                                  command=['--', sys.executable, '-c', 'import time; time.sleep(30)'])
        env = {'MODEL_CHECKPOINT_DIR': str(store), 'MODEL_STEP_ID': 'stalled-store', 'MODEL_SOURCE_KEY': 'source'}
        def credit_of(directory, bound):
            credits.append(original_credit(directory, bound, beat=0.05, slice_seconds=0.5))
            return credits[-1]
        with patch.dict(os.environ, env), patch.object(runtime, 'atomic', stalled), \
                patch.object(runtime, 'Credit', credit_of):
            try:
                code = runtime.process(options)
            finally:
                release.set()
                # The renewal thread may still be inside a stalled write: let it end before the
                # directory it writes to is removed.
                for credit in credits:
                    renewal = getattr(credit, 'renewal', None)
                    if renewal is not None:
                        renewal.join(10)
        value = json.loads(output.read_text())
        self.assertEqual((code, value['reason']), (125, 'ledger'))
        directory = next((store/'checks').iterdir())
        self.assertFalse((directory/'done.json').exists())
        self.assertGreater(original_credit(directory/'ledger', 30).remaining, 25)
        # The checker reports the process reason as its result kind. Only an exhausted bound is terminal.
        self.assertEqual(jobs.row_status([{'verdict':'pass'}, {'verdict':'none','result_kind':value['reason']}], 0), 'continues')
        self.assertEqual(jobs.row_status([{'verdict':'pass'}, {'verdict':'none','result_kind':'timeout'}], 0), 'noresult')

    def test_a_stop_during_a_long_checkpoint_copy_keeps_its_cause_and_the_last_complete_generation(self):
        store = self.root/'store'
        meta = self.root/'meta'
        (meta/'run-1').mkdir(parents=True)
        (meta/'run-1'/'states').write_text('checkpoint')
        output = self.root/'copy.json'
        program = ('import time; print("Checkpointing of run states/run-1", flush=True); '
                   'print("Checkpointing completed at (2026-12-08)", flush=True); time.sleep(60)')
        options = SimpleNamespace(timeout=600.0, result=str(output), save=[], tlc_meta=str(meta), tlc_main=str(self.root/'Main.tla'),
                                  command=['--', sys.executable, '-c', program])
        copying, release = threading.Event(), threading.Event()
        original_copy = runtime.shutil.copytree
        def slow_copy(source, target, *args, **kwargs):
            copying.set()
            release.wait(30)
            return original_copy(source, target, *args, **kwargs)
        env = {'MODEL_CHECKPOINT_DIR': str(store), 'MODEL_STEP_ID': 'long-copy', 'MODEL_SOURCE_KEY': 'source',
               'MODEL_DEADLINE': str(time.time() + 62)}
        with patch.dict(os.environ, env), patch.object(runtime.shutil, 'copytree', slow_copy):
            try:
                code = runtime.process(options)
                directory = next((store/'checks').iterdir())
                self.assertTrue(copying.is_set())
                self.assertEqual((code, json.loads(output.read_text())['reason']), (125, 'continues'))
                self.assertFalse((directory/'done.json').exists())
                self.assertFalse((directory/'checkpoint.json').exists())
            finally:
                release.set()
        deadline = time.time() + 10
        while not (directory/'checkpoint.json').exists() and time.time() < deadline:
            time.sleep(0.05)
        # The reader that ran the copy finishes after the stop, closing its own pipe.
        for thread in threading.enumerate():
            if thread.name in ('model-process-stdout', 'model-process-stderr'):
                thread.join(10)
                self.assertFalse(thread.is_alive())
        # The copy that was in flight is named only once it is complete.
        self.assertEqual(json.loads((directory/'checkpoint.json').read_text())['Generation'], 1)
        self.assertEqual((directory/'g1'/'run-1'/'states').read_text(), 'checkpoint')

    def test_losing_the_whole_remaining_bound_is_terminal_but_a_lost_slice_resumes(self):
        original_atomic, original_credit = runtime.atomic, runtime.Credit
        def run(name, bound, slice_seconds, credit_delay, recovered=0.0):
            store = self.root/name
            output = self.root/(name + '.json')
            sentinel = self.root/(name + '.started')
            def slow(path, value):
                if Path(path).name == 'credit.json':
                    time.sleep(credit_delay)
                original_atomic(path, value)
            def credit(directory, credit_bound):
                if recovered:
                    Path(directory).mkdir(parents=True, exist_ok=True)
                    original_atomic(Path(directory)/'legacy.json', {'Elapsed': round(recovered * 1e9)})
                return original_credit(directory, credit_bound, beat=60, slice_seconds=slice_seconds)
            options = SimpleNamespace(timeout=bound, result=str(output), save=[], tlc_meta=None, tlc_main=None,
                                      command=['--', sys.executable, '-c', 'from pathlib import Path; Path(' + repr(str(sentinel)) + ').touch()'])
            env = {'MODEL_CHECKPOINT_DIR': str(store), 'MODEL_STEP_ID': name, 'MODEL_SOURCE_KEY': 'source'}
            with patch.dict(os.environ, env), patch.object(runtime, 'atomic', slow), patch.object(runtime, 'Credit', credit):
                code = runtime.process(options)
            self.assertFalse(sentinel.exists())  # No checker starts without acknowledged credit.
            return code, json.loads(output.read_text()), next((store/'checks').iterdir())
        # A recovered allowance within the acknowledgement guard is exhausted, with no sleep.
        code, value, directory = run('recovered', 30.0, 600, 0, recovered=29.95)
        self.assertEqual((code, value['reason']), (124, 'timeout'))
        self.assertEqual(json.loads((directory/'done.json').read_text())['reason'], 'timeout')
        self.assertGreater(original_credit(directory/'ledger', 30.0).charged, 29.9)
        # An initial credit write that outlasts the whole remaining bound exhausts it.
        code, value, directory = run('whole', 0.3, 600, 0.3)
        self.assertEqual((code, value['reason']), (124, 'timeout'))
        self.assertTrue((directory/'done.json').exists())
        # A slow write of one slice leaves the unused bound of the same row, its time measured.
        code, value, directory = run('slice', 30.0, 0.2, 0.25)
        self.assertEqual((code, value['reason']), (125, 'ledger'))
        self.assertFalse((directory/'done.json').exists())
        self.assertTrue((directory/'ledger'/'e1'/'closed.json').exists())
        self.assertGreater(original_credit(directory/'ledger', 30.0).remaining, 29)
        self.assertEqual(jobs.row_status([{'verdict':'none','result_kind':'ledger'}], 0), 'continues')
        self.assertEqual(jobs.row_status([{'verdict':'none','result_kind':'timeout'}], 0), 'noresult')

    def test_a_timeout_during_a_checkpoint_copy_records_done_first_and_a_replay_removes_its_generations(self):
        store = self.root/'store'
        meta = self.root/'meta'
        (meta/'run-1').mkdir(parents=True)
        (meta/'run-1'/'states').write_text('checkpoint')
        output = self.root/'timeout.json'
        marker = self.root/'starts'
        program = ('import time; from pathlib import Path; p=Path(' + repr(str(marker)) + '); p.write_text(p.read_text()+"x" if p.exists() else "x"); '
                   'print("Checkpointing of run states/run-1", flush=True); '
                   'print("Checkpointing completed at (2026-12-08)", flush=True); time.sleep(60)')
        options = SimpleNamespace(timeout=1.0, result=str(output), save=[], tlc_meta=str(meta), tlc_main=str(self.root/'Main.tla'),
                                  command=['--', sys.executable, '-c', program])
        copying, release = threading.Event(), threading.Event()
        original_copy = runtime.shutil.copytree
        def slow_copy(source, target, *args, **kwargs):
            copying.set()
            release.wait(30)
            return original_copy(source, target, *args, **kwargs)
        env = {'MODEL_CHECKPOINT_DIR': str(store), 'MODEL_STEP_ID': 'timeout-copy', 'MODEL_SOURCE_KEY': 'source'}
        with patch.dict(os.environ, env):
            with patch.object(runtime.shutil, 'copytree', slow_copy):
                try:
                    code = runtime.process(options)
                    directory = next((store/'checks').iterdir())
                    self.assertTrue(copying.is_set())
                    self.assertEqual((code, json.loads(output.read_text())['reason']), (124, 'timeout'))
                    done = json.loads((directory/'done.json').read_text())
                    self.assertEqual(done['reason'], 'timeout')
                finally:
                    release.set()
                for thread in threading.enumerate():
                    if thread.name in ('model-process-stdout', 'model-process-stderr'):
                        thread.join(10)
                        self.assertFalse(thread.is_alive())
            # The copy released after the timeout finished after the receipt, which it never replaces.
            self.assertEqual((directory/'g1'/'run-1'/'states').read_text(), 'checkpoint')
            self.assertEqual(json.loads((directory/'done.json').read_text()), done)
            replay = SimpleNamespace(**dict(vars(options), result=str(self.root/'replay.json')))
            self.assertEqual(runtime.process(replay), 124)
        self.assertEqual(json.loads((self.root/'replay.json').read_text()), done)
        self.assertFalse([path for path in directory.iterdir() if path.is_dir() and re.fullmatch(r'g[0-9]+', path.name)])
        self.assertEqual(marker.read_text(), 'x')

    def test_snapshot_comparison_reads_only_githubs_not_available_refusal_as_not_contained(self):
        answers = {
            'a'*40: (422, b'{"message":"Server Error: Sorry, this diff is taking too long to generate.","errors":[{"resource":"Comparison","field":"","code":"not_available"}]}'),
            'b'*40: (422, b'{"message":"private-body-marker","errors":[{"resource":"Comparison","code":"invalid"}]}'),
            'c'*40: (200, b'{"status":"behind"}'),
            'd'*40: (200, b'{"status":"ahead"}'),
            'e'*40: (500, b'{"message":"private-body-marker"}'),
            'f'*40: (200, b'private-body-marker is not JSON'),
            '0'*40: (422, b'private-body-marker is not JSON'),
            '1'*40: (200, b'null'),
            '2'*40: (200, b'[]'),
        }
        seen = []
        class Handler(http.server.BaseHTTPRequestHandler):
            def do_GET(self):
                seen.append((self.path, self.headers.get('Authorization')))
                status, body = answers[self.path.split('...')[1].split('?')[0]]
                self.send_response(status)
                self.send_header('Content-Type', 'application/json')
                self.send_header('Content-Length', str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            def log_message(self, *args):
                pass
        server = http.server.ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(thread.join, 5)
        self.addCleanup(server.shutdown)
        base = 'http://127.0.0.1:' + str(server.server_address[1])
        with patch.dict(os.environ, {'GITHUB_API_URL': base, 'no_proxy': '*', 'NO_PROXY': '*'}):
            github = records.GitHub('example/repo', 'private-token-value')
            self.assertFalse(github.contains('main', 'a'*40))
            self.assertTrue(github.contains('main', 'c'*40))
            self.assertFalse(github.contains('main', 'd'*40))
            for sha in ('b'*40, 'e'*40, 'f'*40, '0'*40, '1'*40, '2'*40):
                with self.assertRaises(ValueError) as refused:
                    github.contains('main', sha)
                for private in ('private-token-value', 'private-body-marker', '127.0.0.1', 'compare'):
                    self.assertNotIn(private, str(refused.exception))
        self.assertEqual(seen[0], ('/repos/example/repo/compare/refs%2Fheads%2Fmain...' + 'a'*40 + '?per_page=1&page=2',
                                   'Bearer private-token-value'))

    def proof_record(self, commit='a'*40):
        job = {'apiVersion':'batch/v1','kind':'Job','metadata':{
            'name':'model-native-proof','uid':'8d51920b-85ed-48ad-b97f-237eb92d1038',
            'creationTimestamp':'2026-12-08T00:00:00Z',
            'annotations':{'formal-model/commit':commit,'formal-model/row':'proof-row','private':'private-do-not-publish'},
            'labels':{'formal-model/model':'merge-window'},'namespace':'private-do-not-publish'},
            'spec':{'template':{'spec':{'serviceAccountName':'private-do-not-publish'}}},
            'status':{'conditions':[{'type':'Complete','status':'True'}]}}
        outcome = {'Model':'merge-window','Depth':'deep','Row':'proof-row','Commit':commit,'CheckedHead':commit,
                   'Status':'pass','Written':'2026-12-08T00:01:00Z','Rows':[{'Check':'native-proof','Status':'PASS','Kind':'property','Observation':'not_observed','Line':'private-do-not-publish'}]}
        return job, outcome

    def test_job_records_keep_actual_identity_without_private_configuration(self):
        job, outcome = self.proof_record()
        value = records.retained_record(job, outcome)
        self.assertEqual(value['Job']['metadata']['uid'], job['metadata']['uid'])
        self.assertEqual(value['Job']['metadata']['name'], job['metadata']['name'])
        self.assertNotIn('private-do-not-publish', json.dumps(value))
        self.assertEqual(value['Outcome']['Rows'][0]['Kind'], 'property')
        self.assertEqual(value['Outcome']['Rows'][0]['Observation'], 'not_observed')
        outcome['Rows'][0]['Observation'] = 'observed'
        self.assertEqual(records.retained_record(job, outcome)['Outcome']['Rows'][0]['Observation'], 'observed')
        with self.assertRaises(ValueError):
            records.retained_record(job, dict(outcome, CheckedHead='b'*40))

    def test_artifact_names_and_short_branch_names_do_not_authorize_a_snapshot(self):
        good = {'id':10,'name':records.SNAPSHOTS[0],'expired':False,'workflow_run':{'id':7,'head_sha':'a'*40}}
        other = {'id':11,'name':records.SNAPSHOTS[1],'expired':False,'workflow_run':{'id':8,'head_sha':'a'*40}}
        tagged = {'id':12,'name':records.SNAPSHOTS[0],'expired':False,'workflow_run':{'id':9,'head_sha':'b'*40}}
        class GitHub:
            repository = 'example/repo'
            def pages(self, path, key):
                return [good, other, tagged]
            def run(self, run_id):
                return {'id':run_id,'path':records.WORKFLOW if run_id in (7, 9) else '.github/workflows/another.yaml',
                        'event':'schedule','head_branch':'main','head_sha':'b'*40 if run_id == 9 else 'a'*40,
                        'repository':{'full_name':self.repository},'head_repository':{'full_name':self.repository}}
            def contains(self, branch, sha):
                # A tag named main can run this workflow on code that the default branch lacks.
                return branch == 'main' and sha == 'a'*40
        selected, publish = records.find_snapshot(GitHub(), 'main', '7')
        self.assertEqual(selected['id'], 10)
        self.assertEqual(publish, records.SNAPSHOTS[1])
        good['expired'] = True
        with self.assertRaises(ValueError):
            records.find_snapshot(GitHub(), 'main', '9')

    def test_only_stored_results_are_acknowledged_and_a_newer_job_supersedes_the_row(self):
        directory = self.root/'records'
        directory.mkdir()
        job, outcome = self.proof_record()
        outcome['Rows'] = [{'Check':'native-a','Status':'PASS'},{'Check':'native-b','Status':'FAIL'}]
        record = records.retained_record(job, outcome)
        runtime.atomic(directory/records.record_name(record), record)
        reports = records.undelivered([record], {})
        self.assertEqual([row['Check'] for row in reports[0]['Outcome']['Rows']], ['native-a','native-b'])
        reports_path, results = self.root/'reports.json', self.root/'results.jsonl'
        runtime.atomic(reports_path, reports)
        commit = 'a'*40
        results.write_text('\n'.join(json.dumps(line) for line in [
            {'check':'native-a','exit':0,'result_id':'stored-a','commit':commit},
            {'check':'native-b','exit':1,'result_id':'','commit':commit,'why':'refused'},
            {'check':'native-b','exit':0,'result_id':'stored-elsewhere','commit':'b'*40}]) + '\nnot json\n')
        self.assertEqual(records.acknowledge(reports_path, results, directory), 1)
        _, deliveries, _ = records.read_snapshot(directory)
        pending = records.undelivered([record], deliveries)
        self.assertEqual(pending[0]['Outcome']['Rows'], [{'Check':'native-b','Status':'FAIL'}])
        self.assertEqual(json.loads((directory/records.record_name(record)).read_text()), record)
        runtime.atomic(reports_path, pending)
        results.write_text(json.dumps({'check':'native-b','exit':0,'result_id':'stored-b','commit':commit}) + '\n')
        self.assertEqual(records.acknowledge(reports_path, results, directory), 1)
        _, deliveries, _ = records.read_snapshot(directory)
        self.assertEqual(records.undelivered([record], deliveries), [])
        newer_job, newer_outcome = self.proof_record()
        newer_job['metadata']['uid'] = 'f2a63c6e-3fb3-4c0d-9d0c-2c3f1e7d4b11'
        newer_outcome['Written'] = '2026-12-08T00:02:00.5Z'
        newer = records.retained_record(newer_job, newer_outcome)
        pending = records.undelivered([record, newer], deliveries)
        self.assertEqual([entry['Job']['metadata']['uid'] for entry in pending], [newer_job['metadata']['uid']])

    def test_corrupt_selected_snapshot_does_not_become_an_empty_restore(self):
        directory = self.root / 'selected'
        directory.mkdir()
        (directory/'job.json').write_text('{broken')
        with self.assertRaises(ValueError):
            records.read_snapshot(directory, required=True)

    def test_an_ended_job_is_not_retired_before_its_record_is_archived(self):
        source = self.root / 'repo'
        source.mkdir()
        subprocess.run(['git','init','-q',str(source)], env=self.git_env, check=True)
        row = {'part':'native-part','route':'build','model':'merge-window','row':'proof-row','bound':60,'heap':'16G','workers':8}
        native = source/jobs.WORKFLOW
        native.parent.mkdir(parents=True)
        native.write_text(json.dumps({'jobs':{'formal-models-deep':{'depth':'deep','matrix':[row],'steps':[]}}}))
        subprocess.run(['git','-C',str(source),'add','.'], env=self.git_env, check=True)
        subprocess.run(['git','-C',str(source),'-c','user.name=CI','-c','user.email=ci@example.com','-c','commit.gpgsign=false','commit','-q','-m','native row'], env=self.git_env, check=True)
        commit = subprocess.check_output(['git','-C',str(source),'rev-parse','HEAD'], env=self.git_env, text=True).strip()
        job, outcome = self.proof_record(commit)
        job['metadata']['labels']['formal-model/row'] = jobs.slug('proof-row')
        prefix = 'merge-window/'+commit+'/'+jobs.slug('proof-row')
        class Manager:
            def __init__(self):
                self.deleted = []
                self.jobs = [copy.deepcopy(job)]
            def authenticate(self, options):
                return 'fixture-token'
            def request(self, operation, url, *args, **kwargs):
                if operation == 'GKE discovery':
                    return {'endpoint':'manager.example.test','masterAuth':{'clusterCaCertificate':base64.b64encode(b'fixture-ca').decode()}}
                if operation == 'list Jobs':
                    return {'items':copy.deepcopy(self.jobs),'metadata':{}}
                if operation == 'list row records':
                    return {'items':[{'name':prefix+'/outcome.json','updated':outcome['Written']}]}
                if operation == 'read started.json':
                    return dict({key:outcome[key] for key in ('Model','Depth','Row','Commit')}, Written='2026-12-08T00:00:10Z')
                if operation == 'read outcome.json':
                    return copy.deepcopy(outcome)
                if operation == 'delete Job':
                    self.deleted.append(url)
                    self.jobs = []
                    return {}
                raise AssertionError(operation)
        manager = Manager()
        options = SimpleNamespace(**{key:'fixture' for key in ('provider','gcp_service_account','gcp_project','cluster_location','cluster','namespace','compute_class','job_service_account','checkpoint_bucket','ephemeral_storage')},
                                  prefix='',mode='enroll',commit=commit,model='merge-window',row='',summary='',dry_run=False,
                                  records_dir=str(self.root/'published'),retained_records=str(self.root/'restore'),require_snapshot=False,
                                  reports=str(self.root/'reports.json'),archive_id='')
        with patch.object(jobs,'ROOT',source), patch.object(jobs,'API',return_value=manager), patch.object(jobs.ssl,'create_default_context',return_value=None):
            self.assertEqual(jobs.reconcile(options), 0)
            self.assertEqual(manager.deleted, [])
            # Results are reported before the archive, so that archive carries Dispatch's acknowledgement.
            reports = json.loads(Path(options.reports).read_text())
            self.assertEqual(reports[0]['Job']['metadata']['annotations']['formal-model/commit'], commit)
            self.assertEqual(len(list(Path(options.records_dir).glob('*.json'))), 1)
            results = self.root/'results.jsonl'
            results.write_text(json.dumps({'check':'native-proof','exit':0,'result_id':'stored','commit':commit}) + '\n')
            self.assertEqual(records.acknowledge(options.reports, results, options.records_dir), 1)
            # This receipt is supplied only after the workflow's real upload action succeeds.
            options.archive_id = '123'
            self.assertEqual(jobs.reconcile(options), 0)
            self.assertEqual(len(manager.deleted), 1)
            # A later tick restores that archive: nothing is reported again, and the commit settles.
            later = SimpleNamespace(**dict(vars(options), archive_id='', retained_records=options.records_dir,
                                           records_dir=str(self.root/'published-later'), require_snapshot=True))
            self.assertEqual(jobs.reconcile(later), 0)
            self.assertEqual(json.loads(Path(later.reports).read_text()), [])
            self.assertTrue((Path(later.records_dir)/records.settled_name('merge-window', commit)).exists())
            self.assertEqual(len(manager.deleted), 1)

    # A stand-in for bazel that writes a Build Event Protocol file of the run STANDIN names, and the
    # target's test.xml and test.log where its testResult event says, outside the workspace, as
    # .bazelrc's --symlink_prefix=/ leaves them. A failing log holds the disagreement record
    # STANDIN_RECORD names, as modelreplay.Replay writes it, where one is given.
    STANDIN = r'''
import json, os, sys
from pathlib import Path
mode, args = os.environ['STANDIN'], sys.argv[1:]
bep = next(arg.split('=', 1)[1] for arg in args if arg.startswith('--build_event_json_file='))
target, out = args[-1], Path(os.environ['STANDIN_OUT'])
out.mkdir(parents=True, exist_ok=True)
failed = mode != 'passes'
word = 'FAIL' if failed else 'PASS'
(out/'test.xml').write_text('<testsuites><testsuite name="t"><testcase name="TestReplay">'
                            + ('<failure message="Failed"/>' if failed else '') + '</testcase></testsuite></testsuites>')
record = os.environ.get('STANDIN_RECORD', '')
said = '    comparison: model disagreement: ' + record + '\n' if failed and record else ''
if failed and os.environ.get('STANDIN_SHORTFALL'):
    said += '    coverage: could not compare: the replay compared no readiness of that kind\n'
if failed and os.environ.get('STANDIN_MESSAGE'):
    said += '    comparison: ' + os.environ['STANDIN_MESSAGE'] + '\n'
(out/'test.log').write_text('\x16=== RUN   TestReplay\n' + said + '\x16--- ' + word + ': TestReplay (0.01s)\n\x16' + word + '\n')
def attempt(label, status):
    return {'id': {'testResult': {'label': label, 'run': 1, 'shard': 1, 'attempt': 1}},
            'testResult': {'status': status, 'testActionOutput': [
                {'name': 'test.log', 'uri': 'file://' + str(out/'test.log')},
                {'name': 'test.xml', 'uri': 'file://' + str(out/'test.xml')}]}}
events = [{'id': {'started': {}}, 'started': {}}]
if mode == 'other-target':
    events.append(attempt('//pkg:another_test', 'FAILED'))
elif mode == 'retried':
    events += [attempt('@@' + target, 'FAILED'), attempt('@@' + target, 'PASSED')]
elif mode != 'build-failure':
    events.append(attempt('@@' + target, word + 'ED'))
if mode != 'truncated':
    events.append({'id': {'buildFinished': {}}, 'lastMessage': True})
Path(bep).write_text(''.join(json.dumps(event) + '\n' for event in events))
sys.exit({'passes': 0, 'build-failure': 1}.get(mode, 3))
'''

    # The directed disagreement a fault names, and the record a comparison of that state writes.
    INTENDED = ('test=TestReplay/directed', 'kind=readiness', 'reach=2', 'pr=2', 'head=6', 'model=barred', 'code=ready')
    DIRECTED = {'test': 'TestReplay/directed', 'state': '7', 'action': 'step', 'kind': 'readiness',
                'reach': '2', 'pr': '2', 'head': '6', 'model': 'barred', 'code': 'ready'}

    def go_comparison(self, mode, expected='violation', words=INTENDED, record=DIRECTED, **settings):
        bin_dir = self.root/'bin'
        bin_dir.mkdir(exist_ok=True)
        standin = bin_dir/'bazel'
        standin.write_text('#!' + sys.executable + '\n' + self.STANDIN)
        standin.chmod(0o755)
        result = self.root/(mode + '.json')
        env = {key: value for key, value in os.environ.items()
               if not key.startswith(('MODEL_', 'GITHUB_', 'LEGION_TEST_MODEL_'))}
        env.update(PATH=str(bin_dir) + os.pathsep + os.environ['PATH'], STANDIN=mode, STANDIN_OUT=str(self.root/'output'/mode),
                   STANDIN_RECORD=json.dumps(record) if record else '', RUNNER_TEMP=str(self.root), MODEL_RESULT=str(result),
                   MODEL_RUN='run', MODEL_COMMIT='commit', MODEL_ROW='row', **settings)
        command = [sys.executable, str(here/'model-results.py'), 'go', expected, '//pkg:replay_test', 'TestReplay', '0']
        if expected == 'violation':
            command += list(words)
        code = subprocess.run(command, cwd=self.root, env=env, capture_output=True, text=True).returncode
        value = json.loads(result.read_text())
        return code, value['verdict'], value['result_kind']

    def test_a_go_comparison_counts_only_its_own_invocations_complete_test_of_its_target(self):
        self.assertEqual(self.go_comparison('caught'), (0, 'pass', 'comparison'))
        self.assertEqual(self.go_comparison('passes', expected='hold'), (0, 'pass', 'comparison'))
        self.assertEqual(self.go_comparison('passes'), (1, 'fail', 'comparison'))  # The fault escaped.
        # A failing report at the workspace path an earlier run guessed is no result of this run.
        stale = self.root/'bazel-testlogs'/'pkg'/'replay_test'
        stale.mkdir(parents=True)
        (stale/'test.xml').write_text('<testsuites><testsuite name="t"><testcase name="TestReplay"><failure message="Failed"/>'
                                      '</testcase></testsuite></testsuites>')
        (stale/'test.log').write_text('\x16--- FAIL: TestReplay (0.01s)\n\x16FAIL\n')
        self.assertEqual(self.go_comparison('build-failure'), (1, 'none', 'build'))
        self.assertEqual(self.go_comparison('other-target'), (1, 'none', 'wrong_target'))
        self.assertEqual(self.go_comparison('retried'), (1, 'none', 'incomplete_output'))
        self.assertEqual(self.go_comparison('truncated'), (1, 'none', 'incomplete_output'))
        # A relative trace directory would be written inside the test's sandbox and lost.
        self.assertEqual(self.go_comparison('caught', LEGION_TEST_MODEL_TRACE_CACHE='relative/traces'), (1, 'none', 'infrastructure'))

    def test_a_code_fault_needs_its_own_disagreement_not_any_complete_failure(self):
        # Another assertion of the same test fails, with complete output: the fault is not shown caught.
        records = self.go_comparison('another-assertion', record={'test': 'TestReplay/directed', 'state': '3', 'action': 'step',
                                                                  'kind': 'records', 'step': 'reconcile'})
        self.assertEqual(records, (1, 'fail', 'unintended_failure'))
        self.assertEqual(self.go_comparison('unnamed-failure', record=None), (1, 'fail', 'unintended_failure'))
        # The intended kind at another state of the scenario, or at the same reach in another scenario.
        elsewhere = dict(self.DIRECTED, reach='1')
        self.assertEqual(self.go_comparison('earlier-state', record=elsewhere), (1, 'fail', 'unintended_failure'))
        other = dict(self.DIRECTED, test='TestReplay/another')
        self.assertEqual(self.go_comparison('other-scenario', record=other), (1, 'fail', 'unintended_failure'))
        self.assertEqual(self.go_comparison('other-head', record=dict(self.DIRECTED, head='7')), (1, 'fail', 'unintended_failure'))
        # The code refuses where the model refuses too: no disagreement of readiness.
        agreeing = dict(self.DIRECTED, code='not-ready')
        self.assertEqual(self.go_comparison('code-refuses', record=agreeing), (1, 'fail', 'unintended_failure'))
        self.assertEqual(self.go_comparison('ambiguous-code', record=dict(self.DIRECTED, code='not-ready,ready')), (1, 'fail', 'unintended_failure'))
        self.assertEqual(self.go_comparison('another-test', record=dict(self.DIRECTED, test='TestOther/directed')), (1, 'fail', 'unintended_failure'))
        incomplete = {name: value for name, value in self.DIRECTED.items() if name != 'state'}
        self.assertEqual(self.go_comparison('missing-state', record=incomplete), (1, 'fail', 'unintended_failure'))
        # The record lists every reach its state is, and names the intended one among them.
        self.assertEqual(self.go_comparison('listed-reaches', record=dict(self.DIRECTED, reach='1,2')), (0, 'pass', 'comparison'))
        # A fault that names no disagreement would take any failure: it has no result.
        self.assertEqual(self.go_comparison('unnamed-fault', words=()), (1, 'none', 'infrastructure'))
        # A replay that stops at the intended disagreement falls short of its coverage, which is no unavailable run;
        # the same shortfall beside another assertion's failure decides nothing.
        self.assertEqual(self.go_comparison('stopped-at-fault', STANDIN_SHORTFALL='1'), (0, 'pass', 'comparison'))
        other = {'test': 'TestReplay/directed', 'state': '3', 'action': 'step', 'kind': 'records', 'step': 'reconcile'}
        self.assertEqual(self.go_comparison('stopped-elsewhere', record=other, STANDIN_SHORTFALL='1'), (1, 'none', 'unavailable_comparison'))
        # Finding the intended difference never excuses unavailable input or an interrupted comparison.
        for message in ('model replay unavailable: trace could not be read', 'panic: database driver failed',
                        'could not compare: no state of another trace posts a verdict'):
            with self.subTest(message=message):
                self.assertEqual(self.go_comparison('unavailable', STANDIN_MESSAGE=message), (1, 'none', 'unavailable_comparison'))

    def test_placement_refuses_each_missing_registration_of_the_real_model(self):
        from ci_router_outputs import Evaluator, interpolate

        repository = here.parent.parent
        trees = iter(range(100))
        def tree():
            root = self.root/('tree-' + str(next(trees)))
            for relative in ('.github/ci/model-checks.yaml', '.github/ci/jobs/BUILD.bazel', '.github/workflows/ci-job-models.yaml'):
                (root/relative).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(repository/relative, root/relative)
            for relative in ('.dispatch/spec', 'tests/models/merge-window'):
                shutil.copytree(repository/relative, root/relative)
            (root/'.github'/'scripts').mkdir()
            for name in ('model-jobs.py', 'model-results.py', 'model-process.py', 'model_job_records.py',
                         'ci_router_outputs.py', 'ci_ok_classes.py'):
                shutil.copyfile(here/name, root/'.github'/'scripts'/name)
            return root
        def placement(root):
            result = root/'placement.json'
            env = {key: value for key, value in os.environ.items() if not key.startswith(('MODEL_', 'GITHUB_'))}
            env.update(MODEL_RESULT=str(result), MODEL_RUN='run', MODEL_COMMIT='commit', MODEL_ROW='placement')
            done = subprocess.run([sys.executable, str(root/'.github/scripts/model-jobs.py'), 'placement', '--model', 'merge-window'],
                                  env=env, capture_output=True, text=True)
            return done.returncode, json.loads(result.read_text())['verdict'], done.stderr
        def edit(root, relative, change):
            path = root/relative
            value = yaml.safe_load(path.read_text())
            change(value)
            path.write_text(yaml.safe_dump(value, sort_keys=False))
        def caller_rows(workflow, job):
            matrix = workflow['jobs'][job]['strategy']['matrix']
            matrix['include'] = interpolate(matrix['include'], Evaluator({'inputs': {'models': 'merge-window'}}))
            return matrix['include']
        fast = lambda native: native['jobs']['model-merge-window']['steps']
        holds = 'check-merge-window-ci-stale-becomes-current-id6a8ac7d1-stale-becomes-current'
        self.assertEqual(placement(tree())[:2], (0, 'pass'))
        # Each refusal is a typed fail whose placement diagnostic names what is missing.
        refusals = []
        root = tree()
        shutil.rmtree(root/'tests/models/merge-window')
        refusals.append((root, ('directory', 'tests/models/merge-window/')))
        root = tree()
        (root/'tests/models/merge-window/README.md').unlink()
        refusals.append((root, ('README', 'tests/models/merge-window/README.md')))
        for job, part in (
                ('model-merge-window', 'merge-window-ci-cap-applicability-at-ci-id957d10ab'),
                ('formal-models-deep', 'merge-window-deep-cap-applicability-id43f893a1')):
            root = tree()
            def caller_removed(workflow):
                rows = caller_rows(workflow, job)
                rows.remove(next(row for row in rows if row['part'] == part))
            edit(root, '.github/workflows/ci-job-models.yaml', caller_removed)
            refusals.append((root, ('.github/workflows/ci-job-models.yaml', job, part)))
        root = tree()
        part = 'merge-window-ci-undeclared'
        def undeclared_caller(workflow):
            rows = caller_rows(workflow, 'model-merge-window')
            rows.append(dict(rows[0], part=part))
        edit(root, '.github/workflows/ci-job-models.yaml', undeclared_caller)
        refusals.append((root, ('.github/workflows/ci-job-models.yaml', 'model-merge-window', part)))
        # Caller env still names unrelated code. Only the steps target's real inputs place the model.
        for label in ('//packages/envoy/internal/dispatch/delivery:window_reconcile.go',
                      '//packages/envoy/internal/dispatch/mergewindow:tree'):
            root = tree()
            carrier = root/'.github/ci/jobs/BUILD.bazel'
            carrier.write_text(carrier.read_text().replace('        "' + label + '",\n', ''))
            def unrelated_code(workflow):
                workflow['jobs']['model-merge-window']['env']['BAZEL_TARGETS'] += ' //packages/envoy/internal/clock:all_files'
            edit(root, '.github/workflows/ci-job-models.yaml', unrelated_code)
            refusals.append((root, ('.github/ci/jobs/BUILD.bazel', 'model-merge-window_steps', 'affected code', label)))
        root = tree()
        def bound_removed(native):
            step = next(step for step in fast(native) if step['id'] == holds)
            step['run'] = step['run'].replace(' --timeout 240', '')
        edit(root, '.github/ci/model-checks.yaml', bound_removed)
        refusals.append((root, (holds, 'bound', '--timeout')))
        root = tree()
        edit(root, '.github/ci/model-checks.yaml', lambda native: fast(native).remove(next(s for s in fast(native) if s['id'] == holds)))
        refusals.append((root, ('.dispatch/spec', holds.removeprefix('check-'), 'no step')))
        root = tree()
        fault = 'check-merge-window-ci-stale-becomes-current-id6a8ac7d1-fault-own-push-only'
        edit(root, '.github/ci/model-checks.yaml', lambda native: fast(native).remove(next(s for s in fast(native) if s['id'] == fault)))
        refusals.append((root, ('planted fault', 'tests/models/merge-window/faults/own-push-only.patch')))
        for root, names in refusals:
            code, verdict, stderr = placement(root)
            self.assertEqual((code, verdict), (1, 'fail'), names)
            reported = [line for line in stderr.splitlines() if line.startswith('model-jobs: placement: ')]
            self.assertTrue(any(all(name in line for name in names) for line in reported), (names, stderr))

unittest.main(verbosity=2)
PY
