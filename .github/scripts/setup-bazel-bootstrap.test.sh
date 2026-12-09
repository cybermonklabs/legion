#!/usr/bin/env bash
# Exercise the sourced bootstrap and the action's real install step with ci-tools.sh and a
# loopback release/registry origin. Payloads are distinct shell fixtures, not real Bazel
# binaries; no case runs them, including the foreign-platform row-mapping cases, whose
# system and machine a stand-in uname reports.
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
# Every row a supported platform can select. As in .github/ci-tools.yaml, bazel-diff has Linux
# rows alone.
rows=(bazelisk bazel bazel-diff bazelisk-aarch64 bazel-aarch64 bazel-diff-aarch64
  bazelisk-darwin bazel-darwin bazelisk-darwin-aarch64 bazel-darwin-aarch64)
for row in "${rows[@]}"; do
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "%s" >> "$BOOTSTRAP_EXECUTIONS"\n' "$row" \
    > "$work/payloads/$row"
done

digest_of() {
  local digest
  digest=$(sha256sum -- "$1")
  printf '%s\n' "${digest%% *}"
}
bazel_digest=$(digest_of "$work/payloads/bazel")
# A complete digest no Bazel row has, for metadata an earlier invocation published.
other_digest=$(digest_of "$work/payloads/bazel-diff")

# Build a fixture manifest, not a second reader of the production manifest. The helper
# reads it through its normal supplied-checkout default, and cases use its override: one
# whose bazel-darwin-aarch64 row alone is another version than .bazelversion.
python3 -B - "$checkout/.github/ci-tools.yaml" "$work/split-pin.yaml" "$work/payloads" "${rows[@]}" <<'PY'
import hashlib
import sys
from pathlib import Path

import yaml

manifest, split, payloads = map(Path, sys.argv[1:4])
versions = {"bazelisk": "1.0.0", "bazel": "9.9.9", "bazel-diff": "2.0.0"}
tools = []
for row in sys.argv[4:]:
    name = row.removesuffix("-aarch64").removesuffix("-darwin")
    tools.append(dict(
        name=row, version=versions[name],
        digest=hashlib.sha256((payloads / row).read_bytes()).hexdigest(),
        digest_of="the fixture executable", primary_source="github-release",
        primary=f"https://github.com/example/{row}/releases/download/v{versions[name]}/{row}",
        primary_digest="", primary_digest_of="", primary_member="",
        second_source="ghcr-mirror", max_time=2,
    ))
registry = "ghcr.io/example/fixture/ci"
manifest.write_text(yaml.safe_dump(dict(registry=registry, tools=tools)))
split_tools = [dict(tool, version="8.8.8") if tool["name"] == "bazel-darwin-aarch64" else tool
               for tool in tools]
split.write_text(yaml.safe_dump(dict(registry=registry, tools=split_tools)))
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
# The platform a case runs as, <system>/<machine>, without any binary of that platform.
cat > "$work/bin/uname" <<'SH'
#!/usr/bin/env bash
case "$1" in
  -s) printf '%s\n' "${FIXTURE_PLATFORM%%/*}" ;;
  -m) printf '%s\n' "${FIXTURE_PLATFORM#*/}" ;;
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
    */downloads/metadata/bazelbuild/bazel-*)
      exec python3 -B "$work/metadata-mv.py" "$real_mv" "\$@"
      ;;
  esac
fi
exec "$real_mv" "\$@"
SH
chmod +x "$work/bin/curl" "$work/bin/uname" "$work/bin/mv"

begin_case() {
  echo "case: $1"
  dest="$work/cases/$1"
  mkdir -p -- "$dest"
  : > "$work/requests"
  printf '%s %s\n' "${2:-ok}" "${3:-bazelisk}" > "$work/control"
}

# expect_platform <system>/<machine>: what that platform must select, the expectation of each
# case: the suffix of its rows, its bazel-diff row (none on Darwin), the <os>-<machine> bazelisk
# names its metadata by, and its Bazel row's digest. An unsupported platform selects nothing.
expect_platform() {
  expect_suffix='' expect_diff='' expect_metadata='' expect_digest=''
  case "$1" in
    Linux/x86_64) expect_diff=bazel-diff expect_metadata=linux-x86_64 ;;
    Linux/aarch64 | Linux/arm64)
      expect_suffix=-aarch64 expect_diff=bazel-diff-aarch64 expect_metadata=linux-arm64
      ;;
    Darwin/x86_64) expect_suffix=-darwin expect_metadata=darwin-x86_64 ;;
    Darwin/aarch64 | Darwin/arm64) expect_suffix=-darwin-aarch64 expect_metadata=darwin-arm64 ;;
    *) return 0 ;;
  esac
  expect_digest=$(digest_of "$work/payloads/bazel$expect_suffix")
}

