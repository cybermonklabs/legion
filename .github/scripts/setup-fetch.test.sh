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
#   - pull-test-images.sh (an EOF pulled again, a 60-s outage outlasted, a fault that never ends
#     stopped within 120 s, manifest unknown, a denial and a digest mismatch one pull) with
#     captured Docker stderr, under a stand-in docker and clock
#   - install-noble-packages.sh (zsh and tmux on amd64 and arm64 from a local pool with no index
#     read, a changed pin refused before dpkg, a tool that runs not fetched) through ci-tools.sh's
#     CI_TOOLS_URL_BASE seam, under stand-in dpkg, sudo, apt-get, zsh and tmux
#   - install-frozen-bun.sh (a stalled first attempt cut at its bound and tried again, an
#     out-of-date frozen lockfile and a 404 one attempt, a 503 tried again, the extra arguments
#     passed on) with captured Bun stderr, under a stand-in bun
#   - first-try-cut.sh (a cut only on the runner's timeout line of its own first step and limit, in
#     the trace of a stand-in runner found through its Runner.Worker or through the runner's home;
#     a refusal that names what it could not read), and the guards and the dashboard's second read
#     of `.github/workflows/dispatch-browser.yaml#shard` after a binaries read that timed out and
#     recovered, under a stand-in API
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
  : > "$sdir/state/pull.log"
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
if [ "${1:-}" = pull ]; then
  now=$(date +%s)
  printf '%s %s\n' "$now" "$*" >> "$state/pull.log"
  line=$(head -n 1 "$state/pull.plan")
  if [ "$(wc -l < "$state/pull.plan")" -gt 1 ]; then
    tail -n +2 "$state/pull.plan" > "$state/pull.plan.next"
    mv "$state/pull.plan.next" "$state/pull.plan"
  fi
  case $line in
    ok) printf 'Status: Downloaded newer image for %s\n' "$2" ;;
    err\ *) cat "${line#err }" >&2; exit 1 ;;
    outage\ *)
      read -r _ secs fixture <<<"$line"
      [ -f "$state/pull-outage-from" ] || echo "$now" > "$state/pull-outage-from"
      if [ $((now - $(<"$state/pull-outage-from"))) -lt "$secs" ]; then
        cat "$fixture" >&2
        exit 1
      fi
      printf 'Status: Downloaded newer image for %s\n' "$2"
      ;;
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

# pull-test-images.sh under the stand-in docker and clock above: each pull is logged at the
# stand-in second it starts, and the lines of state/pull.plan answer the pulls in turn, the last
# line every later one: `ok`, `err <stderr fixture>`, or `outage <seconds> <stderr fixture>`
# (that stderr until <seconds> after the first pull, then the image).
pull_image=ghcr.io/cybermonklabs/legion/ci@sha256:2358fcba361ed2233a5ed81b5fe4ca779ccb304120ce531a3bf51c0ed7e2bc11
run_pull() {
  local sdir=$1
  set +e
  out=$(cd "$sdir" && PATH="$sdir/bin:$PATH" CONSTS='' IMAGES="$pull_image" \
    "$script_dir/pull-test-images.sh" 2>&1)
  rc=$?
  set -e
}
pulls() { wc -l < "$1/state/pull.log" | tr -d ' '; }
pull_span() { awk 'NR == 1 { a = $1 } { b = $1 } END { print b - a }' "$1/state/pull.log"; }

# The daemon's EOF answers of jobs 143629030822 and 143639235624.
echo "case: a pull that fails once with unexpected EOF passes with 2 pulls"
for job in 143629030822 143639235624; do
  d="$work/pull-eof-$job"
  setup_step_harness "$d"
  printf 'err %s\nok\n' "$fixtures/docker-pull-job-$job.stderr" > "$d/state/pull.plan"
  run_pull "$d"
  check "job $job's EOF: passes on its second pull" "$(is "$rc|$(pulls "$d")" '0|2')"
  check "job $job's EOF: logs the daemon's answer" \
    "$(contains "$out" '^docker pull: Error response from daemon: .*: EOF$')"
