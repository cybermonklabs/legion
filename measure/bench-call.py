"""Per-call cost of a bounded Docker call, in CPU (user+sys of all reaped descendants) and wall.
usage: python3 -I bench-call.py <n> <tree>...  Runs, interleaved per tree: n plain stand-in calls;
n docker_call calls with the render test's libpq adapter on PYTHONPATH; n without it.
"""
import os
import resource
import subprocess
import sys
import tempfile
import time

n = int(sys.argv[1])
trees = sys.argv[2:]
scratch = tempfile.mkdtemp(dir=os.environ.get("TMPDIR"))
stand = os.path.join(scratch, "bin")
os.mkdir(stand)
with open(os.path.join(stand, "docker"), "w") as f:
    f.write("#!/usr/bin/env bash\nexit 0\n")
os.chmod(os.path.join(stand, "docker"), 0o755)
adapter = os.path.join(scratch, "adapter")
os.mkdir(adapter)
with open(os.path.join(adapter, "sitecustomize.py"), "w") as f:
    f.write("import ctypes.util, os\n_f = ctypes.util.find_library\n")


def cpu():
    u = resource.getrusage(resource.RUSAGE_CHILDREN)
    return u.ru_utime + u.ru_stime


def measure(script, env):
    c, w = cpu(), time.monotonic()
    subprocess.run(["bash", "-c", script], env=env, check=True)
    return (cpu() - c) * 1000 / n, (time.monotonic() - w) * 1000 / n


base = dict(os.environ, PATH=stand + ":" + os.environ["PATH"])
base.pop("PYTHONPATH", None)
for tree in trees:
    lib = os.path.join(tree, "scripts/e2e/lib/docker-call.sh")
    plain = measure(f'for ((i = 0; i < {n}; i++)); do "{stand}/docker" version >/dev/null; done', base)
    call = f'source "{lib}" || exit 2; for ((i = 0; i < {n}; i++)); do docker_call 30 notice docker version >/dev/null; done'
    with_adapter = measure(call, dict(base, PYTHONPATH=adapter))
    without = measure(call, base)
    print(f"{os.path.basename(tree)} n={n} per call (cpu ms, wall ms): plain client {plain[0]:.1f}, {plain[1]:.1f}; "
          f"docker_call with adapter {with_adapter[0]:.1f}, {with_adapter[1]:.1f}; without {without[0]:.1f}, {without[1]:.1f}; "
          f"load {open('/proc/loadavg').read().split()[0]}", flush=True)