# run_install [<system>/<machine> [<with bazel-diff> [strict|plain]]]
# Each invocation has no inherited CI variables, manifest, launcher environment or proxy.
# Its cwd has the wrong pin, to prove the checkout argument decides both pin and rows.
run_install() {
  local platform=${1:-Linux/x86_64} with_diff=${2:-true} mode=${3:-strict}
  local shell=(bash) manifest_env=()
  expect_platform "$platform"
  [ "$mode" != strict ] || shell+=(-euo pipefail)
  [ -z "${manifest_override:-}" ] || manifest_env=("CI_TOOLS_MANIFEST=$manifest_override")
  status=0
  out=$(
    cd -- "$work/other-checkout" &&
      env -i PATH="$work/bin:$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
        FIXTURE_PLATFORM="$platform" BOOTSTRAP_EXECUTIONS="$work/executions" \
        CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" \
        METADATA_PUBLICATION_MODE="${metadata_publication_mode:-}" \
        METADATA_OBSERVATION="$dest/metadata-observation.json" \
        "${manifest_env[@]}" "${shell[@]}" -c '
          source "$1"
          setup_bazel_install "$2" "$3" "$4" "$5"
          status=$?
          [ "$status" -eq 0 ] || exit "$status"
          exec bash -euo pipefail -c '\''
            [ "$(command -v bazel)" = "$1/bazel" ]
            [ "$BAZELISK_HOME" = "$2" ]
            [ "$BAZELISK_VERIFY_SHA256" = "$3" ]
            [ -z "${GITHUB_ENV+x}${GITHUB_PATH+x}${GITHUB_WORKSPACE+x}${GITHUB_ACTION_PATH+x}${RUNNER_TEMP+x}" ]
            echo "exported launcher environment checked without CI variables"
          '\'' _ "$3" "$4" "$6"
        ' _ "$bootstrap" "$checkout" "$dest/private bin" "$dest/bazelisk" "$with_diff" "$expect_digest" 2>&1
  ) || status=$?
}

# check_install: the last run_install installed what its platform must select.
check_install() {
  local cached="$dest/bazelisk/downloads/sha256/$expect_digest/bin/bazel"
  check 'bootstrap succeeds and exports the launcher environment' "$(is "$status" 0)"
  check 'bin/bazel has the selected bazelisk bytes and is executable' \
    "$(cmp -s "$work/payloads/bazelisk$expect_suffix" "$dest/private bin/bazel" && [ -x "$dest/private bin/bazel" ] && echo true || echo false)"
  check 'Bazel cache has the selected verified executable' \
    "$(cmp -s "$work/payloads/bazel$expect_suffix" "$cached" && [ -x "$cached" ] && echo true || echo false)"
  check 'metadata contains exactly the selected Bazel digest' \
    "$(printf '%s' "$expect_digest" | cmp -s - "$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-$expect_metadata" && echo true || echo false)"
}

# The rows the origin was asked for since the case began, by name, one a line, sorted.
requested_rows() {
  local path
  while IFS= read -r path; do
    printf '%s\n' "${path##*/}"
  done < "$work/requests" | sort -u
}

# only_pinned_files <dir>: true where every file under <dir> is the bytes of a fixture row, so
# nothing unverified is left there for a later step to run.
only_pinned_files() {
  local file row pinned
  while IFS= read -r -d '' file; do
    pinned=false
    for row in "${rows[@]}"; do
      if cmp -s -- "$file" "$work/payloads/$row"; then
        pinned=true
        break
      fi
    done
    if [ "$pinned" = false ]; then
      echo false
      return
    fi
  done < <(find "$1" -type f -print0)
  echo true
}

