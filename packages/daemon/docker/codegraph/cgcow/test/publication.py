#!/usr/bin/env python3
import argparse
from contextlib import closing
import fcntl
import json
import os
from pathlib import Path
import signal
import sqlite3
import subprocess
import sys

from crash import attach, configure, initialize, load, unix_db


PROG = Path(__file__).resolve()
POINTER_MAGIC = b"CGCOW-POINTER-1\n"


def command(*args):
    return [sys.executable, "-B", str(PROG), *map(str, args)]


def stock_recreate(root, loader):
    root.mkdir()
    base, pointer = root / "base.db", root / "codegraph.db"
    initialize(base)
    receipt = attach(loader, pointer, base)
    old = root / receipt["container"]
    base_link = old.with_name(old.name + ".base")
    with closing(sqlite3.connect(pointer, isolation_level=None)) as reader:
        configure(reader, "wal")
        reader.execute("UPDATE t SET generation=7 WHERE id=1")
        reader.execute("BEGIN")
        assert reader.execute("SELECT generation FROM t WHERE id=1").fetchone() == (7,)
        # removeDatabaseFiles in stock CodeGraph unlinks these three paths.
        for suffix in ("", "-wal", "-shm"):
            pointer.with_name(pointer.name + suffix).unlink(missing_ok=True)
        with closing(sqlite3.connect(pointer, isolation_level=None)) as current:
            current.execute("CREATE TABLE rebuilt(x)")
            assert pointer.read_bytes()[:16] == b"SQLite format 3\0"
            assert old.is_file() and base_link.is_file()
            assert reader.execute("SELECT generation FROM t WHERE id=1").fetchone() == (7,)
    assert not old.exists() and not base_link.exists() and base.stat().st_nlink == 1, (
        "the stock rebuild left the obsolete generation and pinned its base"
    )
    print("the plain rebuild preserved the old reader and released its base link on close")


