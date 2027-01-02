#!/usr/bin/env python3
import contextlib
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import socket
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid


class ProofFailure(Exception):
    pass


def require(condition, case):
    if not condition:
        raise ProofFailure(case)


def digest(path):
    with path.open('rb') as file:
        return hashlib.file_digest(file, 'sha256').hexdigest()


def bound_file(root, signed, case):
    name, expected = signed['name'], signed['sha256']
    require(re.fullmatch(r'[a-zA-Z0-9_.-]+', name) and name not in ('.', '..'), case + ': name')
    require(re.fullmatch(r'[0-9a-f]{64}', expected), case + ': digest format')
    path = root / name
    require(path.is_file() and digest(path) == expected, case + ': digest mismatch')
    return path


def invoke(argv, env, *, stdin=None, timeout=20):
    return subprocess.run(argv, input=stdin, env=env, capture_output=True, text=True, timeout=timeout)


class Store:
    def __init__(self, dsn, psql, env):
        self.dsn = dsn
        self.psql = psql
        self.env = env

    def sql(self, statement, case, error=None):
        out = invoke([self.psql, '-XqAt', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=verbose', self.dsn],
                     self.env, stdin=statement)
        if error is None:
            require(out.returncode == 0, case + ': SQL refused')
        else:
            match = re.search(r'\b(ERROR|FATAL):\s+([A-Z0-9]{5}):', out.stderr)
            require(out.returncode != 0 and match and match.group(2) == error, case + ': wrong SQL refusal')
        return out.stdout.strip('\n')

    def check(self, statement, want, case):
        require(self.sql(statement, case) == want, case + ': retained data differs')
        print(case, flush=True)

    def database(self, name):
        return Store(urllib.parse.urlsplit(self.dsn)._replace(path='/' + name).geturl(), self.psql, self.env)

    @contextlib.contextmanager
    def scratch(self, seed=None):
        name = 'tree_storage_' + uuid.uuid4().hex
        template = seed or 'template0'
        self.sql(f'create database {name} template {template}', 'create scratch store')
        try:
            yield self.database(name), name
        finally:
            self.sql(f'drop database {name} with (force)', 'drop scratch store')


LOCAL_HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def request(url, method='GET', data=None, token=None, person=None):
    headers = {'Content-Type': 'application/json'}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    if person:
        headers['X-Dispatch-User'] = person
    req = urllib.request.Request(url, method=method, data=data, headers=headers)
    try:
        with LOCAL_HTTP.open(req, timeout=2) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        with error:
            return error.code, error.read()


def setup_omp(home, metadata):
    agent = home / '.omp/profiles/legion/agent'
    agent.mkdir(parents=True)
    for file in ('models.yml', 'config.yml'):
        (agent / file).touch()
    plugins = agent.parent / 'plugins/node_modules/@sjawhar'
    for name, version in metadata['plugins'].items():
        plugin = plugins / name
        plugin.mkdir(parents=True)
        (plugin / 'package.json').write_text(json.dumps({
            'name': '@sjawhar/' + name, 'version': version, 'legion': {'daemonApiVersion': metadata['contract']},
        }))
    omp = home / 'omp'
    omp.write_text('''#!/bin/sh
case "$1" in
--help)
  printf '%s\\n' '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file' '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it' ;;
models)
  printf '%s\\n' 'LEGION_PLUGIN_LOADED=yes' 'LEGION_PLUGIN_ENVOY_INTERFACE=1' 'LEGION_ENVOY_INTERFACE=1' \\
    "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" \\
    "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" \\
    'LEGION_PROMPT_AGENTS=resolved' 'LEGION_AGENT_MODELS=resolved' 'LEGION_PROMPT_SKILLS=resolved' >&2 ;;
*) exit 1 ;;
esac
''')
    omp.chmod(0o700)
    return omp


def executable(operand, directory, inputs, env, case):
    require(re.fullmatch(r'[0-9a-f]{40}', operand['commit']), case + ': commit format')
    directory.mkdir()
    parsed = dict(operand)
    parsed['versions'] = {}
    bazel = case == 'candidate'
    if bazel:
        require(re.fullmatch(r'[0-9a-f]{40}', operand['carrier']), case + ': missing signed carrier identity')
        names = {'legion': None, 'legiond': None}
    else:
        names = operand['binaries']
    if 'archive' in operand:
        require(operand.get('tag'), case + ': archived release needs a tag')
        with tarfile.open(bound_file(inputs, operand['archive'], case + '/archive'), 'r:gz') as archive:
            for name, entry in names.items():
                require(name in ('legion', 'legiond'), case + ': archive binary name')
                members = [member for member in archive.getmembers()
                           if member.isfile() and Path(member.name).name == name]
                require(len(members) == 1, case + ': release archive missing unique ' + name)
                path = directory / name
                with archive.extractfile(members[0]) as src, path.open('xb') as dst:
                    shutil.copyfileobj(src, dst)
                require(digest(path) == entry['sha256'], case + '/' + name + ': archived member digest mismatch')
    for name, entry in names.items():
        require(name in ('legion', 'legiond'), case + ': binary name')
        path = directory / name
        if bazel:
            shutil.copyfile(runfile('BAZEL_' + name.upper()), path)
        elif 'archive' not in operand:
            shutil.copyfile(bound_file(inputs, entry, case + '/' + name), path)
        path.chmod(0o700)
        out = invoke([path, 'version'], env)
        lines = out.stdout.splitlines()
        require(out.returncode == 0 and lines, case + ': version command')
        parts = lines[0].split()
        parsed['versions'][name] = parts
        expected = operand['carrier'] if bazel else operand['commit']
        stamp = identity_stamp(parts, name, expected, bazel)
        require(stamp, case + ': binary revision does not match')
        print(f'{case}/{name} SHA-256 {digest(path)} stamp {stamp}', flush=True)
        if operand.get('tag'):
            require(parts[1].removeprefix('v') == operand['tag'].removeprefix('legion-v'), case + ': tag mismatch')
    require('legion' in names and operand['entry'] in names, case + ': missing entrypoint')
    parsed['entry'] = directory / operand['entry']
    out = invoke([parsed['entry'], 'version', '--contracts'], env)
    header = re.match(r'contract (\d+)\n', out.stdout)
    require(out.returncode == 0 and header, case + ': daemon contract')
    if not bazel:
        require('\norder stamped\n' in out.stdout, case + ': release contract order not stamped')
    parsed['contract'] = int(header.group(1))
    out = invoke([parsed['entry'], 'version'], env)
    versions = re.search(r'^plugins @sjawhar/pi-legion (\S+) @sjawhar/pi-envoy (\S+)$', out.stdout, re.M)
    pair = versions.groups() if versions else ('1.0.0', '1.0.0')
    parsed['plugins'] = dict(zip(('pi-legion', 'pi-envoy'), pair))
    return parsed


def identity_stamp(words, name, revision, unstamped_allowed):
    if len(words) == 4 and words[0] == name and words[2:] == ['commit', revision]:
        return revision
    if unstamped_allowed and words == [name, '(devel)']:
        return 'unstamped'
    return None


def await_boot(proc, base, case, logs, refusal=None, probe='/readyz', token=None):
    until = time.monotonic() + (110 if refusal else 75)
    served = False
    while time.monotonic() < until and proc.poll() is None:
        try:
            status, _ = request(base + probe, token=token)
            if status == 200:
                served = True
                break
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(0.05)
    if refusal is None:
        require(served and proc.poll() is None, case + ': daemon did not reach readiness')
    else:
        text = logs.read_text(errors='replace')
        require(not served and proc.poll() not in (None, 0) and all(phrase in text for phrase in refusal),
                case + ': expected a specific refusal before readiness')
    print(case, flush=True)


@contextlib.contextmanager
def boot(operand, store, project, parent, nats, case, refusal=None, extra=None, state=None):
    home = Path(tempfile.mkdtemp(prefix='boot-', dir=parent))
    omp = setup_omp(home, operand)
    token = home / 'operator'
    token.write_text(uuid.uuid4().hex)
    token.chmod(0o600)
    env = dict(store.env, HOME=str(home), XDG_STATE_HOME=str(home / 'xdg'),
               OMP_PROFILE='legion', LEGION_OMP_PATH=str(omp))
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        port = listener.getsockname()[1]
        cfg = {'project': project, 'bind': '127.0.0.1', 'port': port, 'postgres_dsn': store.dsn,
               'state_dir': str(state or home / 'state'), 'operator_token_file': str(token), 'nats_urls': [nats]}
        if extra:
            cfg.update(extra[0])
            env.update(extra[1])
        config = home / 'legion.yaml'
        config.write_text(json.dumps(cfg))
        logs = home / 'boot.log'
        fd = listener.fileno()
        env['LEGION_LISTEN_FD'] = '3'
        with logs.open('wb') as log:
            proc = subprocess.Popen(['/bin/bash', '-c', 'exec 3<&"$1"; shift; exec "$@"', 'legiond-boot',
                                     str(fd), operand['entry'], 'start', '--config', config],
                                    pass_fds=(fd,), env=env, cwd=home, stdout=log, stderr=subprocess.STDOUT)
            base = f'http://127.0.0.1:{port}'
            try:
                await_boot(proc, base, case, logs, refusal)
                yield base, token.read_text()
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        require(proc.wait(timeout=35) == 0, case + ': shutdown failed')
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()
                        raise ProofFailure(case + ': shutdown timed out') from None


MIGRATION = 20270102072155
LEGACY_EXTRA = 20261225192954
RETIRED = """select count(*) from information_schema.columns
    where table_schema = 'public' and (table_name, column_name) in
      (('issues', 'memory_carried'), ('dispatch_issue_refills', 'marked_at'));"""
RETRY_ROWS = """select issue, dispatch_seq, attempts, extract(epoch from next_at)::bigint, exhausted
    from child_release_retries where issue in ('FIX-2','FIX-999') order by issue;"""
ORIGINAL_RETRIES = 'FIX-2|83|2|1000|f\nFIX-999|91|3|1100|t'
READ_WITNESS = """select r.issue, r.tree, i.tree, r.witness->>'at', r.witness->>'root_generation',
    r.witness->>'generation', extract(epoch from r.taken_at)::bigint
    from step_starts_rollback r join issues i on i.key = r.issue where r.issue = 'FIX-2';"""
ORIGINAL_WITNESS = 'FIX-2|FIX-1|FIX-9|implementing|2|7|900'
REFILLS = """select project, extract(epoch from refilled_at)::bigint from dispatch_issue_refills
    where project in ('FIX','NEW') order by project;"""
ORIGINAL_REFILLS = 'FIX|20\nNEW|'
CARRY = """select issue_key, unit, variant, mode, carried, drawn_at is null from experiment_assignments
    where issue_key = 'FIX-1' and experiment = 'memory';"""
ORIGINAL_CARRY = 'FIX-1|tree|||t|t'
STEP = """select issue, task, place, starts, generation, run, claim from step_starts
    where issue = 'FIX-2' and task = 'default' and kind = 'step' and place = 2;"""
ORIGINAL_STEP = 'FIX-2|default|2|3|7|open|legion-fix-fix-2-implementer'


def marker(migration):
    return f'select count(*) from schema_version where version = {migration};'


def retained(db, stage, historical=False):
    db.check(RETIRED, '0', stage + '/retired-columns')
    db.check(marker(MIGRATION), '1', stage + '/migration-applied-once')
    db.check(marker(LEGACY_EXTRA), '1' if historical else '0', stage + '/historical-marker')
    db.check(RETRY_ROWS, ORIGINAL_RETRIES, stage + '/original-retries')
    db.check(READ_WITNESS, ORIGINAL_WITNESS, stage + '/original-witness')
    db.check(REFILLS, ORIGINAL_REFILLS, stage + '/original-refills')
    db.check(CARRY, ORIGINAL_CARRY, stage + '/original-carry')
    db.check(STEP, ORIGINAL_STEP, stage + '/original-step')


def fence_controls(db):
    def scoped(tree, statement):
        return f"""begin;
        select legion_take_trees('fix', '{{}}', '{{}}', array['{tree}'], '{{}}', '{{}}', '{{}}');
        {statement}
        rollback;
        """

    wake = "update step_starts_rollback set taken_at = to_timestamp(901) where issue = 'FIX-2' returning issue;"
    retry = "update child_release_retries set attempts = attempts + 1 where issue = 'FIX-2' returning issue;"
    orphan = "update child_release_retries set attempts = attempts + 1 where issue = 'FIX-999' returning issue;"
    db.check(scoped('FIX-1', wake), '{FIX-1}\nFIX-2', 'fence/original-owner-can-write-witness')
    db.sql(scoped('FIX-9', wake), 'fence/current-owner-cannot-write-witness', 'LGT01')
    db.check(scoped('FIX-9', retry), '{FIX-9}\nFIX-2', 'fence/current-owner-can-write-retry')
    db.sql(scoped('FIX-1', retry), 'fence/stale-owner-cannot-write-retry', 'LGT01')
    db.check("begin; select legion_take_exclusive('fix'); " + orphan + ' rollback;',
             'FIX-999', 'fence/exclusive-orphan-write-positive')
    db.sql(scoped('FIX-9', orphan), 'fence/orphan-retry-refused-under-tree', 'LGT01')
    db.sql(scoped('FIX-9', 'truncate child_release_retries;'), 'fence/tree-truncate-refused', 'LGT01')
    print('fence/4-refusals', flush=True)


def history_controls(db):
    db.sql('select memory_carried from issues;', 'legacy-reader-refuses-retired-column', '42703')
    db.sql('begin; alter table step_starts_rollback drop column tree; ' + READ_WITNESS,
           'original-witness-reader-refuses-wrong-schema', '42703')
    print('catalog/2-old-reader-refusals', flush=True)


def seed(db, historical=False):
    db.check(RETIRED, '2', 'seed/legacy-columns-present')
    db.check(marker(LEGACY_EXTRA), '1' if historical else '0', 'seed/historical-marker')
    db.sql(Path(__file__).with_name('tree_storage_boot_setup.sql').read_text(), 'seed/previous-schema')
    db.check(RETRY_ROWS, ORIGINAL_RETRIES, 'seed/retry-rows-present')
    db.check(READ_WITNESS, ORIGINAL_WITNESS, 'seed/witness-present')
    db.check("select memory_carried from issues where key = 'FIX-1';", 't', 'seed/old-reader-sees-original-mark')


def positive_copy_guard(admin, original, candidate, temp, nats):
    with admin.scratch(original) as (db, _):
        db.sql("delete from experiment_assignments where issue_key = 'FIX-1' and experiment = 'memory';",
               'missing-carry/remove-copy')
        with boot(candidate, db, 'BOOT', temp, nats, 'missing-carry/refused-before-readiness',
                  ('23514', 'Cannot retire a memory carry mark without its assignment')):
            pass
        db.check(RETIRED, '2', 'missing-carry/rollback-keeps-both-columns')
        db.check(marker(MIGRATION), '0', 'missing-carry/migration-unrecorded')
        db.check("select memory_carried from issues where key = 'FIX-1';", 't', 'missing-carry/flag-intact')
        db.sql("""insert into experiment_assignments (issue_key, experiment, unit, carried)
                  values ('FIX-1', 'memory', 'tree', true);""", 'missing-carry/restore-copy')
        with boot(candidate, db, 'BOOT', temp, nats, 'missing-carry/corrected-input-ready'):
            retained(db, 'missing-carry/corrected-input')


def historical_way_back(admin, original, candidate, temp, nats):
    with admin.scratch(original) as (db, _):
        db.sql("""begin;
          delete from step_starts_rollback where issue = 'FIX-2';
          insert into step_starts_rollback (issue, tree, witness, taken_at)
          select key, tree, step_run_witness(key, tree), now() from issues
          where key in (select issue from step_starts)
          on conflict (issue) do nothing;
          delete from schema_version where version = 20261117064152;
          update issues set phase = 'testing' where key = 'FIX-2';
          commit;""", 'historical-way-back/write-original-witness')
        db.check("select tree, witness->>'at' from step_starts_rollback where issue = 'FIX-2';",
                 'FIX-9|implementing', 'historical-way-back/witness-before-boot')
        with boot(candidate, db, 'BOOT', temp, nats, 'historical-way-back/forward-daemon-ready'):
            db.check(marker(20261117064152), '1', 'historical-way-back/applied-once')
            db.check("select count(*) from step_starts_rollback where issue = 'FIX-2';", '0',
                     'historical-way-back/witness-consumed')
            db.check(STEP, ORIGINAL_STEP.replace('|open|', '|ended|'), 'historical-way-back/original-moved-attempt-ended')


def retry_operations(base, identity, db, sequence, stage, charge='WAVE-5', missing=False):
    def post(path, value):
        status, body = request(base + path, 'POST', json.dumps(value).encode())
        return status, json.loads(body)

    status, refusal = post('/legion/v1/grants', dict(identity, secret=uuid.uuid4().hex))
    require((status, refusal.get('code')) == (403, 'INVALID_SESSION_SECRET'), stage + '/wrong-session-refusal')
    cases = [('WAVE-3', 'RETRY_UNAVAILABLE')] if missing else [
        ('WAVE-3', 'CHILD_RELEASE_BACKOFF'), ('WAVE-4', 'CHILD_RELEASE_STALLED'), (charge, 'CHILD_NOT_RECORDED'),
    ]
    for child, code in cases:
        status, grant = post('/legion/v1/grants', identity)
        require(status == 200 and grant.get('grantId'), stage + '/historical-architect-grant')
        got, answer = post('/legion/v1/waves/release', {'grantId': grant['grantId'], 'issues': [child]})
        require((got, answer.get('code')) == (500 if missing else 409, code), stage + '/' + code)
        print(stage + '/' + code, flush=True)
    if not missing:
        counts = (1, 3, 2, 2 if charge == 'WAVE-6' else 1)
        when = ('t', 't', 't', 't' if charge == 'WAVE-6' else 'f')
        want = '\n'.join(f'WAVE-{i}|{sequence[i]}|{counts[j]}|{"t" if i == 4 else "f"}|{when[j]}'
                         for j, i in enumerate(range(3, 7)))
        db.check("""select issue, dispatch_seq, attempts, exhausted, next_at > to_timestamp(1)
                    from child_release_retries where issue in ('WAVE-3','WAVE-4','WAVE-5','WAVE-6') order by issue;""",
                 want, stage + '/one-real-retry-charged')


def runfile(key):
    return Path(os.environ['TEST_SRCDIR']) / os.environ['TREE_STORAGE_' + key]


@contextlib.contextmanager
def support_process(key, root, env, socket_key=None, port_key=None):
    logs = root / (key.lower() + '.log')
    with contextlib.ExitStack() as cleanup:
        binary = runfile(key)
        base = None
        if socket_key:
            listener = cleanup.enter_context(socket.socket())
            listener.bind(('127.0.0.1', 0))
            listener.listen()
            fd, port = listener.fileno(), listener.getsockname()[1]
            base = f'http://127.0.0.1:{port}'
            env = dict(env, **{socket_key: '3', port_key: str(port)})
            if key == 'DISPATCH':
                env['DISPATCH_SERVER_URL'] = base
            argv = ['/bin/bash', '-c', 'exec 3<&"$1"; shift; exec "$@"', key, str(fd), binary]
            descriptors = (fd,)
        else:
            argv, descriptors = [binary], ()
        log = cleanup.enter_context(logs.open('wb'))
        proc = subprocess.Popen(argv, env=env, cwd=root, pass_fds=descriptors, stdout=log, stderr=subprocess.STDOUT)
        try:
            yield base, proc, logs
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=25)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()


