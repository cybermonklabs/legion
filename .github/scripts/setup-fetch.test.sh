#!/usr/bin/env bash
# Tests for CI setup fetch paths (R1):
#   - install-omp.sh (500 for 60 s with real curl, 404 one request, wrong digest one download)
#   - install-pgdg-key.sh (500 for 60 s with real curl, 404 one request, wrong digest one request
#     and sudo install never runs)
#   - the three push steps' own `run:` text (`.github/workflows/image-candidate.yaml#listener`,
#     `.github/workflows/release-envoy-listener.yaml#docker_push` and its `merge_window_push`)
#     with captured skopeo stderr
#   - the two index steps' own `run:` text (`.github/workflows/release-envoy-listener.yaml#image_index`
#     and its `merge_window_index`) with captured buildx stderr
#
# The two 60-s real-curl cases (install-omp and the PostgreSQL key) run at the same time so the
# harness completes in about 65 s rather than 130 s.
#
# Run from anywhere: .github/scripts/setup-fetch.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
fixtures="$script_dir/testdata/setup-fetch"
stand_in_py="$script_dir/setup-fetch-stand-in.py"
work=$(mktemp -d)
servers=()
trap '[ ${#servers[@]} -eq 0 ] || kill "${servers[@]}" 2>/dev/null || true; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# Build fixture archives: an omp tarball containing bin/omp and a PGDG signing key.
mkdir -p "$work/omp-src/omp-v1.0.0/bin"
printf '#!/usr/bin/env bash\necho "omp 1.0.0"\n' > "$work/omp-src/omp-v1.0.0/bin/omp"
chmod +x "$work/omp-src/omp-v1.0.0/bin/omp"
tar -czf "$work/omp.tar.gz" -C "$work/omp-src" omp-v1.0.0
omp_sha=$(sha256sum "$work/omp.tar.gz" | awk '{print $1}')
printf 'not the pinned omp archive\n' > "$work/omp-wrong.tar.gz"

printf -- '-----BEGIN PGP PUBLIC KEY BLOCK-----\nfixture-pgdg-key\n-----END PGP PUBLIC KEY BLOCK-----\n' > "$work/pgdg.asc"
pgdg_sha=$(sha256sum "$work/pgdg.asc" | awk '{print $1}')
printf 'wrong key bytes\n' > "$work/pgdg-wrong.asc"

OMP_REL_PATH="/example/omp/releases/download/v1.0.0/omp-v1.0.0-linux-x64.tar.gz"
PGDG_REL_PATH="/media/keys/ACCC4CF8.asc"

make_repo_fixture() {
  local dir=$1
  mkdir -p "$dir/packages/daemon/docker"
  printf 'github:example/omp@1.0.0\n' > "$dir/.omp-pin"
  cat > "$dir/packages/daemon/docker/worker.Dockerfile" <<EOF
ARG OMP_SHA256=$omp_sha
ARG PGDG_KEY_SHA256=$pgdg_sha
EOF
}

start_server() {
  local sdir=$1
  mkdir -p "$sdir"
  : > "$sdir/log"
  python3 "$stand_in_py" "$sdir" "$sdir/port" >/dev/null 2>&1 &
  servers+=("$!")
  for _ in $(seq 100); do [ -s "$sdir/port" ] && break; sleep 0.05; done
  server_port=$(cat "$sdir/port")
}

write_routes() {
  local sdir=$1 json=$2
  printf '%s\n' "$json" > "$sdir/routes.json"
}

make_fake_sudo() {
  local bin_dir=$1 log_file=$2
  mkdir -p "$bin_dir"
  : > "$log_file"
  cat > "$bin_dir/sudo" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$*" >> $(printf '%q' "$log_file")
exit 0
SH
  chmod +x "$bin_dir/sudo"
}

