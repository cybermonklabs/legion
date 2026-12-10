#!/usr/bin/env bash
# Exercise the sourced bootstrap and the action's real run body with ci-tools.sh and a
# loopback release/registry origin. Payloads are distinct shell fixtures, not real Bazel
# binaries; no case runs them, including the foreign-architecture row-mapping cases.
# curl still makes the real HTTP requests, with retries disabled to keep refusals focused.
# Run from anywhere: bash .github/scripts/setup-bazel-bootstrap.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd -- "$script_dir/../.." && pwd)
bootstrap="$repository/.github/actions/setup-bazel/bootstrap.sh"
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
mkdir -p "$checkout/.github/scripts" "$work/bin" "$work/tmp" "$work/home" \
  "$work/payloads" "$work/other-checkout"
cp -- "$script_dir/ci-tools.sh" "$checkout/.github/scripts/ci-tools.sh"
printf '9.9.9\n' > "$checkout/.bazelversion"
printf '0.0.0\n' > "$work/other-checkout/.bazelversion"
printf 'caller bazelrc\n' > "$work/home/.bazelrc"
cp -- "$work/home/.bazelrc" "$work/expected-bazelrc"
for row in bazelisk bazel bazel-diff bazelisk-aarch64 bazel-aarch64 bazel-diff-aarch64; do
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "%s" >> "$BOOTSTRAP_EXECUTIONS"\n' "$row" \
    > "$work/payloads/$row"
done

digest_of() {
  local digest
  digest=$(sha256sum -- "$1")
  printf '%s\n' "${digest%% *}"
}
bazel_digest=$(digest_of "$work/payloads/bazel")
arm_digest=$(digest_of "$work/payloads/bazel-aarch64")

# Build a fixture manifest, not a second reader of the production manifest. The helper
# reads it through its normal supplied-checkout default, and one case uses its override.
python3 -B - "$checkout/.github/ci-tools.yaml" "$work/payloads" <<'PY'
import hashlib
import sys
from pathlib import Path

import yaml

manifest, payloads = map(Path, sys.argv[1:])
rows = []
for suffix in ("", "-aarch64"):
    for name, version in (("bazelisk", "1.0.0"), ("bazel", "9.9.9"), ("bazel-diff", "2.0.0")):
        row = name + suffix
        rows.append(dict(
            name=row, version=version,
            digest=hashlib.sha256((payloads / row).read_bytes()).hexdigest(),
            digest_of="the fixture executable", primary_source="github-release",
            primary=f"https://github.com/example/{row}/releases/download/v{version}/{row}",
            primary_digest="", primary_digest_of="", primary_member="",
            second_source="ghcr-mirror", max_time=2,
        ))
manifest.write_text(yaml.safe_dump(dict(registry="ghcr.io/example/fixture/ci", tools=rows)))
PY

cat > "$work/origin.py" <<'PY'
import hashlib
import http.server
import sys
from pathlib import Path

payloads, control, requests, portfile = map(Path, sys.argv[1:])
rows = {p.name: p.read_bytes() for p in payloads.iterdir()}
blobs = {hashlib.sha256(body).hexdigest(): row for row, body in rows.items()}


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        with requests.open("a") as log:
            log.write(self.path + "\n")
        mode, target = control.read_text().split()
        primary = self.path.startswith("/github/")
        row = self.path.rsplit("/", 1)[-1] if primary else blobs.get(self.path.rsplit(":", 1)[-1])
        if mode == "all-fail" or (row == target and (mode == "both-fail" or
                (primary and mode in ("primary-fail", "mirror-corrupt")))):
            self.send_error(404)
            return
        if self.path.startswith("/ghcr/token?"):
            body = b'{"token":"fixture-token"}'
        elif row in rows:
            body = rows[row]
            if row == target and ((primary and mode == "primary-corrupt") or
                                  (not primary and mode == "mirror-corrupt")):
                body += b"changed bytes\n"
        else:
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
printf 'ok bazelisk\n' > "$work/control"
: > "$work/requests"
python3 -B "$work/origin.py" "$work/payloads" "$work/control" "$work/requests" \
  "$work/port" > "$work/origin.log" 2>&1 &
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
real_curl=$(command -v curl)
cat > "$work/bin/curl" <<SH
#!/usr/bin/env bash
exec "$real_curl" "\$@" --retry 0
SH
cat > "$work/bin/uname" <<'SH'
#!/usr/bin/env bash
case "$1" in
  -m) printf '%s\n' "$FIXTURE_MACHINE" ;;
  -s) printf '%s\n' "${FIXTURE_KERNEL:-Linux}" ;;
  *) exit 1 ;;
