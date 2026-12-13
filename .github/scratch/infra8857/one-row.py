import argparse
import json
import pathlib
import subprocess
import sys
import xml.etree.ElementTree as ET

parser = argparse.ArgumentParser()
parser.add_argument("--targets", required=True, type=pathlib.Path)
parser.add_argument("--out", required=True, type=pathlib.Path)
args = parser.parse_args()
args.out.mkdir(parents=True, exist_ok=True)
label = "//packages/claude-envoy:bun_test"
rows = json.loads(args.targets.read_text())["targets"]
if sum(row["label"] == label for row in rows) != 1:
    sys.exit("approved list must contain the inspected label exactly once")
command = ["bazel", "query", "--output=xml", label]
(args.out / "query-command.json").write_text(json.dumps(command) + "\n")
result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=600)
(args.out / "query.xml").write_bytes(result.stdout)
(args.out / "query.stderr").write_bytes(result.stderr)
if result.returncode:
    print(result.stderr.decode(errors="replace"), file=sys.stderr)
    sys.exit(2)
rule = next((node for node in ET.fromstring(result.stdout).findall("rule") if node.get("name") == label), None)
if rule is None:
    sys.exit("query did not return the inspected public label")
attributes = {node.get("name"): [child.get("value") for child in node] for node in rule.findall("list")}
required = {"LEGION_ID_" + name for name in ("DOCKER_SERVER", "CLAUDE_CODE", "CODEX", "ZSH", "TMUX", "COREUTILS", "USER")}
inherited = set(attributes.get("env_inherit", []))
report = {
    "label": label,
    "evidence": "static Bazel declaration inventory, not native case or input-key proof",
    "kind": rule.get("class"),
    "tags": attributes.get("tags", []),
    "env_inherit": sorted(inherited),
    "required_identities": sorted(required),
    "missing_identities": sorted(required - inherited),
}
(args.out / "one-row.json").write_text(json.dumps(report, indent=2) + "\n")
print(json.dumps(report, indent=2))
sys.exit(1 if report["missing_identities"] else 0)