done

# The daemon's client timeouts of jobs 141735185798 and 144549154697, for 60 stand-in seconds.
echo "case: a registry that fails for 60 s and then serves the image passes"
for job in 141735185798 144549154697; do
  d="$work/pull-60s-$job"
  setup_step_harness "$d"
  printf 'outage 60 %s\n' "$fixtures/docker-pull-job-$job.stderr" > "$d/state/pull.plan"
  run_pull "$d"
  check "job $job's timeout: passes on its fifth pull, 75 stand-in seconds after its first" \
    "$(is "$rc|$(pulls "$d")|$(pull_span "$d")|$(tr '\n' ' ' < "$d/state/pauses")" '0|5|75|5 10 20 40 ')"
done

echo "case: a registry that never serves the image stops within 2 minutes"
d="$work/pull-never"
setup_step_harness "$d"
printf 'outage 100000 %s\n' "$fixtures/docker-pull-job-143639235624.stderr" > "$d/state/pull.plan"
run_pull "$d"
check "fails after its sixth pull, 115 stand-in seconds after its first" \
  "$(is "$rc|$(pulls "$d")|$(pull_span "$d")|$(tr '\n' ' ' < "$d/state/pauses")" '1|6|115|5 10 20 40 40 ')"

echo "case: manifest unknown makes 1 pull"
d="$work/pull-unknown"
setup_step_harness "$d"
printf 'err %s\n' "$fixtures/docker-pull-manifest-unknown.stderr" > "$d/state/pull.plan"
run_pull "$d"
check "fails after one pull with no wait" "$(is "$rc|$(pulls "$d")|$(cat "$d/state/pauses")" '1|1|')"

echo "case: a denial makes 1 pull"
d="$work/pull-denied"
setup_step_harness "$d"
printf 'err %s\n' "$fixtures/docker-pull-no-package.stderr" > "$d/state/pull.plan"
run_pull "$d"
check "fails after one pull with no wait" "$(is "$rc|$(pulls "$d")|$(cat "$d/state/pauses")" '1|1|')"

echo "case: a digest that does not match makes 1 pull"
for answer in manifest-mismatch layer-mismatch; do
  d="$work/pull-$answer"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/docker-pull-$answer.stderr" > "$d/state/pull.plan"
  run_pull "$d"
  check "$answer: fails after one pull with no wait" \
    "$(is "$rc|$(pulls "$d")|$(cat "$d/state/pauses")" '1|1|')"
done

# install-noble-packages.sh against a local pool reached through ci-tools.sh's CI_TOOLS_URL_BASE
# seam, with stand-in dpkg, sudo, apt-get, zsh and tmux first on PATH. The real packages' bytes
# are not in this repository, so the pool serves a stand-in file at each pinned path under both
# mirrors' paths, and the script runs as a copy, beside ci-tools.sh, whose pins are those files'
# digests: every other byte of the copy is the script's own.
noble="$work/noble"
mkdir -p "$noble/pool" "$noble/scripts"
ln -s "$script_dir/ci-tools.sh" "$noble/scripts/ci-tools.sh"
cp "$script_dir/install-noble-packages.sh" "$noble/scripts/install-noble-packages.sh"
noble_routes='{'
while read -r _ pin path; do
  file="$noble/pool/${path##*/}"
  printf 'stand-in for %s\n' "${path##*/}" > "$file"
  served=$(sha256sum "$file")
  sed -i "s/$pin/${served%% *}/" "$noble/scripts/install-noble-packages.sh"
  for mirror in ubuntu ubuntu-ports; do
    noble_routes+="\"/$mirror/$path\": {\"mode\": \"file\", \"path\": \"$file\"}, "
  done
done < <(grep -E '^(zsh|tmux) [0-9a-f]{64} pool/' "$script_dir/install-noble-packages.sh")
noble_routes="${noble_routes%, }}"

