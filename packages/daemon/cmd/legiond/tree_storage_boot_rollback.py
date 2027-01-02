#!/usr/bin/env python3
import base64
import contextlib
import hashlib
import json
import os
from pathlib import Path
import re
import select
import shutil
import shlex
import socket
import socketserver
import subprocess
import sys
import tarfile
import tempfile
import threading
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
            print(f'{case} SQLSTATE {error}', flush=True)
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


def request(url, method='GET', data=None, token=None, person=None, write_key=None):
    headers = {'Content-Type': 'application/json'}
    if write_key:
        headers['Idempotency-Key'] = write_key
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


def setup_omp(home, metadata, forward_worker):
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
    run_worker = 'exit 1'
    if forward_worker is not None:
        record = ("import os, signal, sys; "
                  "f = open(sys.argv[1], 'x'); f.write(os.environ['LEGION_GENERATION']); f.close(); signal.pause()")
        run_worker = 'exec ' + shlex.join([sys.executable, '-c', record, str(forward_worker)])
    omp.write_text('''#!/bin/sh
case "$1" in
--help)
  printf '%s\\n' '      --resume-in-cwd                   Keep the launch directory with a named --resume or --restore without moving the session file' '      --session-id=<value>              Resume the session with this id (a lowercase UUID), or start a new session under it' ;;
models)
  printf '%s\\n' 'LEGION_PLUGIN_LOADED=yes' 'LEGION_PLUGIN_ENVOY_INTERFACE=1' 'LEGION_ENVOY_INTERFACE=1' \\
    "LEGION_PLUGIN_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-legion/dist/legion.js" \\
    "LEGION_ENVOY_LOADED_FROM=file://$HOME/.omp/profiles/legion/plugins/node_modules/@sjawhar/pi-envoy/dist/envoy.js" \\
    'LEGION_PROMPT_AGENTS=resolved' 'LEGION_AGENT_MODELS=resolved' 'LEGION_PROMPT_SKILLS=resolved' >&2 ;;
*)
  case "${LEGION_ISSUE:-}:${LEGION_ROLE:-}" in
  WAVE-7:architect) FORWARD_WORKER ;;
  esac
  exit 1 ;;
esac
'''.replace('FORWARD_WORKER', run_worker))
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


CONTROL_SOCKET = 'legiond.sock'
CARRIER_PATHS = {
    'packages/daemon/cmd/legiond/BUILD.bazel',
    'packages/daemon/cmd/legiond/tree_storage_boot_rollback.py',
    'packages/daemon/cmd/legiond/tree_storage_boot_setup.sql',
    'packages/envoy/internal/testnats/cmd/fixturebuckets/BUILD.bazel',
}
DEPLOYMENT_PREVIOUS = {
    'commit': 'ed1e51c4ebf423f6ce3f1c486f0706ac49ff6424',
    'tree': 'e53820d7a8c24118e289855f5fd1bcdaf2abb0ce',
    'tag': 'legion-v61.2.2',
    'entry': 'legiond',
    'archive': {
        'name': 'legion-v61.2.2-linux-amd64.tar.gz',
        'sha256': '9e4383b472909f81a075cf6c1f81b0ce09b4623013f8cfbdad9f223e92530951',
    },
    'binaries': {
        'legion': {'sha256': '0e567511d3527cea15365ab1e72581776c538e83738ff12721fc2b0018108351'},
        'legiond': {'sha256': 'bb1f986e635c28675b47e80863f48cfd4beb8827e7e9de45abd17ce704ac6475'},
    },
}
CONTRAST = {
    'commit': 'ac7fa22f5f91a093b3e3db3c2ef527756c24d5a1',
    'tree': '33dfe65cdf0897c92cfac63c6594551a1779b0ac',
    'entry': 'legion',
    'binaries': {
        'legion': {
            'name': 'historical-legion',
            'sha256': '1861bc7febe4d614714711a7414a9784279657faf9d6c9cee2b1bb79a129ee54',
        },
    },
}


def checkout_git(checkout, env, operation, args):
    executable = os.environ.get('LEGION_TEST_GIT', '')
    require(Path(executable).is_absolute(), 'binding/declared-git-unavailable')
    started = time.monotonic()
    print(f'binding/git {operation} start', flush=True)

    def settled(outcome):
        elapsed = int((time.monotonic() - started) * 1000)
        print(f'binding/git {operation} {outcome} ms={elapsed}', flush=True)

    try:
        out = invoke([executable, '-C', checkout, *args],
                     dict(env, GIT_NO_LAZY_FETCH='1', GIT_NO_REPLACE_OBJECTS='1', GIT_OPTIONAL_LOCKS='0'))
    except subprocess.TimeoutExpired:
        settled('timeout')
        raise ProofFailure('binding/git-operation-timeout') from None
    except OSError:
        settled('unavailable')
        raise ProofFailure('binding/declared-git-unavailable') from None
    settled('ok' if out.returncode == 0 else 'refused')
    require(out.returncode == 0, 'binding/git-operation-refused')
    return out.stdout


def check_checkout_tree(observed, head, tree):
    require(observed and observed[0] == head, 'binding/head-mismatch')
    require(observed == [head, tree], 'binding/tree-mismatch')