# Start the two 60-s real-curl cases in parallel right away so they run concurrently with all the
# fast cases below, then collect their results.
omp60_dir="$work/omp-60s"
make_repo_fixture "$omp60_dir/repo"
mkdir -p "$omp60_dir/rt"
: > "$omp60_dir/github-env"
start_server "$omp60_dir/srv"; omp60_port=$server_port
write_routes "$omp60_dir/srv" "{\"$OMP_REL_PATH\": {\"mode\": \"500-for\", \"seconds\": 60, \"path\": \"$work/omp.tar.gz\"}}"
(
  cd "$omp60_dir/repo"
  set +e
  CI_TOOLS_GITHUB_BASE="http://127.0.0.1:$omp60_port" \
    RUNNER_TEMP="$omp60_dir/rt" GITHUB_ENV="$omp60_dir/github-env" \
    "$script_dir/install-omp.sh" > "$omp60_dir/out" 2>&1
  echo $? > "$omp60_dir/rc"
) &
omp60_pid=$!

pgdg60_dir="$work/pgdg-60s"
make_repo_fixture "$pgdg60_dir/repo"
make_fake_sudo "$pgdg60_dir/bin" "$pgdg60_dir/sudo.log"
start_server "$pgdg60_dir/srv"; pgdg60_port=$server_port
write_routes "$pgdg60_dir/srv" "{\"$PGDG_REL_PATH\": {\"mode\": \"500-for\", \"seconds\": 60, \"path\": \"$work/pgdg.asc\"}}"
(
  cd "$pgdg60_dir/repo"
  set +e
  PATH="$pgdg60_dir/bin:$PATH" CI_TOOLS_URL_BASE="http://127.0.0.1:$pgdg60_port" \
    "$script_dir/install-pgdg-key.sh" > "$pgdg60_dir/out" 2>&1
  echo $? > "$pgdg60_dir/rc"
) &
pgdg60_pid=$!

echo "case: install-omp makes one request on a 404"
d="$work/omp-404"
make_repo_fixture "$d/repo"
mkdir -p "$d/rt"
: > "$d/github-env"
start_server "$d/srv"; p=$server_port
write_routes "$d/srv" "{\"$OMP_REL_PATH\": {\"mode\": \"status\", \"code\": 404}}"
set +e
out=$(cd "$d/repo" && CI_TOOLS_GITHUB_BASE="http://127.0.0.1:$p" \
  RUNNER_TEMP="$d/rt" GITHUB_ENV="$d/github-env" "$script_dir/install-omp.sh" 2>&1)
rc=$?
set -e
check "fails on 404" "$(is "$rc" 1)"
check "makes exactly one request" "$(is "$(grep -c "$OMP_REL_PATH" "$d/srv/log" || true)" 1)"
check "writes nothing to GITHUB_ENV" "$(is "$(cat "$d/github-env")" '')"

echo "case: install-omp refuses an archive of another digest after one download"
d="$work/omp-wrong"
make_repo_fixture "$d/repo"
mkdir -p "$d/rt"
: > "$d/github-env"
start_server "$d/srv"; p=$server_port
write_routes "$d/srv" "{\"$OMP_REL_PATH\": {\"mode\": \"file\", \"path\": \"$work/omp-wrong.tar.gz\"}}"
set +e
out=$(cd "$d/repo" && CI_TOOLS_GITHUB_BASE="http://127.0.0.1:$p" \
  RUNNER_TEMP="$d/rt" GITHUB_ENV="$d/github-env" "$script_dir/install-omp.sh" 2>&1)
rc=$?
set -e
check "fails on digest mismatch" "$(is "$rc" 1)"
check "downloads only once" "$(is "$(grep -c "$OMP_REL_PATH" "$d/srv/log" || true)" 1)"
check "names the sha256 refusal" "$(contains "$out" 'pins '"$omp_sha"', so it is refused')"
check "installs nothing" "$(is "$(cat "$d/github-env")" '')"