@contextlib.contextmanager
def historical_dependencies(admin, temp, nats):
    root = Path(tempfile.mkdtemp(prefix='dispatch-', dir=temp))
    env = dict(admin.env, HOME=str(root))
    operator = 'fake-broker-operator@example.com'
    identity_file, account_file, envoy_token_file = (root / n for n in ('identity', 'account', 'envoy'))
    identity_file.write_text(uuid.uuid4().hex)
    account_file.write_text('e2e-fake-broker-account-token')
    envoy_token = uuid.uuid4().hex
    envoy_token_file.write_text(envoy_token)
    web = root / 'web'
    web.mkdir()
    (web / 'index.html').write_text('<!doctype html><title>Tree storage fixture</title>')
    with contextlib.ExitStack() as stack:
        _, broker_proc, broker_log = stack.enter_context(support_process('BROKER', root, env))
        until = time.monotonic() + 30
        while True:
            reported = re.search(r'^fake broker listener on 127\.0\.0\.1:(\d+)$',
                                 broker_log.read_text(errors='replace'), re.M)
            if reported:
                break
            require(broker_proc.poll() is None and time.monotonic() < until, 'fixture/broker-not-listening')
            time.sleep(0.05)
        broker = 'http://127.0.0.1:' + reported.group(1)
        await_boot(broker_proc, broker, 'fixture/broker-ready', broker_log, probe='/healthz')
        listener, proc, logs = stack.enter_context(support_process('LISTENER', root, dict(
            env, NATS_URLS=nats, ENVOY_API_TOKEN=envoy_token, ENVOY_MACHINE_ID='tree-storage-fixture',
            ENVOY_CONSUMER_NAMES='fixed'), 'ENVOY_LISTEN_FD', 'PORT'))
        await_boot(proc, listener, 'fixture/listener-ready', logs, probe='/healthz', token=envoy_token)
        dispatch_db, _ = stack.enter_context(admin.scratch())
        dispatch, proc, logs = stack.enter_context(support_process('DISPATCH', root, dict(
            env, DATABASE_URL=dispatch_db.dsn, DISPATCH_IDENTITY='header:X-Dispatch-User',
            DISPATCH_IDENTITY_HEADER_TRUSTED='1', DISPATCH_NATS_DISABLED='1',
            DISPATCH_SIGNING_KEY=uuid.uuid4().hex + uuid.uuid4().hex, DISPATCH_WEB_DIST=str(web),
            DISPATCH_AGENT_TOKEN=uuid.uuid4().hex, DISPATCH_AGENT_SECRETS_URL=broker,
            DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=str(account_file)), 'DISPATCH_LISTEN_FD', 'DISPATCH_PORT'))
        await_boot(proc, dispatch, 'fixture/dispatch-ready', logs, probe='/healthz')

        def human(path, method, want, data=None):
            status, response = request(dispatch + '/api/v1' + path, method,
                                       json.dumps(data).encode() if data is not None else None, person=operator)
            require(status == want, 'fixture/Dispatch write or read refused')
            return json.loads(response)

        human('/projects', 'POST', 201, {'key': 'WAVE', 'name': 'Historical wave release'})
        sequence = {}
        for i in range(1, 7):
            issue = f'WAVE-{i}'
            body = {'project': 'WAVE', 'title': f'Historical wave release {i}'}
            if i != 1:
                body['parent'] = 'WAVE-1' if i == 2 else 'WAVE-2'
            row = human('/issues', 'POST', 201, body)
            require(row.get('key') == issue, 'fixture/unexpected-Dispatch-issue-key')
            if i == 1 or i >= 3:
                status = 'in_progress' if i == 1 else 'todo'
                human('/issues/' + issue, 'PATCH', 200, {'status': status, 'force': True})
                row = human('/issues/' + issue, 'GET', 200)
                require(row.get('status') == status and isinstance(row.get('last_seq'), int) and row['last_seq'] > 0,
                        'fixture/Dispatch did not record the requested status and sequence')
                sequence[i] = row['last_seq']
        config = {
            'dispatch_url': dispatch, 'dispatch_token_broker': True, 'dispatch_token_file': str(account_file),
            'envoy_url': listener, 'envoy_token_file': str(envoy_token_file), 'projects': {'WAVE': {}},
            'github_apps': {role: {'app_id': str(i), 'token_command': 'exit 1'}
                            for i, role in enumerate(('implement', 'review'), 1)},
            'gates': {'design': 'off'},
        }
        yield (config, {'AGENT_SECRETS_URL': broker, 'AGENT_SECRETS_MACHINE_IDENTITY': 'kubernetes',
                        'AGENT_SECRETS_MACHINE_TOKEN_FILE': str(identity_file)}), sequence