# noble_run <dir> <tool> <arch> [<script>]: runs the script (the copy above by default) for <tool>
# on a runner whose dpkg answers <arch>. The stand-in dpkg logs each call and marks <tool> installed
# when it installs that tool's own package; the stand-in zsh and tmux run once marked so.
noble_run() {
  local d=$1 tool=$2 arch=$3 script=${4:-$noble/scripts/install-noble-packages.sh} name
  mkdir -p "$d/bin" "$d/state" "$d/rt"
  : > "$d/state/dpkg.log"
  : > "$d/state/sudo.log"
  : > "$d/state/apt.log"
  {
    printf '#!/usr/bin/env bash\nstate=%q\narch=%q\n' "$d/state" "$arch"
    cat <<'SH'
printf '%s\n' "$*" >> "$state/dpkg.log"
if [ "$1" = --print-architecture ]; then
  echo "$arch"
  exit 0
fi
for arg in "$@"; do
  case ${arg##*/} in
    zsh_*) : > "$state/zsh-installed" ;;
    tmux_*) : > "$state/tmux-installed" ;;
  esac
done
SH
  } > "$d/bin/dpkg"
  printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >> %q\nexec "$@"\n' "$d/state/sudo.log" > "$d/bin/sudo"
  for name in apt-get apt; do
    printf '#!/usr/bin/env bash\nprintf "%s %%s\\n" "$*" >> %q\nexit 1\n' "$name" "$d/state/apt.log" > "$d/bin/$name"
  done
  printf '#!/usr/bin/env bash\n[ -e %q ] || exit 127\necho "zsh 5.9 (stand-in)"\n' "$d/state/zsh-installed" > "$d/bin/zsh"
  printf '#!/usr/bin/env bash\n[ -e %q ] || exit 127\necho "tmux 3.4 (stand-in)"\n' "$d/state/tmux-installed" > "$d/bin/tmux"
  chmod +x "$d/bin/"*
  start_server "$d/srv"
  write_routes "$d/srv" "$noble_routes"
  set +e
  out=$(PATH="$d/bin:$PATH" CI_TOOLS_URL_BASE="http://127.0.0.1:$server_port" RUNNER_TEMP="$d/rt" \
    "$script" "$tool" 2>&1)
  rc=$?
  set -e
}
noble_requests() { awk '{ print $3 }' "$1/srv/log" | tr '\n' ' '; }
noble_installs() { sed -n 's/^-G -i //p' "$1/state/dpkg.log" | tr ' ' '\n' | sed 's|.*/||' | tr '\n' ' '; }
# The dpkg -i call goes through sudo where the harness does not run as root, as on a runner.
noble_sudo() { if [ "$(id -u)" -eq 0 ]; then is "$(cat "$1/state/sudo.log")" ''; else contains "$(cat "$1/state/sudo.log")" '^dpkg -G -i '; fi; }

# noble_installs_case <tool> <arch> <mirror path> <pool path>...: the case's checks.
noble_installs_case() {
  local tool=$1 arch=$2 mirror=$3 path want_requests='' want_installs=''
  shift 3
  for path in "$@"; do
    want_requests+="/$mirror/$path "
    want_installs+="${path##*/} "
  done
  d="$work/noble-$tool-$arch"
  noble_run "$d" "$tool" "$arch"
  check "$tool on $arch: succeeds and runs the installed $tool" \
    "$(is "$rc|$(contains "$out" "^$tool [0-9.]* (stand-in)$")" '0|true')"
  check "$tool on $arch: requests the pinned packages from the $mirror pool, and nothing else" \
    "$(is "$(noble_requests "$d")" "$want_requests")"
  check "$tool on $arch: runs no apt-get or apt" "$(is "$(cat "$d/state/apt.log")" '')"
  check "$tool on $arch: installs those packages in one dpkg call" "$(is "$(noble_installs "$d")" "$want_installs")"
  check "$tool on $arch: installs them through sudo" "$(noble_sudo "$d")"
}

echo "case: zsh on amd64 installs the pinned packages and reads no index"
noble_installs_case zsh amd64 ubuntu \
  pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb pool/main/z/zsh/zsh_5.9-6ubuntu2_amd64.deb