# metadata_publication <system>/<machine> <with bazel-diff>: on the case's verified warm cache,
# publish the metadata over a different complete digest, which makes an in-place rewrite
# distinguishable from atomic replacement to a reader that already has the file open, and then
# refuse the rename.
metadata_publication() {
  local platform=$1 with_diff=$2 metadata expected_status metadata_publication_mode
  expect_platform "$platform"
  metadata="$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-$expect_metadata"
  printf 'another invocation owns this file\n' > "$metadata.unrelated"
  for metadata_publication_mode in publish refuse; do
    echo "case: $platform metadata publication with reader — $metadata_publication_mode"
    printf '%s' "$other_digest" > "$metadata"
    rm -f -- "$dest/metadata-observation.json"
    run_install "$platform" "$with_diff" plain
    expected_status=0
    [ "$metadata_publication_mode" != refuse ] || expected_status=1
    check 'bootstrap reports the publication result' "$(is "$status" "$expected_status")"
    check 'reader sees complete digests and publication cleans only its own staging file' \
      "$(python3 -B - "$dest/metadata-observation.json" "$metadata_publication_mode" \
        "$other_digest" "$expect_digest" "$metadata.unrelated" <<'PY'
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
}

echo 'case: sourcing alone changes no options, launcher environment or files'
status=0
out=$(env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" bash -c '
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

# Keep the same cache, remove an executable bit, and make every network request fail.
echo 'case: warm verified artifacts need no network, also without errexit'
printf 'all-fail bazelisk\n' > "$work/control"
: > "$work/requests"
chmod -x "$dest/private bin/bazel"
run_install Linux/x86_64 true plain
check_install
check 'warm bootstrap verifies all three cached artifacts' \
  "$(is "$(grep -c 'the setup-bazel cache served the bytes' <<< "$out")" 3)"
check 'warm bootstrap never reads the network' "$(is "$(cat "$work/requests")" '')"
metadata_publication Linux/x86_64 true

# A Darwin row's metadata is replaced the same way: the helper's rename takes no GNU-only option.
begin_case darwin-metadata
run_install Darwin/arm64 false
check_install
metadata_publication Darwin/arm64 false

# A directory at the metadata's name is refused, not published into, on either platform.
for platform in Linux/x86_64 Darwin/arm64; do
  begin_case "metadata-directory-${platform/\//-}"
  expect_platform "$platform"
  metadata="$dest/bazelisk/downloads/metadata/bazelbuild/bazel-9.9.9-$expect_metadata"
  mkdir -p -- "$metadata"
  printf 'another invocation owns this directory\n' > "$metadata/unrelated"
  run_install "$platform" false
  check 'a directory at the metadata name is refused' "$(is "$status" 1)"
  check 'the refusal names that directory' \
    "$(contains "$out" "bazel-9.9.9-$expect_metadata is a directory")"
  check 'the directory keeps only what it held, and no staged digest is left anywhere' \
    "$([ "$(ls -A -- "$metadata")" = unrelated ] && [ "$(ls -A -- "${metadata%/*}")" = "${metadata##*/}" ] && echo true || echo false)"
done

begin_case without-diff
run_install Linux/x86_64 false
check_install
check 'bazel-diff is neither installed nor fetched when omitted' \
  "$([ ! -e "$dest/private bin/bazel-diff" ] && ! grep -q bazel-diff "$work/requests" && echo true || echo false)"

# Every other supported platform, Linux/x86_64 being the cases above. Linux asks for bazel-diff
# and Darwin, which has no bazel-diff row, does not.
for platform in Linux/aarch64 Linux/arm64 Darwin/x86_64 Darwin/aarch64 Darwin/arm64; do
  begin_case "row-mapping-${platform/\//-}"
  with_diff=false
  [ "${platform%%/*}" != Linux ] || with_diff=true
  run_install "$platform" "$with_diff"
  check_install
  if [ -n "$expect_diff" ]; then
    check 'bazel-diff uses its row' \
      "$(cmp -s "$work/payloads/$expect_diff" "$dest/private bin/bazel-diff" && [ -x "$dest/private bin/bazel-diff" ] && echo true || echo false)"
  else
    check 'no bazel-diff is installed' "$([ ! -e "$dest/private bin/bazel-diff" ] && echo true || echo false)"
  fi
  check "only the selected platform's metadata is published" \
    "$(is "$(ls -A -- "$dest/bazelisk/downloads/metadata/bazelbuild")" "bazel-9.9.9-$expect_metadata")"
  expected_rows=("bazelisk$expect_suffix" "bazel$expect_suffix")
  [ -z "$expect_diff" ] || expected_rows+=("$expect_diff")
  check 'only the selected rows are fetched' \
    "$(is "$(requested_rows)" "$(printf '%s\n' "${expected_rows[@]}" | sort -u)")"
done

for platform in Darwin/x86_64 Darwin/arm64; do
  begin_case "darwin-bazel-diff-${platform#*/}"
  run_install "$platform" true
  check 'bazel-diff on Darwin fails before installing or fetching' \
    "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -e "$dest/bazelisk" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
  check 'refusal names the missing bazel-diff row' \
    "$(contains "$out" "bazel-diff has no row for Darwin on ${platform#*/}")"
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
  run_install Linux/x86_64 true "$mode"
  printf '9.9.9\n' > "$checkout/.bazelversion"
  check 'a pin mismatch fails before creating install directories or fetching' \
    "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -e "$dest/bazelisk" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
  check 'refusal names both versions' "$(contains "$out" '.bazelversion pins 0.0.0.*row.*9.9.9')"
done

# Only the selected platform's Bazel row is held to .bazelversion.
manifest_override="$work/split-pin.yaml"
begin_case selected-row-pin
run_install Darwin/arm64 false
check "a pin the selected row does not match fails before creating install directories or fetching" \
  "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -e "$dest/bazelisk" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
check 'refusal names the selected row and both versions' \
  "$(contains "$out" '.bazelversion pins 9.9.9 and the bazel-darwin-aarch64 row .* is 8.8.8')"
begin_case selected-row-pin-other-platform
run_install Linux/x86_64
check_install
unset manifest_override

for platform in Linux/ppc64le FreeBSD/x86_64; do
  begin_case "unsupported-${platform/\//-}"
  run_install "$platform"
  check 'an unsupported platform fails before installing or fetching' \
    "$([ "$status" -eq 1 ] && [ ! -e "$dest/private bin" ] && [ ! -s "$work/requests" ] && echo true || echo false)"
  check 'refusal names the unsupported system and machine' \
    "$(contains "$out" "no bazelisk or bazel row for ${platform%%/*} on ${platform#*/}")"
done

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
  run_install Linux/x86_64 true plain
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

# Execute the action's actual install step, as the runner's bash runs it, rather than match
# its source text.
python3 -B - "$repository/.github/actions/setup-bazel/action.yml" "$work/action-run.sh" <<'PY'
import sys
from pathlib import Path

import yaml

action = yaml.safe_load(Path(sys.argv[1]).read_text())
Path(sys.argv[2]).write_text(action["runs"]["steps"][0]["run"])
PY
# run_action <system>/<machine> <bazel-diff input>: the step with the variables the runner
# gives it, from a cwd with the wrong pin, so GITHUB_WORKSPACE decides pin and rows.
run_action() {
  local platform=$1 with_diff=$2
  expect_platform "$platform"
  mkdir -p -- "$dest/runner" "$dest/home"
  status=0
  out=$(
    cd -- "$work/other-checkout" &&
      env -i PATH="$work/bin:$PATH" HOME="$dest/home" TMPDIR="$work/tmp" \
        FIXTURE_PLATFORM="$platform" BOOTSTRAP_EXECUTIONS="$work/executions" \
        CI_TOOLS_GITHUB_BASE="$base/github" CI_TOOLS_GHCR_BASE="$base/ghcr" \
        GITHUB_ACTION_PATH="$repository/.github/actions/setup-bazel" GITHUB_WORKSPACE="$checkout" \
        GITHUB_ENV="$dest/github-env" GITHUB_PATH="$dest/github-path" RUNNER_TEMP="$dest/runner" \
        WITH_BAZEL_DIFF="$with_diff" \
        bash --noprofile --norc -e -o pipefail "$work/action-run.sh" 2>&1
  ) || status=$?
}

# env_value <name>: the value the step's GITHUB_ENV gives <name>, the last line's, as the
# runner reads that file for the job's later steps; empty where the step wrote no such file.
env_value() {
  local line value=''
  [ -e "$dest/github-env" ] || return 0
  while IFS= read -r line; do
    [ "${line%%=*}" != "$1" ] || value=${line#*=}
  done < "$dest/github-env"
  printf '%s' "$value"
}

# action_bin: the directory the step's GITHUB_PATH puts first on the later steps' PATH; empty
# where the step wrote no such file.
action_bin() {
  [ ! -e "$dest/github-path" ] || cat -- "$dest/github-path"
}

# check_action_install: the later steps of the job find, through GITHUB_PATH and GITHUB_ENV, the
# bazelisk and seeded Bazel cache that the platform must select.
check_action_install() {
  local bin home
  bin=$(action_bin)
  home=$(env_value BAZELISK_HOME)
  check 'the install step succeeds' "$(is "$status" 0)"
  check "GITHUB_PATH's directory holds the selected bazelisk as bazel, executable" \
    "$(cmp -s "$work/payloads/bazelisk$expect_suffix" "$bin/bazel" && [ -x "$bin/bazel" ] && echo true || echo false)"
  check 'GITHUB_ENV holds bazelisk downloads to the selected Bazel row' \
    "$(is "$(env_value BAZELISK_VERIFY_SHA256)" "$expect_digest")"
  check "GITHUB_ENV's BAZELISK_HOME holds the verified Bazel and its metadata" \
    "$(cmp -s "$work/payloads/bazel$expect_suffix" "$home/downloads/sha256/$expect_digest/bin/bazel" && printf '%s' "$expect_digest" | cmp -s - "$home/downloads/metadata/bazelbuild/bazel-9.9.9-$expect_metadata" && echo true || echo false)"
  check 'GITHUB_ENV holds a runner-tools key' \
    "$([[ "$(env_value LEGION_RUNNER_TOOLS)" =~ ^[0-9a-f]{64}$ ]] && echo true || echo false)"
}

# check_action_refusal: a refused install fails the step before it writes anything a later
# step reads, and leaves no unverified byte under RUNNER_TEMP.
check_action_refusal() {
  check 'the refused install fails the step before any GITHUB_ENV, GITHUB_PATH or ~/.bazelrc' \
    "$([ "$status" -eq 1 ] && [ ! -e "$dest/github-env" ] && [ ! -e "$dest/github-path" ] && [ ! -e "$dest/home/.bazelrc" ] && echo true || echo false)"
  check 'no unverified file is left under RUNNER_TEMP' "$(only_pinned_files "$dest/runner")"
}

begin_case action-linux
run_action Linux/x86_64 true
check_action_install
check "bazel-diff is installed beside bazel when asked for" \
  "$(cmp -s "$work/payloads/bazel-diff" "$(action_bin)/bazel-diff" && [ -x "$(action_bin)/bazel-diff" ] && echo true || echo false)"

begin_case action-darwin primary-fail bazel-darwin-aarch64
run_action Darwin/arm64 false
check_action_install
check "no bazel-diff is installed when not asked for" \
  "$([ -n "$(action_bin)" ] && [ ! -e "$(action_bin)/bazel-diff" ] && echo true || echo false)"
check 'a primary outage of the Bazel row is served by the verified mirror' \
  "$(contains "$out" 'bazel-darwin-aarch64: ghcr-mirror served the bytes')"

begin_case action-darwin-bazel-diff
run_action Darwin/x86_64 true
check_action_refusal
check 'bazel-diff on Darwin is refused before any fetch' \
  "$([ ! -s "$work/requests" ] && echo true || echo false)"
check 'refusal names the missing bazel-diff row' \
  "$(contains "$out" 'bazel-diff has no row for Darwin on x86_64')"

begin_case action-pin-mismatch
printf '0.0.0\n' > "$checkout/.bazelversion"
run_action Linux/x86_64 false
printf '9.9.9\n' > "$checkout/.bazelversion"
check_action_refusal
check "a pin GITHUB_WORKSPACE's Bazel row does not match is refused before any fetch" \
  "$([ ! -s "$work/requests" ] && echo true || echo false)"
check 'refusal names both versions' "$(contains "$out" '.bazelversion pins 0.0.0.*row.*9.9.9')"

begin_case action-digest-refusal primary-corrupt bazel
run_action Linux/x86_64 false
check_action_refusal
check 'the refusal names the Bazel row and the digest mismatch' \
  "$(contains "$out" 'bazel: the bytes from github-release are not the pinned ones')"

check 'the sourced installer never changes the local caller bazelrc' \
  "$(cmp -s "$work/expected-bazelrc" "$work/home/.bazelrc" && echo true || echo false)"
check 'no bootstrap ever executes a downloaded or cached fixture' \
  "$([ ! -e "$work/executions" ] && echo true || echo false)"
summary 'shared Bazel bootstrap and CI action runtime'
