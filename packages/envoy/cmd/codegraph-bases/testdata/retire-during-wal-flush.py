"""Run with a packaged CodeGraph CLI, the consumer executable, and an adapter checkout."""

import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import select
import signal
import subprocess
import tempfile
import time


START_FLUSH = '''
const { start_wal_flush } = await import(process.argv[1]);
const [runtime, path, dev, ino] = process.argv.slice(2);
await start_wal_flush({ runtime, databases: [{ path, dev, ino }] });
'''

OPEN_PAUSE = '''
const fs = require('node:fs');
const sqlite = require('node:sqlite');
const { DatabaseSync } = sqlite;
sqlite.DatabaseSync = class extends DatabaseSync {
  constructor(path, ...args) {
    super(path, ...args);
    if (path !== process.env.FLUSH_TEST_DB) return;
    const event = JSON.stringify({ pid: process.pid, path }) + '\\n';
    fs.writeFileSync(process.env.FLUSH_TEST_OPENED, event);
    const fd = fs.openSync(process.env.FLUSH_TEST_RESUME, 'r');
    try {
      if (fs.readSync(fd, Buffer.alloc(1), 0, 1) !== 1) throw new Error('flush pause ended early');
    } finally {
      fs.closeSync(fd);
    }
  }
};
'''

LEAVE_WAL = '''
const { DatabaseSync } = require('node:sqlite');
const db = new DatabaseSync(process.argv[1]);
db.exec('PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0; CREATE TABLE flush_witness (data BLOB)');
db.prepare('INSERT INTO flush_witness VALUES (zeroblob(?))').run(Number(process.argv[2]));
process.kill(process.pid, 'SIGKILL');
'''


def run(command, checkout, env, exit_code=0):
    result = subprocess.run(command, cwd=checkout, env=env, text=True, capture_output=True, timeout=45)
    if result.returncode != exit_code:
        raise RuntimeError(f'{command[:3]} exited {result.returncode}, expected {exit_code}\n'
                           f'{result.stdout}{result.stderr}')
    return result.stdout


def inode(path):
    info = path.stat()
    return (info.st_dev, info.st_ino)


def has_database_fd(pid, database):
    expected = inode(database)
    for fd in Path(f'/proc/{pid}/fd').iterdir():
        try:
            if inode(fd) == expected:
                return True
        except FileNotFoundError:
            continue
    return False


def wait_for_checkpoint(log, lock, before):
    deadline = time.monotonic() + 15
    while time.monotonic() < deadline:
        if log.exists():
            records = log.read_text().splitlines()
            if records and records[-1].endswith('}'):
                report = json.loads(records[-1])
                assert report['flush'] == 'checkpoint', report
                assert report['busy'] == 0 and report['wal_before'] == before and report['wal_after'] == 0, report
                try:
                    with lock.open('rb') as file:
                        fcntl.flock(file, fcntl.LOCK_EX | fcntl.LOCK_NB)
                    print(json.dumps({'phase': 'checkpoint', **report}), flush=True)
                    return
                except BlockingIOError:
                    pass
        time.sleep(0.05)
    raise RuntimeError('the adapter did not complete the SQLite checkpoint and release its lock')


