#!/usr/bin/env bash
# The runner-tools key of .github/actions/setup-bazel's first step, which .bazelrc's
# `test:ci --test_env=LEGION_RUNNER_TOOLS` puts in every test's key. The harness runs that step
# whole, as the runner's bash runs it, with ci-tools.sh, a fixture manifest and a loopback
# release origin, and reads the key the step writes to GITHUB_ENV: a sha256 of the platform line
# and every probe's output together, the same on an unchanged runner, and another for a changed
# probe or another platform. The payloads are shell fixtures that no case runs.
#
# SETUP_BAZEL_ACTION names another action.yml to run in place of this tree's, for a control.
# Run from anywhere: bash .github/scripts/setup-bazel-runner-tools.test.sh
# CI runs it as //.github/scripts:setup_bazel_runner_tools_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd -- "$script_dir/../.." && pwd)
action=${SETUP_BAZEL_ACTION:-$repository/.github/actions/setup-bazel/action.yml}
work=$(mktemp -d)
server=''
cleanup() {
  if [ -n "$server" ]; then
    kill "$server" 2>/dev/null || true
    wait "$server" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

checkout="$work/checkout"
mkdir -p "$checkout/.github/scripts" "$checkout/.github/actions/setup-bazel" "$work/bin" \
  "$work/probe" "$work/payloads" "$work/tmp"
cp -- "$script_dir/ci-tools.sh" "$checkout/.github/scripts/ci-tools.sh"
# The step sources the action's bootstrap.sh, the one install it shares with bazel/prepush.sh.
cp -- "$repository/.github/actions/setup-bazel/bootstrap.sh" "$checkout/.github/actions/setup-bazel/bootstrap.sh"
printf '9.9.9\n' > "$checkout/.bazelversion"
rows=(bazelisk bazel bazelisk-aarch64 bazel-aarch64)
for row in "${rows[@]}"; do
  printf '#!/usr/bin/env bash\necho "%s ran" >&2\nexit 1\n' "$row" > "$work/payloads/$row"
done

# A fixture manifest beside the copied ci-tools.sh, whose default it is, with the rows the step
# reads on Linux, each served by its github-release primary from the origin below.
python3 -B - "$checkout/.github/ci-tools.yaml" "$work/payloads" "${rows[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

import yaml

manifest, payloads = Path(sys.argv[1]), Path(sys.argv[2])
versions = {"bazelisk": "1.0.0", "bazel": "9.9.9"}
tools = []
for row in sys.argv[3:]:
    version = versions[row.removesuffix("-aarch64")]
    url = f"https://github.com/example/{row}/releases/download/v{version}/{row}"
    tools.append(dict(
        name=row, version=version,
        digest=hashlib.sha256((payloads / row).read_bytes()).hexdigest(),
        digest_of="the fixture executable", primary_source="github-release", primary=url,
        primary_digest="", primary_digest_of="", primary_member="",
        second_source="ghcr-mirror", max_time=2, mirror_from=url, mirror_member="",
    ))
manifest.write_text(yaml.safe_dump(dict(registry="ghcr.io/example/fixture/ci", tools=tools)))
PY

cat > "$work/origin.py" <<'PY'
import http.server
import sys
from pathlib import Path

payloads, portfile = map(Path, sys.argv[1:])
rows = {p.name: p.read_bytes() for p in payloads.iterdir()}


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = rows.get(self.path.rsplit("/", 1)[-1]) if self.path.startswith("/github/") else None
        if body is None:
            self.send_error(404)
            return
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


with http.server.HTTPServer(("127.0.0.1", 0), Handler) as server:
    portfile.write_text(str(server.server_address[1]))
    server.serve_forever()
PY
python3 -B "$work/origin.py" "$work/payloads" "$work/port" > "$work/origin.log" 2>&1 &
server=$!
for ((attempt = 0; attempt < 200; attempt++)); do
  [ ! -s "$work/port" ] || break
  sleep 0.025
done
if [ ! -s "$work/port" ]; then
  cat -- "$work/origin.log" >&2
  echo 'FAIL: fixture origin did not publish its port' >&2
  exit 1
fi
base="http://127.0.0.1:$(cat "$work/port")"

# The platform a case runs as, <system>/<machine>, without any binary of that platform.
cat > "$work/bin/uname" <<'SH'
#!/usr/bin/env bash
case "$1" in
  -s) printf '%s\n' "${FIXTURE_PLATFORM%%/*}" ;;
  -m) printf '%s\n' "${FIXTURE_PLATFORM#*/}" ;;
  *) exit 1 ;;
