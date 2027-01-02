#!/usr/bin/env python3
import argparse
import os
import signal
import sqlite3
import subprocess
from contextlib import closing
from pathlib import Path

import crash
from shadow_replay import replay


def skip_map(args):
    base = args.directory / 'base.db'
    crash.initialize(base)
    states = crash.reference(args.directory, base, 'wal')
    base_hash = crash.file_digest(base)
    with closing(crash.load(args.production)) as loader:
        db = args.directory / 'codegraph.db'
        crash.attach(loader, db, base)
        commits = args.directory / 'commits.bin'
        driver = subprocess.run(
            crash.child_command(args.extension, db, 'wal', commits),
            env={**os.environ, 'CGCOW_KILL_AT': 'wal-truncate:1'},
            capture_output=True, text=True, timeout=20,
        )
        assert driver.returncode == -signal.SIGKILL, driver.stderr
        assert driver.stderr.strip().endswith('cgcow test hook: wal-truncate'), driver.stderr
        assert commits.read_bytes() == b'\x01'
        assert crash.file_digest(base) == base_hash
        with closing(sqlite3.connect(db)) as reopened:
            actual = crash.digest(reopened)
            integrity = reopened.execute('PRAGMA integrity_check').fetchall()
        if integrity != [('ok',)] or actual not in states[1:3]:
            print(f'FAIL committed crash state: {actual} (base state: {actual == states[0]})')
            return 13
        print('Crash state matches the committed reference')
    return 0


def skip_map_close(args):
    base = args.directory / "base.db"
    with closing(crash.unix_db(base)) as db:
        db.executescript(
            "PRAGMA page_size=4096;"
            "CREATE TABLE one(value); INSERT INTO one VALUES(1);"
            "CREATE TABLE two(value); INSERT INTO two VALUES(2);"
        )
    pointer = args.directory / "codegraph.db"
    with closing(crash.load(args.extension)) as loader:
        crash.attach(loader, pointer, base)
    with closing(sqlite3.connect(pointer, isolation_level=None)) as first:
        with closing(sqlite3.connect(pointer, isolation_level=None)) as second:
            first.execute("UPDATE one SET value = 11")
            second.execute("UPDATE two SET value = 22")
    with closing(sqlite3.connect(pointer)) as db:
        values = db.execute("SELECT one.value, two.value FROM one, two").fetchone()
        assert values == (11, 22), ("clean close lost a page map bit", values)
    print("Two handles preserved both updates on clean close")
    return 0


def copy_base(args):
    base = args.directory / 'base.db'
    with closing(crash.unix_db(base)) as db:
        db.executescript(
            "PRAGMA page_size=4096;"
            "CREATE TABLE marker(value); INSERT INTO marker VALUES(1);"
            "CREATE TABLE filler(data); INSERT INTO filler VALUES(zeroblob(64 * 1024 * 1024));"
        )
    with closing(crash.load(args.extension)) as loader:
        db = args.directory / 'codegraph.db'
        receipt = crash.attach(loader, db, base)
        container = args.directory / receipt['container']
        with closing(sqlite3.connect(db, isolation_level=None)) as cow:
            cow.execute("UPDATE marker SET value = 2")
            assert cow.execute("SELECT value FROM marker").fetchone() == (2,)
        base_bytes = base.stat().st_blocks * 512
        cow_bytes = (container.stat().st_blocks + db.stat().st_blocks) * 512
    print(f'Allocated bytes: base={base_bytes}, checkout={cow_bytes}')
    if cow_bytes >= base_bytes:
        print('FAIL checkout allocation reached base allocation')
        return 14
    return 0


def shadow(args):
    base = args.directory / 'base.db'
    crash.initialize(base)
    states = crash.reference(args.directory, base, 'wal')[1:]
    with closing(crash.load(args.production)) as loader:
        db = args.directory / 'codegraph.db'
        crash.attach(loader, db, base)
    log = args.directory / 'shadow.bin'
    driver = subprocess.run(
        crash.child_command(args.extension, db, 'wal', args.directory / 'commits.bin'),
        env={**os.environ, 'CGCOW_SHADOW_LOG': str(log)},
        capture_output=True, text=True, timeout=20,
    )
    assert driver.returncode == 0, driver.stderr
    if not log.is_file() or log.stat().st_size == 0:
        raise AssertionError('WAL shadow log is empty')

    damaged_log = args.directory / 'bad-checksum.bin'
    contents = bytearray(log.read_bytes())
    # The first page follows the file header record and the first frame header.
    contents[4 + 32 + 4 + 24] ^= 1
    damaged_log.write_bytes(contents)
    try:
        list(replay(base, damaged_log, args.directory / 'bad-checksum.db'))
    except ValueError as error:
        assert str(error) == 'shadow WAL checksum mismatch at frame 1', error
        print(f'FAIL planted shadow log corruption: {error}')
    else:
        raise AssertionError('corrupt shadow frame passed checksum validation')

    def check_commit_digests(output, skip_frame=None):
        seen = set()
        commits = 0
        differences = 0
        for generation, _ in replay(base, log, output, skip_frame=skip_frame):
            seen.add(generation)
            commits += 1
            with closing(sqlite3.connect(output.as_uri() + '?immutable=1&vfs=unix', uri=True)) as db:
                differences += crash.digest(db) != states[generation - 1]
        assert seen == set(range(1, len(states) + 1)), (seen, len(states))
        return commits, differences

    # Frame 4 carries the modified table root in the fixture's first transaction.
    _, differences = check_commit_digests(args.directory / 'damaged.db', skip_frame=4)
    assert differences > 0, 'skipping one frame escaped the oracle'
    print(f'FAIL planted skipped frame: {differences} wrong commit digest(s)')
    commits, differences = check_commit_digests(args.directory / 'replayed.db')
    assert differences == 0, (commits, differences)
    print(f'WAL replay matched {commits} commit records across {len(states)} plain-file transactions')
    return 0


def main():
    parser = argparse.ArgumentParser()
    controls = {'skip-map': skip_map, 'skip-map-close': skip_map_close, 'copy-base': copy_base, 'shadow': shadow}
    parser.add_argument('kind', choices=controls)
    parser.add_argument('extension', type=Path)
    parser.add_argument('production', type=Path)
    parser.add_argument('directory', type=Path)
    args = parser.parse_args()
    args.directory = args.directory.resolve()
    args.directory.mkdir()
    return controls[args.kind](args)


if __name__ == '__main__':
    raise SystemExit(main())