echo "case: zsh on arm64 installs the pinned packages and reads no index"
noble_installs_case zsh arm64 ubuntu-ports \
  pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb pool/main/z/zsh/zsh_5.9-6ubuntu2_arm64.deb

echo "case: tmux on amd64 installs the pinned packages and reads no index"
noble_installs_case tmux amd64 ubuntu \
  pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_amd64.deb \
  pool/main/libu/libutempter/libutempter0_1.2.1-3build1_amd64.deb pool/main/t/tmux/tmux_3.4-1build1_amd64.deb

echo "case: tmux on arm64 installs the pinned packages and reads no index"
noble_installs_case tmux arm64 ubuntu-ports \
  pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_arm64.deb \
  pool/main/libu/libutempter/libutempter0_1.2.1-3build1_arm64.deb pool/main/t/tmux/tmux_3.4-1build1_arm64.deb

# One hex digit of one pin changed, as a pin that no longer names the bytes the pool serves.
echo "case: a changed pin fails before dpkg"
for changed in zsh:amd64:zsh_5.9-6ubuntu2_amd64.deb tmux:arm64:tmux_3.4-1build1_arm64.deb; do
  IFS=: read -r tool arch package <<<"$changed"
  d="$work/noble-changed-$tool"
  mkdir -p "$d/scripts"
  ln -s "$script_dir/ci-tools.sh" "$d/scripts/ci-tools.sh"
  pin=$(sed -n "s|^$tool \([0-9a-f]\{64\}\) pool/.*/$package\$|\1|p" "$noble/scripts/install-noble-packages.sh")
  case $pin in 0*) other=1 ;; *) other=0 ;; esac
  sed "s/$pin/$other${pin:1}/" "$noble/scripts/install-noble-packages.sh" > "$d/scripts/install-noble-packages.sh"
  chmod +x "$d/scripts/install-noble-packages.sh"
  noble_run "$d" "$tool" "$arch" "$d/scripts/install-noble-packages.sh"
  check "$tool on $arch: fails naming $package, and dpkg installs nothing" \
    "$(is "$rc|$(contains "$out" "$package is not the package its pin $other${pin:1} names")|$(noble_installs "$d")" '1|true|')"
  check "$tool on $arch: $tool is not installed" "$(is "$(ls "$d/state/$tool-installed" 2>/dev/null)" '')"
done

echo "case: a tool that runs is not fetched"
for tool in zsh tmux; do
  d="$work/noble-runs-$tool"
  mkdir -p "$d/state"
  : > "$d/state/$tool-installed"
  noble_run "$d" "$tool" amd64
  check "$tool: uses the runner's $tool with no request and no dpkg call" \
    "$(is "$rc|$(contains "$out" "^Using the runner's $tool: ")|$(noble_requests "$d")|$(cat "$d/state/dpkg.log")" '0|true||')"
done

# install-frozen-bun.sh under a stand-in bun first on PATH, which logs each call (the second it
# starts, its directory and its arguments) and answers the calls in turn from the lines of
# state/bun.plan, the last line every later call: `ok`, `stall` (it sleeps until the attempt's
# bound ends it), or `err <stderr fixture>` (Bun's own captured text, exit 1).
bun_harness() {
  local sdir=$1
  mkdir -p "$sdir/bin" "$sdir/state" "$sdir/project"
  : > "$sdir/state/bun.log"
  {
    printf '#!/usr/bin/env bash\nstate=%q\n' "$sdir/state"
    cat <<'SH'
printf '%s\t%s\t%s\n' "$(date +%s.%N)" "$PWD" "$*" >> "$state/bun.log"
line=$(head -n 1 "$state/bun.plan")
if [ "$(wc -l < "$state/bun.plan")" -gt 1 ]; then
  tail -n +2 "$state/bun.plan" > "$state/bun.plan.next"
  mv "$state/bun.plan.next" "$state/bun.plan"
fi
case $line in
  ok) echo '1 package installed' ;;
  stall) exec sleep 600 ;;
  err\ *) cat "${line#err }" >&2; exit 1 ;;
