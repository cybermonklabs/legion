#!/usr/bin/env python3
import argparse
from collections import Counter
import fcntl
from hashlib import sha256
import json
import os
from pathlib import Path
import random
import shutil
import signal
import sqlite3
import subprocess
import sys
import time


STEPS = (
    "INSERT INTO t VALUES (3, CAST(printf('%.*c', 512, 'C') AS BLOB), 1)",
    "UPDATE t SET generation = 2 WHERE id = 2",
    "WITH RECURSIVE ids(id) AS (VALUES(4) UNION ALL SELECT id+1 FROM ids WHERE id < 69) "
    "INSERT INTO t SELECT id, CAST(printf('%.*c', 7200 + 3*id, char(65 + id % 26)) AS BLOB), 3 FROM ids",
    "UPDATE t SET payload = CAST(printf('%.*c', 15000 + id, 'D') AS BLOB), generation = 4 WHERE id % 2 = 0",
    "DELETE FROM t WHERE id > 6",
    "VACUUM",
    "UPDATE t SET payload = CAST(printf('%.*c', 11000 + id, 'G') AS BLOB), generation = 7 WHERE id IN (1, 2, 4)",
    "INSERT INTO t VALUES (70, CAST(printf('%.*c', 82000, 'H') AS BLOB), 8)",
    "DELETE FROM t WHERE id NOT IN (2, 70)",
    "VACUUM",
    "DELETE FROM t WHERE id = 70",
    "UPDATE t SET payload = CAST(printf('%.*c', 50, 'L') AS BLOB), generation = 12 WHERE id = 2",
    "VACUUM",
    "INSERT INTO t VALUES (71, CAST(printf('%.*c', 22000, 'N') AS BLOB), 14)",
)
PROG = Path(__file__).resolve()


def load(extension):
    db = sqlite3.connect(":memory:")
    db.enable_load_extension(True)
    db.load_extension(str(extension))
    return db


def unix_db(path):
    return sqlite3.connect(path.as_uri() + "?vfs=unix", uri=True, isolation_level=None)


def initialize(base):
    db = unix_db(base)
    db.executescript(
        "PRAGMA page_size=1024; CREATE TABLE t(id INTEGER PRIMARY KEY, payload BLOB, generation INTEGER);"
        "INSERT INTO t VALUES (1, CAST(printf('%.*c', 7300, 'A') AS BLOB), 0),"
        " (2, CAST(printf('%.*c', 5500, 'B') AS BLOB), 0);"
    )
    db.close()


def digest(db):
    out = sha256()
    for sql in (
        "SELECT type,name,tbl_name,sql FROM sqlite_schema ORDER BY type,name,tbl_name",
        "SELECT id,hex(payload),generation FROM t ORDER BY id",
    ):
        for row in db.execute(sql):
            out.update(json.dumps(row, separators=(",", ":")).encode())
            out.update(b"\n")
    return out.hexdigest()


def file_digest(path):
    with path.open("rb") as file:
        return sha256(file.read()).hexdigest()


def attach(loader, db, base):
    return json.loads(loader.execute("SELECT cgcow_attach(?, ?)", (str(db), str(base))).fetchone()[0])


def configure(db, mode):
    actual = db.execute(f"PRAGMA journal_mode={mode}").fetchone()[0]
    assert actual == mode, (actual, mode)
    db.executescript("PRAGMA synchronous=FULL; PRAGMA cache_size=7; PRAGMA wal_autocheckpoint=0;")


def checkpoint(db):
    result = db.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()
    assert result[0] == 0, result


def execute_step(db, sql):
    if sql == "VACUUM":
        db.execute(sql)
    else:
        db.executescript(f"BEGIN IMMEDIATE; {sql}; COMMIT;")


def reference(root, base, mode):
    plain = root / f"plain-{mode}.db"
    shutil.copyfile(base, plain)
    db = unix_db(plain)
    configure(db, mode)
    states = [digest(db)]
    for sql in STEPS:
        execute_step(db, sql)
        states.append(digest(db))
        if mode == "wal":
            checkpoint(db)
    db.close()
    plain.unlink()
    assert len(set(states)) == len(STEPS) - STEPS.count("VACUUM") + 1, "reference transactions did not change the fixture"
    return states