echo "case: the PostgreSQL key makes one request on a 404"
d="$work/pgdg-404"
make_repo_fixture "$d/repo"
make_fake_sudo "$d/bin" "$d/sudo.log"
start_server "$d/srv"; p=$server_port
write_routes "$d/srv" "{\"$PGDG_REL_PATH\": {\"mode\": \"status\", \"code\": 404}}"
set +e
out=$(cd "$d/repo" && PATH="$d/bin:$PATH" CI_TOOLS_URL_BASE="http://127.0.0.1:$p" \
  "$script_dir/install-pgdg-key.sh" 2>&1)
rc=$?
set -e
check "fails on 404" "$(is "$rc" 1)"
check "makes exactly one request" "$(is "$(grep -c "$PGDG_REL_PATH" "$d/srv/log" || true)" 1)"
check "runs no sudo install" "$(is "$(cat "$d/sudo.log")" '')"

echo "case: a PostgreSQL key of another digest is refused after one request and nothing is installed"
d="$work/pgdg-wrong"
make_repo_fixture "$d/repo"
make_fake_sudo "$d/bin" "$d/sudo.log"
start_server "$d/srv"; p=$server_port
write_routes "$d/srv" "{\"$PGDG_REL_PATH\": {\"mode\": \"file\", \"path\": \"$work/pgdg-wrong.asc\"}}"
set +e
out=$(cd "$d/repo" && PATH="$d/bin:$PATH" CI_TOOLS_URL_BASE="http://127.0.0.1:$p" \
  "$script_dir/install-pgdg-key.sh" 2>&1)
rc=$?
set -e
check "fails on digest mismatch" "$(is "$rc" 1)"
check "makes exactly one request" "$(is "$(grep -c "$PGDG_REL_PATH" "$d/srv/log" || true)" 1)"
check "runs no sudo install" "$(is "$(cat "$d/sudo.log")" '')"

# Helpers for running workflow steps' own `run:` text under a stand-in clock + stand-in skopeo/docker.
step_run_text() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys, yaml
wf_path, job_id, step_name = sys.argv[1:4]
doc = yaml.safe_load(open(wf_path, encoding="utf-8"))
for step in doc["jobs"][job_id]["steps"]:
    if step.get("name") == step_name:
        print(step["run"])
        sys.exit(0)
sys.exit(f"step {step_name!r} not found in {wf_path}#{job_id}")
PY
}

candidate_run=$(step_run_text "$repo_root/.github/workflows/image-candidate.yaml" listener "Push the candidate")
listener_push_run=$(step_run_text "$repo_root/.github/workflows/release-envoy-listener.yaml" docker_push "Push the archive by its digest")
merge_push_run=$(step_run_text "$repo_root/.github/workflows/release-envoy-listener.yaml" merge_window_push "Push the archive by its digest")
index_run=$(step_run_text "$repo_root/.github/workflows/release-envoy-listener.yaml" image_index "Create the image index")
merge_index_run=$(step_run_text "$repo_root/.github/workflows/release-envoy-listener.yaml" merge_window_index "Create the image index")

# Stand-in frozen clock + stand-in skopeo/docker for the workflow step tests.
manifest_body='{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}'
printf '%s' "$manifest_body" > "$work/manifest.json"
manifest_hex=$(sha256sum "$work/manifest.json" | awk '{print $1}')
printf '{"schemaVersion":2,"other":true}' > "$work/manifest-wrong.json"
index_hex=$(printf 'a%.0s' $(seq 64))