esac
SH
  } > "$sdir/bin/bun"
  chmod +x "$sdir/bin/bun"
}
# run_install <dir> <seconds> [<bun install argument>...]: the wrapper, started in <dir>/project.
run_install() {
  local sdir=$1
  shift
  set +e
  out=$(cd "$sdir/project" && PATH="$sdir/bin:$PATH" "$script_dir/install-frozen-bun.sh" "$@" 2>&1)
  rc=$?
  set -e
}
bun_calls() { wc -l < "$1/state/bun.log" | tr -d ' '; }

echo "case: a stalled first attempt is cut at its bound and the second passes"
d="$work/bun-stall"
bun_harness "$d"
printf 'stall\nok\n' > "$d/state/bun.plan"
run_install "$d" 1
check "passes on its second attempt" "$(is "$rc|$(bun_calls "$d")" '0|2')"
# The second attempt starts once the first's 1-s bound has cut it, and before the bound and its
# 5-s kill grace have passed: the stalled attempt held the step no longer than its bound allows.
check "the second attempt starts at least 1 s and less than 6 s after the first" \
  "$(awk -F '\t' 'NR == 1 { a = $1 } NR == 2 { gap = $1 - a } END { print (gap >= 1 && gap < 6) ? "true" : "false" }' "$d/state/bun.log")"
check "says the attempt reached its bound and is tried again" \
  "$(contains "$out" '^::warning::bun install --frozen-lockfile will retry: the attempt reached its 1 s time limit\.$')"

echo "case: a frozen lockfile is not tried again"
d="$work/bun-frozen"
bun_harness "$d"
printf 'err %s\nok\n' "$fixtures/bun-install-frozen.stderr" > "$d/state/bun.plan"
run_install "$d" 30
check "fails after one attempt" "$(is "$rc|$(bun_calls "$d")" '1|1')"
check "names the out-of-date lockfile" \
  "$(contains "$out" '^::error::bun install --frozen-lockfile failed on attempt 1 of 2 (exit 1): the frozen lockfile is out of date\.$')"

echo "case: a 404 from the registry is not tried again"
d="$work/bun-404"
bun_harness "$d"
printf 'err %s\nok\n' "$fixtures/bun-install-404.stderr" > "$d/state/bun.plan"
run_install "$d" 30
check "fails after one attempt" "$(is "$rc|$(bun_calls "$d")" '1|1')"
check "prints Bun's 404 line and no retry" \
  "$(is "$(contains "$out" ' - 404$')|$(contains "$out" 'will retry')" 'true|false')"

echo "case: a 503 is tried again"
d="$work/bun-503-once"
bun_harness "$d"
printf 'err %s\nok\n' "$fixtures/bun-install-503.stderr" > "$d/state/bun.plan"
run_install "$d" 30
check "a 503 once passes on the second attempt" "$(is "$rc|$(bun_calls "$d")" '0|2')"
check "says Bun's answer is a transient registry error" \
  "$(contains "$out" '^::warning::bun install --frozen-lockfile will retry: Bun reported a transient registry error\.$')"
d="$work/bun-503-twice"
bun_harness "$d"
printf 'err %s\n' "$fixtures/bun-install-503.stderr" > "$d/state/bun.plan"
run_install "$d" 30
check "a 503 on both attempts fails after the second" "$(is "$rc|$(bun_calls "$d")" '1|2')"

echo "case: the extra arguments reach bun"
d="$work/bun-arguments"
bun_harness "$d"
printf 'ok\n' > "$d/state/bun.plan"
run_install "$d" 30 --ignore-scripts --filter './' --filter './packages/contracts'
check "passes in one attempt" "$(is "$rc|$(bun_calls "$d")" '0|1')"
check "bun gets the frozen install and each argument after the seconds, in order" \
  "$(is "$(cut -f 3 "$d/state/bun.log")" 'install --frozen-lockfile --ignore-scripts --filter ./ --filter ./packages/contracts')"
check "bun runs in the directory the wrapper was started in" \
  "$(is "$(cut -f 2 "$d/state/bun.log")" "$(cd "$d/project" && pwd)")"