esac
SH
cat > "$work/bin/go" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$GO_READS"
case "$*" in
  'env GOCACHE') printf '%s\n' /fixture/go-build ;;
  'env GOMODCACHE') printf '%s\n' /fixture/go-mod ;;
  'env GOROOT') printf '%s\n' /fixture/go-root ;;
  *) exit 1 ;;
esac
SH
# At metadata publication only, hold a reader of the visible file across the real rename,
# or refuse the rename. The reader and writer are separate processes with no timing race.
cat > "$work/metadata-mv.py" <<'PY'
import json
import os
import subprocess
import sys
from pathlib import Path

real_mv, *arguments = sys.argv[1:]
stage, target = map(Path, arguments[-2:])
staged = stage.read_text()
with target.open() as reader:
    before = reader.read()
    if os.environ["METADATA_PUBLICATION_MODE"] == "refuse":
        status = 73
    else:
        status = subprocess.run([real_mv, *arguments], check=False).returncode
    reader.seek(0)
    held_after = reader.read()
Path(os.environ["METADATA_OBSERVATION"]).write_text(json.dumps(dict(
    before=before, held_after=held_after, staged=staged, visible=target.read_text(),
    stage=str(stage), same_directory=stage.parent == target.parent,
)))
if status:
    print("fixture: metadata publication refused", file=sys.stderr)
raise SystemExit(status)
PY
real_mv=$(command -v mv)
cat > "$work/bin/mv" <<SH
#!/usr/bin/env bash
if [ -n "\${METADATA_PUBLICATION_MODE:-}" ]; then
  case "\${!#}" in
    */downloads/metadata/bazelbuild/bazel-*-linux-*)
      exec python3 -B "$work/metadata-mv.py" "$real_mv" "\$@"
      ;;
  esac
fi
exec "$real_mv" "\$@"
SH
chmod +x "$work/bin/curl" "$work/bin/uname" "$work/bin/go" "$work/bin/mv"

begin_case() {
  echo "case: $1"
  dest="$work/cases/$1"
  mkdir -p -- "$dest"
  : > "$work/requests"
  printf '%s %s\n' "${2:-ok}" "${3:-bazelisk}" > "$work/control"
}

# primary_rows: the rows whose release asset this case's requests asked for, sorted, on one line.
primary_rows() {
  sed -n 's|^/github/.*/||p' "$work/requests" | LC_ALL=C sort -u | paste -sd ' ' -
}

