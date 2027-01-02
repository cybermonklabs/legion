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

import collections
import http.server
import os
import tempfile
import threading

hits = collections.Counter()


class Origin(http.server.BaseHTTPRequestHandler):
    def answer(self, status, headers=(), body=b""):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        hits[self.path] += 1
        kind, _, rest = self.path.strip("/").partition("/")
        if kind == "ok" or (kind == "ratelimit" and hits[self.path] > 1):
            return self.answer(200, body=b"file\n")
        if kind == "ratelimit":
            return self.answer(403, headers=[("Retry-After", "1")])
        return self.answer(int(rest.split("/")[0]))

    def log_message(self, *args):
        pass


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Origin)
threading.Thread(target=server.serve_forever, daemon=True).start()
base = f"http://127.0.0.1:{server.server_port}"
scratch = pathlib.Path(tempfile.mkdtemp())
(scratch / "bin").mkdir()
(scratch / "bin/sleep").write_text('#!/bin/sh\nprintf "%s " "$1" >> "$SLEEPS"\n')
(scratch / "bin/sleep").chmod(0o755)
env = {k: v for k, v in os.environ.items() if k.lower() not in ("http_proxy", "https_proxy", "all_proxy", "no_proxy")}
env.update(PATH=f"{scratch / 'bin'}:{os.environ['PATH']}", SLEEPS=str(scratch / "sleeps"), A=str(scratch / "attempts"), OUT=str(scratch / "out"))
samples = {
    "apt-404": "<- http:400%20URI%20Failure%0aURI:%20http://x/InRelease%0aFailReason:%20HttpError404%0a",
    "apt-503": "<- http:400%20URI%20Failure%0aURI:%20http://x/InRelease%0aFailReason:%20HttpError503%0a",
    "apt-403-rate": "Answer for: http://x/InRelease\nHTTP/1.1 403 Forbidden\nRetry-After: 1\n<- http:400%20URI%20Failure%0aURI:%20http://x/InRelease%0aFailReason:%20HttpError403%0a",
    "apk-404": "ERROR: git-2.49.1-r0: HTTP 404: Not Found",
    "apk-410": "ERROR: git-2.49.1-r0: HTTP 410: Gone",
    "apk-503": "WARNING: fetching https://x/main/APKINDEX.tar.gz: HTTP 503: Service Unavailable",
    "bun-404": "error: GET https://registry.npmjs.org/x/-/x-1.0.0.tgz - 404",
    "bun-503": "error: GET https://registry.npmjs.org/x/-/x-1.0.0.tgz - 503",
    "go-404": "go: golang.org/x/tools/gopls@v0.1.0: reading https://proxy.golang.org/golang.org/x/tools/gopls/@v/v0.1.0.info: 404 Not Found",
    "go-503": "go: golang.org/x/tools/gopls@v0.1.0: reading https://proxy.golang.org/golang.org/x/tools/gopls/@v/v0.1.0.info: 503 Service Unavailable",
    "npm-404": "npm error code E404",
    "npm-503": "npm error code E503",
    "gcloud-404": 'DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 404 1234',
    "gcloud-503": 'DEBUG: https://dl.google.com:443 "GET /dl/cloudsdk/channels/rapid/components-2.json HTTP/1.1" 503 1234',
    "uv-404": "  cause: HTTP status client error (404 Not Found) for url (https://files.pythonhosted.org/x.whl)",
    "uv-503": "  cause: HTTP status server error (503 Service Unavailable) for url (https://files.pythonhosted.org/x.whl)",
    "git-404": "fatal: unable to access 'https://github.com/x/y.git/': The requested URL returned error: 404",
    "git-503": "fatal: unable to access 'https://github.com/x/y.git/': The requested URL returned error: 503",
    "webkit-404": "Error: Download failed: server returned code 404 body 'gone'. URL: https://playwright.download.prss.microsoft.com/x.zip",
    "webkit-503": "Error: Download failed: server returned code 503 body 'busy'. URL: https://playwright.download.prss.microsoft.com/x.zip",
    "corepack-404": "Error: Server answered with HTTP 404 when performing the request to https://registry.npmjs.org/pnpm; for troubleshooting help, see https://github.com/nodejs/corepack#troubleshooting",
    "corepack-503": "Error: Server answered with HTTP 503 when performing the request to https://registry.npmjs.org/pnpm; for troubleshooting help, see https://github.com/nodejs/corepack#troubleshooting",
}
for name, lines in samples.items():
    (scratch / name).write_text(lines + "\n")


def shell(prelude, command):
    for name in ("sleeps", "attempts"):
        (scratch / name).write_text("")
    done = subprocess.run(["sh", "-c", prelude + "\n" + command], env=env, capture_output=True, text=True, timeout=120)
    attempts = len((scratch / "attempts").read_text().splitlines())
    return done.returncode, attempts, (scratch / "sleeps").read_text().split(), done.stderr


tool_verbs = {
    "bun": re.compile(r"\bbun install --frozen-lockfile --ignore-scripts(?! --lockfile-only)"),
    "go": re.compile(r"\bgo (?:mod download|install)\b|\bgo-third-party-notices\.sh --install\b"),
    "npm": re.compile(r"\bnpm ci\b"),
    "gcloud": re.compile(r"/google-cloud-sdk/install\.sh\b"),
    "uv": re.compile(r"\buv (?:venv|pip install)\b"),
    "git": re.compile(r"\bgit fetch\b"),
    "webkit": re.compile(r"\bcli\.js install webkit\b"),
    "corepack": re.compile(r"(?<![\w-])(?:pnpm|yarn) --version\b"),
}
behaved = {}