# first-try-cut.sh, and the dashboard's guard and second read of dispatch-browser.yaml's shard job,
# against a stand-in runner: a runner directory with a bin/Runner.Worker and a trace
# _diag/Worker_20261204-163610-utc.log whose lines take the shapes job 145183092049's trace held
# (its lines 189 and 3066): a step's script text as a JSON string, the two guards' own here, and
# the timeout of the step `Sleep past its limit, first try`, verbatim, beside the timeout lines a
# case adds in that shape. The script finds the trace as on a runner, through a stand-in /proc whose
# <pid>/exe links to bin/Runner.Worker (FIRST_TRY_CUT_PROC), or as in a container job, which sees
# none of the runner's processes, through the runner's home alone (FIRST_TRY_CUT_RUNNER_HOME).
browser_wf="$repo_root/.github/workflows/dispatch-browser.yaml"
# step_field <job> <step id or name> <field>: that field of a step of dispatch-browser.yaml, with
# dispatch-browser, a calling job's id, for ${{ inputs.job }}.
step_field() {
  python3 - "$browser_wf" "$1" "$2" "$3" <<'PY'
import sys
import yaml

wf, job, which, field = sys.argv[1:5]
for step in yaml.safe_load(open(wf, encoding="utf-8"))["jobs"][job]["steps"]:
    if which in (step.get("id"), step.get("name")):
        print(str(step.get(field, "")).replace("${{ inputs.job }}", "dispatch-browser"))
        sys.exit(0)
sys.exit(f"no step {which!r} in {wf}#{job}")
PY
}
binaries_guard=$(step_field shard binaries-cut run)
dashboard_guard=$(step_field shard dashboard-cut run)
dashboard_second_if=$(step_field shard "Download the dashboard again, after a first attempt that did not complete" if)
dashboard_second=$(step_field shard "Download the dashboard again, after a first attempt that did not complete" run)
binaries_line="The action 'Download the binaries, first read' has timed out after 2 minutes."
dashboard_line="The action 'Download the dashboard, first read' has timed out after 2 minutes."

# cut_runner <dir> <timeout line>...: the stand-in runner of a case, its directory under <dir>/home
# and its Runner.Listener and Runner.Worker in <dir>/proc, its trace holding each line given, and
# <dir>/output the guard's empty output file.
cut_runner() {
  local d=$1 runner="$1/home/cached/2.338.2" text line
  shift
  mkdir -p "$runner/bin" "$runner/_diag" "$d/proc/1957" "$d/proc/1976" "$d/no-home" "$d/no-proc"
  : > "$runner/bin/Runner.Worker"
  ln -s "$runner/bin/Runner.Listener" "$d/proc/1957/exe"
  ln -s "$runner/bin/Runner.Worker" "$d/proc/1976/exe"
  {
    for text in "$binaries_guard" "$dashboard_guard"; do
      printf '              "lit": %s\n' "$(jq -n --arg s "$text" '$s')"
    done
    printf '%s\n' "    \"The action 'Sleep past its limit, first try' has timed out after 1 minutes.\""
    for line in "$@"; do
      printf '    %s\n' "$(jq -n --arg s "$line" '$s')"
    done
  } > "$runner/_diag/Worker_20261204-163610-utc.log"
  : > "$d/output"
}
# run_cut <dir> <display name> <minutes> [<proc> <runner home>]: first-try-cut.sh against the case's
# stand-in runner, found through <dir>/proc unless named; sets out and rc.
run_cut() {
  set +e
  out=$(FIRST_TRY_CUT_PROC="${4:-$1/proc}" FIRST_TRY_CUT_RUNNER_HOME="${5:-$1/no-home}" GITHUB_OUTPUT="$1/output" \
    "$script_dir/first-try-cut.sh" "$2" "$3" 2>&1)
  rc=$?
  set -e
}
trace_of() { printf '%s' "$1/home/cached/2\.338\.2/_diag/Worker_20261204-163610-utc\.log"; }