def bind_checkout(checkout, candidate, env):
    head, tree = candidate['carrier'], candidate['carrier_tree']
    merge, merge_tree = candidate['merge'], candidate['merge_tree']
    first, product, product_tree = candidate['protected_parent'], candidate['commit'], candidate['tree']
    wrong_tree = candidate['wrong_tree']
    require(all(re.fullmatch(r'[0-9a-f]{40}', oid) for oid in
                (head, tree, merge, merge_tree, first, product, product_tree, wrong_tree)),
            'binding/invalid-manifest-object')
    require(len({head, merge, first, product}) == 4 and candidate['entry'] == 'legiond',
            'binding/invalid-candidate')

    def git(operation, *args):
        return checkout_git(checkout, env, operation, args)

    observed = git('head-tree', 'rev-parse', 'HEAD', 'HEAD^{tree}').splitlines()
    require(wrong_tree not in (tree, merge_tree), 'binding/wrong-tree-control-not-distinct')
    try:
        check_checkout_tree(observed, head, wrong_tree)
    except ProofFailure as error:
        require(str(error) == 'binding/tree-mismatch', 'binding/wrong-tree-control-wrong-refusal')
    else:
        raise ProofFailure('binding/wrong-tree-control-accepted')
    print('binding/wrong-tree-refused', flush=True)
    check_checkout_tree(observed, head, tree)

    for role, oid, expected_tree, expected_parents in (
        ('carrier', head, tree, [merge]),
        ('protected-merge', merge, merge_tree, [first, product]),
        ('product', product, product_tree, None),
    ):
        header = git(role, 'cat-file', 'commit', oid).split('\n\n', 1)[0]
        require(re.findall(r'^tree ([0-9a-f]{40})$', header, re.M) == [expected_tree]
                and '\ngpgsig ' in header, 'binding/' + role + '-tree-or-signature-header')
        if expected_parents is not None:
            require(re.findall(r'^parent ([0-9a-f]{40})$', header, re.M) == expected_parents,
                    'binding/' + role + '-parents')

    paths = git('fixture-paths', 'diff', '--name-only', '--no-renames', merge, head)
    require(set(paths.splitlines()) == CARRIER_PATHS, 'binding/fixture-paths-mismatch')
    require(not git('tracked-clean', 'status', '--porcelain=v1', '--untracked-files=no'),
            'binding/checkout-has-tracked-edits')
    print(f'binding/managed-checkout {head} tree {tree} product {product} tree {product_tree}', flush=True)
    print(f'binding/protected-merge {merge} tree {merge_tree} first-parent {first}', flush=True)


def startup_observation(case, code, http, logs):
    with logs.open('rb') as stream:
        stream.seek(max(0, os.fstat(stream.fileno()).st_size - 65536))
        tail = stream.read(65536)
    if re.search(rb'control socket path [^\n]* exceeds 107 bytes', tail):
        reason = 'control-path-too-long'
    elif b'jj: declare this tool in the Bazel test' in tail:
        reason = 'undeclared-jj'
    elif b'missing required daemon tools:' in tail:
        reason = 'missing-daemon-tools'
    elif b'legiond holds its state directory' in tail:
        reason = 'control-opened'
    else:
        reason = 'unknown-before-control'
    child = 'running' if code is None else f'exit-{code}' if code >= 0 else f'signal-{-code}'
    print(f'{case} startup child={child} http={http if http is not None else "none"} reason={reason}', flush=True)


def await_boot(proc, base, case, logs, refusal=None, probe='/readyz', token=None):
    until = time.monotonic() + (110 if refusal else 75)
    served = False
    status = None
    while time.monotonic() < until and proc.poll() is None:
        try:
            status, _ = request(base + probe, token=token)
            if status == 200:
                served = True
                break
        except (OSError, urllib.error.URLError):
            pass
        time.sleep(0.05)
    code = proc.poll()
    if refusal is None:
        if not served or code is not None:
            startup_observation(case, code, status, logs)
            raise ProofFailure(case + ': daemon did not reach readiness')
    else:
        text = logs.read_text(errors='replace')
        matched = not served and code not in (None, 0) and all(phrase in text for phrase in refusal)
        if not matched or case == 'startup/overlong-control-path-refused':
            startup_observation(case, code, status, logs)
        require(matched, case + ': expected a specific refusal before readiness')
    print(case, flush=True)


@contextlib.contextmanager
def boot(operand, store, project, parent, nats, case, refusal=None, extra=None, state=None, forward=None):
    home = Path(tempfile.mkdtemp(prefix='boot-', dir=parent))
    omp = setup_omp(home, operand, forward)
    token = home / 'operator'
    token.write_text(uuid.uuid4().hex)
    token.chmod(0o600)
    state = state or home / 'state'
    env = dict(store.env, HOME=str(home), XDG_STATE_HOME=str(home / 'xdg'),
               OMP_PROFILE='legion', LEGION_OMP_PATH=str(omp))
    env['PATH'] = str(state / 'bin') + os.pathsep + store.env['PATH']
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        port = listener.getsockname()[1]
        cfg = {'project': project, 'bind': '127.0.0.1', 'port': port, 'postgres_dsn': store.dsn,
               'state_dir': str(state), 'operator_token_file': str(token), 'nats_urls': [nats]}
        if extra:
            cfg.update(extra[0])
            env.update(extra[1])
        if forward:
            private_tmux = home / 'tmux'
            private_tmux.mkdir()
            env.update(TMUX_TMPDIR=str(private_tmux), TERM='dumb')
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
WITNESS_MIGRATION = 20261117064152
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
CHILD_NOTICE = """select issue, tree, generation, extract(epoch from told_at)::bigint
    from children_first_notices where issue = 'FIX-1';"""
ARCHITECT_NOTICE = """select issue, tree, generation, arm, extract(epoch from told_at)::bigint
    from architect_stalled_notices where issue = 'FIX-1';"""
LIFECYCLE = """select project, tree, epoch, authority, cleanup_started, cleanup_confirmed_at is null,
    extract(epoch from updated_at)::bigint from tree_lifecycles where project = 'fix' and tree = 'FIX-1';"""
CARRY = """select issue_key, unit, variant, mode, carried, drawn_at is null from experiment_assignments
    where issue_key = 'FIX-1' and experiment = 'memory';"""
ORIGINAL_CARRY = 'FIX-1|tree|||t|t'
LEGACY_STEP = """select issue, task, place, starts, generation, run, claim from step_starts
    where issue = 'FIX-2' and task = 'default' and kind = 'step' and place = 2;"""
STEP = """select issue, task, (attempt).place, (attempt).starts, generation, run, claim from step_starts
    where issue = 'FIX-2' and task = 'default' and kind = 'step' and (attempt).place = 2;"""
