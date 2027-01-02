#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

results=$(python3 - "$repository" <<'PY'
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
dockerfile = (root / "packages/daemon/docker/worker.Dockerfile").read_text()
helper = (root / ".github/scripts/ci-retry.sh").read_text().split("\n")
codex = (root / "packages/daemon/docker/install-codex.sh").read_text()


def report(ok, desc):
    print(("true" if ok else "false") + "\t" + desc)


report(helper[0] == "#!/bin/sh" and helper[1].startswith("  retry() {") and helper[7:] == [""],
       "ci-retry.sh holds its shebang and the six lines of retry() alone")
function = helper[1:7]

lines = dockerfile.split("\n")
starts = [i for i, line in enumerate(lines) if line.startswith("  retry() {")]
copies = [lines[i:i + 6] for i in starts]
report(len(copies) >= 14, f"worker.Dockerfile carries retry() in each download RUN ({len(copies)} copies)")
different = [i + 1 for i, copy in zip(starts, copies) if copy != function]
report(not different, "each copy of retry() in worker.Dockerfile is ci-retry.sh's, byte for byte" +
       (f" (line {', '.join(map(str, different))} differs)" if different else ""))

runs = []
i = 0
while i < len(lines):
    line = lines[i]
    start = i
    if not line.startswith("RUN "):
        i += 1
        continue
    text = line
    while text.endswith("\\") and i + 1 < len(lines):
        i += 1
        if re.match(r"\s*#", lines[i]):
            continue
        text = text[:-1] + lines[i]
    heredoc = re.search(r"<<-?'?(\w+)'?\s*$", text)
    if heredoc:
        while i + 1 < len(lines) and lines[i + 1] != heredoc.group(1):
            i += 1
            text += "\n" + lines[i]
        i += 1
    runs.append((start + 1, text))
    i += 1

verb = re.compile(r"\bcurl\s+-(?!-version\b)|\bapt-get(?:\s+-o\s+\S+)*\s+(?:update|install|source)\b|\bapk\s+add\b")
wrapped = re.compile(r'\bretry (\d+) "" $')
sites = 0
for number, text in runs:
    body = re.sub(r"sweep='[^']*'", "sweep=''", text)
    body = re.sub(r"retry\(\) \{.*?done; \};", "retry() { };", body, flags=re.DOTALL)
    report(not re.search(r'\bretry \d+ "" ', body), f"line {number}: each retry names what it downloads")
    body = re.sub(r'\bretry (\d+) "[^"]*" ', r'retry \1 "" ', body)
    found = list(verb.finditer(body))
    if not found:
        continue
    report("retry() {" in body, f"line {number}: the RUN that downloads defines retry()")
    report(0 <= body.find("permanent=") < body.find("retry() {"), f"line {number}: the RUN sets permanent before retry()")
    for match in found:
        sites += 1
        word = match.group(0).split()[0]
        before = wrapped.search(body[:match.start()])
        report(before is not None, f"line {number}: {word} runs through retry <bound> \"<what>\"")
        if word == "curl":
            segment = re.split(r";|&&|\|\|", body[match.start():], maxsplit=1)[0]
            limit = re.search(r"--max-time (\d+)", segment)
            report(limit is not None and before is not None and int(before.group(1)) > int(limit.group(1)),
                   f"line {number}: the retried curl's --max-time is under its bound")
            report("--retry" not in segment, f"line {number}: the retried curl makes no retries of its own")
    report(not re.search(r'\bretry \d+ "[^"]*" retry\b', body), f"line {number}: no retry wraps another retry")
    for sweep in re.findall(r"sweep='([^']*)'", text):
        bounds = re.search(r"timeout (\d+) curl [^;]*--max-time (\d+)", sweep)
        report(bounds is not None and int(bounds.group(1)) > int(bounds.group(2)),
               f"line {number}: the sweep bounds each curl beyond its --max-time")
report(sites >= 30, f"worker.Dockerfile's download sites were found ({sites})")

report('. "$(dirname -- "$0")/../../../.github/scripts/ci-retry.sh"' in codex, "install-codex.sh sources ci-retry.sh")
call = re.search(r'^retry (\d+) "[^"]+" curl [^\n]*--max-time (\d+)', codex, re.MULTILINE)
report(call is not None and int(call.group(1)) > int(call.group(2)), "install-codex.sh's curl runs through retry under its bound")
report(len(re.findall(r"\bcurl\s+-", codex)) == 1, "install-codex.sh has no other curl")
codex_run = next((text for _, text in runs if "install-codex.sh" in text), "")
report("source=packages/daemon/docker/install-codex.sh,target=/tmp/codex/packages/daemon/docker/install-codex.sh" in codex_run
       and "source=.github/scripts/ci-retry.sh,target=/tmp/codex/.github/scripts/ci-retry.sh" in codex_run,
       "the Codex RUN mounts install-codex.sh and ci-retry.sh where the script finds the helper")
PY
)
status=$?
check "the checks ran" "$(is "$status" 0)"
while IFS=$'\t' read -r ok desc; do
  [ -n "$ok" ] && check "$desc" "$ok"
done <<<"$results"

summary "worker.Dockerfile retry"