echo "case: first-try-cut.sh writes cut only on the timeout line of its own first step"
d="$work/cut-other-step"
cut_runner "$d" "$binaries_line"
run_cut "$d" 'Download the dashboard, first read' 2
check "the timeout line of another step gives no cut, and the step fails" "$(is "$rc|$(cat "$d/output")" '1|')"
check "it says the first step ended on an answer that a second read cannot change, and names the trace" \
  "$(contains "$out" "^::error::'Download the dashboard, first read' ended on an answer that a second read of the same source cannot change: the runner's trace $(trace_of "$d") holds no line saying its 2-minute limit cut it\.")"
d="$work/cut-other-limit"
cut_runner "$d" "The action 'Download the dashboard, first read' has timed out after 3 minutes."
run_cut "$d" 'Download the dashboard, first read' 2
check "the timeout line of its step at another limit gives no cut, and the step fails" "$(is "$rc|$(cat "$d/output")" '1|')"
d="$work/cut-no-line"
cut_runner "$d"
run_cut "$d" 'Download the dashboard, first read' 2
check "a trace with no timeout line of its step gives no cut, and the step fails" "$(is "$rc|$(cat "$d/output")" '1|')"
d="$work/cut-own-line"
cut_runner "$d" "$dashboard_line"
run_cut "$d" 'Download the dashboard, first read' 2
check "its own line, in the trace of the directory its Runner.Worker runs from, gives cut=true" \
  "$(is "$rc|$(cat "$d/output")" '0|cut=true')"
check "it names the trace that says so" \
  "$(contains "$out" "^The runner's trace $(trace_of "$d") says its 2-minute limit cut 'Download the dashboard, first read', so the second read runs\.$")"
# A container job: no Runner.Worker among its processes, and the runner's home mounted, where an
# older runner version's trace that holds no timeout line sits beside the newest, which holds it.
d="$work/cut-own-line-container"
cut_runner "$d" "$dashboard_line"
mkdir -p "$d/home/cached/2.330.0/_diag"
printf '    "%s"\n' 'Job completed.' > "$d/home/cached/2.330.0/_diag/Worker_20261203-090000-utc.log"
touch -d '2026-12-03 09:00:00' "$d/home/cached/2.330.0/_diag/Worker_20261203-090000-utc.log"
run_cut "$d" 'Download the dashboard, first read' 2 "$d/no-proc" "$d/home"
check "its own line, in the newest trace under the runner's home in a container job, gives cut=true" \
  "$(is "$rc|$(cat "$d/output")" '0|cut=true')"

echo "case: first-try-cut.sh fails naming what it could not read when it finds no runner directory"
d="$work/cut-no-runner"
mkdir -p "$d/proc/1957" "$d/home"
ln -s /usr/lib/systemd/systemd "$d/proc/1957/exe"
: > "$d/output"
run_cut "$d" 'Download the dashboard, first read' 2 "$d/proc" "$d/home"
check "no Runner.Worker and no trace under the runner's home give no cut, and the step fails" \
  "$(is "$rc|$(cat "$d/output")" '1|')"
check "it names the process it found none of and the traces it found none of" \
  "$(contains "$out" "^::error::first-try-cut.sh read no trace of this job: no Runner.Worker process runs in $d/proc, and $d/home/cached/\*/_diag/Worker_\*\.log matches no file\.")"
d="$work/cut-no-trace"
cut_runner "$d"
rm "$d/home/cached/2.338.2/_diag/Worker_20261204-163610-utc.log"
run_cut "$d" 'Download the dashboard, first read' 2
check "a Runner.Worker whose directory holds no trace gives no cut, and the step fails" \
  "$(is "$rc|$(cat "$d/output")" '1|')"
check "it names the traces of that directory it found none of" \
  "$(contains "$out" "^::error::first-try-cut.sh read no trace of this job: $d/home/cached/2\.338\.2/_diag/Worker_\*\.log, the trace of the Runner\.Worker of $d/home/cached/2\.338\.2, matches no file\.")"