# Each invocation has no inherited CI variables, manifest, launcher environment or proxy.
# Its cwd has the wrong pin, to prove the checkout argument decides both pin and rows.
# run_install [machine] [with bazel-diff] [strict|plain] [reuse]: a local caller, which reuses a
# verified cache unless reuse is false, the action's mode; on a Linux host unless fixture_kernel
# names another kernel.
run_install() {
  local machine=${1:-x86_64} with_diff=${2:-true} mode=${3:-strict} reuse=${4:-true}
  local expected=$bazel_digest
  local shell=(bash) manifest_env=()
  [ "$machine" = x86_64 ] || expected=$arm_digest
  [ "$mode" != strict ] || shell+=(-euo pipefail)
  [ -z "${manifest_override:-}" ] || manifest_env=("CI_TOOLS_MANIFEST=$manifest_override")
  status=0
  out=$(
    cd -- "$work/other-checkout" &&
      env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
        FIXTURE_MACHINE="$machine" FIXTURE_KERNEL="${fixture_kernel:-Linux}" BOOTSTRAP_EXECUTIONS="$work/executions" \
        CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" \
        METADATA_PUBLICATION_MODE="${metadata_publication_mode:-}" \
        METADATA_OBSERVATION="$dest/metadata-observation.json" \
        "${manifest_env[@]}" "${shell[@]}" -c '
          source "$1"
          setup_bazel_install "$2" "$3" "$4" "$5" "$7"
          status=$?
          [ "$status" -eq 0 ] || exit "$status"
          exec bash -euo pipefail -c '\''
            [ "$(command -v bazel)" = "$1/bazel" ]
            [ "$BAZELISK_HOME" = "$2" ]
            [ "$BAZELISK_VERIFY_SHA256" = "$3" ]
            [ -z "${GITHUB_ENV+x}${GITHUB_PATH+x}${GITHUB_WORKSPACE+x}${GITHUB_ACTION_PATH+x}${RUNNER_TEMP+x}" ]
            echo "exported launcher environment checked without CI variables"
          '\'' _ "$3" "$4" "$6"
        ' _ "$bootstrap" "$checkout" "$dest/private bin" "$dest/bazelisk" "$with_diff" "$expected" "$reuse" 2>&1
  ) || status=$?
}

check_install() {
  local suffix=${1:-} machine=x86_64 digest=$bazel_digest
  if [ -n "$suffix" ]; then
    machine=arm64
    digest=$arm_digest
  fi
  check 'bootstrap succeeds and exports the launcher environment' "$(is "$status" 0)"
  check 'bin/bazel has the selected bazelisk bytes and is executable' \
    "$(cmp -s "$work/payloads/bazelisk$suffix" "$dest/private bin/bazel" && [ -x "$dest/private bin/bazel" ] && echo true || echo false)"
  check 'Bazel cache has the selected verified executable' \
    "$(cmp -s "$work/payloads/bazel$suffix" "$dest/bazelisk/downloads/sha256/$digest/bin/bazel" && [ -x "$dest/bazelisk/downloads/sha256/$digest/bin/bazel" ] && echo true || echo false)"
  check 'metadata contains exactly the selected Bazel digest' \
    "$(printf '%s' "$digest" | cmp -s - "$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-$machine" && echo true || echo false)"
}