ORIGINAL_STEP = 'FIX-2|default|2|3|7|open|legion-fix-fix-2-implementer'


def marker(migration):
    return f'select count(*) from schema_version where version = {migration};'


def retained_notice_rows(db, stage):
    db.check(CHILD_NOTICE, 'FIX-1|FIX-1|2|31', stage + '/original-child-notice')
    db.check(ARCHITECT_NOTICE, 'FIX-1|FIX-1|2|observe|32', stage + '/original-architect-notice')
    db.check(LIFECYCLE, 'fix|FIX-1|2|workflow|f|t|33', stage + '/original-tree-lifecycle')


def retained(db, stage, historical=False):
    db.check(RETIRED, '0', stage + '/retired-columns')
    db.check(marker(MIGRATION), '1', stage + '/migration-applied-once')
    db.check(marker(LEGACY_EXTRA), '1' if historical else '0', stage + '/historical-marker')
    db.check(RETRY_ROWS, ORIGINAL_RETRIES, stage + '/original-retries')
    db.check(READ_WITNESS, ORIGINAL_WITNESS, stage + '/original-witness')
    db.check(REFILLS, ORIGINAL_REFILLS, stage + '/original-refills')
    retained_notice_rows(db, stage)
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
    db.check(scoped('FIX-1', wake), '{FIX-1}\nFIX-2', 'database-fence/stored-tree-can-write-witness')
    db.sql(scoped('FIX-9', wake), 'database-fence/current-tree-cannot-write-witness', 'LGT01')
    db.check(scoped('FIX-9', retry), '{FIX-9}\nFIX-2', 'database-fence/current-tree-can-write-retry')
    db.sql(scoped('FIX-1', retry), 'database-fence/stored-tree-cannot-write-retry', 'LGT01')
    db.check("begin; select legion_take_exclusive('fix'); " + orphan + ' rollback;',
             'FIX-999', 'database-fence/exclusive-orphan-write-positive')
    db.sql(scoped('FIX-9', orphan), 'database-fence/orphan-retry-refused-under-tree', 'LGT01')
    db.sql(scoped('FIX-9', 'truncate child_release_retries;'), 'database-fence/tree-truncate-refused', 'LGT01')


def retired_column_controls(db):
    db.sql('select memory_carried from issues;', 'catalog/retired-memory-column-refused', '42703')
    db.sql('select marked_at from dispatch_issue_refills;', 'catalog/retired-refill-column-refused', '42703')


def seed(db, historical=False):
    db.check(RETIRED, '2', 'seed/legacy-columns-present')
    db.check(marker(LEGACY_EXTRA), '1' if historical else '0', 'seed/historical-marker')
    db.sql(Path(__file__).with_name('tree_storage_boot_setup.sql').read_text(), 'seed/previous-schema')
    db.check(RETRY_ROWS, ORIGINAL_RETRIES, 'seed/retry-rows-present')
    db.check(READ_WITNESS, ORIGINAL_WITNESS, 'seed/witness-present')
    db.check(LEGACY_STEP if historical else STEP, ORIGINAL_STEP, 'seed/original-step')
    db.check(REFILLS, ORIGINAL_REFILLS, 'seed/retained-refill-fields')
    retained_notice_rows(db, 'seed')
    db.check("select memory_carried from issues where key = 'FIX-1';", 't', 'seed/old-reader-sees-original-mark')


def positive_copy_guard(admin, original, candidate, temp, nats, checkout, migration_digest):
    migration = checkout / 'packages/daemon/internal/store/migrations/20270102072155_legacy_tree_columns.up.sql'
    require(digest(migration) == migration_digest, 'missing-carry/migration-digest-mismatch')
    mutant, removed = re.subn(r'^do \$retire\$\n.*?^end \$retire\$;\n', '', migration.read_text(), flags=re.M | re.S)
    require(removed == 1, 'missing-carry/mutant-guard-not-found')
    with admin.scratch(original) as (db, missing):
        db.sql("delete from experiment_assignments where issue_key = 'FIX-1' and experiment = 'memory';",
               'missing-carry/remove-copy')
        with boot(candidate, db, 'BOOT', temp, nats, 'missing-carry/refused-before-readiness',
                  ('23514', 'Cannot retire a memory carry mark without its assignment')):
            pass
        db.check(RETIRED, '2', 'missing-carry/rollback-keeps-both-columns')
        db.check(marker(MIGRATION), '0', 'missing-carry/migration-unrecorded')
        db.check("select memory_carried from issues where key = 'FIX-1';", 't', 'missing-carry/flag-intact')
        with admin.scratch(missing) as (unguarded, _):
            unguarded.sql(mutant, 'missing-carry/guard-removed-sql')
            try:
                unguarded.check(RETIRED, '2', 'missing-carry/rollback-keeps-both-columns')
            except ProofFailure as error:
                require(str(error) == 'missing-carry/rollback-keeps-both-columns: retained data differs',
                        'missing-carry/mutant-failed-for-other-reason')
            else:
                raise ProofFailure('missing-carry/guard-removed-mutant-survived')
            unguarded.check(RETIRED, '0', 'missing-carry/mutant-dropped-both-columns')
            unguarded.check("""select count(*) from experiment_assignments
                               where issue_key = 'FIX-1' and experiment = 'memory';""",
                            '0', 'missing-carry/guard-removed-mutant-rejected')
        db.sql("""insert into experiment_assignments (issue_key, experiment, unit, carried)
                  values ('FIX-1', 'memory', 'tree', true);""", 'missing-carry/restore-copy')
        with boot(candidate, db, 'BOOT', temp, nats, 'missing-carry/corrected-input-ready'):
            retained(db, 'missing-carry/corrected-input')


