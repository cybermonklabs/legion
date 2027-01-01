#!/usr/bin/env python3
"""INFRA-9347: check each registered input against the brief's SHA-256, stage it, and name the run.

  stage.py check --run run.json --inputs DIR --dest /work/in
      Stops with an error before anything runs if one input's bytes differ from its SHA-256 in run.json
      (the brief's value, or the value the brief's own measure.py pins). Copies each input to DEST under
      the name the brief gives it, and writes the run's commits, output and arms to $GITHUB_ENV.
  stage.py arm-done --run run.json --index K --state DIR
      Exits 0 once arm K has ended: the next arm's directory exists, or DIR/measure.exit does.
  stage.py client --out FILE
      Records this client's CPUs, memory, /dev/shm and CPU model.
Standard library only.
"""

import argparse
import hashlib
import json
import os
import shutil
import sys
import time
from pathlib import Path


def sha256(path):
    with open(path, "rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def check(args):
    run = json.loads(Path(args.run).read_text())
    dest = Path(args.dest)
    dest.mkdir(parents=True, exist_ok=True)
    wrong = []
    for item in run["inputs"]:
        source = Path(args.inputs) / item["file"]
        got = sha256(source)
        if got != item["sha256"]:
            wrong.append(f'{item["artifact"]}: got {got}, the brief states {item["sha256"]}')
        else:
            print(f'{item["artifact"]} -> {item["as"]}: sha256 {got} matches')
    if wrong:
        for line in wrong:
            print(f"::error::wrong input bytes, {line}", file=sys.stderr)
        sys.exit(1)
    for item in run["inputs"]:
        shutil.copyfile(Path(args.inputs) / item["file"], dest / item["as"])
        if sha256(dest / item["as"]) != item["sha256"]:
            sys.exit(f'::error::the staged copy of {item["artifact"]} differs from its source')
    with open(os.environ["GITHUB_ENV"], "a") as env:
        env.write(f'FML_LABEL={run["label"]}\nFML_HEAD={run["head"]}\nFML_SECOND_REF={run["second_ref"]}\n'
                  f'FML_OUT={run["out"]}\nFML_ARMS={" ".join(run["arms"])}\nFML_ARM_COUNT={len(run["arms"])}\n'
                  f'FML_SHM={run["client"]["shm"]}\nFML_DEADLINE={run["deadline_seconds"]}\n')
    print(f'brief {run["brief"]["artifact"]} (sha256 {run["brief"]["sha256"]}): {len(run["inputs"])} inputs staged in {dest}')


def arm_done(args):
    run = json.loads(Path(args.run).read_text())
    out, arms, k = Path(run["out"]), run["arms"], args.index
    ended = Path(args.state) / "measure.exit"
    while True:
        if k + 1 < len(arms) and (out / arms[k + 1]).exists():
            print(f"arm {arms[k]} ended: {arms[k + 1]} has started")
            return
        if ended.exists():
            print(f"arm {arms[k]}: the measurement has exited with {ended.read_text().strip()}")
            return
        time.sleep(15)


def client(args):
    facts = {"cpus": os.cpu_count(), "sched_getaffinity": len(os.sched_getaffinity(0))}
    for line in Path("/proc/meminfo").read_text().splitlines():
        if line.startswith("MemTotal:"):
            facts["mem_total_kib"] = int(line.split()[1])
    st = os.statvfs("/dev/shm")
    facts["dev_shm_bytes"] = st.f_blocks * st.f_frsize
    for line in Path("/proc/cpuinfo").read_text().splitlines():
        if line.startswith("model name"):
            facts["cpu_model"] = line.split(":", 1)[1].strip()
            break
    facts["boot_id"] = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    facts["runner_name"] = os.environ.get("RUNNER_NAME")
    facts["image"] = os.environ.get("ImageOS"), os.environ.get("ImageVersion")
    Path(args.out).write_text(json.dumps(facts, indent=2) + "\n")
    print(json.dumps(facts))


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    c = sub.add_parser("check")
    c.add_argument("--run", required=True)
    c.add_argument("--inputs", required=True)
    c.add_argument("--dest", required=True)
    a = sub.add_parser("arm-done")
    a.add_argument("--run", required=True)
    a.add_argument("--index", type=int, required=True)
    a.add_argument("--state", required=True)
    f = sub.add_parser("client")
    f.add_argument("--out", required=True)
    args = parser.parse_args()
    {"check": check, "arm-done": arm_done, "client": client}[args.command](args)


if __name__ == "__main__":
    main()
