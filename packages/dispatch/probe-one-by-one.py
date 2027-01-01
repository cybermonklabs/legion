import os, re, signal, subprocess, sys, time
from concurrent.futures import ThreadPoolExecutor
path = sys.argv[1]
limit = int(sys.argv[2]) * 1024 * 1024
secs = int(sys.argv[3])
src = open(path).read()
names = []
for m in re.finditer(r'(?m)^\s*(?:test|it)(?:\.each\([^)]*\))?\(\s*(?:"((?:[^"\\]|\\.)*)"|`((?:[^`\\]|\\.)*)`)', src):
    names.append((src[: m.start()].count("\n") + 1, m.group(1) if m.group(1) is not None else m.group(2)))
print(f"CASES {len(names)}", flush=True)
def rss_of_group(pgid):
    total = 0
    for pid in os.listdir("/proc"):
        if not pid.isdigit():
            continue
        try:
            if os.getpgid(int(pid)) != pgid:
                continue
            with open(f"/proc/{pid}/statm") as f:
                total += int(f.read().split()[1]) * 4096
        except Exception:
            pass
    return total
def run(item):
    line, name = item
    pat = re.escape(name.replace("\\\"", "\"")).replace("/", "\\/")
    if "${" in name:
        pat = ".*".join(re.escape(part) for part in re.split(r"\$\{[^}]*\}", name))
    start = time.time()
    proc = subprocess.Popen(["bun", "run", "test:web", path, "-t", pat], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, start_new_session=True)
    peak, why = 0, None
    while proc.poll() is None:
        time.sleep(0.5)
        r = rss_of_group(proc.pid)
        peak = max(peak, r)
        if r > limit:
            why = "MEMORY"
        elif time.time() - start > secs:
            why = "TIME"
        if why:
            os.killpg(proc.pid, signal.SIGKILL)
            break
    out = proc.stdout.read().decode(errors="replace")
    proc.wait()
    passed = len(re.findall(r"(?m)^\(pass\)", out))
    failed = len(re.findall(r"(?m)^\(fail\)", out))
    state = why or ("PASS" if proc.returncode == 0 and passed > 0 else f"RC{proc.returncode}")
    tail = "" if state == "PASS" else " | " + " / ".join(l.strip()[:160] for l in out.splitlines() if re.search(r"error|Error|\(fail\)|matched|Ran", l))[:600]
    print(f"{state} line={line} pass={passed} fail={failed} peakMB={peak // 1048576} secs={time.time() - start:.0f} :: {name[:110]}{tail}", flush=True)
with ThreadPoolExecutor(int(sys.argv[4])) as pool:
    list(pool.map(run, names))
print("DONE", flush=True)