def historical_witness_replay(admin, original, historical, temp, nats):
    with admin.scratch(original) as (db, _):
        captured_at = db.sql("""update step_starts_rollback set taken_at = clock_timestamp()
                    where issue = 'FIX-2' returning extract(epoch from taken_at)::bigint;""",
                             'historical-witness/synthetic-capture-after-entry-migration')
        expected_witness = ORIGINAL_WITNESS.rsplit('|', 1)[0] + '|' + captured_at
        db.sql(f"""begin;
          insert into step_starts_rollback (issue, tree, witness, taken_at)
          select key, tree, step_run_witness(key, tree), now() from issues
          where key in (select issue from step_starts)
          on conflict (issue) do nothing;
          delete from schema_version where version = {WITNESS_MIGRATION};
          commit;""", 'historical-witness/capture-by-documented-way-back')
        db.check(READ_WITNESS, expected_witness, 'historical-witness/stored-original-tree-before-boot')
        db.check(LEGACY_STEP, ORIGINAL_STEP, 'historical-witness/start-open-before-replay')
        db.sql("update issues set phase = 'testing' where key = 'FIX-2';",
               'historical-witness/synthetic-older-phase-transition')
        db.check("select phase from issues where key = 'FIX-2';", 'testing',
                 'historical-witness/synthetic-older-phase-observed')
        db.sql('alter table step_starts_rollback rename column tree to hidden_tree;',
               'historical-witness/hide-column-on-scratch-store')
        db.sql(READ_WITNESS, 'historical-witness/independent-sql-reader-refused', '42703')
        state = temp / 'witness-replay-state'
        with boot(historical, db, 'BOOT', temp, nats, 'historical-witness/boot-reader-refused-SQLSTATE-42703',
                  ('20261117064152_step_starts_roll_forward', 'column r.tree does not exist', '42703'), state=state):
            pass
        db.check(marker(WITNESS_MIGRATION), '0', 'historical-witness/failed-replay-not-recorded')
        db.check(marker(MIGRATION), '0', 'historical-witness/later-retirement-not-recorded')
        db.check(RETIRED, '2', 'historical-witness/later-retirement-not-applied')
        db.check(LEGACY_STEP, ORIGINAL_STEP, 'historical-witness/refusal-keeps-open-start')
        db.sql('alter table step_starts_rollback rename column hidden_tree to tree;',
               'historical-witness/restore-column')
        db.check(READ_WITNESS, expected_witness, 'historical-witness/refusal-keeps-original-tree-witness')
        with boot(historical, db, 'BOOT', temp, nats, 'historical-witness/recovered-daemon-ready', state=state):
            db.check(marker(WITNESS_MIGRATION), '1', 'historical-witness/applied-once')
            db.check("select count(*) from step_starts_rollback where issue = 'FIX-2';", '0',
                     'historical-witness/witness-consumed')
            db.check(LEGACY_STEP, ORIGINAL_STEP.replace('|open|', '|ended|'), 'historical-witness/original-attempt-ended')


