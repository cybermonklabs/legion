"""Where one bounded call's wall time goes: a scratch copy of a tree's docker-call.py with
CLOCK_MONOTONIC stamps at each phase, run n times from bash like docker_call runs it.
usage: python3 -I runner-phases.py <n> <tree>
Stamps: bash-before-start, py-main (imports done), popen-returned, threads-started, child-exit-seen,
finish (before os._exit), bash-wait-returned. Prints the mean of each gap.
"""
import os
import re
import statistics
import subprocess
import sys
import tempfile

n, tree = int(sys.argv[1]), sys.argv[2]
scratch = tempfile.mkdtemp(dir=os.environ.get("TMPDIR"))
src = open(os.path.join(tree, "scripts/e2e/lib/docker-call.py")).read()
stamp = 'os.write(2, ("STAMP %s %.6f\\n" % ({!r}, time.clock_gettime(time.CLOCK_MONOTONIC))).encode())'


def insert(text, anchor, name, after=True, indent=None):
    assert text.count(anchor) == 1, anchor
    line = (indent if indent is not None else re.match(r" *", anchor).group(0)) + stamp.format(name) + "\n"
    return text.replace(anchor, anchor + line if after else line + anchor)


src = insert(src, "    standard_descriptors()\n", "py-main")
src = insert(src, "    copies = [\n", "popen-returned", after=False)
src = insert(src, "    for copier in copies:\n        copier.start()\n", "threads-started")
src = insert(src, "            status = child.wait()\n", "child-exit-seen", after=False, indent="            ")
src = insert(src, "        os._exit(status)\n", "finish", after=False)
runner = os.path.join(scratch, "docker-call.py")
open(runner, "w").write(src)
stand = os.path.join(scratch, "bin")
os.mkdir(stand)
open(os.path.join(stand, "docker"), "w").write("#!/usr/bin/env bash\nexit 0\n")
os.chmod(os.path.join(stand, "docker"), 0o755)
script = f'''
for ((i = 0; i < {n}; i++)); do
  c=$(mktemp -d "$TMPDIR/p.XXXXXXXX")
  t0=$EPOCHREALTIME
  python3 -S "{runner}" 30 "$c" notice docker version >/dev/null &
  wait $!
  t1=$EPOCHREALTIME
  printf 'BASH %s %s\\n' "$t0" "$t1" >&2
  rm -rf -- "$c"
done
'''
env = dict(os.environ, PATH=stand + ":" + os.environ["PATH"], LEGION_E2E_DOCKER_GUARD="/nonexistent")
env.pop("PYTHONPATH", None)
out = subprocess.run(["bash", "-c", script], env=env, capture_output=True, text=True).stderr
# EPOCHREALTIME is wall clock and the stamps are monotonic: use the per-run total from bash, and
# the gaps between python stamps.
runs, current = [], {}
for line in out.splitlines():
    if line.startswith("STAMP "):
        _, name, value = line.split()
        current[name] = float(value)
    elif line.startswith("BASH "):
        _, t0, t1 = line.split()
        current["total"] = float(t1) - float(t0)
        runs.append(current)
        current = {}
order = ["py-main", "popen-returned", "threads-started", "child-exit-seen", "finish"]
gaps = {f"{a} -> {b}": [r[b] - r[a] for r in runs if a in r and b in r] for a, b in zip(order, order[1:])}
total = [r["total"] for r in runs]
inside = [r["finish"] - r["py-main"] for r in runs if "finish" in r]
print(f"n={len(runs)} mean total (bash start to wait return) {statistics.mean(total) * 1000:.1f} ms; "
      f"inside python main to finish {statistics.mean(inside) * 1000:.1f} ms; "
      f"so start + exit outside main {statistics.mean(total) * 1000 - statistics.mean(inside) * 1000:.1f} ms")
for k, v in gaps.items():
    print(f"  {k:36s} mean {statistics.mean(v) * 1000:7.1f} ms  median {statistics.median(v) * 1000:7.1f} ms")
print("load", open("/proc/loadavg").read().split()[0])
