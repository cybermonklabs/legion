#!/usr/bin/env python3
"""Equality, size and crash checks of cgcow against stock SQLite files, run inside a build Job (submit.py renders the Job).

`refs` builds four commits with fixed dates in a repository: cgeq-base (the base tree, no parent), cgeq-one (the base
tree with the one path that a one-file commit changes), cgeq-many and cgeq-hour (the trees of two later commits).
`job` indexes cgeq-base with stock `codegraph init` and seals it. The equality arm runs, for each edit, stock
`codegraph sync` on a full copy (A) and through `cgcow_attach` (one run for each layer build), then compares `query`,
`callers --json` and `node` output for a fixed sample of symbols, a per-table digest of every table, and the size of
each checkout file against the base. The crash arm kills stock `codegraph sync` through the test-hook build at page
writes, WAL commits, checkpoints and random times, reopens the database with the production build and compares it with
a replay of the build's shadow WAL log. Output is JSON lines that start with `CGEQ ` and hold counts, sizes and
digests only, never a path, a symbol or a file's content.
"""

import argparse
import base64
import hashlib
import importlib.util
import json
import math
import os
import queue
import random
import re
import shutil
import signal
import struct
import subprocess
import sys
import threading
import time
from collections import Counter
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
NODE = os.environ.get('CGEQ_NODE', '/opt/codegraph/node')
CODEGRAPH = os.environ.get('CGEQ_CODEGRAPH', '/opt/codegraph/bin/codegraph')
DBTOOL = HERE / 'dbtool.cjs'
REPLAYER = HERE.parent / 'shadow_replay.py'
REFS = ('cgeq-base', 'cgeq-one', 'cgeq-many', 'cgeq-hour')
SETS = {'one': 'cgeq-one', 'many': 'cgeq-many', 'hour': 'cgeq-hour'}
CONTROLS = ('wbase', 'dropblock', 'copybase')
KILL_KINDS = ('slot-write', 'slot-bit', 'wal-sync', 'checkpoint', 'wal-truncate')
REQUIRED_KINDS = ('slot-write', 'wal-sync', 'checkpoint')
RECOVERED = ('last', 'next', 'refused')
BLOCK = 4096
SAMPLE_KINDS = 'function,method,class,interface,struct,trait,enum,type_alias,variable,constant,property,field'
VALVE = {'CODEGRAPH_WAL_VALVE_MB': '1'}
FIXED = {
    'GIT_AUTHOR_NAME': 'cgeq', 'GIT_AUTHOR_EMAIL': 'cgeq@invalid', 'GIT_AUTHOR_DATE': '2000-01-01T00:00:00Z',
    'GIT_COMMITTER_NAME': 'cgeq', 'GIT_COMMITTER_EMAIL': 'cgeq@invalid', 'GIT_COMMITTER_DATE': '2000-01-01T00:00:00Z',
}


def now():
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())


def emit(event, **fields):
    print('CGEQ ' + json.dumps({'ev': event, 'at': now(), **fields}, sort_keys=True), flush=True)


def git(repo, *args, env=None, text=True):
    return subprocess.run(['git', '-C', str(repo), *args], check=True, capture_output=True, text=text,
                          env={**os.environ, **FIXED, **(env or {})}).stdout


def sha256_file(path):
    digest = hashlib.sha256()
    with open(path, 'rb') as stream:
        for chunk in iter(lambda: stream.read(1 << 22), b''):
            digest.update(chunk)
    return digest.hexdigest()


def size(path):
    try:
        st = os.stat(path)
    except FileNotFoundError:
        return None
    return {'bytes': st.st_size, 'alloc': st.st_blocks * 512}


def make_refs(repo, base, one, many, hour):
    """Write the four cgeq refs into repo. Returns identifiers and counts only."""
    parent = git(repo, 'rev-parse', f'{one}^').strip()
    paths = [p for p in git(repo, 'diff-tree', '-r', '--no-renames', '--name-only', '--no-commit-id', parent, one).split('\n') if p]
    if len(paths) != 1:
        raise SystemExit(f'the one-file commit changes {len(paths)} paths')
    path = paths[0]
    if git(repo, 'ls-tree', parent, '--', path) != git(repo, 'ls-tree', base, '--', path):
        raise SystemExit('the one-file commit does not start from the base blob at its path')
    entry = git(repo, 'ls-tree', one, '--', path).split('\t')[0].split()
    base_tree = git(repo, 'rev-parse', f'{base}^{{tree}}').strip()
    index = Path(git(repo, 'rev-parse', '--absolute-git-dir').strip()) / 'cgeq-index'
    env = {'GIT_INDEX_FILE': str(index)}
    git(repo, 'read-tree', base_tree, env=env)
    if entry:
        git(repo, 'update-index', '--add', '--cacheinfo', f'{entry[0]},{entry[2]},{path}', env=env)
    else:
        git(repo, 'update-index', '--force-remove', '--', path, env=env)
    one_tree = git(repo, 'write-tree', env=env).strip()
    index.unlink()
    trees = {'cgeq-base': base_tree, 'cgeq-one': one_tree,
             'cgeq-many': git(repo, 'rev-parse', f'{many}^{{tree}}').strip(),
             'cgeq-hour': git(repo, 'rev-parse', f'{hour}^{{tree}}').strip()}
    commits = {'cgeq-base': git(repo, 'commit-tree', base_tree, '-m', 'cgeq base').strip()}
    for ref in REFS[1:]:
        commits[ref] = git(repo, 'commit-tree', trees[ref], '-p', commits['cgeq-base'], '-m', ref).strip()
    for ref in REFS:
        git(repo, 'update-ref', f'refs/heads/{ref}', commits[ref])
    changed = {ref: len([p for p in git(repo, 'diff', '--no-renames', '--name-only', commits['cgeq-base'], commits[ref]).split('\n') if p])
               for ref in REFS[1:]}
    return {'base': base, 'one': one, 'many': many, 'hour': hour, 'trees': trees, 'commits': commits, 'git_changed': changed}