echo 'case: sourcing alone changes no options, launcher environment or files'
status=0
out=$(env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
  CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" bash -c '
  options=$-
  path=$PATH
  source "$1"
  [ "$options" = "$-" ] && [ "$path" = "$PATH" ] &&
    [ -z "${BAZELISK_HOME+x}${BAZELISK_VERIFY_SHA256+x}" ] &&
    declare -F setup_bazel_install >/dev/null && ! declare -F ci_tools_fetch >/dev/null
' _ "$bootstrap" 2>&1) || status=$?
check 'source defines the installer without installing or changing the shell' "$(is "$status" 0)"
check 'source performs no HTTP request' "$(is "$(cat "$work/requests")" '')"

begin_case fresh
run_install
check_install
check 'optional bazel-diff has the selected bytes and is executable' \
  "$(cmp -s "$work/payloads/bazel-diff" "$dest/private bin/bazel-diff" && [ -x "$dest/private bin/bazel-diff" ] && echo true || echo false)"
check 'the primary served the pinned fixture bytes' "$(contains "$out" 'bazel: github-release served the bytes')"
check 'chmod gives the published metadata file 0644, readable by every user like the cache'"'"'s other files' \
  "$(is "$(stat -c %a "$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64")" 644)"

# Keep the same cache, remove an executable bit, and make every network request fail.
echo 'case: warm verified artifacts need no network, also without errexit'
printf 'all-fail bazelisk\n' > "$work/control"
: > "$work/requests"
chmod -x "$dest/private bin/bazel"
run_install x86_64 true plain
check_install
check 'warm bootstrap verifies all three cached artifacts' \
  "$(is "$(grep -c 'the setup-bazel cache served the bytes' <<< "$out")" 3)"
check 'warm bootstrap never reads the network' "$(is "$(cat "$work/requests")" '')"

# Reuse the verified warm cache. A different complete digest makes an in-place rewrite
# distinguishable from atomic replacement to a reader that already has the file open.
metadata="$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64"
printf 'another invocation owns this file\n' > "$metadata.unrelated"
for metadata_publication_mode in publish refuse; do
  echo "case: metadata publication with reader — $metadata_publication_mode"
  printf '%s' "$arm_digest" > "$metadata"
  rm -f -- "$dest/metadata-observation.json"
  run_install x86_64 true plain
  expected_status=0
  [ "$metadata_publication_mode" != refuse ] || expected_status=1
  check 'bootstrap reports the publication result' "$(is "$status" "$expected_status")"
  check 'reader sees complete digests and publication cleans only its own staging file' \
    "$(python3 -B - "$dest/metadata-observation.json" "$metadata_publication_mode" \
      "$arm_digest" "$bazel_digest" "$metadata.unrelated" <<'PY'
import json
import sys
from pathlib import Path

record, mode, previous, wanted, unrelated = sys.argv[1:]
try:
    observed = json.loads(Path(record).read_text())
    expected = previous if mode == "refuse" else wanted
    valid = (
        observed["before"] == previous and observed["held_after"] == previous
        and observed["staged"] == wanted and observed["visible"] == expected
        and observed["same_directory"] and not Path(observed["stage"]).exists()
        and Path(unrelated).read_text() == "another invocation owns this file\n"
    )
except (OSError, ValueError, KeyError) as error:
    print(f"metadata observation failed: {error}", file=sys.stderr)
    valid = False
print("true" if valid else "false")
PY
    )"
done
unset metadata_publication_mode

# The action's mode on the same warm cache: every row is fetched again, as each call of
# .github/actions/setup-bazel fetches it, over a cached executable that changed as well.
echo 'case: reuse false fetches every row again over a warm cache'
printf 'ok bazelisk\n' > "$work/control"
: > "$work/requests"
printf '#!/usr/bin/env bash\necho unverified >> "$BOOTSTRAP_EXECUTIONS"\n' > "$dest/private bin/bazel-diff"
run_install x86_64 true strict false
check_install
check 'every row is fetched from its release asset although each is cached' \
  "$(is "$(primary_rows)/$(grep -c 'github-release served the bytes' <<< "$out")" 'bazel bazel-diff bazelisk/3')"
check 'a cached executable that changed is overwritten with the row bytes, not refused' \
  "$(cmp -s "$work/payloads/bazel-diff" "$dest/private bin/bazel-diff" && [ -x "$dest/private bin/bazel-diff" ] && echo true || echo false)"

# The two parts a caller may run in place of setup_bazel_install: the diff part takes its bin dir
# and reuse, and installs the row the bazel part published, which it refuses to run without.
begin_case parts
status=0
out=$(
  cd -- "$work/other-checkout" &&
    env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" FIXTURE_MACHINE=x86_64 \
      BOOTSTRAP_EXECUTIONS="$work/executions" CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" \
      bash -c '
        source "$1"
        early=0
        setup_bazel_install_diff "$3" false || early=$?
        setup_bazel_install_bazel "$2" "$3" "$4" false || exit 1
        bare=0
        setup_bazel_install_diff || bare=$?
        setup_bazel_install_diff "$3" false || exit 1
        echo "early=$early bare=$bare row=$setup_bazel_diff_row"
      ' _ "$bootstrap" "$checkout" "$dest/private bin" "$dest/bazelisk" 2>&1
) || status=$?
check 'the diff part refuses to run before the bazel part or without its two arguments, and then installs the published row' \
  "$(is "$status/$(tail -n 1 <<< "$out")" '0/early=2 bare=2 row=bazel-diff')"