def driver(args):
    loader = load(args.extension)
    loader.close()
    db = sqlite3.connect(args.db, isolation_level=None)
    configure(db, args.journal)
    started = time.monotonic_ns()
    with args.commit_log.open("xb", buffering=0) as log:
        for i, sql in enumerate(STEPS, 1):
            execute_step(db, sql)
            entry = bytes([i])
            assert log.write(entry) == len(entry)
            os.fsync(log.fileno())
            if i == 1:
                print("ready", flush=True)
            if args.journal == "wal":
                checkpoint(db)
    db.close()
    print(f"elapsed_ns={time.monotonic_ns() - started}", flush=True)


def child_command(extension, db, journal, commit_log):
    return [sys.executable, "-u", str(PROG), "drive", str(extension), str(db), journal, str(commit_log)]


def run_case(loader, production_base, tmp, extension, mode, states, *, point=None, delay=None, trace=False):
    tmp.mkdir()
    base_before = file_digest(production_base)
    db = tmp / "codegraph.db"
    attach(loader, db, production_base)
    log = tmp / "committed.bin"
    command = child_command(extension, db, mode, log)
    env = {**os.environ}
    env.pop("CGCOW_KILL_AT", None)
    env.pop("CGCOW_TRACE_HOOKS", None)
    if point:
        env["CGCOW_KILL_AT"] = point
    if trace:
        env["CGCOW_TRACE_HOOKS"] = "1"
    with (tmp / "driver.err").open("w+") as stderr:
        with subprocess.Popen(command, stdout=subprocess.PIPE, stderr=stderr, env=env, text=True) as child:
            if delay is not None:
                assert child.stdout.readline() == "ready\n", f"driver failed before ready: {command}"
                time.sleep(delay)
                child.kill()
            stdout, _ = child.communicate(timeout=20)
        stderr.seek(0)
        output = stderr.read()
    finished_before_signal = delay is not None and child.returncode == 0
    expected = -signal.SIGKILL if point or (delay is not None and not finished_before_signal) else 0
    assert child.returncode == expected, (mode, point, delay, child.returncode, output[-2000:])
    if point:
        assert output.strip().endswith(f"cgcow test hook: {point.split(':', 1)[0]}"), (point, output)
    assert base_before == file_digest(production_base), f"base SHA-256 changed during {mode}/{point or delay}"

    commits = log.read_bytes() if log.exists() else b""
    assert commits == bytes(range(1, len(commits) + 1)), commits.hex()
    k = len(commits)
    if not expected:
        assert k == len(STEPS), (mode, k)
    if delay is not None:
        assert k > 0, (mode, delay, k)
    expected_states = states[k:k+2] if expected else states[-1:]
    assert expected_states, (mode, point, k)
    reopened = sqlite3.connect(db, isolation_level=None)
    try:
        integrity = reopened.execute("PRAGMA integrity_check").fetchall()
        assert integrity == [("ok",)], (mode, point, delay, k, integrity)
        actual = digest(reopened)
        assert actual in expected_states, (mode, point, delay, k, actual, expected_states)
        if point and point.startswith("truncate-base:"):
            resume = k if actual == states[k] else k + 1
            configure(reopened, mode)
            for sql in STEPS[resume:]:
                execute_step(reopened, sql)
                if mode == "wal":
                    checkpoint(reopened)
            assert digest(reopened) == states[-1], (mode, point, "regrowth digest")
            assert reopened.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
    finally:
        reopened.close()
    assert base_before == file_digest(production_base), f"base SHA-256 changed on recovery: {mode}/{point or delay}"
    elapsed = next((int(line.split("=")[1]) for line in stdout.splitlines() if line.startswith("elapsed_ns=")), None)
    events = Counter(line.removeprefix("cgcow test event: ") for line in output.splitlines()
                     if line.startswith("cgcow test event: "))
    shutil.rmtree(tmp)
    return elapsed, events, None if finished_before_signal else k