class Measured:
    """Run a command with its output in a file; record wall time, peak RSS (wait4) and peak sizes of watched files."""

    def __init__(self, cmd, *, env, cwd, log, watch=None, timeout=None):
        watch = watch or {}
        self.peaks = {name: 0 for name in watch}
        stop = threading.Event()
        expired = []

        def sample():
            while not stop.is_set():
                for name, path in watch.items():
                    try:
                        self.peaks[name] = max(self.peaks[name], os.stat(path).st_size)
                    except FileNotFoundError:
                        pass
                stop.wait(0.05)

        sampler = threading.Thread(target=sample, daemon=True)
        sampler.start()
        start = time.monotonic()
        with open(log, 'ab') as out:
            proc = subprocess.Popen(cmd, cwd=cwd, env=env, stdout=out, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
                                    start_new_session=True)

            def expire():
                expired.append(True)
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass

            timer = threading.Timer(timeout, expire) if timeout else None
            if timer:
                timer.start()
            _, status, usage = os.wait4(proc.pid, 0)
            if timer:
                timer.cancel()
            proc.returncode = os.waitstatus_to_exitcode(status)
        stop.set()
        sampler.join()
        self.rc = proc.returncode
        self.timed_out = bool(expired)
        self.wall_s = round(time.monotonic() - start, 2)
        self.maxrss_kib = usage.ru_maxrss


def node_json(args, env, timeout=3600):
    proc = subprocess.run([NODE, str(DBTOOL), *args], env=env, capture_output=True, text=True, timeout=timeout)
    if proc.returncode:
        refusal = re.search(r'^cgcow: ([a-z ]+):', proc.stderr, re.M)
        return {'error': f'dbtool {args[0]} exited {proc.returncode}', 'refusal': refusal.group(1) if refusal else None,
                'stderr_sha256': hashlib.sha256(proc.stderr.encode()).hexdigest()}
    return json.loads(proc.stdout)


def load_replayer():
    spec = importlib.util.spec_from_file_location('shadow_replay', REPLAYER)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def wal_commits(path, checksum):
    """Frames of a WAL file that SQLite's recovery accepts: header and rolling checksums valid, salts equal."""
    with open(path, 'rb') as wal:
        header = wal.read(32)
        if len(header) < 32:
            return None
        magic, _, page_size = struct.unpack_from('>III', header)
        if magic not in (0x377F0682, 0x377F0683):
            return None
        order = '>' if magic & 1 else '<'
        state = checksum(header[:24], (0, 0), order)
        if state != struct.unpack_from('>II', header, 24):
            return None
        frames, index = [], 0
        while len(frame := wal.read(24 + page_size)) == 24 + page_size:
            index += 1
            page, commit = struct.unpack_from('>II', frame)
            if not page or frame[8:16] != header[16:24]:
                break
            state = checksum(frame[:8], state, order)
            state = checksum(memoryview(frame)[24:], state, order)
            if state != struct.unpack_from('>II', frame, 16):
                break
            frames.append({'index': index, 'page': page, 'commit': commit, 'offset': 32 + (index - 1) * (24 + page_size) + 24})
    return {'page_size': page_size, 'frames': frames}


class Checkout:
    def __init__(self, repo):
        self.repo = Path(repo)
        self.cg = self.repo / '.codegraph'
        self.db = self.cg / 'codegraph.db'
        self.root = str(self.repo).encode()

    def clean(self):
        self.cg.mkdir(exist_ok=True)
        for entry in self.cg.iterdir():
            if entry.name != '.gitignore':
                if entry.is_dir() and not entry.is_symlink():
                    shutil.rmtree(entry)
                else:
                    entry.unlink()

    def container(self):
        found = [p for p in self.cg.iterdir() if p.name.startswith('codegraph.db.cgcow-') and p.name.count('.') == 2
                 and not p.name.endswith(('-wal', '-shm', '-journal'))]
        return found[0] if len(found) == 1 else None