check '  whose bytes it installs, executable, in the bin dir it is given' \
  "$(cmp -s "$work/payloads/bazel-diff" "$dest/private bin/bazel-diff" && [ -x "$dest/private bin/bazel-diff" ] && echo true || echo false)"

begin_case non-linux-host
fixture_kernel=Darwin
run_install arm64
unset fixture_kernel
check 'a host whose kernel is not Linux is refused before installing or fetching' \
  "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
check 'refusal names the kernel' "$(contains "$out" "Linux binaries, and this host's kernel is Darwin")"

begin_case without-diff
run_install x86_64 false
check_install
check 'bazel-diff is neither installed nor fetched when omitted' \
  "$([ ! -e "$dest/private bin/bazel-diff" ] && ! grep -q bazel-diff "$work/requests" && echo true || echo false)"

for machine in aarch64 arm64; do
  begin_case "$machine-row-mapping"
  run_install "$machine"
  check_install -aarch64
  check 'bazel-diff uses its aarch64 row' \
    "$(cmp -s "$work/payloads/bazel-diff-aarch64" "$dest/private bin/bazel-diff" && echo true || echo false)"
  check 'no x86_64 metadata or row was selected' \
    "$([ ! -e "$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64" ] && ! grep -q '/bazel/releases/' "$work/requests" && echo true || echo false)"
done

begin_case manifest-override
manifest_override="$work/override.yaml"
cp -- "$checkout/.github/ci-tools.yaml" "$manifest_override"
printf 'tools: []\n' > "$checkout/.github/ci-tools.yaml"
run_install
check_install
cp -- "$manifest_override" "$checkout/.github/ci-tools.yaml"
unset manifest_override

for mode in strict plain; do
  begin_case "version-mismatch-$mode"
  printf '0.0.0\n' > "$checkout/.bazelversion"
  run_install x86_64 true "$mode"
  printf '9.9.9\n' > "$checkout/.bazelversion"
  check 'a pin mismatch fails before creating install directories or fetching' \
    "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -e "$dest/bazelisk" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
  check 'refusal names both versions' "$(contains "$out" '.bazelversion pins 0.0.0.*row.*9.9.9')"
done

begin_case unsupported-platform
run_install ppc64le
check 'unsupported machine fails before installing or fetching' \
  "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
check 'refusal names the unsupported machine' "$(contains "$out" 'no bazelisk or bazel row for a ppc64le runner')"

for row in bazelisk bazel bazel-diff; do
  begin_case "corrupt-cache-$row"
  mkdir -p "$dest/private bin" "$dest/bazelisk/downloads/sha256/$bazel_digest/bin"
  cp -- "$work/payloads/bazelisk" "$dest/private bin/bazel"
  cp -- "$work/payloads/bazel" "$dest/bazelisk/downloads/sha256/$bazel_digest/bin/bazel"
  cp -- "$work/payloads/bazel-diff" "$dest/private bin/bazel-diff"
  case "$row" in
    bazelisk) corrupt="$dest/private bin/bazel" ;;
    bazel) corrupt="$dest/bazelisk/downloads/sha256/$bazel_digest/bin/bazel" ;;
    bazel-diff) corrupt="$dest/private bin/bazel-diff" ;;
  esac
  printf '#!/usr/bin/env bash\necho unverified >> "$BOOTSTRAP_EXECUTIONS"\n' > "$corrupt"
  chmod +x "$corrupt"
  cp -- "$corrupt" "$dest/corrupt-before"
  run_install
  check 'corrupt executable is refused, not replaced by a fetch' \
    "$([ "$status" -eq 1 ] && [ ! -s "$work/requests" ] && cmp -s "$corrupt" "$dest/corrupt-before" && echo true || echo false)"
  check 'digest refusal names the cache, not a transport outage' \
    "$(contains "$out" "$row: the bytes from the setup-bazel cache are not the pinned ones")"
done

