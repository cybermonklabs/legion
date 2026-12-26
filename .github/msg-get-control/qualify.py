import json
from pathlib import Path
import re
import sys


root = Path(sys.argv[1])
subject = "$JS.API.STREAM.MSG.GET.KV_envoy_fanout"
reasons = []
phases = {}

for name, expected in (("baseline", 0), ("mutant", 1), ("restored", 0)):
    directory = root / name
    log = (directory / "test.log").read_text(errors="replace") if (directory / "test.log").exists() else ""
    code_file = directory / "phase-exit"
    code = int(code_file.read_text()) if code_file.exists() else None
    captures = []
    records = sorted(directory.glob("program-*.json"))
    for metadata in records:
        if metadata.name.endswith(".capture.json"):
            continue
        stem = metadata.with_suffix("")
        completed = Path(str(stem) + ".capture.json")
        output = Path(str(stem) + ".log")
        identity = json.loads(metadata.read_text())
        completion = json.loads(completed.read_text()) if completed.exists() else {}
        size = output.stat().st_size if output.exists() else None
        complete = completion.get("eof") is True and completion.get("exit_status") == 0 and completion.get("bytes") == size
        captures.append({"metadata": str(metadata.relative_to(root)), "pid": identity["pid"], "complete": complete, "bytes": size})
    backend = re.search(r"^CONTROL_CONTAINER_STARTS [1-9][0-9]*$", log, re.M) is not None
    selected = re.findall(r"^=== RUN   (\S+)\s*$", log, re.M) == ["TestFirstDeployRow06BothLate"]
    forbidden = re.search(r"--- SKIP:|no tests to run|panic:|test timed out|ran past its deadline", log) is not None
    verdict = "FAIL" if name == "mutant" else "PASS"
    result = re.search(r"^--- " + verdict + r": TestFirstDeployRow06BothLate \(", log, re.M) is not None
    phases[name] = {"expected_exit": expected, "actual_exit": code, "docker_containers_started": backend,
                    "only_row06_selected": selected, "expected_test_result": result, "forbidden_failure": forbidden,
                    "captures": captures}
    if code != expected or not backend or not selected or not result or forbidden:
        reasons.append(name + ": phase result, selection, backend, or deadline did not qualify")
    if not captures or not all(capture["complete"] for capture in captures):
        reasons.append(name + ": program capture is absent or incomplete")

attribution = []
for capture in phases["mutant"]["captures"]:
    metadata = root / capture["metadata"]
    program_log = metadata.with_suffix(".log")
    lines = program_log.read_text(errors="replace").splitlines() if program_log.exists() else []
    for number, line in enumerate(lines, 1):
        try:
            entry = json.loads(line)
        except json.JSONDecodeError:
            continue
        reason = entry.get("reason", "")
        if (entry.get("fact") == "fanout_ownership" and
                entry.get("msg") == "catch-up waits at its start: fan-out does not own its partitions" and
                "$KV.envoy_fanout.readiness" in reason and
                "Permissions Violation for Publish to \"" + subject + "\"" in reason):
            attribution.append({"log": str(program_log.relative_to(root)), "line": number, "reason": reason})

mutant_log = (root / "mutant" / "test.log").read_text(errors="replace") if (root / "mutant" / "test.log").exists() else ""
failed_stage = [line for line in mutant_log.splitlines()
                if re.search(r"_test\.go:[0-9]+:", line)]
endpoint_failure = any(
    re.search(r"first_deploy_live_test\.go:[0-9]+: .*gave up waiting for member .* to hold interest in envoy\.catchup\.v1\.\S+ in account ", line)
    for line in failed_stage
)
if not attribution:
    reasons.append("mutant: no existing fan-out wait log names the readiness key and literal MSG.GET permission refusal")
if not endpoint_failure:
    reasons.append("mutant: no unchanged Row06 failure reports endpoint interest waiting")
summary = {"qualified": not reasons, "reasons": reasons, "phases": phases,
           "literal_refusal_attribution": attribution, "failed_stage": failed_stage,
           "real_program_exit_status": "unknown unless unchanged cmdtest printed it in test.log",
           "coverage": "TestFirstDeployRow06BothLate only"}
(root / "qualification.json").write_text(json.dumps(summary, indent=2) + "\n")
for reason in reasons:
    print("CONTROL_NOT_PROOF " + reason)
print("CONTROL_QUALIFIED" if not reasons else "CONTROL_NOT_QUALIFIED")
sys.exit(bool(reasons))