class Harness:
    def __init__(self, args):
        self.args = args
        self.work = Path(args.work).resolve()
        self.main = Checkout(self.work / 'repo')
        self.repo = self.main.repo
        self.logs = self.work / 'logs'
        self.out = self.work / 'out'
        self.base = self.work / 'base' / 'codegraph.db'
        for directory in (self.logs, self.out, self.base.parent):
            directory.mkdir(parents=True, exist_ok=True)
        self.env = {**os.environ, 'DO_NOT_TRACK': '1'}
        self.env.pop('NODE_OPTIONS', None)
        root = Path(args.so_root) if args.so_root else None
        self.layers = {name: root / name for name in args.variants.split(',') if name} if root else {}
        self.prod = self.layers.get('prod')
        self.summary = []

    def env_for(self, layer, extra=None):
        env = dict(self.env)
        if layer is not None:
            env['NODE_OPTIONS'] = f'--require={layer / "preload.cjs"}'
        env.update(extra or {})
        return env

    def prepare(self):
        a = self.args
        if self.repo.exists():
            shutil.rmtree(self.repo)
        self.repo.mkdir()
        git(self.repo, 'init', '-q')
        if a.bundle:
            git(self.repo, 'fetch', '-q', a.bundle, *(f'refs/heads/{r}:refs/heads/{r}' for r in REFS))
            refs = {'commits': {r: git(self.repo, 'rev-parse', r).strip() for r in REFS},
                    'trees': {r: git(self.repo, 'rev-parse', f'{r}^{{tree}}').strip() for r in REFS}}
            base = refs['commits']['cgeq-base']
            refs['git_changed'] = {r: len([p for p in git(self.repo, 'diff', '--no-renames', '--name-only', base, r).split('\n') if p]) for r in REFS[1:]}
        else:
            git(self.repo, 'fetch', '-q', '--depth=2', '--no-tags', a.remote, a.base, a.one, a.many, a.hour)
            refs = make_refs(self.repo, a.base, a.one, a.many, a.hour)
        if a.expect_trees:
            expected = json.loads(a.expect_trees)
            if expected != refs['trees']:
                raise SystemExit('the trees differ from the expected trees')
        git(self.repo, 'checkout', '-q', 'cgeq-base')
        emit('refs', repository=a.name, **refs)

    def build_base(self):
        co = self.main
        log = self.logs / 'init.log'
        run = Measured([CODEGRAPH, 'init', '-y', str(self.repo)], env=self.env, cwd=self.repo, log=log,
                       watch={'wal': co.cg / 'codegraph.db-wal'}, timeout=self.args.init_timeout)
        if run.rc:
            emit('base', repository=self.args.name, init_rc=run.rc, init_wall_s=run.wall_s, init_maxrss_kib=run.maxrss_kib)
            raise SystemExit('codegraph init failed')
        seal = node_json(['seal', str(co.db)], self.env)
        leftovers = sorted(p.name for p in co.cg.iterdir() if p.name not in ('.gitignore', 'codegraph.db'))
        shutil.move(str(co.db), self.base)
        co.clean()
        os.chmod(self.base, 0o644)
        self.base_sha = sha256_file(self.base)
        self.base_alloc = size(self.base)['alloc']
        emit('base', repository=self.args.name, init_rc=run.rc, init_wall_s=run.wall_s, init_maxrss_kib=run.maxrss_kib,
             init_peak_wal=run.peaks['wal'], seal=seal, leftover_kinds=len(leftovers), sha256=self.base_sha,
             size=size(self.base), counts=node_json(['counts', str(self.base)], self.env))

    def choose_sample(self, changed, env):
        listed = self.work / 'changed.json'
        listed.write_text(json.dumps(changed))
        found = {}
        for db in (self.base, self.main.db):
            names = node_json(['names', str(db), str(listed), SAMPLE_KINDS], env)
            if 'error' in names:
                raise SystemExit('could not read symbol names')
            found.setdefault('changed', set()).update(names['changed'])
            found.setdefault('other', set()).update(names['other'])
        listed.unlink()
        usable = lambda name: name and '\n' not in name and '\0' not in name
        in_changed = sorted(n for n in found['changed'] if usable(n))
        rest = sorted((n for n in found['other'] if usable(n) and n not in found['changed']),
                      key=lambda n: hashlib.sha256(n.encode()).hexdigest())[:self.args.sample_other]
        sample = in_changed + rest
        return sample, {'changed_file_symbols': len(in_changed), 'other': len(rest), 'total': len(sample),
                        'sha256': hashlib.sha256('\n'.join(sample).encode()).hexdigest()}

    def queries(self, sample, env, tag):
        directory = self.out / tag
        directory.mkdir(parents=True, exist_ok=True)
        root = str(self.repo)
        jobs = []
        for index, name in enumerate(sample):
            jobs.append(('query', index, [CODEGRAPH, 'query', '-p', root, '--', name]))
            jobs.append(('callers', index, [CODEGRAPH, 'callers', '-p', root, '-j', '--', name]))
            jobs.append(('node', index, [CODEGRAPH, 'node', '-p', root, '--', name]))

        def one(job):
            kind, index, cmd = job
            try:
                proc = subprocess.run(cmd, cwd=self.repo, env=env, capture_output=True, timeout=300, stdin=subprocess.DEVNULL)
                rc, stdout = proc.returncode, proc.stdout
            except subprocess.TimeoutExpired:
                rc, stdout = 'timeout', b''
            (directory / f'{kind}-{index}.out').write_bytes(stdout)
            normal = stdout.replace(self.main.root, b'<ROOT>')
            return (kind, index), {'digest': hashlib.sha256(f'{rc}\0'.encode() + normal).hexdigest(),
                                   'raw': hashlib.sha256(f'{rc}\0'.encode() + stdout).hexdigest(), 'rc': rc,
                                   'bytes': len(stdout)}

        start = time.monotonic()
        with ThreadPoolExecutor(self.args.jobs) as pool:
            results = dict(pool.map(one, jobs))
        shutil.rmtree(directory)
        nonzero = sum(1 for r in results.values() if r['rc'] != 0)
        return results, {'invocations': len(results), 'nonzero_exit': nonzero, 'wall_s': round(time.monotonic() - start, 2),
                         'stdout_bytes': sum(r['bytes'] for r in results.values())}

    def tree(self, set_name, variant, layer, base_path, changed, sample, extra=None):
        """Sync one checkout: a full copy when layer is None, else attach and sync through layer; read through prod."""
        co = self.main
        tag = f'{set_name}-{variant}'
        read_env = self.env_for(None if layer is None else self.prod)
        co.clean()
        record = {'set': set_name, 'variant': variant}
        if layer is None:
            shutil.copyfile(base_path, co.db)
            wal = co.cg / 'codegraph.db-wal'
            watch = {'wal': wal}
        else:
            record['base_sha256_before'] = sha256_file(base_path)
            receipt = node_json(['attach', str(layer / 'cgcow.so'), str(co.db), str(base_path)], self.env)
            if 'error' in receipt:
                record['attach'] = receipt
                return record, None, None
            wal = co.cg / f'{receipt["container"]}-wal'
            watch = {'wal': wal, 'mirror': co.cg / 'codegraph.db-wal'}
            record['attach'] = {k: receipt.get(k) for k in ('logical_size',)}
        sync = Measured([CODEGRAPH, 'sync', str(self.repo)], env=self.env_for(layer, extra), cwd=self.repo,
                        log=self.logs / f'{tag}-sync.log', watch=watch, timeout=self.args.sync_timeout)
        record['sync'] = {'rc': sync.rc, 'wall_s': sync.wall_s, 'maxrss_kib': sync.maxrss_kib, 'peak': sync.peaks}
        record['after_sync'] = self.sizes(co, layer, wal)
        if sample is None:
            sample, record['sample'] = self.choose_sample(changed, read_env)
        results, record['queries'] = self.queries(sample, read_env, tag)
        dumped = node_json(['dump', str(co.db)], read_env)
        record['integrity_ok'] = dumped.get('integrity') == ['ok']
        record['tables'] = {name: t['rows'] for name, t in dumped.get('tables', {}).items()}
        record['checkpoint'] = node_json(['checkpoint', str(co.db)], read_env)
        record['after_checkpoint'] = self.sizes(co, layer, wal)
        if layer is not None:
            record['base_sha256_after'] = sha256_file(base_path)
            record['base_unchanged'] = record['base_sha256_after'] == record['base_sha256_before']
            record['size'] = self.size_check(record)
        return record, (results, dumped), sample

    def sizes(self, co, layer, wal):
        out = {'wal': size(wal)}
        if layer is None:
            out['db'] = size(co.db)
            return out
        info = node_json(['info', str((self.prod or layer) / 'cgcow.so'), str(co.db)], self.env)
        out['info'] = {k: info.get(k) for k in ('mode', 'logical_size', 'blocks_set', 'allocated_bytes', 'wal_size', 'error')}
        out['pointer'] = size(co.db)
        out['mirror'] = size(co.cg / 'codegraph.db-wal')
        container = co.container()
        out['container'] = size(container) if container else {'found': 0}
        out['base_link_nlink'] = [os.stat(p).st_nlink for p in co.cg.iterdir() if p.name.endswith('.base')]
        return out

    def size_check(self, record):
        """The size arm: every checkout file, after sync, after a TRUNCATE checkpoint and at its peak, is below the base."""
        allocs = {}
        for when in ('after_sync', 'after_checkpoint'):
            for name in ('container', 'pointer', 'mirror', 'wal'):
                entry = record.get(when, {}).get(name)
                if isinstance(entry, dict) and entry.get('alloc') is not None:
                    allocs[f'{when}.{name}'] = entry['alloc']
        for name, peak in record['sync']['peak'].items():
            allocs[f'peak.{name}'] = peak
        container = allocs.get('after_checkpoint.container')
        largest = max(allocs, key=allocs.get) if allocs else None
        return {'base_alloc': self.base_alloc, 'container_alloc': container, 'largest_file': largest,
                'largest_bytes': allocs.get(largest), 'container_ratio': round(container / self.base_alloc, 6) if container else None,
                'ok': container is not None and all(v < self.base_alloc for v in allocs.values())}

    def compare(self, reference, candidate):
        (qa, da), (qb, db) = reference, candidate
        kinds, differ = {}, set()
        for key, value in qa.items():
            entry = kinds.setdefault(key[0], {'total': 0, 'equal': 0, 'raw_equal': 0})
            entry['total'] += 1
            other = qb.get(key)
            same = bool(other and other['digest'] == value['digest'])
            entry['equal'] += same
            entry['raw_equal'] += bool(other and other['raw'] == value['raw'])
            if not same:
                differ.add(key)
        ta, tb = da.get('tables', {}), db.get('tables', {})
        tables_differ = sorted(n for n in set(ta) | set(tb) if ta.get(n, {}).get('ordered') != tb.get(n, {}).get('ordered'))
        content_differ = sorted(n for n in set(ta) | set(tb) if ta.get(n, {}).get('content') != tb.get(n, {}).get('content'))
        queries_equal = not differ and len(qa) == len(qb) and len(qa) > 0
        tables_equal = not tables_differ and len(ta) > 0
        integrity = da.get('integrity') == ['ok'] and db.get('integrity') == ['ok']
        return {'queries': kinds, 'tables_total': len(ta), 'tables_differ': tables_differ, 'tables_content_differ': content_differ,
                'table_digests': {n: tb.get(n, {}).get('ordered') for n in sorted(tb)},
                'integrity_both_ok': integrity, 'equal': queries_equal and tables_equal and integrity}, differ

    def drop_target(self, names):
        """A changed leaf page of the nodes table that holds a sampled changed symbol, as a cgcow block number."""
        listed = self.work / 'target-names.json'
        listed.write_text(json.dumps(names))
        found = node_json(['target', str(self.base), str(self.main.db), str(listed)], self.env)
        listed.unlink()
        if 'error' in found:
            return {'error': found['error'], 'block': None, 'hits': []}
        block = (found['pageno'] - 1) * found['page_size'] // BLOCK if found.get('pageno') else None
        return {**found, 'block': block, 'symbols_on_page': len(found['hits'])}

    def equality_arm(self):
        a = self.args
        for set_name in a.sets.split(','):
            ref = SETS[set_name]
            git(self.repo, 'checkout', '-q', ref)
            changed = [p for p in git(self.repo, 'diff', '--no-renames', '--name-only', 'cgeq-base', ref).split('\n') if p]
            record, reference, sample = self.tree(set_name, 'A', None, self.base, changed, None)
            record['git_changed'] = len(changed)
            emit('tree', **record)
            if record['sync']['rc'] != 0 or reference is None:
                self.summary.append({'set': set_name, 'variant': 'A', 'role': 'reference', 'ok': False})
                continue
            plan = ['A2'] if a.baseline else []
            if set_name == a.control_set:
                plan += [v for v in ('wbase', 'copybase') if v in self.layers]
            if set_name == a.drop_set and 'dropblock' in self.layers:
                plan.append('dropblock')
            if 'prod' in self.layers:
                plan.append('prod')
            target = None
            if 'dropblock' in plan:
                target = self.drop_target(sample[:record['sample']['changed_file_symbols']])
                emit('target', repository=a.name, set=set_name, **{k: v for k, v in target.items() if k != 'hits'})
            for variant in plan:
                self.variant_run(set_name, variant, reference, changed, sample, target)
            self.main.clean()

    def variant_run(self, set_name, variant, reference, changed, sample, target):
        a = self.args
        role = {'A2': 'baseline', 'prod': 'production'}.get(variant, 'control')
        layer = self.layers.get(variant)
        verdict = {'set': set_name, 'variant': variant, 'role': role}
        base_path, extra = self.base, None
        if variant == 'dropblock':
            if target.get('block') is None:
                verdict.update(ok=False, reason='no changed nodes page holds a sampled changed symbol')
                emit('verdict', repository=a.name, **verdict)
                self.summary.append({k: verdict.get(k) for k in ('set', 'variant', 'role', 'ok')})
                return
            extra = {'CGCOW_FAULT_BLOCK': str(target['block'])}
        if variant == 'wbase':
            base_path = self.work / 'base' / 'wbase-copy.db'
            shutil.copyfile(self.base, base_path)
            os.chmod(base_path, 0o644)
        record, candidate, _ = self.tree(set_name, variant, layer, base_path, changed, sample, extra)
        emit('tree', **record)
        differ = set()
        if candidate is None:
            verdict.update(equal=False, reason='attach failed')
        else:
            found, differ = self.compare(reference, candidate)
            verdict.update(found)
            verdict['sync_rc'] = record['sync']['rc']
            verdict['equal'] = verdict['equal'] and record['sync']['rc'] == 0
        if layer is not None:
            verdict['base_unchanged'] = record.get('base_unchanged')
            verdict['size'] = record.get('size')
        if role == 'baseline':
            verdict['ok'] = verdict['equal']
        elif role == 'production':
            verdict['ok'] = verdict['equal'] and verdict.get('base_unchanged') is True and (verdict.get('size') or {}).get('ok') is True
        elif variant == 'wbase':
            verdict['detected'] = verdict.get('base_unchanged') is False
        elif variant == 'dropblock':
            verdict['block'] = target['block']
            verdict['answers_differ'] = len(differ)
            verdict['target_symbols'] = len(target['hits'])
            verdict['target_symbols_differ'] = len({index for _, index in differ} & set(target['hits']))
            verdict['detected'] = len(differ) > 0
        elif variant == 'copybase':
            verdict['detected'] = (verdict.get('size') or {}).get('ok') is False
        if role == 'control':
            verdict['ok'] = verdict['detected']
        emit('verdict', repository=a.name, **verdict)
        self.summary.append({k: verdict.get(k) for k in ('set', 'variant', 'role', 'ok')})
        if variant == 'wbase':
            base_path.unlink()

    def crash_arm(self):
        a = self.args
        ref = SETS[a.crash_set]
        git(self.repo, 'checkout', '-q', ref)
        self.replayer = load_replayer()
        slots = queue.Queue()
        slots.put(self.main)
        ignore = self.main.cg / '.gitignore'
        for number in range(1, a.crash_slots):
            path = self.work / f'slot{number}'
            git(self.repo, 'worktree', 'add', '-q', '--detach', str(path), ref)
            co = Checkout(path)
            co.cg.mkdir(exist_ok=True)
            if ignore.exists():
                shutil.copyfile(ignore, co.cg / '.gitignore')
            slots.put(co)

        def run(variant, layer, kind, point, env=None, trace=False):
            co = slots.get()
            try:
                return self.trial(co, variant, layer, kind, point, env, trace)
            finally:
                slots.put(co)

        for variant in ('hooks', 'skipmap'):
            if variant not in self.layers:
                continue
            layer = self.layers[variant]
            trace = run(variant, layer, 'trace', None, trace=True)
            emit('crash', repository=a.name, **trace)
            trials, valve = [], None
            if not trace.get('events', {}).get('wal-truncate'):
                extra = run(variant, layer, 'trace', None, VALVE, trace=True)
                emit('crash', repository=a.name, **extra)
                trials.append(extra)
                valve = extra.get('events', {}).get('wal-truncate', 0)
            plan = self.kill_plan(variant, trace.get('events', {}), trace['sync']['wall_s'], valve)
            with ThreadPoolExecutor(a.crash_slots) as pool:
                futures = [pool.submit(run, variant, layer, kind, point, env) for kind, point, env in plan]
                for future in as_completed(futures):
                    result = future.result()
                    trials.append(result)
                    emit('crash', repository=a.name, **result)
            self.crash_verdict(variant, trace, trials)

    def kill_plan(self, variant, events, wall, valve):
        """Kill points spread over the trace's event counts. WAL truncation points use a low stock WAL valve
        (CODEGRAPH_WAL_VALVE_MB) when the default sync never truncates the WAL to zero."""
        a = self.args
        spread = lambda count, fractions: sorted({min(count, max(1, math.ceil(count * f))) for f in fractions}) if count else []
        plan = []
        if variant == 'hooks':
            for kind in KILL_KINDS:
                plan += [(kind, n, None) for n in spread(events.get(kind, 0), (0.1, 0.5, 0.9))]
            plan += [('wal-truncate', n, VALVE) for n in spread(valve or 0, (0.1, 0.5, 0.9))]
            rng = random.Random(f'{a.name}/{a.crash_seed}')
            plan += [('time', round(wall * rng.uniform(0.05, 0.95), 2), None) for _ in range(a.random_kills)]
        else:
            for kind, fractions in (('wal-truncate', (0.0, 1.0)), ('wal-sync', (0.9,)), ('checkpoint', (1.0,))):
                plan += [(kind, n, None) for n in spread(events.get(kind, 0), fractions)]
            plan += [('wal-truncate', n, VALVE) for n in spread(valve or 0, (0.0, 1.0))]
        return plan

    def trial(self, co, variant, layer, kind, point, env=None, trace=False):
        """Sync through layer until a kill point, reopen through prod, compare with the shadow log's replay."""
        a = self.args
        tdir = self.work / 'trials' / f'{variant}-{kind}-{point}{"-valve" if env else ""}'
        if tdir.exists():
            shutil.rmtree(tdir)
        tdir.mkdir(parents=True)
        result = {'variant': variant, 'kind': kind, 'point': point, 'slot': co.repo.name, 'valve': bool(env)}
        try:
            co.clean()
            receipt = node_json(['attach', str(layer / 'cgcow.so'), str(co.db), str(self.base)], self.env)
            if 'error' in receipt:
                result.update(outcome='attach-failed')
                return result
            container = co.cg / receipt['container']
            shadow = tdir / 'shadow.log'
            extra = {'CGCOW_SHADOW_LOG': str(shadow)}
            if trace:
                extra['CGCOW_TRACE_HOOKS'] = '1'
            elif kind != 'time':
                extra['CGCOW_KILL_AT'] = f'{kind}:{point}'
            extra.update(env or {})
            log = tdir / 'sync.log'
            sync = Measured([CODEGRAPH, 'sync', str(co.repo)], env=self.env_for(layer, extra), cwd=co.repo, log=log,
                            timeout=point if kind == 'time' else a.sync_timeout)
            text = log.read_bytes()
            result['sync'] = {'rc': sync.rc, 'wall_s': sync.wall_s, 'maxrss_kib': sync.maxrss_kib, 'timed_out': sync.timed_out}
            result['killed'] = sync.rc == -signal.SIGKILL
            if trace:
                result['events'] = {k: text.count(f'cgcow test event: {k}\n'.encode()) for k in KILL_KINDS}
            elif kind != 'time':
                result['hook_fired'] = f'cgcow test hook: {kind}\n'.encode() in text
            wal = Path(f'{container}-wal')
            wal_copy = tdir / 'wal.copy'
            if wal.exists():
                shutil.copyfile(wal, wal_copy)
            result['wal_bytes'] = wal_copy.stat().st_size if wal_copy.exists() else None
            if not shadow.exists():
                shadow.write_bytes(b'')
            result['shadow_bytes'] = shadow.stat().st_size
            oracle = tdir / 'oracle.db'
            last, commits = None, 0
            try:
                for mark in self.replayer.replay(self.base, shadow, oracle):
                    last, commits = mark, commits + 1
            except ValueError as error:
                result.update(outcome='oracle-error', oracle_error=type(error).__name__)
                return result
            result['commits'] = commits
            result['last_commit'] = list(last) if isinstance(last, tuple) else last
            nxt = self.next_state(last, wal_copy, oracle, tdir / 'next.db')
            result['next_available'] = nxt is not None
            read = self.env_for(self.prod)
            recovered = node_json(['recover', str(co.db)], read)
            if 'error' in recovered:
                result['refusal'] = recovered.get('refusal')
                result['outcome'] = 'refused' if recovered.get('refusal') else 'error'
            else:
                plain = self.env_for(None)
                with ThreadPoolExecutor(3) as pool:
                    got = pool.submit(node_json, ['dump', str(co.db), 'keep-time'], read)
                    want = pool.submit(self.plain_dump, oracle, plain)
                    then = pool.submit(self.plain_dump, nxt, plain) if nxt else None
                    got, want, then = got.result(), want.result(), then.result() if then else None
                result['integrity_ok'] = got.get('integrity') == ['ok']
                result['oracle_integrity_ok'] = want.get('integrity') == ['ok']
                same = lambda x, y: bool(x.get('tables')) and all(
                    x['tables'].get(n, {}).get('ordered') == y.get('tables', {}).get(n, {}).get('ordered')
                    for n in set(x['tables']) | set(y.get('tables', {})))
                result['tables_differ_last'] = sum(1 for n in set(got.get('tables', {})) | set(want.get('tables', {}))
                                                   if got.get('tables', {}).get(n, {}).get('ordered') != want.get('tables', {}).get(n, {}).get('ordered'))
                if 'error' in got:
                    result['outcome'] = 'error'
                elif not result['integrity_ok']:
                    result['outcome'] = 'integrity'
                elif same(got, want):
                    result['outcome'] = 'last'
                elif then and same(got, then):
                    result['outcome'] = 'next'
                else:
                    result['outcome'] = 'mismatch'
            result['base_unchanged'] = sha256_file(self.base) == self.base_sha
            return result
        finally:
            shutil.rmtree(tdir, ignore_errors=True)

    def plain_dump(self, path, env):
        recovered = node_json(['recover', str(path)], env)
        if 'error' in recovered:
            return recovered
        return node_json(['dump', str(path), 'keep-time'], env)

    def next_state(self, last, wal_copy, oracle, out):
        """The state after the commit that follows the log's last commit, when the WAL holds one the log does not."""
        if not wal_copy.exists():
            return None
        parsed = wal_commits(wal_copy, self.replayer.wal_checksum)
        if not parsed:
            return None
        logged = last[1] if isinstance(last, tuple) else (last or 0)
        indexes = {f['index'] for f in parsed['frames'] if f['commit']}
        if logged and logged not in indexes:
            return None
        later = [f for f in parsed['frames'] if f['index'] > logged]
        commit = next((f for f in later if f['commit']), None)
        if commit is None:
            return None
        page_size = parsed['page_size']
        shutil.copyfile(oracle, out)
        with open(wal_copy, 'rb') as wal, open(out, 'r+b') as db:
            for frame in later:
                if frame['index'] > commit['index']:
                    break
                if frame['page'] <= commit['commit']:
                    wal.seek(frame['offset'])
                    db.seek((frame['page'] - 1) * page_size)
                    db.write(wal.read(page_size))
            db.truncate(commit['commit'] * page_size)
        return out

    def crash_verdict(self, variant, trace, trials):
        a = self.args
        outcomes = Counter(t.get('outcome') for t in trials)
        base_changed = sum(1 for t in [trace, *trials] if t.get('base_unchanged') is not True)
        if variant == 'hooks':
            fired = {k: sum(1 for t in trials if t['kind'] == k and t.get('hook_fired')) for k in KILL_KINDS}
            fired_ok = {k: sum(1 for t in trials if t['kind'] == k and t.get('hook_fired') and t.get('outcome') in RECOVERED) for k in KILL_KINDS}
            timed = sum(1 for t in trials if t['kind'] == 'time' and t.get('killed'))
            failed = sum(1 for t in trials if t.get('outcome') not in RECOVERED)
            trace_ok = trace.get('outcome') == 'last' and trace['sync']['rc'] == 0
            ok = (trace_ok and not failed and not base_changed and timed >= 1
                  and all(fired_ok[k] >= 3 for k in REQUIRED_KINDS))
            emit('crash_verdict', repository=a.name, role='crash', variant=variant, trace_ok=trace_ok, trials=len(trials),
                 kills_fired=fired, kills_fired_recovered=fired_ok, timed_kills=timed, outcomes=dict(outcomes), failed=failed,
                 base_changed=base_changed, ok=ok)
        else:
            judged = [t for t in trials if t.get('outcome') not in ('attach-failed', 'oracle-error')]
            wrong = [t for t in judged if t.get('outcome') not in RECOVERED]
            ok = bool(wrong) and not base_changed
            emit('crash_verdict', repository=a.name, role='control', variant=variant, trials=len(trials),
                 outcomes=dict(outcomes), detected=bool(wrong), detected_by=sorted({f'{t["kind"]}:{t["point"]}' for t in wrong}),
                 base_changed=base_changed, ok=ok)
        self.summary.append({'set': a.crash_set, 'variant': variant, 'role': 'crash' if variant == 'hooks' else 'control', 'ok': ok})

    def run(self):
        a = self.args
        self.prepare()
        self.build_base()
        arms = a.arms.split(',')
        if 'equality' in arms:
            self.equality_arm()
        if 'crash' in arms:
            self.crash_arm()
        if self.base_sha != sha256_file(self.base):
            self.summary.append({'set': '-', 'variant': 'master-base', 'ok': False})
        ok = bool(self.summary) and all(item['ok'] for item in self.summary)
        emit('summary', repository=a.name, ok=ok, results=self.summary)
        return 0 if ok else 1