def behave(number, text, body):
    definitions = [re.search(r"permanent='[^']*';", text), re.search(r"retry\(\) \{.*?done; \}", text, re.DOTALL),
                   re.search(r"fetch_url='[^']*'; export fetch_url;", text), re.search(r"sweep='[^']*';", text),
                   re.search(r'fetch\(\) \{ dest=\$1; name=\$2; shift 2; retry \d+ "\$name" sh -c "\$sweep" sh "\$dest" "\$name" "\$@"; \}', text)]
    prelude = "\n".join(m.group(0) for m in definitions if m)
    tools = tuple(sorted({name for name, pattern in tool_verbs.items() if pattern.search(body)}))
    kinds = (tools, bool(definitions[2]) and "sweep='" not in text, bool(re.search(r"\bapt-get\b", body)),
             bool(re.search(r"\bapk\s+add\b", body)), bool(definitions[3] and definitions[4]))
    if (prelude, kinds) in behaved:
        report(True, f"line {number}: its definitions behave as line {behaved[(prelude, kinds)]}'s, which ran")
        return
    behaved[(prelude, kinds)] = number
    tag = f"L{number}"
    status, attempts, sleeps, _ = shell(prelude, 'retry 60 probe sh -c \'echo x >> "$A"; echo boom >&2; exit 7\'')
    report(status == 7 and attempts == 5 and sleeps == ["10", "20", "40", "80"],
           f"line {number}: its retry() makes 5 attempts with waits 10 20 40 80 and returns the last status (got {status}, {attempts}, {sleeps})")
    def tried(command, sample):
        return shell(prelude, f'retry 60 probe sh -c \'echo x >> "$A"; cat "$1" >&2; exit 100\' sh {scratch / sample}' if command is None else command)
    if definitions[2] and "sweep='" not in text:
        for path, want_status, want_hits in ((f"/status/404/{tag}", 22, 1), (f"/status/503/{tag}", 22, 5), (f"/ratelimit/{tag}", 0, 2)):
            status, _, _, _ = shell(prelude, f'retry 60 probe sh -c "$fetch_url" sh 5 "$OUT" "{base}{path}"')
            report(status == want_status and hits[path] == want_hits,
                   f"line {number}: its retry() and fetch_url ask {path.split('/')[1]} {path.split('/')[2] if path.startswith('/status') else ''} {want_hits} time(s) (got {hits[path]}, exit {status})")
    if re.search(r"\bapt-get\b", body):
        for sample, want in (("apt-404", 1), ("apt-503", 5), ("apt-403-rate", 5)):
            status, attempts, _, _ = tried(None, sample)
            report(status == 100 and attempts == want, f"line {number}: its retry() gives apt's {sample[4:]} {want} attempt(s) (got {attempts})")
    for name in tools:
        for sample, want in ((f"{name}-404", 1), (f"{name}-503", 5)):
            status, attempts, _, _ = tried(None, sample)
            report(status == 100 and attempts == want, f"line {number}: its retry() gives {name}'s {sample.split('-')[1]} {want} attempt(s) (got {attempts})")
    if re.search(r"\bapk\s+add\b", body):
        for sample, want in (("apk-404", 1), ("apk-410", 1), ("apk-503", 5)):
            status, attempts, _, _ = tried(None, sample)
            report(status == 100 and attempts == want, f"line {number}: its retry() gives apk's {sample[4:]} {want} attempt(s) (got {attempts})")
    if definitions[3] and definitions[4]:
        cases = ((f"/status/503/{tag}s1", f"/ok/{tag}s1", 0, 1), (f"/status/404/{tag}s2", f"/status/410/{tag}s2", None, 1),
                 (f"/status/404/{tag}s3", f"/status/503/{tag}s3", None, 5))
        for first, second, want_status, want_hits in cases:
            status, _, _, _ = shell(prelude, f'fetch "$OUT" probe "{base}{first}" "{base}{second}"')
            ok = (status == 0) if want_status == 0 else (status != 0)
            report(ok and hits[first] == want_hits and hits[second] == want_hits,
                   f"line {number}: its sweep tries {first.split('/')[2]} then {second.split('/')[1:3]} {want_hits} time(s) each and {'succeeds' if want_status == 0 else 'fails'} (got {hits[first]}, {hits[second]}, exit {status})")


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
verb = re.compile(r'\bsh -c "\$fetch_url"|\bapt-get(?:\s+-o\s+\S+)*\s+(?:update|install|source)\b|\bapk\s+add\b|'
                  + "|".join(pattern.pattern for pattern in tool_verbs.values()))
wrapped = re.compile(r'\bretry (\d+) "" [^;&|()]*$')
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
        word = "fetch_url" if match.group(0).startswith("sh") else match.group(0).split()[0].lstrip("/")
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
            report("-o Debug::Acquire::http=1 -o Debug::Acquire::https=1" in segment, f"line {number}: apt-get prints each answer's headers")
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
    for bound in re.findall(r"\bretry (\d+) ", body):
        report(int(bound) >= 60, f"line {number}: each retry bound is at least 60 s ({bound})")
    if "retry() {" in body:
        behave(number, text, body)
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