begin_case failed-fetch both-fail
run_install
check 'a failed primary and mirror install no launcher or metadata' \
  "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin/bazel" ] && [ ! -e "$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64" ] && echo true || echo false)"
check 'fetch failure names both sources' "$(contains "$out" 'no source served the bytes; github-release:.*ghcr-mirror:')"

for row in bazelisk bazel bazel-diff; do
  begin_case "digest-refusal-$row" primary-corrupt "$row"
  run_install x86_64 true plain
  check 'primary digest mismatch fails without reading any second source' \
    "$([ "$status" -eq 1 ] && ! grep -q '/ghcr/' "$work/requests" && echo true || echo false)"
  check 'refusal names the row and the digest mismatch' \
    "$(contains "$out" "$row: the bytes from github-release are not the pinned ones")"
  case "$row" in
    bazelisk) refused="$dest/private bin/bazel" ;;
    bazel) refused="$dest/bazelisk/downloads/sha256/$bazel_digest/bin/bazel" ;;
    bazel-diff) refused="$dest/private bin/bazel-diff" ;;
  esac
  check 'unverified bytes never reach their executable path' "$([ ! -e "$refused" ] && echo true || echo false)"
done

begin_case verified-fallback primary-fail
run_install
check_install
check 'transport failure uses the verified mirror' \
  "$(contains "$out" 'bazelisk: ghcr-mirror served the bytes')"

begin_case mirror-digest-refusal mirror-corrupt
run_install
check 'mirror digest mismatch fails without installing its bytes' \
  "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin/bazel" ] && echo true || echo false)"
check 'mirror mismatch is a digest refusal' \
  "$(contains "$out" 'bazelisk: the bytes from ghcr-mirror are not the pinned ones')"

# Execute the action's run body.
python3 -B - "$repository/.github/actions/setup-bazel/action.yml" "$work/action-run.sh" <<'PY'
import sys
from pathlib import Path

import yaml

