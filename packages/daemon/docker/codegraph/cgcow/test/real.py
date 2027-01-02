#!/usr/bin/env python3
import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import random
import re
import shutil
import signal
import sqlite3
import subprocess
import time

from crash import attach, file_digest, load, unix_db


SYMBOL = "cowRecoveryLeaf"
QUERIES = ("query", "callers", "node")


def env(preload=None):
    result = {**os.environ, "CODEGRAPH_NO_WAL_DEFER": "1", "DO_NOT_TRACK": "1", "NO_COLOR": "1"}
    result.pop("NODE_OPTIONS", None)
    if preload:
        result["NODE_OPTIONS"] = f'--require="{preload}"'
    return result


def cli(repo, executable, *arguments, preload=None):
    run = subprocess.run([executable, "--no-color", *arguments], cwd=repo, env=env(preload),
                         capture_output=True, timeout=40)
    if run.returncode:
        raise RuntimeError((list(arguments), run.returncode, run.stderr.decode(), run.stdout.decode()))
    return run.stdout


def edits(repo):
    files = sorted(p for p in (repo / "src").glob("*.ts") if not p.name.endswith(".test.ts"))
    assert len(files) >= 12
    for i, path in enumerate(files[:12]):
        with path.open("a") as src:
            src.write(f"\nexport function cowRecoveryChanged{i}() {{ return {i}; }}\n")
    (repo / "src" / "cow_recovery_fixture.ts").write_text(
        f"export function {SYMBOL}() {{ return 6812; }}\n"
        f"export function cowRecoveryCaller() {{ return {SYMBOL}(); }}\n"
    )


def outputs(repo, executable, preload=None):
    result = {}
    for command in QUERIES:
        flags = ("--json",) if command == "callers" else ()
        result[command] = cli(repo, executable, command, SYMBOL, *flags, preload=preload)
    assert SYMBOL.encode() in result["query"] and SYMBOL.encode() in result["node"]
    assert b"cowRecoveryCaller" in result["callers"]
    result["changed"] = cli(repo, executable, "query", "cowRecoveryChanged", "--limit", "12", preload=preload)
    changed = set(re.findall(rb'\bcowRecoveryChanged\d+\b', result["changed"]))
    assert changed == {f"cowRecoveryChanged{i}".encode() for i in range(12)}, changed
    return result


def require_generation(loader, pointer, receipt):
    info = json.loads(loader.execute("SELECT cgcow_info(?)", (str(pointer),)).fetchone()[0])
    assert info["mode"] == "cow" and info["container"] == receipt["container"], info
    return info


def stop_sync(repo, executable, preload, delay):
    with (repo / ".codegraph" / "killed.log").open("wb") as log:
        with subprocess.Popen([executable, "--no-color", "sync"], cwd=repo, env=env(preload),
                              stdout=log, stderr=subprocess.STDOUT) as child:
            time.sleep(delay)
            child.kill()
            return child.wait(timeout=30)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("repo", type=Path, help="public pi-codegraph checkout after stock codegraph init")
    parser.add_argument("extension", type=Path)
    parser.add_argument("directory", type=Path)
    parser.add_argument("--codegraph", default="/opt/codegraph/bin/codegraph")
    parser.add_argument("--kills", type=int, default=8)
    args = parser.parse_args()
    assert args.kills > 0
    work = args.directory.resolve()
    work.mkdir()
    repo = args.repo.resolve()
    preload = args.extension.resolve().with_name("preload.cjs")
    base = work / "base.db"
    source = repo / ".codegraph" / "codegraph.db"
    old = unix_db(source)
    assert old.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()[0] == 0
    assert old.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
    old.close()
    shutil.copyfile(source, base)
    sealed = unix_db(base)
    assert sealed.execute("PRAGMA journal_mode=DELETE").fetchone() == ("delete",)
    sealed.close()
    checksum = file_digest(base)

    tree = work / "checkout"
    shutil.copytree(repo, tree, ignore=shutil.ignore_patterns(".codegraph"))
    edits(tree)
    index = tree / ".codegraph"
    index.mkdir()
    pointer = index / "codegraph.db"
    shutil.copyfile(base, pointer)
    started = time.monotonic()
    cli(tree, args.codegraph, "sync")
    duration = time.monotonic() - started
    expected = outputs(tree, args.codegraph)
    print(f"stock {cli(tree, args.codegraph, '--version').decode().strip()}: plain sync {duration:.3f}s", flush=True)
    print("plain query digests " + json.dumps({k: sha256(v).hexdigest() for k, v in expected.items()}), flush=True)
    plain = unix_db(pointer)
    assert plain.execute("PRAGMA wal_checkpoint(TRUNCATE)").fetchone()[0] == 0
    plain.close()
    synced_plain = work / "synced-plain.db"
    shutil.copyfile(pointer, synced_plain)
    shutil.rmtree(index)
    loader = load(args.extension.resolve())
    index.mkdir()
    receipt = attach(loader, pointer, base)
    synced_plain.replace(pointer)
    assert (index / receipt["container"]).is_file()
    assert outputs(tree, args.codegraph, preload=preload) == expected
    try:
        require_generation(loader, pointer, receipt)
    except AssertionError:
        print("control: equal query bytes from a replacement plain file failed the generation check", flush=True)
    else:
        raise AssertionError("generation check accepted a plain replacement file")
    shutil.rmtree(index)
    rng = random.Random(6812)
    sustained = 0
    for trial in range(1, args.kills + 1):
        index.mkdir()
        receipt = attach(loader, pointer, base)
        container = index / receipt["container"]
        fraction = rng.uniform(0.42, 0.96)
        delay = duration * fraction
        rc = stop_sync(tree, args.codegraph, preload, delay)
        if rc == 0:
            shutil.rmtree(index)
            index.mkdir()
            receipt = attach(loader, pointer, base)
            container = index / receipt["container"]
            delay *= 0.7
            rc = stop_sync(tree, args.codegraph, preload, delay)
        assert rc == -signal.SIGKILL, (trial, rc, (index / "killed.log").read_text())
        info = require_generation(loader, pointer, receipt)
        wal_size = info["wal_size"]
        changed = info["blocks_set"]
        assert file_digest(base) == checksum
        db = sqlite3.connect(pointer, isolation_level=None)
        assert db.execute("PRAGMA integrity_check").fetchall() == [("ok",)]
        db.close()
        cli(tree, args.codegraph, "sync", preload=preload)
        assert container.is_file()
        assert outputs(tree, args.codegraph, preload=preload) == expected, trial
        require_generation(loader, pointer, receipt)
        assert file_digest(base) == checksum
        if wal_size > 32 or changed:
            sustained += 1
        print(f"kill {trial}: {delay:.3f}s, WAL {wal_size} bytes, {changed} changed blocks, "
              "integrity ok, resync and stock outputs equal", flush=True)
        shutil.rmtree(index)
    loader.close()
    assert sustained, "no SIGKILL reached a sync with WAL frames or changed container blocks"
    print(f"{args.kills} SIGKILL recoveries, {sustained} after storage changed, base SHA-256 {checksum}")


if __name__ == "__main__":
    main()
