#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

results=$(python3 - "$repository" <<'PY'
import pathlib
import re
import subprocess
import sys

root = pathlib.Path(sys.argv[1])
dockerfile = (root / "packages/daemon/docker/worker.Dockerfile").read_text()
helper = (root / ".github/scripts/ci-retry.sh").read_text().split("\n")
codex = (root / "packages/daemon/docker/install-codex.sh").read_text()


def report(ok, desc):
    print(("true" if ok else "false") + "\t" + desc)


report(helper[0] == "#!/bin/sh" and helper[1].startswith("  retry() {") and helper[7].startswith("  fetch_url='")
       and helper[8:] == [""], "ci-retry.sh holds its shebang, the six lines of retry() and the line of fetch_url alone")
function, wrapper = helper[1:7], helper[7]

lines = dockerfile.split("\n")
starts = [i for i, line in enumerate(lines) if line.startswith("  retry() {")]
report(len(starts) >= 14, f"worker.Dockerfile carries retry() in each download RUN ({len(starts)} copies)")
different = [i + 1 for i in starts if lines[i:i + 6] != function]
report(not different, "each copy of retry() in worker.Dockerfile is ci-retry.sh's, byte for byte" +
       (f" (line {', '.join(map(str, different))} differs)" if different else ""))
wrappers = [i for i, line in enumerate(lines) if line.startswith("  fetch_url=")]
different = [i + 1 for i in wrappers if lines[i] != wrapper]
report(wrappers and not different, f"each copy of fetch_url in worker.Dockerfile is ci-retry.sh's, byte for byte ({len(wrappers)} copies)" +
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

wrapper_text = wrapper[:-1]
verb = re.compile(r'\bsh -c "\$fetch_url"|\bapt-get(?:\s+-o\s+\S+)*\s+(?:update|install|source)\b|\bapk\s+add\b')
wrapped = re.compile(r'\bretry (\d+) "" $')
sites = 0
for number, text in runs:
    body = text.replace(wrapper_text, "fetch_url=''; export fetch_url; ")
    body = re.sub(r"sweep='[^']*'", "sweep=''", body)
    body = re.sub(r"retry\(\) \{.*?done; \};", "retry() { };", body, flags=re.DOTALL)
    report(not re.search(r"\bcurl\s+-(?!-version\b)", body), f"line {number}: no curl runs outside fetch_url")
    found = list(verb.finditer(body))
    if not found and "sweep='" not in text:
        continue
    report("retry() {" in body, f"line {number}: the RUN that downloads defines retry()")
    report(0 <= body.find("permanent=") < body.find("retry() {"), f"line {number}: the RUN sets permanent before retry()")
    report(not re.search(r'\bretry \d+ "" ', body), f"line {number}: each retry names what it downloads")
    body = re.sub(r'\bretry (\d+) "[^"]*" ', r'retry \1 "" ', body)
    found = list(verb.finditer(body))
    for match in found:
        sites += 1
        word = "fetch_url" if match.group(0).startswith("sh") else match.group(0).split()[0]
        before = wrapped.search(body[:match.start()])
        report(before is not None, f"line {number}: {word} runs through retry <bound> \"<what>\"")
        segment = re.split(r";|&&|\|\|", body[match.start():], maxsplit=1)[0]
        if word == "fetch_url":
            report("fetch_url=''; export fetch_url;" in body[:match.start()], f"line {number}: the RUN defines fetch_url before it runs")
            limit = re.match(r'sh -c "\$fetch_url" sh (\d+) ', segment)
            report(limit is not None and before is not None and int(before.group(1)) > int(limit.group(1)),
                   f"line {number}: the fetch's --max-time is under its bound")
        elif word == "apt-get":
            report("-o Debug::pkgAcquire::Worker=1" in segment, f"line {number}: apt-get prints each failed URI")
            if re.match(r"apt-get(\s+-o\s+\S+)*\s+update", segment):
                report("-o APT::Update::Error-Mode=any" in segment, f"line {number}: apt-get update fails on any failed index")
    report(not re.search(r'\bretry \d+ "" retry\b', body), f"line {number}: no retry wraps another retry")
    for sweep in re.findall(r"sweep='([^']*)'", text):
        bounds = re.search(r'timeout (\d+) sh -c "\$fetch_url" sh (\d+) ', sweep)
        report(bounds is not None and int(bounds.group(1)) > int(bounds.group(2)),
               f"line {number}: the sweep fetches each address through fetch_url, bounded beyond its --max-time")
        report(not re.search(r"\bcurl\s+-", sweep), f"line {number}: the sweep runs no curl of its own")
    if "sweep='" in text:
        report(re.search(r'fetch\(\) \{ dest=\$1; name=\$2; shift 2; retry \d+ "\$name" sh -c "\$sweep" sh "\$dest" "\$name" "\$@"; \}', text) is not None,
               f"line {number}: each sweep runs through retry")
        report(text.count('sh -c "$sweep"') == 1 and 'fetch "' in text, f"line {number}: the sweep runs only through fetch()")
    permanent = re.search(r"permanent='([^']*)'", text)
    if permanent:
        def matches(line):
            return subprocess.run(["grep", "-Eiq", "-e", permanent.group(1)], input=line + "\n", text=True).returncode == 0
        samples = []
        if 'sh -c "$fetch_url"' in body and "sweep='" not in text:
            samples += [("curl: (22) The requested URL returned error: 404", True), ("curl: (22) The requested URL returned error: 503", False),
                        ("fetch_url: https://x answered HTTP 403, a rate limit (Retry-After: 1)", False)]
        if re.search(r"\bapt-get\b", body):
            samples += [("<- http:400%20URI%20Failure%0aURI:%20http://x/InRelease%0aFailReason:%20HttpError404%0a", True),
                        ("<- http:400%20URI%20Failure%0aURI:%20http://x/InRelease%0aFailReason:%20HttpError503%0a", False)]
        if re.search(r"\bapk\s+add\b", body):
            samples += [("ERROR: git-2.49.1-r0: HTTP 404: Not Found", True), ("ERROR: git-2.49.1-r0: HTTP 503: Service Unavailable", False)]
        if "sweep='" in text:
            samples += [("tar: x: every address gave an answer no retry changes", True), ("tar: x did not download from https://x (exit 22)", False)]
        for line, final in samples:
            report(matches(line) == final, f"line {number}: its permanent pattern reads {line[:40]!r} as " +
                   ("an answer no retry changes" if final else "a fault to retry"))
report(sites >= 30, f"worker.Dockerfile's download sites were found ({sites})")

report('. "$(dirname -- "$0")/../../../.github/scripts/ci-retry.sh"' in codex, "install-codex.sh sources ci-retry.sh")
call = re.search(r'^retry (\d+) "[^"]+" sh -c "\$fetch_url" sh (\d+) ', codex, re.MULTILINE)
report(call is not None and int(call.group(1)) > int(call.group(2)), "install-codex.sh's download runs through retry and fetch_url under its bound")
report(not re.search(r"\bcurl\s+-", codex), "install-codex.sh runs no curl of its own")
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