def separate_attaches(root, hooks, loader):
    root.mkdir()
    base, pointer = root / "base.db", root / "codegraph.db"
    initialize(base)
    attach_cmd = command("attach", hooks, pointer, base)
    first = subprocess.Popen(attach_cmd, env={**os.environ, "CGCOW_PAUSE_ATTACH": "1"})
    second = None
    try:
        _, status = os.waitpid(first.pid, os.WUNTRACED)
        assert os.WIFSTOPPED(status) and os.WSTOPSIG(status) == signal.SIGSTOP
        assert not pointer.exists(), "attach paused too late"
        dir_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
        try:
            try:
                fcntl.flock(dir_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                pass
            else:
                raise AssertionError("attach published a generation without the directory lock")
        finally:
            os.close(dir_fd)
        second = subprocess.Popen(attach_cmd)
        os.kill(first.pid, signal.SIGCONT)
        assert first.wait(timeout=15) == second.wait(timeout=15) == 0
    finally:
        for process in (first, second):
            if process is not None and process.poll() is None:
                process.kill()
                process.wait(timeout=10)
    generations = list(root.glob("codegraph.db.cgcow-*.base"))
    assert len(generations) == 1
    receipt = json.loads(loader.execute("SELECT cgcow_info(?)", (str(pointer),)).fetchone()[0])
    assert receipt["mode"] == "cow" and generations[0].name == receipt["container"] + ".base"
    with closing(sqlite3.connect(pointer)) as con:
        assert con.execute("SELECT generation FROM t WHERE id=1").fetchone() == (0,)
    print("overlapping attaches left one base link and a readable pointer")


def checkpoint_progress(root, hooks, loader):
    root.mkdir()
    base, pointer = root / "base.db", root / "codegraph.db"
    initialize(base)
    attach(loader, pointer, base)
    mirror = root / "codegraph.db-wal"
    with closing(sqlite3.connect(pointer, isolation_level=None)) as writer:
        configure(writer, "wal")
        writer.execute("UPDATE t SET payload=CAST(printf('%.*c', 7300, 'Z') AS BLOB)")
        before_mirror = mirror.stat()
        assert before_mirror.st_size > 32
        before_pointer = pointer.stat()
        os.utime(pointer, ns=(before_pointer.st_atime_ns, before_pointer.st_mtime_ns - 1_000_000_000))
        before_pointer = pointer.stat()
        env = {**os.environ, "CGCOW_PAUSE_CHECKPOINT": "1"}
        with subprocess.Popen(command("checkpoint", hooks, pointer), env=env) as worker:
            try:
                _, status = os.waitpid(worker.pid, os.WUNTRACED)
                assert os.WIFSTOPPED(status) and os.WSTOPSIG(status) == signal.SIGSTOP, (
                    "checkpoint did not pause after writing a page"
                )
                assert pointer.stat().st_mtime_ns > before_pointer.st_mtime_ns, (
                    "checkpoint wrote a page without advancing the pointer's mtime"
                )
                after_mirror = mirror.stat()
                assert (after_mirror.st_size, after_mirror.st_mtime_ns) == (
                    before_mirror.st_size, before_mirror.st_mtime_ns
                )
                worker.send_signal(signal.SIGCONT)
                assert worker.wait(timeout=10) == 0
            finally:
                if worker.poll() is None:
                    worker.kill()
                    worker.wait(timeout=10)
        assert writer.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
    print("the paused checkpoint advanced the pointer mtime while the WAL mirror stayed steady")


def link_publication(root, hooks, loader):
    root.mkdir()
    base, pointer = root / "base.db", root / "codegraph.db"
    initialize(base)
    env = {**os.environ, "CGCOW_FAIL_PUBLISH_RENAME": "1"}
    subprocess.run(command("attach", hooks, pointer, base), env=env, check=True, timeout=10)
    receipt = json.loads(loader.execute("SELECT cgcow_info(?)", (str(pointer),)).fetchone()[0])
    container = root / receipt["container"]
    assert receipt["mode"] == "cow" and container.stat().st_nlink == 1
    assert not list(root.glob("*.building")), "linkat publication left the staging name"
    with closing(sqlite3.connect(pointer)) as db:
        assert db.execute("SELECT generation FROM t WHERE id=1").fetchone() == (0,)
    print("linkat published after renameat2 EINVAL, removed staging, and left one container link")


def killed_attach(root, hooks, mode):
    root.mkdir()
    base, pointer = root / "base.db", root / "codegraph.db"
    initialize(base)
    suffix = "-wal" if mode == "wal" else "-journal"
    sidecar = pointer.with_name(pointer.name + suffix)
    previous = None
    if mode == "wal":
        previous = unix_db(pointer)
        configure(previous, "wal")
        previous.executescript("CREATE TABLE t(generation); INSERT INTO t VALUES (25); PRAGMA user_version=25")
    else:
        with subprocess.Popen(command("journal-writer", pointer), stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, text=True) as writer:
            try:
                assert writer.stdout.readline() == "ready\n"
            finally:
                writer.kill()
                assert writer.wait(timeout=10) == -signal.SIGKILL
        with sidecar.open("rb") as journal:
            assert journal.read(8).hex() == "d9d505f920a163d7", "the previous journal was not hot"
    try:
        assert sidecar.stat().st_size > 32
        env = {**os.environ, "CGCOW_KILL_AT": "attach-published:1"}
        process = subprocess.run(command("attach", hooks, pointer, base), env=env, timeout=15)
        assert process.returncode == -signal.SIGKILL, process.returncode
        assert pointer.read_bytes()[:16] == POINTER_MAGIC
        with closing(unix_db(pointer)) as raw:
            try:
                raw.execute("SELECT count(*) FROM t").fetchone()
            except sqlite3.DatabaseError as exc:
                assert exc.sqlite_errorcode == sqlite3.SQLITE_NOTADB, (mode, exc)
            else:
                raise AssertionError(f"plain SQLite replayed the old {mode} into the new pointer")
        assert pointer.read_bytes()[:16] == POINTER_MAGIC
        assert not sidecar.exists() or sidecar.stat().st_size == 0
        with closing(sqlite3.connect(pointer)) as cow:
            assert cow.execute("SELECT generation FROM t WHERE id=1").fetchone() == (0,)
    finally:
        if previous is not None:
            previous.close()
    print(f"a kill after pointer publication left no replayable old {mode} sidecar")


def journal_writer(pointer):
    with closing(unix_db(pointer)) as db:
        db.executescript(
            "PRAGMA journal_mode=DELETE; PRAGMA cache_size=3; PRAGMA synchronous=FULL;"
            "CREATE TABLE t(id INTEGER PRIMARY KEY, data BLOB);"
            "WITH RECURSIVE ids(id) AS (VALUES(1) UNION ALL SELECT id+1 FROM ids WHERE id < 150) "
            "INSERT INTO t SELECT id, CAST(printf('%.*c', 3500, 'A') AS BLOB) FROM ids;"
            "BEGIN IMMEDIATE; PRAGMA user_version=25;"
            "UPDATE t SET data=CAST(printf('%.*c', 3500, 'B') AS BLOB)"
        )
        print("ready", flush=True)
        sys.stdin.readline()
        raise AssertionError("the hot journal writer was not killed")


def main():
    parser = argparse.ArgumentParser()
    modes = parser.add_subparsers(dest="mode", required=True)
    suite = modes.add_parser("suite")
    suite.add_argument("production", type=Path)
    suite.add_argument("hooks", type=Path)
    suite.add_argument("directory", type=Path)
    attach_cmd = modes.add_parser("attach")
    attach_cmd.add_argument("extension", type=Path)
    attach_cmd.add_argument("pointer", type=Path)
    attach_cmd.add_argument("base", type=Path)
    checkpoint_cmd = modes.add_parser("checkpoint")
    checkpoint_cmd.add_argument("extension", type=Path)
    checkpoint_cmd.add_argument("pointer", type=Path)
    writer = modes.add_parser("journal-writer")
    writer.add_argument("pointer", type=Path)
    args = parser.parse_args()
    if args.mode == "attach":
        with closing(load(args.extension)) as loader:
            attach(loader, args.pointer, args.base)
    elif args.mode == "checkpoint":
        with closing(load(args.extension)), closing(sqlite3.connect(args.pointer, timeout=0)) as db:
            busy, logged, checkpointed = db.execute("PRAGMA wal_checkpoint(PASSIVE)").fetchone()
            assert not busy and logged == checkpointed and logged > 0
    elif args.mode == "journal-writer":
        journal_writer(args.pointer)
    else:
        root = args.directory.resolve()
        root.mkdir()
        with closing(load(args.production)) as loader:
            stock_recreate(root / "recreate", loader)
            separate_attaches(root / "parallel", args.hooks, loader)
            checkpoint_progress(root / "checkpoint-progress", args.hooks, loader)
            link_publication(root / "link-publication", args.hooks, loader)
            killed_attach(root / "legacy-wal", args.hooks, "wal")
            killed_attach(root / "legacy-journal", args.hooks, "rollback journal")


if __name__ == "__main__":
    main()