AUTH_ENVELOPED_OID = bytes.fromhex('060b2a864886f70d0109100117')


def receive(args):
    """Take one private input as CMS AuthEnvelopedData (AES-256-GCM) to a key made here that never leaves the pod."""
    keys = Path(args.keys)
    keys.mkdir(mode=0o700, parents=True, exist_ok=True)
    key, cert = keys / 'input.key', keys / 'input.pem'
    subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:3072', '-noenc', '-days', '2', '-subj', '/CN=cgeq-input',
                    '-keyout', key, '-out', cert], check=True, capture_output=True)
    der = subprocess.run(['openssl', 'x509', '-in', cert, '-outform', 'DER'], check=True, capture_output=True).stdout
    print('INPUT_CERT ' + base64.b64encode(der).decode(), flush=True)
    deadline = time.monotonic() + args.wait
    while True:
        proc = subprocess.run(['gcloud', 'storage', 'objects', 'describe', args.object, '--format=json(name,generation,size)'],
                              capture_output=True, text=True)
        if proc.returncode == 0:
            meta = json.loads(proc.stdout)
            break
        if time.monotonic() > deadline:
            raise SystemExit('the private input did not arrive')
        time.sleep(10)
    envelope = keys / 'input.p7m'
    subprocess.run(['gcloud', 'storage', 'cp', f'{args.object}#{meta["generation"]}', envelope], check=True, capture_output=True)
    if envelope.stat().st_size != int(meta['size']):
        raise SystemExit('the private input has the wrong size')
    header = envelope.read_bytes()[:30]
    offset = 2 + (header[1] & 0x7f if header[1] & 0x80 else 0)
    if header[0] != 0x30 or not header[offset:].startswith(AUTH_ENVELOPED_OID):
        raise SystemExit('the private input is not authenticated CMS')
    out = Path(args.out)
    subprocess.run(['openssl', 'cms', '-decrypt', '-binary', '-inform', 'DER', '-in', envelope, '-recip', cert, '-inkey', key,
                    '-out', out], check=True, capture_output=True)
    key.unlink()
    envelope.unlink()
    if sha256_file(out) != args.sha256:
        raise SystemExit('the private input differs from the expected digest')
    print(f'INPUT_RECEIVED {meta["generation"]}', flush=True)
    return 0


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest='command', required=True)
    rec = sub.add_parser('receive')
    rec.add_argument('--object', required=True)
    rec.add_argument('--sha256', required=True)
    rec.add_argument('--out', required=True)
    rec.add_argument('--keys', required=True)
    rec.add_argument('--wait', type=int, default=3600)
    refs = sub.add_parser('refs')
    refs.add_argument('--repo', required=True)
    for name in ('base', 'one', 'many', 'hour'):
        refs.add_argument(f'--{name}', required=True)
    job = sub.add_parser('job')
    job.add_argument('--name', required=True)
    job.add_argument('--work', required=True)
    job.add_argument('--remote')
    job.add_argument('--bundle')
    for name in ('base', 'one', 'many', 'hour'):
        job.add_argument(f'--{name}')
    job.add_argument('--expect-trees')
    job.add_argument('--so-root')
    job.add_argument('--variants', default='prod,wbase,dropblock,copybase')
    job.add_argument('--arms', default='equality')
    job.add_argument('--sets', default='one,many,hour')
    job.add_argument('--control-set', default='one')
    job.add_argument('--drop-set', default='many')
    job.add_argument('--crash-set', default='many')
    job.add_argument('--crash-slots', type=int, default=4)
    job.add_argument('--crash-seed', default='1')
    job.add_argument('--random-kills', type=int, default=3)
    job.add_argument('--baseline', action='store_true')
    job.add_argument('--sample-other', type=int, default=200)
    job.add_argument('--jobs', type=int, default=8)
    job.add_argument('--init-timeout', type=int, default=7200)
    job.add_argument('--sync-timeout', type=int, default=3600)
    args = parser.parse_args()
    if args.command == 'refs':
        print(json.dumps(make_refs(Path(args.repo), args.base, args.one, args.many, args.hour), sort_keys=True))
        return 0
    if args.command == 'receive':
        return receive(args)
    emit('env', repository=args.name, arms=args.arms, variants=args.variants,
         node=subprocess.run([NODE, '-p', 'process.version + " " + process.versions.sqlite'], capture_output=True, text=True).stdout.strip(),
         codegraph=subprocess.run([CODEGRAPH, '--version'], capture_output=True, text=True).stdout.strip(),
         cpu_max=Path('/sys/fs/cgroup/cpu.max').read_text().strip() if Path('/sys/fs/cgroup/cpu.max').exists() else None,
         memory_max=Path('/sys/fs/cgroup/memory.max').read_text().strip() if Path('/sys/fs/cgroup/memory.max').exists() else None)
    return Harness(args).run()


def private_main():
    try:
        return main()
    except Exception as error:
        frame = error.__traceback__
        while frame and frame.tb_next:
            frame = frame.tb_next
        emit('error', type=type(error).__name__, line=frame.tb_lineno if frame else None)
        return 1
    except SystemExit as error:
        if error.code in (0, None) or isinstance(error.code, int):
            raise
        emit('error', type='SystemExit', reason=str(error.code))
        return 1


if __name__ == '__main__':
    sys.exit(private_main())
