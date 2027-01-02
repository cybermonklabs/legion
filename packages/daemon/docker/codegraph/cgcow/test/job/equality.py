#!/usr/bin/env python3
"""Equality and size check of cgcow against a full copy, run inside a build Job (submit.py renders the Job).

`refs` builds three commits with fixed dates in a repository: cgeq-base (the base tree, no parent), cgeq-one (the base
tree with the one path that a one-file commit changes) and cgeq-many (the tree of a later commit). `job` indexes
cgeq-base with stock `codegraph init`, seals it, and for each edit runs stock `codegraph sync` on a full copy (A) and
through `cgcow_attach` (B, one run for each build variant), then compares `query`, `callers --json` and `node` output
for a fixed sample of symbols and a per-table digest of every table. It prints JSON lines that start with `CGEQ ` and
hold counts, sizes and digests only, never a path, a symbol or a file's content.
"""

import argparse
import base64
import hashlib
import json
import os
import shutil
import signal
import subprocess
import sys
import threading
import time
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

HERE = Path(__file__).resolve().parent
NODE = os.environ.get('CGEQ_NODE', '/opt/codegraph/node')
CODEGRAPH = os.environ.get('CGEQ_CODEGRAPH', '/opt/codegraph/bin/codegraph')
DBTOOL = HERE / 'dbtool.cjs'
REFS = ('cgeq-base', 'cgeq-one', 'cgeq-many')
SAMPLE_KINDS = 'function,method,class,interface,struct,trait,enum,type_alias,variable,constant,property,field'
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


def make_refs(repo, base, one, many):
    """Write the three cgeq refs into repo. Returns identifiers and counts only."""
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
    many_tree = git(repo, 'rev-parse', f'{many}^{{tree}}').strip()
    b = git(repo, 'commit-tree', base_tree, '-m', 'cgeq base').strip()
    e1 = git(repo, 'commit-tree', one_tree, '-p', b, '-m', 'cgeq one').strip()
    e2 = git(repo, 'commit-tree', many_tree, '-p', b, '-m', 'cgeq many').strip()
    for ref, commit in zip(REFS, (b, e1, e2)):
        git(repo, 'update-ref', f'refs/heads/{ref}', commit)
    changed = {ref: len([p for p in git(repo, 'diff', '--no-renames', '--name-only', b, commit).split('\n') if p])
               for ref, commit in zip(REFS[1:], (e1, e2))}
    return {'base': base, 'one': one, 'many': many, 'trees': {'cgeq-base': base_tree, 'cgeq-one': one_tree, 'cgeq-many': many_tree},
            'commits': dict(zip(REFS, (b, e1, e2))), 'git_changed': changed}


class Measured:
    """Run a command with its output in a file; record wall time, peak RSS (wait4) and peak sizes of watched files."""

    def __init__(self, cmd, *, env, cwd, log, watch=(), timeout=None):
        self.peaks = {name: 0 for name in watch}
        stop = threading.Event()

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
            timer = threading.Timer(timeout, lambda: os.killpg(proc.pid, signal.SIGKILL)) if timeout else None
            if timer:
                timer.start()
            _, status, usage = os.wait4(proc.pid, 0)
            if timer:
                timer.cancel()
            proc.returncode = os.waitstatus_to_exitcode(status)
        stop.set()
        sampler.join()
        self.rc = proc.returncode
        self.wall_s = round(time.monotonic() - start, 2)
        self.maxrss_kib = usage.ru_maxrss


def node_json(args, env, timeout=3600):
    proc = subprocess.run([NODE, str(DBTOOL), *args], env=env, capture_output=True, text=True, timeout=timeout)
    if proc.returncode:
        return {'error': f'dbtool {args[0]} exited {proc.returncode}', 'stderr_sha256': hashlib.sha256(proc.stderr.encode()).hexdigest()}
    return json.loads(proc.stdout)