def exercise(args, work):
    checkout = work / 'checkout'
    checkout.mkdir()
    engine = args.codegraph.resolve(strict=True)
    consumer = args.consumer.resolve(strict=True)
    adapter = args.adapter.resolve(strict=True)
    repo = 'github.com/example/wal-retire'
    buckets = {'us-west1': 'example-bases-test', 'us-central1': 'example-bases-test-central'}
    image_list = work / 'image-list.json'
    image_list.write_text(json.dumps({'revision': 0, 'sources': [], 'buckets': buckets}) + '\n')
    env = {key: value for key, value in os.environ.items()
           if not key.startswith(('CODEGRAPH_', 'GIT_')) and key != 'NODE_OPTIONS'}
    env.update(PATH=f'{engine.parent}:{consumer.parent}:{env["PATH"]}', CODEGRAPH_BASES_IMAGE_LIST=str(image_list),
               XDG_CONFIG_HOME=str(work / 'config'), XDG_STATE_HOME=str(work / 'state'),
               GIT_CONFIG_NOSYSTEM='1', GIT_CONFIG_GLOBAL=os.devnull)
    assert engine.name == 'codegraph', engine
    run(['git', 'init', '--quiet', '--initial-branch=main'], checkout, env)
    run(['git', 'remote', 'add', 'origin', f'https://{repo}.git'], checkout, env)
    (checkout / 'app.ts').write_text('export const retirementWitness = 1;\n')
    run(['git', 'add', 'app.ts'], checkout, env)
    run(['git', '-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.test',
         'commit', '--quiet', '-m', 'Index fixture'], checkout, env)
    run([engine, 'init', '--yes', '--local-only'], checkout, env)
    database = checkout / '.codegraph' / 'codegraph.db'
    wal, shm, lock = [database.with_name(database.name + suffix) for suffix in ('-wal', '-shm', '.flock')]
    assert lock.is_file(), 'the local CLI must establish the actual lock inode'
    db_inode, lock_inode = inode(database), inode(lock)
    floor = int(run([args.bun, '-e', 'console.log((await import(process.argv[1])).WAL_FLOOR_BYTES)', adapter], checkout, env))
    assert floor > 0, floor
    run([args.node, '-e', LEAVE_WAL, database, str(2 * floor)], checkout, env, -signal.SIGKILL)
    before = wal.stat().st_size
    assert before > floor and shm.is_file(), (before, floor)

    store_root = work / 'shared'
    store_root.mkdir()
    engine_hash = json.loads(run([engine, 'base', 'engine-id'], checkout, env))['hash']
    store = store_root / engine_hash
    config = store_root / 'shared.json'
    source = {'repo': repo, 'repositoryId': 123456789, 'defaultBranch': 'main'}
    env['CODEGRAPH_BASES_BUCKETS'] = ','.join(f'{region}={bucket}' for region, bucket in buckets.items())
    env['CODEGRAPH_SHARED_CONFIG'] = str(config)
    config.write_text(json.dumps({'store': str(store), 'buckets': buckets,
                                 'repositories': [{**source, 'sourceClone': str(checkout)}]}))
    run([engine, 'base', 'build', '--repo', repo], checkout, env)
    generation = (store / repo / 'newest').read_text().strip()
    config.write_text(json.dumps({'store': str(store), 'listRevision': 1, 'buckets': buckets, 'repositories': [source]}))
    status_command = [engine, 'status', '--json', '--verify-content']
    initial = json.loads(run(status_command, checkout, env))
    assert initial['state'] == 'not-initialized', initial

    preload = work / 'pause-open.cjs'
    preload.write_text(OPEN_PAUSE)
    opened = work / 'opened'
    resume = work / 'resume'
    os.mkfifo(opened, 0o600)
    os.mkfifo(resume, 0o600)
    flush_env = dict(env, NODE_OPTIONS=f'--require="{preload}"', FLUSH_TEST_DB=str(database),
                     FLUSH_TEST_OPENED=str(opened), FLUSH_TEST_RESUME=str(resume))
    command = [consumer, 'retire-index', '--checkout', checkout, '--store', store_root]
    pending = store_root / 'pending-index-deletions' / (hashlib.sha256(os.fsencode(checkout)).hexdigest() + '.json')
    with opened.open('r+b', buffering=0) as event_pipe, resume.open('r+b', buffering=0) as resume_pipe:
        run([args.bun, '-e', START_FLUSH, adapter, args.node, database, *map(str, db_inode)], checkout, flush_env)
        try:
            assert select.select([event_pipe], [], [], 15)[0], 'adapter never opened the large-WAL database'
            event = json.loads(event_pipe.read(4096))
            assert event['path'] == str(database) and has_database_fd(event['pid'], database), event
            assert wal.stat().st_size == before, 'the checkpoint ran before the pause'
            run([engine, 'init', '--yes', '--base', generation], checkout, env)
            status = json.loads(run(status_command, checkout, env))
            assert (status['mode'], status['state'], status['contentCheck'], status['generation']) == (
                'shared', 'ready', 'match', generation), status
            assert has_database_fd(event['pid'], database), event
            legacy_inodes = {path: inode(path) for path in (database, wal, shm, lock)}
            assert legacy_inodes[database] == db_inode and legacy_inodes[lock] == lock_inode
            print(json.dumps({'phase': 'paused', 'pid': event['pid'], 'wal_bytes': before,
                              'flush_floor': floor, 'overlay': generation, 'content_check': status['contentCheck']}), flush=True)
            run(command, checkout, env)
            assert database.exists() and wal.exists() and shm.exists(), 'retirement unlinked the paused flush database'
            assert {path: inode(path) for path in legacy_inodes} == legacy_inodes, 'retirement replaced a legacy file while the flush was paused'
            assert wal.stat().st_size == before, 'retirement changed the paused write-ahead log'
            assert json.loads(pending.read_text()) == {'checkout': str(checkout)}, 'retirement must leave a pending record'
        finally:
            resume_pipe.write(b'1')
        wait_for_checkpoint(work / 'state' / 'pi-codegraph' / 'wal-flush.jsonl', lock, before)

    run(command, checkout, env)
    assert not any(path.exists() for path in (database, wal, shm, pending)), 'retirement left legacy files or a pending record'
    assert inode(lock) == lock_inode, 'retirement changed the lock inode'
    print(json.dumps({'phase': 'retired', 'overlay': generation, 'lock_inode': lock_inode[1]}), flush=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--codegraph', required=True, type=Path)
    parser.add_argument('--consumer', required=True, type=Path)
    parser.add_argument('--adapter', required=True, type=Path, help='path to src/wal_flush.ts')
    parser.add_argument('--node', required=True, type=Path, help='the packaged runtime with node:sqlite')
    parser.add_argument('--bun', default='bun', help='runtime for the adapter TypeScript source')
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix='retire-wal-flush-') as work:
        exercise(args, Path(work).resolve())