def restore_architect(db, sequence, contract):
    secret, session = uuid.uuid4().hex, str(uuid.uuid4())
    hashed = hashlib.sha256(secret.encode()).hexdigest()
    db.sql(f"""begin;
        insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state)
        values ('WAVE-1', 'WAVE-1', 'WAVE', 'historical architect', 'planning', 1, 'in_progress', 'a',
                {sequence[1]}, 'admitted') on conflict (key) do nothing;
        insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
                            launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by,
                            plugin_contract, capability_hash)
        values ('legion-wave-wave-1-architect', 'wave', 'WAVE-1', 'WAVE-1', 'architect', 1, '{session}',
                'scratch-session', 'suspended', 0, 0, 0, 0, 'operator', {contract}, decode('{hashed}', 'hex'));
        commit;""", 'fixture/restore-original-architect-identity')
    return {'sessionId': session, 'secret': secret, 'issue': 'WAVE-1', 'tree': 'WAVE-1'}


def legacy_cycle(admin, contrast, candidate, temp, nats):
    with admin.scratch() as (db, name), historical_dependencies(admin, temp, nats) as (extra, sequence):
        with boot(contrast, db, 'BOOT', temp, nats, 'active-rollback/original-daemon-ready'):
            pass
        seed(db, historical=True)
        identity = restore_architect(db, sequence, contrast['contract'])
        db.sql(f"""insert into child_release_retries (issue, dispatch_seq, attempts, next_at, exhausted)
                  values ('WAVE-3', {sequence[3]}, 1, 'infinity', false),
                         ('WAVE-4', {sequence[4]}, 3, 'infinity', true),
                         ('WAVE-5', {sequence[5]}, 1, to_timestamp(1), false),
                         ('WAVE-6', {sequence[6]}, 1, to_timestamp(1), false);""", 'seed/real-wave-retries')
        state = temp / 'wave-state'
        with boot(contrast, db, 'WAVE', temp, nats, 'active-rollback/original-wave-ready', extra=extra, state=state) as (base, _):
            retry_operations(base, identity, db, sequence, 'active-rollback/original')
        for stage in ('upgraded', 'restarted'):
            with boot(candidate, db, 'BOOT', temp, nats, 'active-rollback/' + stage + '-ready', state=temp / 'legacy-state'):
                retained(db, 'active-rollback/' + stage, historical=True)
                db.check("select attempts from child_release_retries where issue = 'WAVE-5';", '2',
                         'active-rollback/' + stage + '/original-writer-result-retained')
        with boot(contrast, db, 'WAVE', temp, nats, 'active-rollback/rolled-back-ready', extra=extra, state=state) as (base, _):
            retry_operations(base, identity, db, sequence, 'active-rollback/rolled-back', charge='WAVE-6')
        with admin.scratch(name) as (damaged, _):
            damaged.sql('drop table child_release_retries;', 'retry-loss/drop-from-scratch-copy')
            damaged.sql('select issue from child_release_retries;', 'retry-loss/table-does-not-resolve', '42P01')
            with boot(contrast, damaged, 'WAVE', temp, nats, 'retry-loss/daemon-ready', extra=extra) as (base, _):
                retry_operations(base, identity, damaged, sequence, 'retry-loss', missing=True)
        with boot(candidate, db, 'BOOT', temp, nats, 'active-rollback/reapply-daemon-ready', state=temp / 'legacy-state'):
            retained(db, 'active-rollback/reapplied', historical=True)
            db.check("select issue, attempts from child_release_retries where issue in ('WAVE-5','WAVE-6') order by issue;",
                     'WAVE-5|2\nWAVE-6|2', 'active-rollback/both-old-writer-results-retained')