setup_step_harness() {
  local sdir=$1
  mkdir -p "$sdir/bin" "$sdir/state" "$sdir/rt"
  date +%s > "$sdir/state/clock-frozen"
  echo 0 > "$sdir/state/clock-offset"
  : > "$sdir/state/pauses"
  : > "$sdir/state/inspect.log"
  : > "$sdir/state/copy.log"
  : > "$sdir/state/create.log"
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\n' "$sdir/state"
    cat <<'SH'
offset=$(cat "$state/clock-offset" 2>/dev/null || echo 0)
echo "$1" >> "$state/pauses"
echo "$((offset + ${1%%.*}))" > "$state/clock-offset.next"
mv "$state/clock-offset.next" "$state/clock-offset"
SH
  } > "$sdir/bin/sleep"
  {
    printf '#!/usr/bin/env bash\nstate=%q\nreal_date=%q\n' "$sdir/state" "$(command -v date)"
    cat <<'SH'
if [ "$*" = +%s ]; then
  echo $(($(cat "$state/clock-frozen") + $(cat "$state/clock-offset" 2>/dev/null || echo 0)))
else
  exec "$real_date" "$@"
fi
SH
  } > "$sdir/bin/date"
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\n' "$sdir/state"
    cat <<'SH'
case ${1:-} in
  copy)
    printf '%s\n' "$*" >> "$state/copy.log"
    exit 0
    ;;
  inspect)
    now=$(date +%s)
    printf '%s %s\n' "$now" "$*" >> "$state/inspect.log"
    line=$(head -n 1 "$state/inspect.plan")
    if [ "$(wc -l < "$state/inspect.plan")" -gt 1 ]; then
      tail -n +2 "$state/inspect.plan" > "$state/inspect.plan.next"
      mv "$state/inspect.plan.next" "$state/inspect.plan"
    fi
    case $line in
      ok\ *) cat "${line#ok }" ;;
      err\ *) cat "${line#err }" >&2; exit 1 ;;
      outage\ *)
        read -r _ secs fixture okfile <<<"$line"
        [ -f "$state/outage-from" ] || echo "$now" > "$state/outage-from"
        first=$(<"$state/outage-from")
        if [ $((now - first)) -lt "$secs" ]; then
          cat "$fixture" >&2
          exit 1
        fi
        cat "$okfile"
        ;;
    esac
    ;;
esac
SH
  } > "$sdir/bin/skopeo"
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\nindex_hex=%q\n' "$sdir/state" "$index_hex"
    cat <<'SH'
if [ "${1:-} ${2:-} ${3:-}" = "buildx imagetools create" ]; then
  printf '%s\n' "$*" >> "$state/create.log"
  shift 3
  meta=''
  while [ $# -gt 0 ]; do
    if [ "$1" = --metadata-file ]; then meta=$2; shift 2; else shift; fi
  done
  [ -z "$meta" ] || printf '{"containerimage.descriptor":{"digest":"sha256:%s"}}\n' "$index_hex" > "$meta"
  exit 0
fi
if [ "${1:-} ${2:-} ${3:-}" = "buildx imagetools inspect" ]; then
  now=$(date +%s)
  printf '%s %s\n' "$now" "$*" >> "$state/inspect.log"
  line=$(head -n 1 "$state/inspect.plan")
  if [ "$(wc -l < "$state/inspect.plan")" -gt 1 ]; then
    tail -n +2 "$state/inspect.plan" > "$state/inspect.plan.next"
    mv "$state/inspect.plan.next" "$state/inspect.plan"
  fi
  case $line in
    ok) printf 'Name: %s\nDigest: sha256:%s\n' "${@: -1}" "$index_hex" ;;
    err\ *) cat "${line#err }" >&2; exit 1 ;;
  esac
  exit 0
fi
echo "unexpected docker call: $*" >&2
exit 2
SH
  } > "$sdir/bin/docker"
  chmod +x "$sdir/bin/sleep" "$sdir/bin/date" "$sdir/bin/skopeo" "$sdir/bin/docker"
}

make_candidate_oci() {
  local rt=$1
  mkdir -p "$rt/oci/amd64" "$rt/oci-src"
  printf '{"manifests":[{"digest":"sha256:%s"}]}\n' "$manifest_hex" > "$rt/oci-src/index.json"
  tar -cf "$rt/oci/amd64/envoy.oci.tar" -C "$rt/oci-src" index.json
}

