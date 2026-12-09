"""Capture the built CLI's held hand-off without replacing any protocol field."""
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile

binary, counts, server, *flags = sys.argv[1:]
assert flags in ([], ["--check"]), flags
directory = Path(tempfile.mkdtemp(prefix="template-capture-", dir=os.environ["TMPDIR"]))
print(f"CAPTURE raw directory {directory}", flush=True)
for case in ("made", "found"):
    handoff = directory / "template.json"
    command = [binary, "--counts", counts, "--template-on", server, "--shape", "ci", "--template-out", str(handoff), "--hold"]
    child = subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    output = []
    ready = None
    for line in child.stdout:
        output.append(line)
        if re.fullmatch(r"dispatch-seed: holding shape template \S+ until stdin closes\n", line):
            ready = line
            break
    if ready is None:
        raise RuntimeError(f"{case}: holder exited before readiness: {''.join(output)}")
    original = handoff.read_text()
    value = json.loads(original)
    assert value["holder_pid"] == child.pid, (value, child.pid)
    assert type(value["slot_holder_pid"]) is int and value["slot_holder_pid"] > 0, value
    assert value["found"] == (case == "found"), value
    child.stdin.close()
    output.extend(child.stdout.readlines())
    code = child.wait()
    raw = "".join(output)
    (directory / f"{case}.raw.stdout").write_text(raw)
    (directory / f"{case}.raw.json").write_text(original)
    print(f"CAPTURE RAW {case}.stdout BEGIN\n{raw}CAPTURE RAW {case}.stdout END", flush=True)
    print(f"CAPTURE RAW {case}.json BEGIN\n{original}CAPTURE RAW {case}.json END", flush=True)
    assert code == 0, (case, code, raw)
    def normalize(text):
        text = re.sub(r"dispatch_shape_ci_[0-9a-f]{16}", "dispatch_shape_ci_0123456789abcdef", text)
        return re.sub(r"dispatch_shared_v1_[0-9a-f]{16}_[0-9a-f]{12}", "dispatch_shared_v1_0123456789abcdef_0123456789ab", text)
    value["template"] = normalize(value["template"])
    value["migrated_template"] = normalize(value["migrated_template"])
    # Keep whether the seed itself or a distinct outer process owns the budget slot.
    value["slot_holder_pid"] = 12345 if value["slot_holder_pid"] == value["holder_pid"] else 23456
    value["holder_pid"] = 12345
    reduced = json.dumps(value, indent=2) + "\n"
    ready = normalize(ready)
    (directory / f"{case}.json").write_text(reduced)
    (directory / f"{case}.stdout").write_text(ready)
    print(f"CAPTURE FIXTURE {case}.json BEGIN\n{reduced}CAPTURE FIXTURE {case}.json END", flush=True)
    print(f"CAPTURE FIXTURE {case}.stdout BEGIN\n{ready}CAPTURE FIXTURE {case}.stdout END", flush=True)
    if flags:
        for suffix, expected in (("json", reduced), ("stdout", ready)):
            stored = Path(__file__).with_name(f"{case}.{suffix}").read_text()
            assert stored == expected, (case, suffix, stored, expected)
