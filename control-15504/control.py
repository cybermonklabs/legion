"""The control run of google/gvisor#15504's Python readers (INFRA-8839), each run from its own
file as it stands there."""
import importlib.util
import os

repo = os.environ["CTL_REPO"]
parent = int(os.environ["CTL_PARENT"])


def load(path, name):
    spec = importlib.util.spec_from_file_location(name, os.path.join(repo, path))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def report(name, xs):
    print(f"CONTROL {name}: {len(xs)} listed, {len(set(xs))} distinct", flush=True)


pack = load("scripts/e2e/lib/pack-memory-peak.py", "pack_memory_peak")
report("e2e children (pack-memory-peak.py)", pack.children().get(parent, []))
stub = load("scripts/e2e/lib/pane-stub.py", "pane_stub")
report("e2e helpers_of_this_user (pane-stub.py)", [found[0] for found in stub.helpers_of_this_user(["ctl-op"])])
# as-role.py runs main() at its end, unguarded: its definitions alone are run here.
with open(os.path.join(repo, "scripts/e2e/lib/as-role.py")) as opened:
    source = opened.read().rsplit("\nmain()", 1)[0]
names = {"__name__": "as_role"}
exec(compile(source, "as-role.py", "exec"), names)
report("e2e pids_of (as-role.py)", names["pids_of"]("/proc"))