echo "case: the candidate's manifest read makes one read on manifest unknown"
d="$work/cand-unknown"
setup_step_harness "$d"
make_candidate_oci "$d/rt"
printf 'err %s\n' "$fixtures/skopeo-manifest-unknown.stderr" > "$d/state/inspect.plan"
set +e
out=$(PATH="$d/bin:$PATH" HEAD_SHA="$(printf '1%.0s' $(seq 40))" LEGS=1 \
  IMAGE=ghcr.io/cybermonklabs/legion/envoy RUNNER_TEMP="$d/rt" GITHUB_STEP_SUMMARY="$d/summary" \
  bash -euo pipefail -c "$candidate_run" 2>&1)
rc=$?
set -e
check "fails on manifest unknown" "$(is "$rc" 1)"
check "makes exactly one skopeo inspect read with no sleep" \
  "$(is "$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$(cat "$d/state/pauses")" '1|')"

echo "case: a listener push's manifest read makes one read on a denial"
for label in docker_push merge_window_push; do
  d="$work/listener-denied-$label"
  setup_step_harness "$d"
  mkdir -p "$d/rt/digests"
  : > "$d/rt/digests/$manifest_hex"
  printf 'err %s\n' "$fixtures/skopeo-denied-creds.stderr" > "$d/state/inspect.plan"
  step_text=$listener_push_run
  [ "$label" = docker_push ] || step_text=$merge_push_run
  set +e
  out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
    ARCHIVE="$d/envoy.oci.tar" RUNNER_TEMP="$d/rt" \
    bash -euo pipefail -c "$step_text" 2>&1)
  rc=$?
  set -e
  check "$label fails on denial after one inspect read with no sleep" \
    "$(is "$rc|$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$(cat "$d/state/pauses")" '1|1|')"
done

echo "case: a manifest read that fails once with a 502 reads again and the digest check runs"
d="$work/push-502-ok"
setup_step_harness "$d"
mkdir -p "$d/rt/digests"
: > "$d/rt/digests/$manifest_hex"
printf 'err %s\nok %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest.json" > "$d/state/inspect.plan"
set +e
out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
  ARCHIVE="$d/envoy.oci.tar" RUNNER_TEMP="$d/rt" \
  bash -euo pipefail -c "$listener_push_run" 2>&1)
rc=$?
set -e
check "recovers on second inspect read after 502 with matching digest" \
  "$(is "$rc|$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$(tr '\n' ' ' < "$d/state/pauses")" '0|2|5 ')"
# And verify the sha256 digest check actually fails when the read-back bytes do not match.
d="$work/push-502-mismatch"
setup_step_harness "$d"
mkdir -p "$d/rt/digests"
: > "$d/rt/digests/$manifest_hex"
printf 'err %s\nok %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest-wrong.json" > "$d/state/inspect.plan"
set +e
out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
  ARCHIVE="$d/envoy.oci.tar" RUNNER_TEMP="$d/rt" \
  bash -euo pipefail -c "$listener_push_run" 2>&1)
rc=$?
set -e
check "digest check fails when read-back manifest bytes differ from pinned digest" \
  "$(is "$rc|$(contains "$out" 'the registry holds sha256:')" '1|true')"

echo "case: a manifest read outlasts a 60-s outage"
d="$work/push-60s"
setup_step_harness "$d"
mkdir -p "$d/rt/digests"
: > "$d/rt/digests/$manifest_hex"
printf 'outage 60 %s %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest.json" > "$d/state/inspect.plan"
set +e
out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
  ARCHIVE="$d/envoy.oci.tar" RUNNER_TEMP="$d/rt" \
  bash -euo pipefail -c "$listener_push_run" 2>&1)