action = yaml.safe_load(Path(sys.argv[1]).read_text())
Path(sys.argv[2]).write_text(action["runs"]["steps"][0]["run"])
PY
run_action() {
  local with_diff=$1 go_env=$2 job=$3 restore=${4:-true} disk=${5:-true}
  mkdir -p "$dest/runner" "$dest/home"
  status=0
  out=$(env -i PATH="$work/bin:$PATH" HOME="$dest/home" TMPDIR="$work/tmp" \
    FIXTURE_MACHINE=x86_64 BOOTSTRAP_EXECUTIONS="$work/executions" GO_READS="$dest/go-reads" \
    CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" \
    GITHUB_ACTION_PATH="$repository/.github/actions/setup-bazel" GITHUB_WORKSPACE="$checkout" \
    GITHUB_ENV="$dest/github-env" GITHUB_PATH="$dest/github-path" RUNNER_TEMP="$dest/runner" \
    WITH_BAZEL_DIFF="$with_diff" EXPORT_GO_ENV="$go_env" JOB="$job" \
    RESTORE_CACHE="$restore" RESTORE_DISK_CACHE="$disk" bash "$work/action-run.sh" 2>&1) || status=$?
}

begin_case action-exports
run_action true true fixture-job
check 'the real action body succeeds' "$(is "$status" 0)"
check 'later steps receive the same bin path' "$(is "$(cat "$dest/github-path")" "$dest/runner/bazel-bin")"
expected_env=$(printf 'BAZELISK_HOME=%s\nBAZELISK_VERIFY_SHA256=%s\nGOCACHE=/fixture/go-build\nGOMODCACHE=/fixture/go-mod\nGOROOT=/fixture/go-root' \
  "$dest/runner/bazelisk" "$bazel_digest")
check 'later steps receive the same Bazel and optional Go environment' \
  "$(is "$(cat "$dest/github-env")" "$expected_env")"
check 'optional bazel-diff is installed on that bin path' \
  "$(cmp -s "$work/payloads/bazel-diff" "$dest/runner/bazel-bin/bazel-diff" && [ -x "$dest/runner/bazel-bin/bazel-diff" ] && echo true || echo false)"
expected_rc=$'common --repository_cache=/tmp/legion-bazel/repository-cache\ncommon --disk_cache=/tmp/legion-bazel/disk-cache'
check 'the action writes the same home bazelrc' "$(is "$(cat "$dest/home/.bazelrc")" "$expected_rc")"
check 'the action says what it installed in one line' \
  "$(is "$(grep '^setup-bazel:' <<< "$out")" 'setup-bazel: bazelisk 1.0.0 as bazel, Bazel 9.9.9 from its row, caches under /tmp/legion-bazel')"

# A second call in the same job, over the first call's files and under a fault on one release
# asset, as tool-fallback-arm-bazel makes it: every row is fetched again, so the fault is met.
echo 'case: a second call of the action fetches every row again'
: > "$work/requests"
printf 'primary-fail bazel\n' > "$work/control"
run_action true true fixture-job
check 'the second call succeeds over the files the first left' "$(is "$status" 0)"
check '  asking every row of its release asset again, cached or not' "$(is "$(primary_rows)" 'bazel bazel-diff bazelisk')"
check '  so the faulted row comes from its mirror' "$(contains "$out" 'bazel: ghcr-mirror served the bytes')"

# bazel-diff is fetched after the launcher's and Go's environment are written, so a failed fetch
# leaves them written for later steps, with Bazel seeded, and no bin path or bazelrc.
begin_case action-diff-fetch-fails both-fail bazel-diff
run_action true true fixture-job
check 'a failed bazel-diff fetch fails the step after the launcher and Go environment are written' \
  "$(is "$status/$(cat "$dest/github-env" 2>/dev/null)" "1/$(printf 'BAZELISK_HOME=%s\nBAZELISK_VERIFY_SHA256=%s\nGOCACHE=/fixture/go-build\nGOMODCACHE=/fixture/go-mod\nGOROOT=/fixture/go-root' \
    "$dest/runner/bazelisk" "$bazel_digest")")"
check '  with Bazel seeded, and neither the bin path nor the bazelrc written' \
  "$([ -s "$dest/runner/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-linux-x86_64" ] && [ ! -e "$dest/github-path" ] && [ ! -e "$dest/home/.bazelrc" ] && echo true || echo false)"

begin_case action-omits-options
run_action false false '' false
check 'disabling cache restoration still needs no job input' "$(is "$status" 0)"
check 'false options neither install bazel-diff nor read Go' \
  "$([ ! -e "$dest/runner/bazel-bin/bazel-diff" ] && [ ! -e "$dest/go-reads" ] && ! grep -q bazel-diff "$work/requests" && echo true || echo false)"
check 'only the two launcher variables are exported' \
  "$(is "$(cat "$dest/github-env")" "$(printf 'BAZELISK_HOME=%s\nBAZELISK_VERIFY_SHA256=%s' "$dest/runner/bazelisk" "$bazel_digest")")"

begin_case action-requires-job
run_action true true ''
check 'missing job is refused before bootstrap or CI files are written' \
  "$([ "$status" -eq 1 ] && [ ! -s "$work/requests" ] && [ ! -e "$dest/github-env" ] && [ ! -e "$dest/home/.bazelrc" ] && echo true || echo false)"
check 'the existing job-input refusal is retained' \
  "$(contains "$out" 'inputs.job is required when restoring the disk cache')"

begin_case action-repository-cache-only
run_action false false '' true false
check 'repository-cache-only still needs no job input' "$(is "$status" 0)"

check 'the sourced installer never changes the local caller bazelrc' \
  "$(cmp -s "$work/expected-bazelrc" "$work/home/.bazelrc" && echo true || echo false)"
check 'no bootstrap ever executes a downloaded or cached fixture' \
  "$([ ! -e "$work/executions" ] && echo true || echo false)"
summary 'shared Bazel bootstrap and CI action runtime'