def main():
    require(len(sys.argv) == 3 and os.environ.get('TEST_SRCDIR') and os.environ.get('TEST_TMPDIR'),
            'launch the named Bazel target with the generation-pinned proof manifest and its SHA-256')
    manifest_path = Path(sys.argv[1]).resolve(strict=True)
    require(digest(manifest_path) == sys.argv[2], 'proof manifest digest mismatch')
    manifest = json.loads(manifest_path.read_text())
    require(manifest['format'] == 1, 'unsupported proof manifest')
    root = manifest_path.parent
    require(manifest['contrast']['commit'] == 'ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1',
            'wrong active rollback contrast revision')
    require(manifest['candidate']['commit'] == '83d4581adcd99ef8629b5899ec44a1fafd3c49c6' and
            manifest['candidate']['tree'] == '7ee812733b4460e81b46a5b6e6311b02259aae31',
            'wrong guarded product commit or tree')
    require(manifest['candidate']['commit'] != manifest['previous']['commit'] and
            manifest['previous']['tag'].startswith('legion-v'), 'previous release identity overlaps candidate')
    require('archive' in manifest['previous'], 'previous release needs its published archive')
    for name in ('candidate', 'previous', 'contrast'):
        require(re.fullmatch(r'[0-9a-f]{40}', manifest[name]['tree']), name + ': missing immutable source tree')
    env = {'PATH': os.environ['PATH'], 'LANG': 'C.UTF-8', 'AWS_EC2_METADATA_DISABLED': 'true', 'NO_PROXY': '*'}
    psql = shutil.which('psql', path=env['PATH'])
    require(psql, 'missing pinned PostgreSQL client')
    dsn = os.environ['LEGION_TEST_PG_DSN']
    nats = os.environ['LEGION_TEST_NATS_URLS'].split(',')[0]
    url = urllib.parse.urlsplit(dsn)
    require(url.scheme == 'postgres' and url.hostname == '127.0.0.1' and url.path == '/postgres' and
            urllib.parse.urlsplit(nats).hostname == '127.0.0.1', 'test accepts only its isolated services')
    admin = Store(dsn, psql, env)
    with tempfile.TemporaryDirectory(prefix='retirement-', dir=os.environ['TEST_TMPDIR']) as scratch:
        temp = Path(scratch)
        candidate, previous, contrast = [executable(manifest[name], temp / name, root, env, name)
                                         for name in ('candidate', 'previous', 'contrast')]
        for name, old in (('legion', contrast), ('legiond', previous)):
            require(identity_stamp(old['versions'][name], name, candidate['carrier'], True) is None,
                    'candidate substitution was not refused')
        print('binding/2-candidate-substitutions-refused', flush=True)
        provision = invoke([runfile('BUCKETS'), '-private-projects-synced', '-role-stores'],
                           dict(env, FIXTUREBUCKETS_URL=nats), timeout=40)
        require(provision.returncode == 0, 'fixture/NATS-buckets-not-provisioned')
        print('bound-product ' + candidate['commit'], flush=True)
        print('bound-carrier ' + candidate['carrier'], flush=True)
        for name, meta in (('previous', previous), ('contrast', contrast)):
            print('bound-' + name + ' ' + meta['commit'], flush=True)
        print('bound-proof-manifest ' + digest(manifest_path), flush=True)

        with admin.scratch() as (fresh, _):
            for stage in ('fresh-install', 'fresh-restart'):
                with boot(candidate, fresh, 'BOOT', temp, nats, stage + '/ready', state=temp / 'fresh-state'):
                    fresh.check(RETIRED, '0', stage + '/retired-columns')
                    fresh.check(marker(MIGRATION), '1', stage + '/migration-applied-once')
                    fresh.check("select count(*) from child_release_retries;", '0', stage + '/live-retry-table')
                    fresh.check("select count(*) from step_starts_rollback;", '0', stage + '/live-witness-table')

        with admin.scratch() as (upgraded, name):
            with boot(previous, upgraded, 'BOOT', temp, nats, 'published-previous/original-daemon-ready', state=temp / 'upgrade-state'):
                pass
            seed(upgraded)
            positive_copy_guard(admin, name, candidate, temp, nats)
            historical_way_back(admin, name, candidate, temp, nats)
            for stage, binary in (('upgrade', candidate), ('restart', candidate),
                                  ('published-previous-rollback', previous), ('forward-reapply', candidate)):
                with boot(binary, upgraded, 'BOOT', temp, nats, stage + '/ready', state=temp / 'upgrade-state') as (base, _):
                    retained(upgraded, stage)
                    if stage == 'upgrade':
                        with boot(previous, upgraded, 'BOOT', temp, nats, 'exclusive-daemon/second-owner-refused',
                                  ('held by another live daemon on this database',)):
                            pass
                        require(request(base + '/readyz')[0] == 200, 'exclusive-daemon/original-still-ready')
                        fence_controls(upgraded)
                        history_controls(upgraded)
        legacy_cycle(admin, contrast, candidate, temp, nats)


if __name__ == '__main__':
    try:
        main()
    except ProofFailure as error:
        sys.exit(str(error))
    except (KeyError, ValueError, OSError, subprocess.TimeoutExpired) as error:
        sys.exit('proof setup failed: ' + type(error).__name__)