def retry_operations(base, identity, db, sequence, stage, seeded_at, charge='WAVE-5', unavailable=False):
    def post(path, value):
        status, body = request(base + path, 'POST', json.dumps(value).encode())
        return status, json.loads(body)

    status, refusal = post('/legion/v1/grants', dict(identity, secret=uuid.uuid4().hex))
    require((status, refusal.get('code')) == (403, 'INVALID_SESSION_SECRET'), stage + '/wrong-session-refusal')
    print(stage + '/wrong-session-refusal', flush=True)
    cases = [('WAVE-3', 'RETRY_UNAVAILABLE')] if unavailable else [
        ('WAVE-3', 'CHILD_RELEASE_BACKOFF'), ('WAVE-4', 'CHILD_RELEASE_STALLED'), (charge, 'CHILD_NOT_RECORDED'),
    ]
    for child, code in cases:
        status, grant = post('/legion/v1/grants', identity)
        require(status == 200 and grant.get('grantId'), stage + '/historical-architect-grant')
        got, answer = post('/legion/v1/waves/release', {'grantId': grant['grantId'], 'issues': [child]})
        require((got, answer.get('code')) == (500 if unavailable else 409, code), stage + '/' + code)
        print(stage + '/' + code, flush=True)
    if not unavailable:
        counts = (1, 3, 2, 2 if charge == 'WAVE-6' else 1)
        where = ('future-seed', 'future-seed', 'recharged', 'recharged' if charge == 'WAVE-6' else 'due-seed')
        want = '\n'.join(f'WAVE-{i}|{sequence[i]}|{counts[j]}|{"t" if i == 4 else "f"}|{where[j]}'
                         for j, i in enumerate(range(3, 7)))
        db.check(f"""select issue, dispatch_seq, attempts, exhausted,
                    case when not isfinite(next_at) then 'infinite'
                         when next_at = to_timestamp({seeded_at}) + interval '24 hours' then 'future-seed'
                         when next_at = to_timestamp({seeded_at}) - interval '1 hour' then 'due-seed'
                         when next_at > to_timestamp({seeded_at}) then 'recharged'
                    end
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


FORWARD_REPOSITORY = 'storage-fixture/wave'


@contextlib.contextmanager
def github_tunnel(port):
    class Tunnel(socketserver.StreamRequestHandler):
        def handle(self):
            try:
                self.relay()
            except OSError:
                return

        def relay(self):
            self.connection.settimeout(2)
            line = self.rfile.readline(4096)
            if not re.fullmatch(rb'CONNECT (?:api\.)?github\.com:443 HTTP/1\.[01]\r\n', line):
                self.connection.sendall(b'HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n')
                return
            for _ in range(32):
                if self.rfile.readline(4096) == b'\r\n':
                    break
            else:
                return
            with socket.create_connection(('127.0.0.1', port), timeout=2) as peer:
                self.connection.sendall(b'HTTP/1.1 200 Connection Established\r\n\r\n')
                both = (self.connection, peer)
                while True:
                    for source in select.select(both, (), ())[0]:
                        data = source.recv(65536)
                        if not data:
                            return
                        other = peer if source is self.connection else self.connection
                        other.sendall(data)

    with socketserver.ThreadingTCPServer(('127.0.0.1', 0), Tunnel) as server:
        server.daemon_threads = True
        thread = threading.Thread(target=server.serve_forever)
        thread.start()
        try:
            yield f'http://127.0.0.1:{server.server_address[1]}'
        finally:
            server.shutdown()
            thread.join()


def fixture_app_release(base, app_id, signing_key, env):
    def part(data):
        return base64.urlsafe_b64encode(data).decode().rstrip('=')

    now = int(time.time())
    signing = part(b'{"alg":"RS256"}') + '.' + part(json.dumps(
        {'iss': str(app_id), 'iat': now - 60, 'exp': now + 540}).encode())
    signed = subprocess.run(['openssl', 'dgst', '-sha256', '-sign', signing_key], input=signing.encode(),
                            env=env, capture_output=True, timeout=20)
    require(signed.returncode == 0, 'fixture/github-app-signature')
    local_jwt = signing + '.' + part(signed.stdout)
    status, response = request(f'{base}/repos/{FORWARD_REPOSITORY}/installation', token=local_jwt)
    require(status == 200, 'fixture/github-installation-refused')
    installation = json.loads(response)['id']
    status, response = request(f'{base}/app/installations/{installation}/access_tokens', 'POST', json.dumps({
        'permissions': {'contents': 'write', 'pull_requests': 'write', 'issues': 'write'},
        'repositories': [FORWARD_REPOSITORY.split('/')[1]],
    }).encode(), token=local_jwt)
    require(status == 201, 'fixture/github-token-refused')
    scoped = json.loads(response)
    require(scoped.get('repository_selection') == 'selected' and scoped.get('token'),
            'fixture/github-token-not-scoped')
    return {'installation_id': installation, 'token': scoped['token'], 'expires_at': scoped['expires_at']}


@contextlib.contextmanager
def forward_repository(checkout, directory, env, prior):
    root = directory / 'github'
    root.mkdir(mode=0o700)
    env = dict(env, HOME=str(root))
    standin = checkout / 'scripts/e2e/lib/github-standin.ts'
    ca, key, cert, tls_key, signing_key = (root / name for name in ('ca.pem', 'ca.key', 'tls.pem', 'tls.key', 'app.key'))
    require(invoke(['bun', standin, 'certificate', '--ca-cert', ca, '--ca-key', key, '--out-cert', cert,
                    '--out-key', tls_key], env).returncode == 0, 'fixture/github-certificate')
    require(invoke(['openssl', 'genpkey', '-algorithm', 'RSA', '-pkeyopt', 'rsa_keygen_bits:2048',
                    '-out', signing_key], env).returncode == 0, 'fixture/github-app-key')
    cli = ['bun', standin, 'serve', '--repository', FORWARD_REPOSITORY, '--dir', root / 'repository',
           '--tls-port', '0', '--tls-cert', cert, '--tls-key', tls_key, '--http-port', '0',
           '--listen', '127.0.0.1', '--log', root / 'calls.jsonl']
    with subprocess.Popen(cli, cwd=root, env=env, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL) as proc:
        try:
            require(select.select([proc.stdout], [], [], 20)[0], 'fixture/github-not-ready')
            ports = json.loads(proc.stdout.readline(4096))
            require(ports.get('repository') == FORWARD_REPOSITORY, 'fixture/github-wrong-repository')
            plain = f"http://127.0.0.1:{ports['httpPort']}"
            with github_tunnel(ports['tlsPort']) as proxy:
                connection = {'HTTPS_PROXY': proxy, 'https_proxy': proxy, 'HTTP_PROXY': proxy, 'http_proxy': proxy,
                              'NO_PROXY': '127.0.0.1,localhost', 'no_proxy': '127.0.0.1,localhost',
                              'SSL_CERT_FILE': str(ca), 'GIT_SSL_CAINFO': str(ca), 'GIT_TERMINAL_PROMPT': '0'}
                config = dict(prior[0], github_apps={}, runtime={'tmux': {'pane_env': connection}})
                for role, app_id in (('implement', 1001), ('review', 1002)):
                    release = fixture_app_release(plain, app_id, signing_key, env)
                    path = root / (role + '-release.json')
                    path.write_text(json.dumps({'installations': {FORWARD_REPOSITORY.split('/')[0]: release}}))
                    path.chmod(0o600)
                    config['github_apps'][role] = {'app_id': str(app_id), 'token_command': 'cat ' + shlex.quote(str(path))}
                    if role == 'implement':
                        git_env = dict(env, **connection, GIT_CONFIG_COUNT='1', GIT_CONFIG_KEY_0='http.extraHeader',
                                       GIT_CONFIG_VALUE_0='Authorization: Bearer ' + release['token'])
                        git = os.environ['LEGION_TEST_GIT']
                        result = invoke([git, 'ls-remote', '--exit-code', f'https://github.com/{FORWARD_REPOSITORY}.git',
                                         'refs/heads/main'], git_env)
                        require(result.returncode == 0 and re.fullmatch(r'[0-9a-f]{40}\trefs/heads/main\n', result.stdout),
                                'fixture/github-default-branch-unreadable')
                print('fixture/github-repository-served', flush=True)
                yield config, dict(prior[1], **connection)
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
            DISPATCH_IDENTITY_HEADER_TRUSTED='1', NATS_URLS=nats,
            ENVOY_URL=listener, ENVOY_TOKEN=envoy_token,
            DISPATCH_SIGNING_KEY=uuid.uuid4().hex + uuid.uuid4().hex, DISPATCH_WEB_DIST=str(web),
            DISPATCH_AGENT_TOKEN=uuid.uuid4().hex, DISPATCH_AGENT_SECRETS_URL=broker,
            DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=str(account_file)), 'DISPATCH_LISTEN_FD', 'DISPATCH_PORT'))
        await_boot(proc, dispatch, 'fixture/dispatch-ready', logs, probe='/healthz')

        def human(path, method, want, data=None, version=1, write_key=None,
                  refusal='fixture/Dispatch write or read refused'):
            status, response = request(dispatch + f'/api/v{version}' + path, method,
                                       json.dumps(data).encode() if data is not None else None,
                                       person=operator, write_key=write_key)
            require(status == want, refusal)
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
                        'AGENT_SECRETS_MACHINE_TOKEN_FILE': str(identity_file)}), sequence, human, dispatch_db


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


WAVE_RETRIES = """select issue, dispatch_seq, attempts, extract(epoch from next_at), exhausted
    from child_release_retries where issue in ('WAVE-3','WAVE-4','WAVE-5','WAVE-6') order by issue;"""


def forward_route_refusals(base, operator, identity, db):
    def post(path, value, token=None):
        status, body = request(base + path, 'POST', json.dumps(value).encode(), token=token)
        return status, json.loads(body)

    status, answer = post('/legion/v1/grants', dict(identity, secret=uuid.uuid4().hex))
    require((status, answer.get('code')) == (403, 'INVALID_SESSION_SECRET'),
            'historical-copy/forward-wrong-session-refusal')
    print('historical-copy/forward-wrong-session-refusal', flush=True)
    status, answer = post('/legion/v1/grants', identity)
    require((status, answer.get('code')) == (403, 'INVALID_SESSION_SECRET'),
            'historical-copy/forward-old-capability-still-active')
    print('historical-copy/forward-old-capability-refused', flush=True)
    hashed = hashlib.sha256(identity['secret'].encode()).hexdigest()
    session = identity['sessionId']
    db.check(f"""select count(*) from claims c where c.token = 'legion-wave-wave-1-architect'
                 and c.issue = 'WAVE-1' and c.tree = 'WAVE-1' and c.session = '{session}'
                 and c.generation = 1 and c.terminal_capability_generation = 1
                 and c.terminal_capability_hash = decode('{hashed}', 'hex')
                 and coalesce(octet_length(c.capability_hash), 0) = 0
                 and not exists (select from claim_launches l where l.claim = c.token);""",
             '1', 'historical-copy/forward-revocation-without-start')
    status, grant = post('/legion/v1/grants', {}, token=operator)
    require(status == 200 and grant.get('grantId'), 'historical-copy/forward-current-operator-refused')
    print('historical-copy/forward-current-operator-authenticated', flush=True)
    status, answer = post('/legion/v1/waves/release', {'grantId': grant['grantId'], 'issues': ['WAVE-6']},
                          token=operator)
    require((status, answer.get('code')) == (410, 'ROUTE_REMOVED'), 'historical-copy/forward-old-route-not-retired')
    print('historical-copy/forward-old-route-refused', flush=True)


def forward_dispatch_admission(db, dispatch, board, worker):
    dispatch('/issues/WAVE-1', 'PATCH', 200, {'labels_add': ['legion'], 'repo': FORWARD_REPOSITORY}, version=2)
    child = dispatch('/issues', 'POST', 201, {'project': 'WAVE', 'title': 'Forward admission', 'parent': 'WAVE-1',
                                              'repo': FORWARD_REPOSITORY})
    require(child.get('key') == 'WAVE-7' and child.get('status') in ('backlog', 'triage')
            and child.get('resolved_repo') == FORWARD_REPOSITORY,
            'historical-copy/native-child-not-eligible')
    db.check("select count(*) from claims where issue = 'WAVE-7';", '0', 'historical-copy/native-no-prior-launch')
    path, key = '/issues/WAVE-7', str(uuid.uuid4())
    labeled = dispatch(path, 'PATCH', 200, {'labels_add': ['legion']}, version=2)
    require('legion' in labeled.get('labels', ()) and labeled.get('status') == child['status']
            and isinstance(labeled.get('last_seq'), int), 'historical-copy/native-child-label-not-stored')
    update = {'status': 'todo', 'expected_sequence': labeled['last_seq'], 'write_id': str(uuid.uuid4())}

    def release_child():
        return dispatch(path + '/status-writes', 'POST', 200, update, version=2, write_key=key,
                        refusal='historical-copy/native-dispatch-write-refused')

    released = release_child()
    revision = released.get('last_seq')
    require(released.get('key') == 'WAVE-7' and released.get('status') == 'todo'
            and isinstance(revision, int) and revision > labeled['last_seq'],
            'historical-copy/native-dispatch-did-not-release')
    board.check(f"""select e.seq from event_write_ids w join events e on e.id = w.event_id
                    where w.write_id = '{update["write_id"]}' and w.issue_key = 'WAVE-7'
                      and e.type = 'issue.updated' and e.payload->>'status' = 'todo';""",
                str(revision), 'historical-copy/native-release-event-bound')
    launch = """select c.tree, c.generation, l.generation, c.locator is not null
                from claims c join claim_launches l on l.claim = c.token
                where c.issue = 'WAVE-7' and c.role = 'architect' order by l.generation;"""
    until = time.monotonic() + 20
    while True:
        current = db.sql(launch, 'historical-copy/read-forward-launch')
        require('\n' not in current, 'historical-copy/native-child-launched-twice')
        match = re.fullmatch(r'WAVE-1\|([1-9][0-9]*)\|\1\|t', current)
        if match and worker.is_file():
            generation = match[1]
            if worker.read_text() == generation:
                break
        require(time.monotonic() < until, 'historical-copy/native-child-not-launched')
        time.sleep(0.1)
    db.check(f"""select count(*) from issues where key = 'WAVE-7' and project = 'WAVE'
                 and status = 'in_progress' and issue_state = 'admitted' and last_dispatch_seq >= {revision};""",
             '1', 'historical-copy/native-dispatch-admission')
    print('historical-copy/native-launch-once', flush=True)
    replayed = release_child()
    require(replayed.get('key') == 'WAVE-7' and replayed.get('last_seq') == revision,
            'historical-copy/native-replay-not-idempotent')
    board.check("""select count(*) from events where issue_key = 'WAVE-7' and type = 'issue.updated'
                   and payload->'changed' ? 'status' and payload->>'status' = 'todo';""",
                '1', 'historical-copy/native-replay-keeps-one-release')
    db.check(launch, current, 'historical-copy/native-replay-keeps-launch')


def legacy_cycle(admin, contrast, previous, candidate, temp, nats, checkout):
    with admin.scratch() as (db, name), historical_dependencies(admin, temp, nats) as (extra, sequence, dispatch, board):
        with boot(contrast, db, 'BOOT', temp, nats, 'active-rollback/original-daemon-ready'):
            pass
        seed(db, historical=True)
        historical_witness_replay(admin, name, contrast, temp, nats)
        identity = restore_architect(db, sequence, contrast['contract'])
        seeded_at = int(db.sql('select floor(extract(epoch from clock_timestamp()))::bigint;', 'seed/database-clock'))
        future = f"to_timestamp({seeded_at}) + interval '24 hours'"
        due = f"to_timestamp({seeded_at}) - interval '1 hour'"
        db.sql(f"""insert into child_release_retries (issue, dispatch_seq, attempts, next_at, exhausted)
                  values ('WAVE-3', {sequence[3]}, 1, {future}, false),
                         ('WAVE-4', {sequence[4]}, 3, {future}, true),
                         ('WAVE-5', {sequence[5]}, 1, {due}, false),
                         ('WAVE-6', {sequence[6]}, 1, {due}, false);""", 'seed/real-wave-retries')
        db.check("""select issue, isfinite(next_at), next_at > clock_timestamp()
                    from child_release_retries where issue in ('WAVE-3','WAVE-4','WAVE-5','WAVE-6') order by issue;""",
                 'WAVE-3|t|t\nWAVE-4|t|t\nWAVE-5|t|f\nWAVE-6|t|f', 'seed/finite-future-and-due-retries')
        state = temp / 'wave-state'
        with boot(contrast, db, 'WAVE', temp, nats, 'active-rollback/original-wave-ready', extra=extra, state=state) as (base, _):
            db.sql("update child_release_retries set next_at = 'infinity' where issue = 'WAVE-3';",
                   'retry-sentinel/inject-unreadable-timestamp')
            retry_operations(base, identity, db, sequence, 'retry-sentinel', seeded_at, unavailable=True)
            db.sql(f"update child_release_retries set next_at = {future} where issue = 'WAVE-3';",
                   'retry-sentinel/restore-finite-timestamp')
            retry_operations(base, identity, db, sequence, 'active-rollback/original', seeded_at)
            charged = db.sql(WAVE_RETRIES, 'active-rollback/record-exact-first-charge')
        with admin.scratch(name) as (compatible, compatible_name):
            current_state = temp / 'legacy-state'
            for stage, binary in (('upgraded', candidate), ('restarted', candidate),
                                  ('published-previous-rollback', previous),
                                  ('published-previous-restart', previous), ('reapplied', candidate)):
                with boot(binary, db, 'BOOT', temp, nats, 'active-rollback/' + stage + '-ready', state=current_state):
                    retained(db, 'active-rollback/' + stage, historical=True)
                    db.check(WAVE_RETRIES, charged, 'active-rollback/' + stage + '/original-writer-result-retained')
            with boot(contrast, db, 'BOOT', temp, nats, 'historical-binary/newer-schema-refused-SQLSTATE-42703',
                      ('column c.suspended_by does not exist', '42703')):
                pass
            retained(db, 'historical-binary/converted-store-unchanged', historical=True)

            with boot(contrast, compatible, 'WAVE', temp, nats, 'historical-copy/rolled-back-ready',
                      extra=extra, state=temp / 'historical-copy-state') as (base, _):
                retry_operations(base, identity, compatible, sequence, 'historical-copy/rolled-back',
                                 seeded_at, charge='WAVE-6')
                both_charged = compatible.sql(WAVE_RETRIES, 'historical-copy/record-exact-both-charges')
            with admin.scratch(compatible_name) as (damaged, _):
                damaged.sql('drop table child_release_retries;', 'retry-loss/drop-from-scratch-copy')
                damaged.sql('select issue from child_release_retries;', 'retry-loss/table-does-not-resolve', '42P01')
                with boot(contrast, damaged, 'WAVE', temp, nats, 'retry-loss/daemon-ready', extra=extra) as (base, _):
                    retry_operations(base, identity, damaged, sequence, 'retry-loss', seeded_at, unavailable=True)
            worker = temp / 'forward-worker'
            with forward_repository(checkout, temp, admin.env, extra) as forward_extra, \
                    boot(candidate, compatible, 'WAVE', temp, nats, 'historical-copy/forward-daemon-ready',
                         extra=forward_extra, forward=worker) as (base, operator):
                retained(compatible, 'historical-copy/reapplied', historical=True)
                compatible.check(WAVE_RETRIES, both_charged, 'historical-copy/both-old-writer-results-retained')
                forward_route_refusals(base, operator, identity, compatible)
                compatible.check(WAVE_RETRIES, both_charged, 'historical-copy/forward-refusal-keeps-exact-retries')
                forward_dispatch_admission(compatible, dispatch, board, worker)
                compatible.check(WAVE_RETRIES, both_charged, 'historical-copy/native-forward-keeps-exact-retries')


def main():
    print('setup/fixture-entry', flush=True)
    require(len(sys.argv) == 4 and os.environ.get('TEST_SRCDIR') and os.environ.get('TEST_TMPDIR'),
            'setup/expected-manifest-digest-and-checkout')
    env = {'PATH': os.environ['PATH'], 'LANG': 'C.UTF-8', 'AWS_EC2_METADATA_DISABLED': 'true', 'NO_PROXY': '*'}
    checkout = Path(sys.argv[3]).resolve(strict=True)
    print('setup/checkout-resolved', flush=True)
    manifest_path = Path(sys.argv[1]).resolve(strict=True)
    manifest_digest = digest(manifest_path)
    require(manifest_digest == sys.argv[2], 'proof manifest digest mismatch')
    manifest = json.loads(manifest_path.read_text())
    require(manifest['format'] == 3, 'unsupported proof manifest')
    previous = manifest['previous']
    require(re.fullmatch(r'legion-v\d+\.\d+\.\d+', previous['tag'])
            and previous['entry'] == 'legiond'
            and set(previous['binaries']) == {'legion', 'legiond'}
            and previous['commit'] != DEPLOYMENT_PREVIOUS['commit'], 'wrong published predecessor identity')
    require(manifest['contrast'] == CONTRAST, 'wrong active rollback contrast identity')
    require(manifest['deployment-previous'] == DEPLOYMENT_PREVIOUS, 'wrong deployment rollback identity')
    print('setup/manifest-verified', flush=True)
    bind_checkout(checkout, manifest['candidate'], env)
    psql = shutil.which('psql', path=env['PATH'])
    require(psql, 'missing pinned PostgreSQL client')
    dsn = os.environ['LEGION_TEST_PG_DSN']
    nats = os.environ['LEGION_TEST_NATS_URLS'].split(',')[0]
    url = urllib.parse.urlsplit(dsn)
    require(url.scheme == 'postgres' and url.hostname == '127.0.0.1' and url.path == '/postgres' and
            urllib.parse.urlsplit(nats).hostname == '127.0.0.1', 'test accepts only its isolated services')
    admin = Store(dsn, psql, env)
    print(f'startup/bazel-test-tmpdir-bytes {len(os.fsencode(os.environ["TEST_TMPDIR"]))}', flush=True)
    with tempfile.TemporaryDirectory(prefix='legion-storage-', dir='/tmp') as scratch:
        temp = Path(scratch)
        candidate, previous, deployed, contrast = [
            executable(manifest[name], temp / name, manifest_path.parent, env, name)
            for name in ('candidate', 'previous', 'deployment-previous', 'contrast')
        ]
        print('setup/comparator-inputs-verified', flush=True)
        for name, old in (('legion', contrast), ('legiond', previous), ('legiond', deployed)):
            require(identity_stamp(old['versions'][name], name, candidate['carrier'], True) is None,
                    'candidate substitution was not refused')
        print('binding/3-candidate-substitutions-refused', flush=True)
        provision = invoke([runfile('BUCKETS'), '-private-projects-synced', '-role-stores'],
                           dict(env, FIXTUREBUCKETS_URL=nats), timeout=40)
        require(provision.returncode == 0, 'fixture/NATS-buckets-not-provisioned')
        print('binding/candidate-hashes-above-are-from-managed-bazel-runfiles', flush=True)
        for name, meta in (('previous', previous), ('deployment-previous', deployed), ('contrast', contrast)):
            print('bound-' + name + ' ' + meta['commit'], flush=True)
        print('bound-proof-manifest ' + manifest_digest, flush=True)
        print('setup/runtime-entry', flush=True)

        with admin.scratch() as (fresh, _):
            state = temp / 'fresh-state'
            with boot(candidate, fresh, 'BOOT', temp, nats, 'startup/overlong-control-path-refused',
                      ('control socket path ', ' exceeds 107 bytes'), state=temp / ('x' * 108)):
                pass
            fresh.check("select to_regclass('schema_version') is null;", 't',
                        'startup/refusal-left-database-fresh')
            for stage in ('fresh-install', 'fresh-restart'):
                with boot(candidate, fresh, 'BOOT', temp, nats, stage + '/ready', state=state):
                    require((state / CONTROL_SOCKET).is_socket(), stage + '/control-socket-not-open')
                    print(stage + '/control-socket-open', flush=True)
                    fresh.check(RETIRED, '0', stage + '/retired-columns')
                    fresh.check(marker(MIGRATION), '1', stage + '/migration-applied-once')
                    fresh.check("select count(*) from child_release_retries;", '0', stage + '/live-retry-table')
                    fresh.check("select count(*) from step_starts_rollback;", '0', stage + '/live-witness-table')

        with admin.scratch() as (upgraded, name):
            with boot(previous, upgraded, 'BOOT', temp, nats, 'published-previous/original-daemon-ready', state=temp / 'upgrade-state'):
                pass
            seed(upgraded)
            positive_copy_guard(admin, name, candidate, temp, nats, checkout,
                                manifest['candidate']['migration_sha256'])
            for stage, binary in (('upgrade', candidate), ('restart', candidate),
                                  ('published-previous-rollback', previous),
                                  ('published-previous-restart', previous), ('forward-reapply', candidate)):
                with boot(binary, upgraded, 'BOOT', temp, nats, stage + '/ready', state=temp / 'upgrade-state') as (base, _):
                    retained(upgraded, stage)
                    if stage == 'upgrade':
                        with boot(previous, upgraded, 'BOOT', temp, nats, 'exclusive-daemon/second-owner-refused',
                                  ('held by another live daemon on this database',)):
                            pass
                        require(request(base + '/readyz')[0] == 200, 'exclusive-daemon/original-still-ready')
                        print('exclusive-daemon/original-still-ready', flush=True)
                        fence_controls(upgraded)
                        retired_column_controls(upgraded)
        with admin.scratch() as (deployment, _):
            state = temp / 'deployment-state'
            with boot(deployed, deployment, 'BOOT', temp, nats, 'deployment-previous/original-daemon-ready', state=state):
                pass
            seed(deployment)
            for stage, binary in (('upgrade', candidate), ('rollback', deployed),
                                  ('restart', deployed), ('forward-reapply', candidate)):
                stage = 'deployment-previous/' + stage
                with boot(binary, deployment, 'BOOT', temp, nats, stage + '/ready', state=state):
                    retained(deployment, stage)
        legacy_cycle(admin, contrast, previous, candidate, temp, nats, checkout)


if __name__ == '__main__':
    try:
        main()
    except ProofFailure as error:
        sys.exit(str(error))
    except (KeyError, ValueError, OSError, subprocess.TimeoutExpired, tarfile.TarError) as error:
        sys.exit('proof setup failed: ' + type(error).__name__)