class Harness:
    def __init__(self, args):
        self.args = args
        self.work = Path(args.work).resolve()
        self.repo = self.work / 'repo'
        self.cg = self.repo / '.codegraph'
        self.db = self.cg / 'codegraph.db'
        self.logs = self.work / 'logs'
        self.out = self.work / 'out'
        self.base = self.work / 'base' / 'codegraph.db'
        for directory in (self.logs, self.out, self.base.parent):
            directory.mkdir(parents=True, exist_ok=True)
        self.env = {**os.environ, 'DO_NOT_TRACK': '1'}
        self.env.pop('NODE_OPTIONS', None)
        self.root = str(self.repo).encode()

    def env_for(self, layer):
        if layer is None:
            return dict(self.env)
        return {**self.env, 'NODE_OPTIONS': f'--require={layer / "preload.cjs"}'}

    def clean_index(self):
        for entry in self.cg.iterdir():
            if entry.name != '.gitignore':
                if entry.is_dir() and not entry.is_symlink():
                    shutil.rmtree(entry)
                else:
                    entry.unlink()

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
            git(self.repo, 'fetch', '-q', '--depth=2', '--no-tags', a.remote, a.base, a.one, a.many)
            refs = make_refs(self.repo, a.base, a.one, a.many)
        if a.expect_trees:
            expected = json.loads(a.expect_trees)
            if expected != refs['trees']:
                raise SystemExit('the trees differ from the expected trees')
        git(self.repo, 'checkout', '-q', 'cgeq-base')
        emit('refs', repository=a.name, **refs)

    def build_base(self):
        log = self.logs / 'init.log'
        run = Measured([CODEGRAPH, 'init', '-y', str(self.repo)], env=self.env, cwd=self.repo, log=log,
                       watch={'wal': self.cg / 'codegraph.db-wal'}, timeout=self.args.init_timeout)
        if run.rc:
            emit('base', repository=self.args.name, init_rc=run.rc, init_wall_s=run.wall_s, init_maxrss_kib=run.maxrss_kib)
            raise SystemExit('codegraph init failed')
        seal = node_json(['seal', str(self.db)], self.env)
        leftovers = sorted(p.name for p in self.cg.iterdir() if p.name not in ('.gitignore', 'codegraph.db'))
        shutil.move(str(self.db), self.base)
        self.clean_index()
        os.chmod(self.base, 0o644)
        self.base_sha = sha256_file(self.base)
        emit('base', repository=self.args.name, init_rc=run.rc, init_wall_s=run.wall_s, init_maxrss_kib=run.maxrss_kib,
             init_peak_wal=run.peaks['wal'], seal=seal, leftover_kinds=len(leftovers), sha256=self.base_sha,
             size=size(self.base), counts=node_json(['counts', str(self.base)], self.env))

    def choose_sample(self, changed, env):
        listed = self.work / 'changed.json'
        listed.write_text(json.dumps(changed))
        found = {}
        for db in (self.base, self.db):
            names = node_json(['names', str(db), str(listed), SAMPLE_KINDS], env)
            if 'error' in names:
                raise SystemExit('could not read symbol names')
            found.setdefault('changed', set()).update(names['changed'])
            found.setdefault('other', set()).update(names['other'])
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
            normal = stdout.replace(self.root, b'<ROOT>')
            return (kind, index), {'digest': hashlib.sha256(f'{rc}\0'.encode() + normal).hexdigest(),
                                   'raw': hashlib.sha256(f'{rc}\0'.encode() + stdout).hexdigest(), 'rc': rc,
                                   'bytes': len(stdout)}

        start = time.monotonic()
        with ThreadPoolExecutor(self.args.jobs) as pool:
            results = dict(pool.map(one, jobs))
        nonzero = sum(1 for r in results.values() if r['rc'] != 0)
        return results, {'invocations': len(results), 'nonzero_exit': nonzero, 'wall_s': round(time.monotonic() - start, 2),
                         'stdout_bytes': sum(r['bytes'] for r in results.values())}

    def tree(self, set_name, variant, layer, base_path, changed, sample):
        tag = f'{set_name}-{variant}'
        env = self.env_for(layer)
        self.clean_index()
        record = {'set': set_name, 'variant': variant}
        if layer is None:
            shutil.copyfile(base_path, self.db)
            wal = self.cg / 'codegraph.db-wal'
            watch = {'wal': wal}
        else:
            record['base_sha256_before'] = sha256_file(base_path)
            receipt = node_json(['attach', str(layer / 'cgcow.so'), str(self.db), str(base_path)], self.env)
            if 'error' in receipt:
                record['attach'] = receipt
                return record, None, None
            container = self.cg / receipt['container']
            wal = Path(f'{container}-wal')
            watch = {'wal': wal, 'mirror': self.cg / 'codegraph.db-wal'}
            record['attach'] = {k: receipt.get(k) for k in ('logical_size',)}
        sync = Measured([CODEGRAPH, 'sync', str(self.repo)], env=env, cwd=self.repo, log=self.logs / f'{tag}-sync.log',
                        watch=watch, timeout=self.args.sync_timeout)
        record['sync'] = {'rc': sync.rc, 'wall_s': sync.wall_s, 'maxrss_kib': sync.maxrss_kib, 'peak': sync.peaks}
        record['after_sync'] = self.sizes(layer, wal)
        chosen = None
        if sample is None:
            sample, chosen = self.choose_sample(changed, env)
            record['sample'] = chosen
        results, record['queries'] = self.queries(sample, env, tag)
        dumped = node_json(['dump', str(self.db)], env)
        record['integrity_ok'] = dumped.get('integrity') == ['ok']
        record['tables'] = {name: t['rows'] for name, t in dumped.get('tables', {}).items()}
        record['checkpoint'] = node_json(['checkpoint', str(self.db)], env)
        record['after_checkpoint'] = self.sizes(layer, wal)
        if layer is not None:
            record['base_sha256_after'] = sha256_file(base_path)
            record['base_unchanged'] = record['base_sha256_after'] == record['base_sha256_before']
        return record, (results, dumped), sample

    def sizes(self, layer, wal):
        out = {'wal': size(wal)}
        if layer is None:
            out['db'] = size(self.db)
            return out
        info = node_json(['info', str(layer / 'cgcow.so'), str(self.db)], self.env)
        out['info'] = {k: info.get(k) for k in ('mode', 'logical_size', 'blocks_set', 'allocated_bytes', 'wal_size', 'error')}
        out['pointer'] = size(self.db)
        out['mirror'] = size(self.cg / 'codegraph.db-wal')
        container = [p for p in self.cg.iterdir() if p.name.startswith('codegraph.db.cgcow-') and p.name.count('.') == 2
                     and '-' in p.name[len('codegraph.db.cgcow'):] and not p.name.endswith(('-wal', '-shm', '-journal'))]
        out['container'] = size(container[0]) if len(container) == 1 else {'found': len(container)}
        out['base_link_nlink'] = [os.stat(p).st_nlink for p in self.cg.iterdir() if p.name.endswith('.base')]
        return out

    def compare(self, reference, candidate):
        (qa, da), (qb, db) = reference, candidate
        kinds = {}
        for key, value in qa.items():
            entry = kinds.setdefault(key[0], {'total': 0, 'equal': 0, 'raw_equal': 0})
            entry['total'] += 1
            other = qb.get(key)
            entry['equal'] += bool(other and other['digest'] == value['digest'])
            entry['raw_equal'] += bool(other and other['raw'] == value['raw'])
        ta, tb = da.get('tables', {}), db.get('tables', {})
        differ = sorted(n for n in set(ta) | set(tb) if ta.get(n, {}).get('ordered') != tb.get(n, {}).get('ordered'))
        content_differ = sorted(n for n in set(ta) | set(tb) if ta.get(n, {}).get('content') != tb.get(n, {}).get('content'))
        queries_equal = all(k['equal'] == k['total'] for k in kinds.values()) and len(qa) == len(qb) and len(qa) > 0
        tables_equal = not differ and len(ta) > 0
        integrity = da.get('integrity') == ['ok'] and db.get('integrity') == ['ok']
        return {'queries': kinds, 'tables_total': len(ta), 'tables_differ': differ, 'tables_content_differ': content_differ,
                'integrity_both_ok': integrity, 'equal': queries_equal and tables_equal and integrity}

    def run(self):
        a = self.args
        self.prepare()
        self.build_base()
        layers = {name: Path(a.so_root) / name for name in a.variants.split(',') if name} if a.so_root else {}
        summary = []
        for set_name, ref in (('one', 'cgeq-one'), ('many', 'cgeq-many')):
            git(self.repo, 'checkout', '-q', ref)
            changed = [p for p in git(self.repo, 'diff', '--no-renames', '--name-only', 'cgeq-base', ref).split('\n') if p]
            record, reference, sample = self.tree(set_name, 'A', None, self.base, changed, None)
            record['git_changed'] = len(changed)
            emit('tree', **record)
            if record['sync']['rc'] != 0:
                summary.append({'set': set_name, 'variant': 'A', 'ok': False})
                continue
            plan = []
            if a.baseline:
                plan.append(('A2', None, 'baseline'))
            for variant in layers:
                if variant == 'prod' or set_name == 'one':
                    plan.append((variant, layers[variant], 'control' if variant != 'prod' else 'production'))
            plan.sort(key=lambda item: {'baseline': 0, 'control': 1, 'production': 2}[item[2]])
            for variant, layer, role in plan:
                base_path = self.base
                if variant == 'wbase':
                    base_path = self.work / 'base' / 'wbase-copy.db'
                    shutil.copyfile(self.base, base_path)
                    os.chmod(base_path, 0o644)
                record, candidate, _ = self.tree(set_name, variant, layer, base_path, changed, sample)
                emit('tree', **record)
                verdict = {'set': set_name, 'variant': variant, 'role': role}
                if candidate is None:
                    verdict.update(equal=False, reason='attach failed')
                else:
                    verdict.update(self.compare(reference, candidate))
                    verdict['sync_rc'] = record['sync']['rc']
                    verdict['equal'] = verdict['equal'] and record['sync']['rc'] == 0
                if layer is not None:
                    verdict['base_unchanged'] = record.get('base_unchanged')
                if role == 'baseline':
                    verdict['ok'] = verdict['equal']
                elif role == 'production':
                    verdict['ok'] = verdict['equal'] and verdict.get('base_unchanged') is True
                elif variant == 'drop':
                    verdict['detected'] = not verdict['equal']
                    verdict['ok'] = verdict['detected']
                elif variant == 'wbase':
                    verdict['detected'] = verdict.get('base_unchanged') is False
                    verdict['ok'] = verdict['detected']
                emit('verdict', repository=a.name, **verdict)
                summary.append({k: verdict.get(k) for k in ('set', 'variant', 'role', 'ok')})
                if variant == 'wbase':
                    base_path.unlink()
            self.clean_index()
        if self.base_sha != sha256_file(self.base):
            summary.append({'set': '-', 'variant': 'master-base', 'ok': False})
        ok = bool(summary) and all(item['ok'] for item in summary)
        emit('summary', repository=a.name, ok=ok, results=summary)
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
    refs.add_argument('--base', required=True)
    refs.add_argument('--one', required=True)
    refs.add_argument('--many', required=True)
    job = sub.add_parser('job')
    job.add_argument('--name', required=True)
    job.add_argument('--work', required=True)
    job.add_argument('--remote')
    job.add_argument('--bundle')
    job.add_argument('--base')
    job.add_argument('--one')
    job.add_argument('--many')
    job.add_argument('--expect-trees')
    job.add_argument('--so-root')
    job.add_argument('--variants', default='drop,wbase,prod')
    job.add_argument('--baseline', action='store_true')
    job.add_argument('--sample-other', type=int, default=200)
    job.add_argument('--jobs', type=int, default=8)
    job.add_argument('--init-timeout', type=int, default=7200)
    job.add_argument('--sync-timeout', type=int, default=3600)
    args = parser.parse_args()
    if args.command == 'refs':
        print(json.dumps(make_refs(Path(args.repo), args.base, args.one, args.many), sort_keys=True))
        return 0
    if args.command == 'receive':
        return receive(args)
    emit('env', repository=args.name, node=subprocess.run([NODE, '-p', 'process.version + " " + process.versions.sqlite'],
                                                           capture_output=True, text=True).stdout.strip(),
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