# if_holds <if> <step id> <output file>: whether a step's `if:` of the form
# steps.<id>.outputs.<name> == '<value>' holds against that step's outputs. Any other form stops the
# harness, so that no case reads a condition it cannot evaluate as one that is false.
if_holds() {
  local cond=$1 id=$2 file=$3
  if ! [[ $cond =~ ^steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\ ==\ \'([^\']*)\'$ ]]; then
    echo "setup-fetch.test.sh reads an if: of the form steps.<id>.outputs.<name> == '<value>', and was given: $cond" >&2
    exit 1
  fi
  [ "${BASH_REMATCH[1]}" = "$id" ] && [ "$(sed -n "s/^${BASH_REMATCH[2]}=//p" "$file" | tail -n 1)" = "${BASH_REMATCH[3]}" ]
}
# shard_reads <dir>: the shard job's steps after both its first reads did not succeed, as the runner
# runs them, in a workspace that holds .github: each guard's own text, then the dashboard's second
# read only after a guard that passed and only where its `if:` holds against that guard's outputs,
# its requests going to a stand-in for the API. Sets binaries_rc, dashboard_rc, dashboard_out and
# second_ran.
shard_reads() {
  local d=$1
  mkdir -p "$d/workspace"
  ln -s "$repo_root/.github" "$d/workspace/.github"
  start_server "$d/srv"
  : > "$d/binaries-output"
  set +e
  (cd "$d/workspace" && FIRST_TRY_CUT_PROC="$d/proc" FIRST_TRY_CUT_RUNNER_HOME="$d/no-home" \
    GITHUB_OUTPUT="$d/binaries-output" bash -e -c "$binaries_guard") > "$d/binaries.out" 2>&1
  binaries_rc=$?
  dashboard_out=$(cd "$d/workspace" && FIRST_TRY_CUT_PROC="$d/proc" FIRST_TRY_CUT_RUNNER_HOME="$d/no-home" \
    GITHUB_OUTPUT="$d/output" bash -e -c "$dashboard_guard" 2>&1)
  dashboard_rc=$?
  set -e
  second_ran=false
  if [ "$dashboard_rc" -eq 0 ] && if_holds "$dashboard_second_if" dashboard-cut "$d/output"; then
    second_ran=true
    set +e
    (cd "$d/workspace" && GH_TOKEN=t GITHUB_API_URL="http://127.0.0.1:$server_port" \
      GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID=47373701722 bash -e -c "$dashboard_second") > "$d/second.out" 2>&1
    set -e
  fi
}

echo "case: a binaries read that timed out and recovered gives the dashboard's permanent refusal no cut"
d="$work/recovered-binaries"
cut_runner "$d" "$binaries_line"
shard_reads "$d"
check "the binaries' guard reads its own first read's timeout and writes cut=true" \
  "$(is "$binaries_rc|$(cat "$d/binaries-output")" '0|cut=true')"
check "the dashboard's guard writes no cut and fails the job" "$(is "$dashboard_rc|$(cat "$d/output")" '1|')"
check "it says the dashboard's first read ended on an answer that a second read cannot change" \
  "$(contains "$dashboard_out" "^::error::'Download the dashboard, first read' ended on an answer that a second read of the same source cannot change")"
check "the dashboard's second read does not run and makes zero requests" \
  "$(is "$second_ran|$(wc -l < "$d/srv/log" | tr -d ' ')" 'false|0')"
# The control: the same steps after the dashboard's own limit cut its first read.
d="$work/cut-dashboard"
cut_runner "$d" "$binaries_line" "$dashboard_line"
shard_reads "$d"
check "after its own timeout the dashboard's guard writes cut=true and its second read runs" \
  "$(is "$dashboard_rc|$(cat "$d/output")|$second_ran" '0|cut=true|true')"
check "and the second read asks the stand-in API for the run's artifacts of the dashboard's name" \
  "$(contains "$(cat "$d/srv/log")" ' GET /repos/cybermonklabs/legion/actions/runs/47373701722/artifacts?name=dispatch-browser-dashboard&per_page=100$')"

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