def ordinals(total, all_points):
    assert total > 0
    if all_points or total <= 16:
        return range(1, total + 1)
    return sorted({1, 2, 3, total - 1, total, *(total * i // 12 for i in range(1, 12))})


def campaign(args):
    base = args.directory / "base.db"
    initialize(base)
    loader = load(args.production)
    initial_hash = file_digest(base)
    expected = {
        "wal": {"slot-write", "slot-bit", "wal-sync", "checkpoint", "truncate", "truncate-base", "wal-truncate"},
        "delete": {"slot-write", "slot-bit", "rollback", "rollback-main", "truncate", "truncate-base"},
    }
    rng = random.Random(6812)
    for mode, modes in expected.items():
        if args.journal and args.journal != mode:
            continue
        plain_states = reference(args.directory, base, mode)
        _, events, _ = run_case(loader, base, args.directory / "measure", args.hooks, mode,
                                      plain_states, trace=True)
        assert modes <= events.keys(), (mode, events)
        for kind in sorted(events):
            points = ordinals(events[kind], args.all_points)[args.part_index::args.part_count]
            if not points:
                continue
            ks = set()
            for point in points:
                _, _, k = run_case(loader, base, args.directory / "injected", args.hooks, mode, plain_states,
                                   point=f"{kind}:{point}")
                ks.add(k)
            print(f"{mode} {kind}: {len(points)}/{events[kind]} events killed, recovered; commit logs {sorted(ks)}",
                  flush=True)
        elapsed, _, _ = run_case(loader, base, args.directory / "timing", args.production, mode, plain_states)
        assert elapsed and elapsed > 0
        # Sample the first half of an untraced production run. Each kill starts its
        # timer after the child has finished and logged its first transaction.
        ks = set()
        misses = 0
        delays = [rng.uniform(0.00005, elapsed / 2_000_000_000) for _ in range(args.external)]
        delays = delays[args.part_index::args.part_count]
        for delay in delays:
            for _ in range(4):
                _, _, k = run_case(loader, base, args.directory / "external", args.production, mode,
                                   plain_states, delay=delay)
                if k is not None:
                    ks.add(k)
                    break
                misses += 1
                delay /= 4
            else:
                raise AssertionError(f"{mode}: driver finished before four successive external kills")
        print(f"{mode} external SIGKILL: {len(delays)} recovered; commit logs {sorted(ks)}; "
              f"finished before signal: {misses}", flush=True)
    loader.close()
    assert initial_hash == file_digest(base)
    print(f"all production reopens passed integrity_check, D_k/D_k+1 and base SHA-256: {initial_hash}")


def control(args):
    base = args.directory / "base.db"
    seed = unix_db(base)
    seed.executescript("CREATE TABLE t(id INTEGER PRIMARY KEY, payload BLOB, generation INTEGER);"
                       "INSERT INTO t VALUES (1, CAST(printf('%.*c', 80, 'A') AS BLOB), 0)")
    seed.close()
    plain = args.directory / "plain.db"
    shutil.copyfile(base, plain)
    updates = ("UPDATE t SET generation = 88 WHERE id = 1",
               "UPDATE t SET generation = 89 WHERE id = 1")
    db = unix_db(plain)
    for sql in updates:
        execute_step(db, sql)
    expected = digest(db)
    db.close()
    loader = load(args.extension)
    pointer = args.directory / "codegraph.db"
    before = file_digest(base)
    attach(loader, pointer, base)
    db = sqlite3.connect(pointer, isolation_level=None)
    for sql in updates:
        execute_step(db, sql)
    db.close()
    after = file_digest(base)
    if before != after:
        print(f"FAIL base SHA-256: {before} != {after}")
        return 11
    db = sqlite3.connect(pointer, isolation_level=None)
    actual = digest(db)
    db.close()
    loader.close()
    if expected != actual:
        print(f"FAIL logical digest: {expected} != {actual}")
        return 12
    print("base SHA-256 and logical digest equal their references")
    return 0


def coherence_child(args):
    load(args.extension).close()
    db = sqlite3.connect(args.db, isolation_level=None, timeout=0)
    try:
        db.execute("BEGIN IMMEDIATE")
        if args.wait_for_lock:
            raise AssertionError("second process took writer lock while first process held it")
        assert db.execute("SELECT generation FROM t WHERE id=1").fetchone() == (33,)
        db.execute("UPDATE t SET generation=44 WHERE id=1")
        db.execute("COMMIT")
    except sqlite3.OperationalError as exc:
        if not args.wait_for_lock or exc.sqlite_errorcode != sqlite3.SQLITE_BUSY:
            raise
    finally:
        db.close()


def coherence(args):
    loader = load(args.production)
    for mode in ("wal", "delete"):
        base = args.directory / f"base-{mode}.db"
        initialize(base)
        before = file_digest(base)
        pointer = args.directory / f"codegraph-{mode}.db"
        attach(loader, pointer, base)
        db = sqlite3.connect(pointer, isolation_level=None)
        configure(db, mode)
        db.execute("BEGIN IMMEDIATE")
        extra = sqlite3.connect(pointer, isolation_level=None)
        assert extra.execute("SELECT generation FROM t WHERE id=1").fetchone() == (0,)
        extra.close()
        loader.execute("SELECT cgcow_info(?)", (str(pointer),)).fetchone()
        command = [sys.executable, str(PROG), "coherence-child", str(args.production), str(pointer)]
        subprocess.run([*command, "--wait-for-lock"], check=True, timeout=10)
        db.execute("UPDATE t SET generation=33 WHERE id=1")
        db.execute("COMMIT")
        if mode == "wal":
            checkpoint(db)
        subprocess.run(command, check=True, timeout=10)
        if mode == "wal":
            checkpoint(db)
        assert db.execute("SELECT generation FROM t WHERE id=1").fetchone() == (44,)
        assert db.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
        db.close()
        assert before == file_digest(base)
        print(f"{mode}: two processes exchanged writes and preserved writer locks across a local close and info")
    retirement(args, loader)
    reattach_preserves_reserved_lock(args, loader)
    replaced_pointer_wal(args.directory, loader)
    loader.close()


def reattach_preserves_reserved_lock(args, loader):
    base = args.directory / "base-reserved.db"
    initialize(base)
    pointer = args.directory / "reserved.db"
    old = args.directory / attach(loader, pointer, base)["container"]
    owner = sqlite3.connect(pointer, isolation_level=None)
    try:
        configure(owner, "delete")
        owner.execute("BEGIN IMMEDIATE")
        attach(loader, pointer, base)
        assert old.is_file(), "reattach removed a generation with a reserved lock"
        subprocess.run(
            [sys.executable, str(PROG), "coherence-child", str(args.production), str(old), "--wait-for-lock"],
            check=True, timeout=10,
        )
    finally:
        owner.close()
    assert not old.exists(), "the final close did not reap the old locked generation"
    print("reattach preserved the old generation's reserved lock across processes")


def reject_retired_update(db, generation):
    try:
        db.execute("UPDATE t SET generation=? WHERE id=1", (generation,))
    except sqlite3.OperationalError as exc:
        assert exc.sqlite_errorcode == sqlite3.SQLITE_READONLY, exc
    else:
        raise AssertionError("retired WAL write succeeded")


def retirement_child(args):
    load(args.extension).close()
    writer = sqlite3.connect(args.db, isolation_level=None)
    configure(writer, "wal")
    execute_step(writer, "UPDATE t SET generation=77 WHERE id=1")
    reader = sqlite3.connect(args.db, isolation_level=None)
    print("ready", flush=True)
    assert sys.stdin.readline() == "read\n"
    assert reader.execute("SELECT generation FROM t WHERE id=1").fetchone() == (77,)
    reject_retired_update(writer, 88)
    reject_retired_update(reader, 99)
    assert reader.execute("SELECT generation FROM t WHERE id=1").fetchone() == (77,)
    writer.close()
    reader.close()


def retirement(args, loader):
    base = args.directory / "base-retirement.db"
    initialize(base)
    pointer = args.directory / "retirement.db"
    receipt = attach(loader, pointer, base)
    old = args.directory / receipt["container"]
    wal = old.with_name(old.name + "-wal")
    command = [sys.executable, str(PROG), "retirement-child", str(args.production), str(pointer)]
    with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, text=True) as child:
        try:
            assert child.stdout.readline() == "ready\n"
            assert wal.stat().st_size > 32
            attach(loader, pointer, base)
            assert old.is_file() and wal.is_file(), "attach removed the live generation or its WAL"
            _, stderr = child.communicate("read\n", timeout=10)
            assert child.returncode == 0, stderr
        finally:
            if child.poll() is None:
                child.kill()
    assert not old.exists() and not wal.exists(), "the final close did not reap the retired generation"
    current = sqlite3.connect(pointer)
    assert current.execute("SELECT generation FROM t WHERE id=1").fetchone() == (0,)
    current.close()
    print("reattach preserved old reads, refused old WAL writes, and reaped both retired files")


def replaced_pointer_wal(directory, loader):
    root = directory / "replaced-pointer"
    root.mkdir()
    base = root / "base.db"
    initialize(base)
    pointer = root / "codegraph.db"
    receipt = attach(loader, pointer, base)
    old_wal = root / (receipt["container"] + "-wal")
    mirror = root / "codegraph.db-wal"
    old = sqlite3.connect(pointer, isolation_level=None)
    configure(old, "wal")
    execute_step(old, "UPDATE t SET generation=1 WHERE id=1")
    assert old_wal.stat().st_size > 32 and mirror.is_file()
    dir_fd = os.open(root, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(dir_fd, fcntl.LOCK_EX)
        pointer.unlink()
        mirror.unlink()
        current = sqlite3.connect(pointer, isolation_level=None)
        try:
            # A rebuild can open its new database while another operation
            # holds the directory lock, so the orphan scan can be skipped.
            assert not (root / (receipt["container"] + ".retired")).exists()
            configure(current, "wal")
            current.executescript(
                "CREATE TABLE rows(id INTEGER PRIMARY KEY, data BLOB);"
                "WITH RECURSIVE ids(id) AS (VALUES(1) UNION ALL SELECT id+1 FROM ids WHERE id < 300) "
                "INSERT INTO rows SELECT id, CAST(printf('%.*c', 3000, 'R') AS BLOB) FROM ids;"
            )
            before = file_digest(mirror)
            size = mirror.stat().st_size
            assert size > old_wal.stat().st_size
            reject_retired_update(old, 2)
            checkpoint(old)
            assert file_digest(mirror) == before, f"old generation changed the new WAL size from {size} to {mirror.stat().st_size}"
            assert current.execute("SELECT count(*) FROM rows").fetchone() == (300,)
        finally:
            current.close()
    finally:
        os.close(dir_fd)
        old.close()
    print("a stale WAL writer and checkpointer left the rebuilt database's WAL intact")


def main():
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    test = sub.add_parser("campaign")
    test.add_argument("production", type=Path)
    test.add_argument("hooks", type=Path)
    test.add_argument("directory", type=Path)
    test.add_argument("--journal", choices=("wal", "delete"))
    test.add_argument("--external", type=int, default=8)
    test.add_argument("--all-points", action="store_true")
    test.add_argument("--part-index", type=int, default=0)
    test.add_argument("--part-count", type=int, default=1)
    test = sub.add_parser("control")
    test.add_argument("extension", type=Path)
    test.add_argument("directory", type=Path)
    test = sub.add_parser("coherence")
    test.add_argument("production", type=Path)
    test.add_argument("directory", type=Path)
    test = sub.add_parser("coherence-child")
    test.add_argument("extension", type=Path)
    test.add_argument("db", type=Path)
    test.add_argument("--wait-for-lock", action="store_true")
    test = sub.add_parser("retirement-child")
    test.add_argument("extension", type=Path)
    test.add_argument("db", type=Path)
    drive = sub.add_parser("drive")
    drive.add_argument("extension", type=Path)
    drive.add_argument("db", type=Path)
    drive.add_argument("journal", choices=("wal", "delete"))
    drive.add_argument("commit_log", type=Path)
    args = parser.parse_args()
    if args.command == "campaign" and not 0 <= args.part_index < args.part_count <= args.external:
        parser.error("the partition index must start at zero and the partition count must fit the external kills")
    if args.command == "drive":
        driver(args)
    elif args.command == "coherence-child":
        coherence_child(args)
    elif args.command == "retirement-child":
        retirement_child(args)
    else:
        args.directory = args.directory.resolve()
        args.directory.mkdir()
        if args.command == "control":
            return control(args)
        if args.command == "campaign":
            campaign(args)
        else:
            coherence(args)
    return 0


if __name__ == "__main__":
    sys.exit(main())