esac
SH
# A probe whose output differs from the runner's own: one of the programs the step reads.
cat > "$work/probe/strace" <<'SH'
#!/usr/bin/env bash
echo 'strace -- version 0.0-fixture'
SH
chmod +x "$work/bin/uname" "$work/probe/strace"

# Execute the action's actual first step rather than match its source text.
python3 -B - "$action" "$work/action-run.sh" <<'PY'
import sys
from pathlib import Path

import yaml

action = yaml.safe_load(Path(sys.argv[1]).read_text())
Path(sys.argv[2]).write_text(action["runs"]["steps"][0]["run"])
PY

# run_step <system>/<machine> [<directory first on PATH>]: the step with the variables the runner
# gives it; sets status, out and key, the LEGION_RUNNER_TOOLS its GITHUB_ENV gives later steps.
run_step() {
  local platform=$1 first=${2:-} dest line
  dest=$(mktemp -d "$work/run.XXXXXX")
  mkdir -p -- "$dest/runner" "$dest/home"
  status=0
  out=$(
    cd -- "$work" &&
      env -i PATH="${first:+$first:}$work/bin:$PATH" HOME="$dest/home" TMPDIR="$work/tmp" \
        FIXTURE_PLATFORM="$platform" CI_TOOLS_GITHUB_BASE="$base/github" \
        CI_TOOLS_GHCR_BASE="$base/ghcr" GITHUB_ACTION_PATH="$checkout/.github/actions/setup-bazel" \
        GITHUB_WORKSPACE="$checkout" GITHUB_ENV="$dest/github-env" \
        GITHUB_PATH="$dest/github-path" RUNNER_TEMP="$dest/runner" \
        bash --noprofile --norc -e -o pipefail "$work/action-run.sh" 2>&1
  ) || status=$?
  key=''
  if [ -e "$dest/github-env" ]; then
    while IFS= read -r line; do
      [ "${line%%=*}" != LEGION_RUNNER_TOOLS ] || key=${line#*=}
    done < "$dest/github-env"
  fi
}

is_sha256() { [[ $1 =~ ^[0-9a-f]{64}$ ]] && echo true || echo false; }

run_step Linux/x86_64
first_key=$key
check 'the step succeeds on Linux/x86_64' "$(is "$status" 0)"
[ "$status" -eq 0 ] || printf '%s\n' "$out" >&2
check "GITHUB_ENV's LEGION_RUNNER_TOOLS is a sha256, 64 hexadecimal characters (got '$key')" \
  "$(is_sha256 "$key")"

run_step Linux/x86_64
check 'an unchanged runner gives the same key twice' "$(is "$key" "$first_key")"

run_step Linux/x86_64 "$work/probe"
check 'a changed probe output gives a sha256 too' "$(is_sha256 "$key")"
check 'a changed probe output changes the key' \
  "$([ "$key" != "$first_key" ] && echo true || echo false)"

run_step Linux/aarch64
check 'another platform gives a sha256 too' "$(is_sha256 "$key")"
check 'the platform line is part of the key: Linux/aarch64 is not Linux/x86_64' \
  "$([ "$key" != "$first_key" ] && echo true || echo false)"

summary "setup-bazel's runner-tools key"