rc=$?
set -e
span=$(awk 'NR == 1 { a = $1 } { b = $1 } END { print b - a }' "$d/state/inspect.log")
check "succeeds on fifth attempt at 75 stand-in seconds" \
  "$(is "$rc|$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$span|$(tr '\n' ' ' < "$d/state/pauses")" '0|5|75|5 10 20 40 ')"

echo "case: an index step's inspect makes one read on manifest unknown"
for label in image_index merge_window_index; do
  d="$work/index-unknown-$label"
  setup_step_harness "$d"
  mkdir -p "$d/rt/digests"
  : > "$d/rt/digests/$(printf '1%.0s' $(seq 64))"
  : > "$d/rt/digests/$(printf '2%.0s' $(seq 64))"
  : > "$d/github-output"
  printf 'err %s\n' "$fixtures/buildx-manifest-unknown.stderr" > "$d/state/inspect.plan"
  step_text=$index_run
  [ "$label" = image_index ] || step_text=$merge_index_run
  set +e
  out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
    SHA="$(printf '3%.0s' $(seq 40))" RUNNER_TEMP="$d/rt" GITHUB_OUTPUT="$d/github-output" \
    bash -euo pipefail -c "$step_text" 2>&1)
  rc=$?
  set -e
  check "$label fails after one inspect read with no sleep" \
    "$(is "$rc|$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$(cat "$d/state/pauses")" '1|1|')"
done

echo "case: an index step's inspect reads again after a 502"
for label in image_index merge_window_index; do
  d="$work/index-502-$label"
  setup_step_harness "$d"
  mkdir -p "$d/rt/digests"
  : > "$d/rt/digests/$(printf '1%.0s' $(seq 64))"
  : > "$d/rt/digests/$(printf '2%.0s' $(seq 64))"
  : > "$d/github-output"
  printf 'err %s\nok\n' "$fixtures/buildx-502-default.stderr" > "$d/state/inspect.plan"
  step_text=$index_run
  [ "$label" = image_index ] || step_text=$merge_index_run
  set +e
  out=$(PATH="$d/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
    SHA="$(printf '3%.0s' $(seq 40))" RUNNER_TEMP="$d/rt" GITHUB_OUTPUT="$d/github-output" \
    bash -euo pipefail -c "$step_text" 2>&1)
  rc=$?
  set -e
  check "$label succeeds on second inspect read after 502 without recreating index" \
    "$(is "$rc|$(wc -l < "$d/state/inspect.log" | tr -d ' ')|$(wc -l < "$d/state/create.log" | tr -d ' ')" '0|2|1')"
done

# Collect the two parallel 60-s real-curl cases.
wait "$omp60_pid" "$pgdg60_pid" || true

echo "case: install-omp outlasts 500 for 60 s"
rc=$(cat "$omp60_dir/rc")
check "real curl outlasts 500 for 60 s and installs omp" "$(is "$rc" 0)"
check "sent multiple requests across the 60-s outage" \
  "$([ "$(grep -c "$OMP_REL_PATH" "$omp60_dir/srv/log" || true)" -ge 6 ] && echo true || echo false)"
check "wrote LEGION_TEST_OMP to GITHUB_ENV" "$(contains "$(cat "$omp60_dir/github-env")" '^LEGION_TEST_OMP=')"

echo "case: the PostgreSQL key outlasts 500 for 60 s"
rc=$(cat "$pgdg60_dir/rc")
check "real curl outlasts 500 for 60 s and installs the key" "$(is "$rc" 0)"
check "sent multiple requests across the 60-s outage" \
  "$([ "$(grep -c "$PGDG_REL_PATH" "$pgdg60_dir/srv/log" || true)" -ge 6 ] && echo true || echo false)"
check "installed the verified key with sudo install" \
  "$(contains "$(cat "$pgdg60_dir/sudo.log")" 'install -m 0644 .* /etc/apt/keyrings/pgdg.asc$')"

summary "setup-fetch.test.sh"
