"""CPU (user+sys of reaped descendants) and wall per run of each part of one bounded Docker call.
usage: python3 -I bench-parts.py <n> <tree>
"""
import os
import resource
import subprocess
import sys
import tempfile
import time

n, tree = int(sys.argv[1]), sys.argv[2]
scratch = tempfile.mkdtemp(dir=os.environ.get("TMPDIR"))
stand = os.path.join(scratch, "bin")
os.mkdir(stand)
with open(os.path.join(stand, "docker"), "w") as f:
    f.write("#!/usr/bin/env bash\nexit 0\n")
os.chmod(os.path.join(stand, "docker"), 0o755)
record = os.path.join(scratch, "result")
with open(record, "w") as f:
    f.write("v1 legion-call.abcdefgh exit complete 0 yes\n")
runner = os.path.join(tree, "scripts/e2e/lib/docker-call.py")
imports = "import errno, fcntl, math, os, queue, signal, subprocess, sys, threading, time"
env = dict(os.environ, PATH=stand + ":" + os.environ["PATH"], LEGION_E2E_DOCKER_GUARD="/nonexistent")
env.pop("PYTHONPATH", None)
parts = {
    "bash loop overhead (true)": "true",
    "plain stand-in client": f'"{stand}/docker" version >/dev/null',
    "python3 -S -c pass": "python3 -S -c pass",
    "python3 -S runner imports": f"python3 -S -c '{imports}'",
    "python3 -S runner + client": f'python3 -S "{runner}" 30 - notice docker version >/dev/null',
    "mktemp -d then rm -d": 'c=$(mktemp -d "$TMPDIR/b.XXXXXXXX") && rm -f -d -- "$c"',
    "3 x $(trap -p SIG)": "a=$(trap -p HUP); b=$(trap -p INT); c=$(trap -p TERM)",
    "read_wire (subshell + tr)": f"w=$({{ LC_ALL=C tr -c 'a-zA-Z0-9.,:/_+ \\n-' '!' && printf '.'; }} <\"{record}\")",
}


def cpu():
    u = resource.getrusage(resource.RUSAGE_CHILDREN)
    return u.ru_utime + u.ru_stime


for rnd in range(2):
    for name, body in parts.items():
        c, w = cpu(), time.monotonic()
        subprocess.run(["bash", "-c", f"for ((i = 0; i < {n}; i++)); do {body}; done"], env=env, check=True)
        print(f"round {rnd} {name:30s} cpu {(cpu() - c) * 1000 / n:7.1f} ms wall {(time.monotonic() - w) * 1000 / n:7.1f} ms", flush=True)
print("load", open("/proc/loadavg").read().split()[0])
