#!/usr/bin/env bash
# Tests for CI setup fetch paths:
#   - install-omp.sh (500 for 60 s with real curl, 404 one request, wrong digest one download)
#   - install-pgdg-key.sh (500 for 60 s with real curl, 404 one request, wrong digest one request
#     and sudo install never runs)
#   - the three push steps' own `run:` text (`.github/workflows/image-candidate.yaml#listener`,
#     `.github/workflows/release-envoy-listener.yaml#docker_push` and its `merge_window_push`),
#     the two index steps' (`.github/workflows/release-envoy-listener.yaml#image_index` and its
#     `merge_window_index`) and the record step of `.github/workflows/browser-image.yaml#build`,
#     with captured skopeo, buildx and crane stderr: each read that follows the step's own write
#     reads again on manifest unknown (2 reads after one, and six when it never ends, the last
#     115 stand-in seconds after the first) and makes 1 read on a denial, and each push's and
#     index step's makes 1 read on a NAME_UNKNOWN body (a written fixture), on a digest that
#     does not match (crane's and Docker's captured words) and on skopeo's line for NAME_UNKNOWN,
#     UNAUTHORIZED and DENIED as each code's default message alone (written fixtures)
#   - pull-test-images.sh (an EOF pulled again, a 60-s outage outlasted, a fault that never ends
#     stopped within 120 s, manifest unknown, a denial and a digest mismatch one pull) with
#     captured Docker stderr, under a stand-in docker and clock
#   - install-noble-packages.sh (zsh and tmux on amd64 and arm64 from a local pool with no index
#     read, a changed pin refused before dpkg, a tool that runs not fetched; zsh's packages through
#     500 for 60 s with real curl, a 404 one request and another digest one download, each of
#     those two installing nothing; https alone handed to curl for the request and its redirects
#     where CI_TOOLS_REDIRECT_HTTP is not 1) through ci-tools.sh's CI_TOOLS_URL_BASE seam, over
#     http under CI_TOOLS_REDIRECT_HTTP=1, under stand-in dpkg, sudo, apt-get, zsh and tmux; and
#     its two sources on each architecture, each a stand-in server of its own behind a curl that
#     sends each source's requests to one of them and runs the real curl under a shortened ladder
#     (a first source that takes each connection and sends nothing asked for one package and the
#     second for every package, a file of another sha256 from the second refused before dpkg, a
#     first source that serves the only one asked; for zsh on amd64, a 503 to the end of the
#     first's ladder leaving the packages to the second, and a 404 ending the install)
#   - install-frozen-bun.sh (a stalled first attempt cut at its bound and tried again, an
#     out-of-date frozen lockfile and a 404 one attempt, a 503 tried again, the extra arguments
#     passed on) with captured Bun stderr, under a stand-in bun
#   - first-try-cut.sh (a cut only on the runner's timeout line of its own first step and limit, in
#     the trace of a stand-in runner found through its Runner.Worker or through the runner's home;
#     a refusal that names what it could not read), and the guards and the dashboard's second read
#     of `.github/workflows/dispatch-browser.yaml#shard` after a binaries read that timed out and
#     recovered, under a stand-in API
#   - the count, in `.github/workflows/image-candidate.yaml#listener`, of the archives its download
#     step leaves, laid out as actions/download-artifact v8.0.1 lays them out for that step's
#     inputs: a leg of two legs whose run holds one archive fails naming found 1, and one whose run
#     holds two copies both
#
# The three 60-s real-curl cases (install-omp, the PostgreSQL key and zsh's packages) run at the
# same time, so the harness waits out one 60-s outage rather than three.
#
# Run from anywhere: .github/scripts/setup-fetch.test.sh
# IMAGE_CANDIDATE_WORKFLOW names the image-candidate.yaml whose listener the candidate cases run
# (this checkout's by default), so that they can run against another copy, such as main's:
#   git show main:.github/workflows/image-candidate.yaml > "$TMPDIR/image-candidate.yaml"
#   IMAGE_CANDIDATE_WORKFLOW="$TMPDIR/image-candidate.yaml" .github/scripts/setup-fetch.test.sh
# RELEASE_LISTENER_WORKFLOW names, the same way, the release-envoy-listener.yaml whose push and
# index steps the listener cases run (this checkout's by default):
#   git show main:.github/workflows/release-envoy-listener.yaml > "$TMPDIR/release-envoy-listener.yaml"
#   RELEASE_LISTENER_WORKFLOW="$TMPDIR/release-envoy-listener.yaml" .github/scripts/setup-fetch.test.sh
# NOBLE_INSTALLER names, the same way, the install-noble-packages.sh whose copy the zsh and tmux
# cases run (this checkout's by default), beside this checkout's ci-tools.sh. A negative control
# runs the copy of commit 0444a6e5, from before the second source:
#   git show 0444a6e5:.github/scripts/install-noble-packages.sh > "$TMPDIR/install-noble-packages.sh"
#   NOBLE_INSTALLER="$TMPDIR/install-noble-packages.sh" .github/scripts/setup-fetch.test.sh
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
  server_pid=$!
  servers+=("$server_pid")
  for _ in $(seq 100); do [ -s "$sdir/port" ] && break; sleep 0.05; done
  server_port=$(cat "$sdir/port")
}

# stop_server <pid>: stops the one server start_server started as <pid>, waits for it, and takes it
# out of servers, so that the EXIT trap never signals a pid the system has since given another
# process. The server's log stays: it records each request before it answers it.
stop_server() {
  local pid=$1 i
  kill "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  for i in "${!servers[@]}"; do
    [ "${servers[i]}" != "$pid" ] || unset 'servers[i]'
  done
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

# Start the 60-s real-curl cases of install-omp and the PostgreSQL key in parallel right away so
# they run concurrently with all the fast cases below (zsh's starts beside them once noble_run is
# defined), then collect their results.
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

# step_field <workflow> <job> <step id, name or action> <field>: that field of a step of the
# workflow, with dispatch-browser, a calling job's id, for ${{ inputs.job }}. A step's action is its
# uses: up to the @, and a field is a key of the step or a path of keys, such as with.merge-multiple.
step_field() {
  python3 - "$1" "$2" "$3" "$4" <<'PY'
import sys
import yaml

wf, job, which, field = sys.argv[1:5]
for step in yaml.safe_load(open(wf, encoding="utf-8"))["jobs"][job]["steps"]:
    if which in (step.get("id"), step.get("name"), step.get("uses", "").partition("@")[0]):
        value = step
        for key in field.split("."):
            value = value.get(key, "") if isinstance(value, dict) else ""
        print(str(value).replace("${{ inputs.job }}", "dispatch-browser"))
        sys.exit(0)
sys.exit(f"no step {which!r} in {wf}#{job}")
PY
}

workflows="$repo_root/.github/workflows"
candidate_wf=${IMAGE_CANDIDATE_WORKFLOW:-$workflows/image-candidate.yaml}
listener_wf=${RELEASE_LISTENER_WORKFLOW:-$workflows/release-envoy-listener.yaml}
candidate_run=$(step_field "$candidate_wf" listener "Push the candidate" run)
candidate_merge=$(step_field "$candidate_wf" listener actions/download-artifact with.merge-multiple)
listener_push_run=$(step_field "$listener_wf" docker_push "Push the archive by its digest" run)
merge_push_run=$(step_field "$listener_wf" merge_window_push "Push the archive by its digest" run)
index_run=$(step_field "$listener_wf" image_index "Create the image index" run)
merge_index_run=$(step_field "$listener_wf" merge_window_index "Create the image index" run)
record_run=$(step_field "$workflows/browser-image.yaml" build record run)

# Stand-in frozen clock + stand-in skopeo/docker/crane for the workflow step tests.
manifest_body='{"schemaVersion":2,"mediaType":"application/vnd.oci.image.manifest.v1+json"}'
printf '%s' "$manifest_body" > "$work/manifest.json"
manifest_hex=$(sha256sum "$work/manifest.json" | awk '{print $1}')
printf '{"schemaVersion":2,"other":true}' > "$work/manifest-wrong.json"
printf '{"schemaVersion":2,"layers":[{"size":10},{"size":32}]}' > "$work/image-manifest.json"
index_hex=$(printf 'a%.0s' $(seq 64))

# pop_plan, written into each stand-in below: `pop <plan file>` prints the plan's first line and
# drops it while another line follows, so the plan's last line answers every later call.
# shellcheck disable=SC2016 # the stand-ins expand it, not this shell
pop_plan='pop() { head -n 1 "$1"; if [ "$(wc -l < "$1")" -gt 1 ]; then tail -n +2 "$1" > "$1.next"; mv "$1.next" "$1"; fi; }'

setup_step_harness() {
  local sdir=$1
  mkdir -p "$sdir/bin" "$sdir/state" "$sdir/rt"
  date +%s > "$sdir/state/clock-frozen"
  echo 0 > "$sdir/state/clock-offset"
  : > "$sdir/state/pauses"
  : > "$sdir/state/inspect.log"
  : > "$sdir/state/copy.log"
  : > "$sdir/state/create.log"
  : > "$sdir/state/tag.log"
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
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\n%s\n' "$sdir/state" "$pop_plan"
    cat <<'SH'
case ${1:-} in
  copy)
    printf '%s\n' "$*" >> "$state/copy.log"
    exit 0
    ;;
  inspect)
    now=$(date +%s)
    printf '%s %s\n' "$now" "$*" >> "$state/inspect.log"
    line=$(pop "$state/inspect.plan")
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
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\nindex_hex=%q\n%s\n' "$sdir/state" "$index_hex" "$pop_plan"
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
  line=$(pop "$state/inspect.plan")
  case $line in
    ok) printf 'Name: %s\nDigest: sha256:%s\n' "${@: -1}" "$index_hex" ;;
    err\ *) cat "${line#err }" >&2; exit 1 ;;
  esac
  exit 0
fi
if [ "${1:-}" = pull ]; then
  now=$(date +%s)
  printf '%s %s\n' "$now" "$*" >> "$state/pull.log"
  line=$(pop "$state/pull.plan")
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
  {
    printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\n%s\n' "$sdir/state" "$pop_plan"
    cat <<'SH'
case ${1:-} in
  tag) printf '%s\n' "$*" >> "$state/tag.log" ;;
  manifest)
    printf '%s %s\n' "$(date +%s)" "$*" >> "$state/inspect.log"
    line=$(pop "$state/inspect.plan")
    case $line in
      ok\ *) cat "${line#ok }" ;;
      err\ *) cat "${line#err }" >&2; exit 1 ;;
    esac
    ;;
  *) echo "unexpected crane call: $*" >&2; exit 2 ;;
esac
SH
  } > "$sdir/bin/crane"
  chmod +x "$sdir/bin/sleep" "$sdir/bin/date" "$sdir/bin/skopeo" "$sdir/bin/docker" "$sdir/bin/crane"
}

# candidate_oci <runner temp> <archive> <artifact> <arch>...: <runner temp>/oci as
# actions/download-artifact v8.0.1 leaves it for the listener's download step of the workflow under
# test, from a run that holds the artifacts <artifact>-<arch>, each the one archive
# <archive>-<arch>.oci.tar a leg of release-envoy-listener.yaml uploads, whose index.json names
# manifest.json: in oci itself where that step sets merge-multiple or one artifact matches, and in a
# directory named for each artifact otherwise (the action's src/download-artifact.ts).
candidate_oci() {
  local rt=$1 archive=$2 artifact=$3 dir arch
  shift 3
  mkdir -p "$rt/oci-src"
  printf '{"manifests":[{"digest":"sha256:%s"}]}\n' "$manifest_hex" > "$rt/oci-src/index.json"
  for arch in "$@"; do
    dir=$rt/oci
    if [ "${candidate_merge,,}" != true ] && [ $# -gt 1 ]; then
      dir+=/$artifact-$arch
    fi
    mkdir -p "$dir"
    tar -cf "$dir/$archive-$arch.oci.tar" -C "$rt/oci-src" index.json
  done
}

# candidate_step <dir> <image> <legs>: the listener's push step of the workflow under test, under
# <dir>'s harness, for <legs> legs of ghcr.io/cybermonklabs/legion/<image> and the archives
# <dir>/rt/oci holds; prints what the step prints and exits as it exits.
candidate_step() {
  PATH="$1/bin:$PATH" HEAD_SHA="$(printf '1%.0s' $(seq 40))" LEGS="$3" \
    IMAGE="ghcr.io/cybermonklabs/legion/$2" RUNNER_TEMP="$1/rt" GITHUB_STEP_SUMMARY="$1/summary" \
    bash -euo pipefail -c "$candidate_run" 2>&1
}

# run_push <dir> <candidate|docker_push|merge_window_push>: that push step's own text, under
# <dir>'s harness, for an archive whose one manifest is manifest.json; sets out and rc.
run_push() {
  local sdir=$1 text
  set +e
  if [ "$2" = candidate ]; then
    candidate_oci "$sdir/rt" envoy envoy-image-oci amd64
    out=$(candidate_step "$sdir" envoy 1)
  else
    text=$listener_push_run
    [ "$2" = docker_push ] || text=$merge_push_run
    mkdir -p "$sdir/rt/digests"
    : > "$sdir/rt/digests/$manifest_hex"
    out=$(PATH="$sdir/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
      ARCHIVE="$sdir/envoy.oci.tar" RUNNER_TEMP="$sdir/rt" \
      bash -euo pipefail -c "$text" 2>&1)
  fi
  rc=$?
  set -e
}
# run_index <dir> <image_index|merge_window_index>: that index step's own text, under <dir>'s
# harness, for two legs' digests; sets out and rc.
run_index() {
  local sdir=$1 text=$index_run
  [ "$2" = image_index ] || text=$merge_index_run
  mkdir -p "$sdir/rt/digests"
  : > "$sdir/rt/digests/$(printf '1%.0s' $(seq 64))"
  : > "$sdir/rt/digests/$(printf '2%.0s' $(seq 64))"
  : > "$sdir/github-output"
  set +e
  out=$(PATH="$sdir/bin:$PATH" IMAGE=ghcr.io/cybermonklabs/legion/envoy \
    SHA="$(printf '3%.0s' $(seq 40))" RUNNER_TEMP="$sdir/rt" GITHUB_OUTPUT="$sdir/github-output" \
    bash -euo pipefail -c "$text" 2>&1)
  rc=$?
  set -e
}
# run_record <dir> <publish>: browser-image.yaml's record step, as the runner runs it (bash -e),
# in a workspace that holds .github, under <dir>'s harness, with GH_RETRY_SECONDS=10 so that each
# wait of gh-read.sh's ladder reaches the stand-in sleep, and no limit for gh-read.sh to read;
# sets out and rc.
run_record() {
  local sdir=$1
  mkdir -p "$sdir/workspace"
  ln -sfn "$repo_root/.github" "$sdir/workspace/.github"
  set +e
  out=$(cd "$sdir/workspace" && env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES PATH="$sdir/bin:$PATH" \
    GH_RETRY_SECONDS=10 REGISTRY=ghcr.io/cybermonklabs/legion/ci ROW_DIGEST="sha256:$(printf '4%.0s' $(seq 64))" \
    BUILT_DIGEST="sha256:$(printf '5%.0s' $(seq 64))" PUBLISH="$2" GITHUB_OUTPUT="$sdir/github-output" \
    GITHUB_STEP_SUMMARY="$sdir/summary" bash -e -c "$record_run" 2>&1)
  rc=$?
  set -e
}
# reads, read_span, waits <dir>: the case's manifest reads, the stand-in seconds from its first read
# to its last, and the waits it slept, each with a space after it.
reads() { wc -l < "$1/state/inspect.log" | tr -d ' '; }
read_span() { awk 'NR == 1 { a = $1 } { b = $1 } END { print b - a }' "$1/state/inspect.log"; }
waits() { tr '\n' ' ' < "$1/state/pauses"; }

# The reads that follow a write of their own step: each push's manifest read after its copy, each
# index step's inspect after its create, and the record step's manifest read after its tag.
echo "case: each push's manifest read after its copy reads again on manifest unknown, and passes with 2 reads"
for step in candidate docker_push merge_window_push; do
  d="$work/push-unknown-once-$step"
  setup_step_harness "$d"
  printf 'err %s\nok %s\n' "$fixtures/skopeo-manifest-unknown.stderr" "$work/manifest.json" > "$d/state/inspect.plan"
  run_push "$d" "$step"
  check "$step: copies once and passes on its second read, 5 s after the first" \
    "$(is "$rc|$(wc -l < "$d/state/copy.log" | tr -d ' ')|$(reads "$d")|$(waits "$d")" '0|1|2|5 ')"
done

echo "case: each push's manifest read answered manifest unknown to the end stops when its 120 s are spent"
for step in candidate docker_push merge_window_push; do
  d="$work/push-unknown-$step"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/skopeo-manifest-unknown.stderr" > "$d/state/inspect.plan"
  run_push "$d" "$step"
  check "$step: fails after its sixth read, 115 stand-in seconds after its first" \
    "$(is "$rc|$(reads "$d")|$(read_span "$d")|$(waits "$d")" '1|6|115|5 10 20 40 40 ')"
done

echo "case: each push's manifest read answered a denial after its copy makes one read"
for step in candidate docker_push merge_window_push; do
  d="$work/push-denied-$step"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/skopeo-denied-creds.stderr" > "$d/state/inspect.plan"
  run_push "$d" "$step"
  check "$step: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
done

echo "case: a manifest read that fails once with a 502 reads again and the digest check runs"
d="$work/push-502-ok"
setup_step_harness "$d"
printf 'err %s\nok %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest.json" > "$d/state/inspect.plan"
run_push "$d" docker_push
check "recovers on second inspect read after 502 with matching digest" \
  "$(is "$rc|$(reads "$d")|$(waits "$d")" '0|2|5 ')"
# And verify the sha256 digest check actually fails when the read-back bytes do not match.
d="$work/push-502-mismatch"
setup_step_harness "$d"
printf 'err %s\nok %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest-wrong.json" > "$d/state/inspect.plan"
run_push "$d" docker_push
check "digest check fails when read-back manifest bytes differ from pinned digest" \
  "$(is "$rc|$(contains "$out" 'the registry holds sha256:')" '1|true')"

echo "case: a manifest read outlasts a 60-s outage"
d="$work/push-60s"
setup_step_harness "$d"
printf 'outage 60 %s %s\n' "$fixtures/skopeo-502.stderr" "$work/manifest.json" > "$d/state/inspect.plan"
run_push "$d" docker_push
check "succeeds on fifth attempt at 75 stand-in seconds" \
  "$(is "$rc|$(reads "$d")|$(read_span "$d")|$(waits "$d")" '0|5|75|5 10 20 40 ')"

echo "case: each index step's inspect after its create reads again on manifest unknown, and passes with 2 reads"
for step in image_index merge_window_index; do
  d="$work/index-unknown-once-$step"
  setup_step_harness "$d"
  printf 'err %s\nok\n' "$fixtures/buildx-manifest-unknown.stderr" > "$d/state/inspect.plan"
  run_index "$d" "$step"
  check "$step: creates the index once and passes on its second read, 5 s after the first" \
    "$(is "$rc|$(wc -l < "$d/state/create.log" | tr -d ' ')|$(reads "$d")|$(waits "$d")" '0|1|2|5 ')"
done

echo "case: each index step's inspect answered manifest unknown to the end stops when its 120 s are spent"
for step in image_index merge_window_index; do
  d="$work/index-unknown-$step"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/buildx-manifest-unknown.stderr" > "$d/state/inspect.plan"
  run_index "$d" "$step"
  check "$step: fails after its sixth read, 115 stand-in seconds after its first" \
    "$(is "$rc|$(reads "$d")|$(read_span "$d")|$(waits "$d")" '1|6|115|5 10 20 40 40 ')"
done

echo "case: each index step's inspect answered a denial after its create makes one read"
for step in image_index merge_window_index; do
  d="$work/index-denied-$step"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/buildx-no-package.stderr" > "$d/state/inspect.plan"
  run_index "$d" "$step"
  check "$step: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
done

echo "case: an index step's inspect reads again after a 502"
for step in image_index merge_window_index; do
  d="$work/index-502-$step"
  setup_step_harness "$d"
  printf 'err %s\nok\n' "$fixtures/buildx-502-default.stderr" > "$d/state/inspect.plan"
  run_index "$d" "$step"
  check "$step succeeds on second inspect read after 502 without recreating index" \
    "$(is "$rc|$(reads "$d")|$(wc -l < "$d/state/create.log" | tr -d ' ')" '0|2|1')"
done

echo "case: browser-image's record step reads the image it tagged again on manifest unknown, and passes with 2 reads"
d="$work/record-unknown-once"
setup_step_harness "$d"
printf 'err %s\nok %s\n' "$fixtures/crane-manifest-unknown.stderr" "$work/image-manifest.json" > "$d/state/inspect.plan"
run_record "$d" true
check "tags once and passes on its second read, 5 s after the first" \
  "$(is "$rc|$(wc -l < "$d/state/tag.log" | tr -d ' ')|$(reads "$d")|$(waits "$d")" '0|1|2|5 ')"
check "and records the image's size from that read" "$(contains "$out" '^compressed size: 42 bytes in 2 layers$')"

echo "case: browser-image's record step answered manifest unknown to the end stops when its 40 s are spent"
# Its two reads share the step's 2 minutes, so each reads within a window of 40 s (--window 40).
d="$work/record-unknown"
setup_step_harness "$d"
printf 'err %s\n' "$fixtures/crane-manifest-unknown.stderr" > "$d/state/inspect.plan"
run_record "$d" true
check "fails after its fourth read, 35 stand-in seconds after its first" \
  "$(is "$rc|$(reads "$d")|$(read_span "$d")|$(waits "$d")" '1|4|35|5 10 20 ')"

echo "case: browser-image's record step answered a denial after its tag makes one read"
d="$work/record-denied"
setup_step_harness "$d"
printf 'err %s\n' "$fixtures/crane-manifest-badlogin.stderr" > "$d/state/inspect.plan"
run_record "$d" true
check "fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"

echo "case: browser-image's record step, where this run pushed nothing, makes one read on manifest unknown"
# A read before any write of the run: manifest unknown is the registry's answer, not a write it
# has not shown yet.
d="$work/record-no-write"
setup_step_harness "$d"
printf 'err %s\n' "$fixtures/crane-manifest-unknown.stderr" > "$d/state/inspect.plan"
run_record "$d" false
check "tags nothing and fails after one read with no wait" \
  "$(is "$rc|$(wc -l < "$d/state/tag.log" | tr -d ' ')|$(reads "$d")|$(waits "$d")" '1|0|1|')"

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
#
# The pool is served over http, and the script hands curl the protocols ci-tools.sh's
# ci_tools__store_proto names for the request and its redirects: https alone, and http beside it
# under CI_TOOLS_REDIRECT_HTTP=1, which no workflow and no action sets. So every run of the script
# from here on, the 60-s one included, runs with it, as .github/scripts/ci-tools.test.sh's runs do
# for their http stand-ins, but the case "a noble package fetch hands curl https alone ...", which
# runs without it.
export CI_TOOLS_REDIRECT_HTTP=1
noble="$work/noble"
# The script the cases run a copy of: this checkout's, or the one NOBLE_INSTALLER names. The copy
# is made executable, which a file `git show` wrote is not.
noble_installer=${NOBLE_INSTALLER:-$script_dir/install-noble-packages.sh}
mkdir -p "$noble/pool" "$noble/scripts"
ln -s "$script_dir/ci-tools.sh" "$noble/scripts/ci-tools.sh"
cp "$noble_installer" "$noble/scripts/install-noble-packages.sh"
chmod +x "$noble/scripts/install-noble-packages.sh"
noble_routes='{'
while read -r _ pin path; do
  file="$noble/pool/${path##*/}"
  printf 'stand-in for %s\n' "${path##*/}" > "$file"
  served=$(sha256sum "$file")
  sed -i "s/$pin/${served%% *}/" "$noble/scripts/install-noble-packages.sh"
  for mirror in ubuntu ubuntu-ports; do
    noble_routes+="\"/$mirror/$path\": {\"mode\": \"file\", \"path\": \"$file\"}, "
  done
done < <(grep -E '^(zsh|tmux) [0-9a-f]{64} pool/' "$noble_installer")
noble_routes="${noble_routes%, }}"

# noble_run <dir> <tool> <arch> [<script>]: runs the script (the copy above by default) for <tool>
# on a runner whose dpkg answers <arch>. The stand-in dpkg logs each call and marks <tool> installed
# when it installs that tool's own package; the stand-in zsh and tmux run once marked so.
# The run's CI_TOOLS_URL_BASE is the case's server, unless the call sets noble_seam: the cases of
# the two sources set it empty, as that seam is in every job.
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
  out=$(PATH="$d/bin:$PATH" CI_TOOLS_URL_BASE="${noble_seam-http://127.0.0.1:$server_port}" RUNNER_TEMP="$d/rt" \
    "$script" "$tool" 2>&1)
  rc=$?
  set -e
  # The script has ended, and the server logged each request before it answered it.
  [ "$script" = true ] || stop_server "$server_pid"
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

# zsh's 60-s real-curl case, started here, beside the two started above, and collected at their
# wait: the pool's zsh-common answers 500 for its first 60 s, and the script's real ci_tools_curl
# keeps trying through it. zsh's other package is asked for once zsh-common has come, after the
# outage, so the pool serves it as it is. noble_run, given `true` as its script and the case's
# pool as noble_routes for that one call, builds the case's stand-ins, starts its server in this
# shell and keeps it, and runs nothing; the script then runs in the background as noble_run would
# run it, and the server is stopped once the wait below has collected it.
zsh60_dir="$work/noble-zsh-60s"
zsh60_routes=$(jq -c --arg path /ubuntu/pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb \
  '.[$path] |= {mode: "500-for", seconds: 60, path: .path}' <<<"$noble_routes")
noble_routes=$zsh60_routes noble_run "$zsh60_dir" zsh amd64 true
zsh60_port=$server_port
zsh60_server=$server_pid
(
  set +e
  PATH="$zsh60_dir/bin:$PATH" CI_TOOLS_URL_BASE="http://127.0.0.1:$zsh60_port" RUNNER_TEMP="$zsh60_dir/rt" \
    "$noble/scripts/install-noble-packages.sh" zsh > "$zsh60_dir/out" 2>&1
  echo $? > "$zsh60_dir/rc"
) &
zsh60_pid=$!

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

# The two sources of a tool's packages, each a stand-in server of its own. The cases above reach one
# pool through the CI_TOOLS_URL_BASE seam, which replaces a source's scheme and host, so under it
# the script's two sources are one address. These cases leave that seam empty, as it is in every
# job, so the script asks its own sources' https addresses, and a curl first on the case's PATH
# sends each request to a stand-in by the place of its source in the run: the source the run asks
# first is the first stand-in, the case's own server, and the next source it asks is the second,
# noble_run's. The place decides and the source's name does not, so the same two stand-ins, in the
# same order, stand for the sources of whichever script runs. A script from before the second
# source (NOBLE_INSTALLER, above) asks its one source, which is the first stand-in, and has none
# to reach the second with: against it, the cases whose first stand-in never serves fail because
# the install does, and the checks of which address was asked and of the log's lines fail because
# that script names another address and writes no such line, which says nothing of a stall.
# That curl also writes down each address it was asked for, which is where a case reads which
# sources the script asked, and in what order.
# It then runs the real curl on the stand-in's address with the arguments the script wrote, the
# `--proto` pair among them, and `--max-time 2 --retry-max-time 1` after them, which curl reads as
# the last word on both: an attempt that receives nothing ends after 2 s, and curl starts no other
# once 1 s has passed. So the ladder of a source that takes a connection and sends nothing is one
# real request, held until curl's own time limit ends it, in 2 s where the unshortened ladder the
# 60-s case above runs would take more than two minutes.
real_curl=$(command -v curl)
# noble_sources <dir> <routes>: the stand-in of the source a run asks first, a server in
# <dir>/first/srv that answers <routes>, so that noble_requests <dir>/first reads its requests, with
# its pid in noble_first; and that curl in <dir>/bin, where noble_run puts the case's other
# stand-ins. <dir>/asked holds each address the curl was asked for, one to a line.
noble_sources() {
  local d=$1
  mkdir -p "$d/bin"
  : > "$d/asked"
  : > "$d/origins"
  start_server "$d/first/srv"
  noble_first=$server_pid
  write_routes "$d/first/srv" "$2"
  {
    printf '#!/usr/bin/env bash\ncase_dir=%q\nreal_curl=%q\n' "$d" "$real_curl"
    cat <<'SH'
arguments=("$@")
last=$(($# - 1))
url=${arguments[last]}
printf '%s\n' "$url" >> "$case_dir/asked"
rest=${url#*://}
origin=${url%%://*}://${rest%%/*}
grep -qxF -- "$origin" "$case_dir/origins" || printf '%s\n' "$origin" >> "$case_dir/origins"
case $(grep -nxF -- "$origin" "$case_dir/origins") in
  1:*) port=$(cat "$case_dir/first/srv/port") ;;
  2:*) port=$(cat "$case_dir/srv/port") ;;
  *)
    echo "curl: (3) the stand-in curl reaches two sources, and $origin is a third" >&2
    exit 3
    ;;
esac
arguments[last]=http://127.0.0.1:$port/${rest#*/}
exec "$real_curl" "${arguments[@]}" --max-time 2 --retry-max-time 1
SH
  } > "$d/bin/curl"
}
noble_asked() { tr '\n' ' ' < "$1/asked"; }
# noble_named <out>: the address the script's log names for each package it held to its pin.
noble_named() { sed -n 's/^install-noble-packages\.sh: .* came from //p' <<<"$1" | tr '\n' ' '; }

# Each tool on each architecture, with the two sources its packages come from, in the order the
# script asks them, and those packages' paths in the pool.
noble_chains=(
  'zsh amd64 https://azure.archive.ubuntu.com/ubuntu https://archive.ubuntu.com/ubuntu pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb pool/main/z/zsh/zsh_5.9-6ubuntu2_amd64.deb'
  'zsh arm64 https://azure.ports.ubuntu.com/ubuntu-ports https://ports.ubuntu.com/ubuntu-ports pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb pool/main/z/zsh/zsh_5.9-6ubuntu2_arm64.deb'
  'tmux amd64 https://azure.archive.ubuntu.com/ubuntu https://archive.ubuntu.com/ubuntu pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_amd64.deb pool/main/libu/libutempter/libutempter0_1.2.1-3build1_amd64.deb pool/main/t/tmux/tmux_3.4-1build1_amd64.deb'
  'tmux arm64 https://azure.ports.ubuntu.com/ubuntu-ports https://ports.ubuntu.com/ubuntu-ports pool/main/libe/libevent/libevent-core-2.1-7t64_2.1.12-stable-9ubuntu2_arm64.deb pool/main/libu/libutempter/libutempter0_1.2.1-3build1_arm64.deb pool/main/t/tmux/tmux_3.4-1build1_arm64.deb'
)
# noble_chain <row of noble_chains>: that row as tool, arch, cloud (the source asked first),
# canonical (the second), root (the path both serve the pool under) and packages.
noble_chain() {
  local words
  read -r -a words <<<"$1"
  tool=${words[0]} arch=${words[1]} cloud=${words[2]} canonical=${words[3]}
  packages=("${words[@]:4}")
  root=/${cloud#https://*/}
}
# Every pinned path taken and never answered.
noble_stalls=$(jq -c 'map_values({mode: "stall"})' <<<"$noble_routes")

echo "case: a first source that takes each connection and sends nothing is left after one ladder, and the second source serves every package"
for chain in "${noble_chains[@]}"; do
  noble_chain "$chain"
  d="$work/noble-stalled-$tool-$arch"
  noble_sources "$d" "$noble_stalls"
  noble_seam='' noble_run "$d" "$tool" "$arch"
  stop_server "$noble_first"
  want_asked="$cloud/${packages[0]} " want_requests='' want_installs=''
  for path in "${packages[@]}"; do
    want_asked+="$canonical/$path "
    want_requests+="$root/$path "
    want_installs+="${path##*/} "
  done
  check "$tool on $arch: succeeds and runs the installed $tool" \
    "$(is "$rc|$(contains "$out" "^$tool [0-9.]* (stand-in)$")" '0|true')"
  check "$tool on $arch: asks $cloud for the first package, then $canonical for it and for each package after it" \
    "$(is "$(noble_asked "$d")" "$want_asked")"
  check "$tool on $arch: the real curl's attempt at the first source reaches its time limit (exit 28), and the log says the next source is asked" \
    "$(has_text "$out" "::warning::install-noble-packages.sh: ${packages[0]##*/} did not download from $cloud/${packages[0]} (exit 28), a fault of the network, so the next source is asked")"
  check "$tool on $arch: the first source took one request, for that package" \
    "$(is "$(noble_requests "$d/first")" "$root/${packages[0]} ")"
  check "$tool on $arch: the second source served each package once" "$(is "$(noble_requests "$d")" "$want_requests")"
  check "$tool on $arch: the log names $canonical as the source of each package" \
    "$(is "$(noble_named "$out")" "${want_asked#* }")"
  check "$tool on $arch: installs those packages in one dpkg call" "$(is "$(noble_installs "$d")" "$want_installs")"
done

# The second source answers the first package's path with the second package's bytes.
echo "case: a file of another sha256 from the second source, after a first that sends nothing, fails before dpkg"
for chain in "${noble_chains[@]}"; do
  noble_chain "$chain"
  d="$work/noble-stalled-wrong-$tool-$arch"
  name=${packages[0]##*/}
  pin=$(awk -v tool="$tool" -v path="${packages[0]}" '$1 == tool && $3 == path { print $2 }' "$noble/scripts/install-noble-packages.sh")
  wrong_routes=$(jq -c --arg path "$root/${packages[0]}" --arg other "$noble/pool/${packages[1]##*/}" \
    '.[$path].path = $other' <<<"$noble_routes")
  noble_sources "$d" "$noble_stalls"
  noble_seam='' noble_routes=$wrong_routes noble_run "$d" "$tool" "$arch"
  stop_server "$noble_first"
  check "$tool on $arch: fails naming $name's pin and the source that served other bytes" \
    "$(is "$rc|$(has_text "$out" "from $canonical/${packages[0]}, $name is not the package its pin $pin names, so nothing is installed")" '1|true')"
  check "$tool on $arch: asks $cloud and then $canonical for that package, and no source for anything after it" \
    "$(is "$(noble_asked "$d")" "$cloud/${packages[0]} $canonical/${packages[0]} ")"
  check "$tool on $arch: runs dpkg only to read the architecture, so nothing is installed" \
    "$(is "$(cat "$d/state/dpkg.log")" '--print-architecture')"
done

# The second source holds no package, so a request to it would fail the install.
echo "case: a first source that serves is the only source asked"
for chain in "${noble_chains[@]}"; do
  noble_chain "$chain"
  d="$work/noble-first-serves-$tool-$arch"
  noble_sources "$d" "$noble_routes"
  noble_seam='' noble_routes='{}' noble_run "$d" "$tool" "$arch"
  stop_server "$noble_first"
  want_asked='' want_installs=''
  for path in "${packages[@]}"; do
    want_asked+="$cloud/$path "
    want_installs+="${path##*/} "
  done
  check "$tool on $arch: succeeds and runs the installed $tool" \
    "$(is "$rc|$(contains "$out" "^$tool [0-9.]* (stand-in)$")" '0|true')"
  check "$tool on $arch: asks $cloud for each package" "$(is "$(noble_asked "$d")" "$want_asked")"
  check "$tool on $arch: the second source is asked nothing" "$(is "$(noble_requests "$d")" '')"
  check "$tool on $arch: the log names $cloud as the source of each package" \
    "$(is "$(noble_named "$out")" "$want_asked")"
  check "$tool on $arch: installs those packages in one dpkg call" "$(is "$(noble_installs "$d")" "$want_installs")"
done

# An answer decides whether the next source is asked: a 503 is one the ladder tries again, so one
# that outlasts the ladder is a fault of the network, and a 404 is one no retry changes. The second
# source holds every package in both runs, so after the 404 a request to it would install zsh.
echo "case: a first source that answers 503 to the end of its ladder is left for the second, and one that answers 404 ends the install"
noble_chain "${noble_chains[0]}"
d="$work/noble-first-503"
noble_sources "$d" "$(jq -c 'map_values({mode: "status", code: 503})' <<<"$noble_routes")"
noble_seam='' noble_run "$d" "$tool" "$arch"
stop_server "$noble_first"
check "a 503: zsh installs, each package asked of $canonical after one ladder at $cloud" \
  "$(is "$rc|$(noble_asked "$d")" "0|$cloud/${packages[0]} $canonical/${packages[0]} $canonical/${packages[1]} ")"
d="$work/noble-first-404"
noble_sources "$d" '{}'
noble_seam='' noble_run "$d" "$tool" "$arch"
stop_server "$noble_first"
check "a 404: fails on that answer, naming the address that gave it" \
  "$(is "$rc|$(has_text "$out" "${packages[0]##*/} did not download from $cloud/${packages[0]} (exit 22), so nothing is installed")" '1|true')"
check "a 404: the first source took one request, and the second none" \
  "$(is "$(noble_asked "$d")|$(noble_requests "$d/first")|$(noble_requests "$d")" "$cloud/${packages[0]} |$root/${packages[0]} |")"
check "a 404: runs dpkg only to read the architecture, so nothing is installed" \
  "$(is "$(cat "$d/state/dpkg.log")" '--print-architecture')"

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

echo "case: a registry request timeout is tried again"
d="$work/bun-408-once"
bun_harness "$d"
printf 'error: GET http://127.0.0.1/example.tgz - 408\n' > "$d/408.stderr"
printf 'err %s\nok\n' "$d/408.stderr" > "$d/state/bun.plan"
run_install "$d" 30
check "a 408 once passes on the second attempt" "$(is "$rc|$(bun_calls "$d")" '0|2')"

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
browser_wf="$workflows/dispatch-browser.yaml"
binaries_guard=$(step_field "$browser_wf" shard binaries-cut run)
dashboard_guard=$(step_field "$browser_wf" shard dashboard-cut run)
dashboard_second_if=$(step_field "$browser_wf" shard "Download the dashboard again, after a first attempt that did not complete" if)
dashboard_second=$(step_field "$browser_wf" shard "Download the dashboard again, after a first attempt that did not complete" run)
# Each timeout line names its first read's own limit, as the runner writes it.
binaries_line="The action 'Download the binaries, first read' has timed out after $(step_field "$browser_wf" shard binaries timeout-minutes) minutes."
dashboard_line="The action 'Download the dashboard, first read' has timed out after $(step_field "$browser_wf" shard dashboard timeout-minutes) minutes."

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
# A container job: no Runner.Worker among its processes, and the runner's home mounted, where a
# trace that holds no timeout line sits beside the newest, which holds it: older by its time,
# under a version directory whose name sorts after the newest's, so a script that took the last
# match of the glob rather than the newest file would read it.
d="$work/cut-own-line-container"
cut_runner "$d" "$dashboard_line"
mkdir -p "$d/home/cached/2.340.0/_diag"
printf '    "%s"\n' 'Job completed.' > "$d/home/cached/2.340.0/_diag/Worker_20261203-090000-utc.log"
touch -d '2026-12-03 09:00:00' "$d/home/cached/2.340.0/_diag/Worker_20261203-090000-utc.log"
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

# Collect the three parallel 60-s real-curl cases; zsh's is checked after the last case below.
wait "$omp60_pid" "$pgdg60_pid" "$zsh60_pid" || true
stop_server "$zsh60_server"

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

# The listener's count of the archives its download step left in oci, laid out by candidate_oci for
# that step's inputs: Image Candidate run 47569596022's loadtest leg read a run that held
# loadtest-image-oci-amd64 alone.
echo "case: a leg whose run holds one archive counts it"
d="$work/candidate-one-archive"
setup_step_harness "$d"
candidate_oci "$d/rt" loadtest loadtest-image-oci amd64
set +e
out=$(candidate_step "$d" loadtest 2)
rc=$?
set -e
said=$(sed -n 's/^::error:://p' <<<"$out")
check "fails before any copy" "$(is "$rc|$(wc -l < "$d/state/copy.log" | tr -d ' ')" '1|0')"
check "its error names found 1 (the step said: $said)" \
  "$(contains "$out" "^::error::ghcr\.io/cybermonklabs/legion/loadtest expected 2 archives from the run's legs, found 1$")"

echo "case: a leg whose run holds two archives counts both"
d="$work/candidate-two-archives"
setup_step_harness "$d"
printf 'ok %s\n' "$work/manifest.json" > "$d/state/inspect.plan"
candidate_oci "$d/rt" envoy envoy-image-oci amd64 arm64
set +e
out=$(candidate_step "$d" envoy 2)
rc=$?
set -e
check "copies both archives and passes, each read once with no wait" \
  "$(is "$rc|$(wc -l < "$d/state/copy.log" | tr -d ' ')|$(reads "$d")|$(waits "$d")" '0|2|2|')"
check "the copies are of the amd64 archive and then of the arm64 one" \
  "$(is "$(sed -n 's|.* oci-archive:.*/\([^/ ]*\) docker://.*|\1|p' "$d/state/copy.log" | tr '\n' ' ')" 'envoy-amd64.oci.tar envoy-arm64.oci.tar ')"

echo "case: zsh outlasts 500 for 60 s"
rc=$(cat "$zsh60_dir/rc")
out=$(cat "$zsh60_dir/out")
check "real curl outlasts 500 for 60 s, and zsh installs and runs" \
  "$(is "$rc|$(contains "$out" '^zsh [0-9.]* (stand-in)$')" '0|true')"
check "sent multiple requests for zsh-common across the 60-s outage" \
  "$([ "$(grep -c zsh-common_5.9-6ubuntu2_all.deb "$zsh60_dir/srv/log" || true)" -ge 6 ] && echo true || echo false)"
check "asked for zsh_5.9-6ubuntu2_amd64.deb once" \
  "$(is "$(grep -c zsh_5.9-6ubuntu2_amd64.deb "$zsh60_dir/srv/log" || true)" 1)"
check "installs both pinned packages in one dpkg call" \
  "$(is "$(noble_installs "$zsh60_dir")" 'zsh-common_5.9-6ubuntu2_all.deb zsh_5.9-6ubuntu2_amd64.deb ')"

echo "case: a zsh package's 404 makes one request and installs nothing"
d="$work/noble-zsh-404"
zsh404_routes=$(jq -c --arg path /ubuntu/pool/main/z/zsh/zsh_5.9-6ubuntu2_amd64.deb \
  '.[$path] = {mode: "status", code: 404}' <<<"$noble_routes")
noble_routes=$zsh404_routes noble_run "$d" zsh amd64
check "fails on curl's 404 line, naming zsh_5.9-6ubuntu2_amd64.deb" \
  "$(is "$rc|$(contains "$out" '^curl: (22) The requested URL returned error: 404$')|$(contains "$out" 'zsh_5\.9-6ubuntu2_amd64\.deb did not download from .* (exit 22), so nothing is installed$')" '1|true|true')"
check "makes one request for it, after zsh-common's one" \
  "$(is "$(noble_requests "$d")" '/ubuntu/pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb /ubuntu/pool/main/z/zsh/zsh_5.9-6ubuntu2_amd64.deb ')"
check "runs dpkg only to read the architecture, so nothing is installed" \
  "$(is "$(cat "$d/state/dpkg.log")" '--print-architecture')"

# zsh-common's path serves zsh_5.9-6ubuntu2_amd64.deb's bytes, a package of another digest.
echo "case: a zsh package of another digest is refused after one download and nothing is installed"
d="$work/noble-zsh-wrong"
pin=$(sed -n 's|^zsh \([0-9a-f]\{64\}\) pool/.*/zsh-common_5\.9-6ubuntu2_all\.deb$|\1|p' "$noble/scripts/install-noble-packages.sh")
zsh_wrong_routes=$(jq -c --arg path /ubuntu/pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb \
  --arg other "$noble/pool/zsh_5.9-6ubuntu2_amd64.deb" '.[$path].path = $other' <<<"$noble_routes")
noble_routes=$zsh_wrong_routes noble_run "$d" zsh amd64
check "fails naming zsh-common_5.9-6ubuntu2_all.deb's pin" \
  "$(is "$rc|$(contains "$out" "zsh-common_5\.9-6ubuntu2_all\.deb is not the package its pin $pin names, so nothing is installed$")" '1|true')"
check "downloads it once and asks for nothing after it" \
  "$(is "$(noble_requests "$d")" '/ubuntu/pool/main/z/zsh/zsh-common_5.9-6ubuntu2_all.deb ')"
check "runs dpkg only to read the architecture, so nothing is installed" \
  "$(is "$(cat "$d/state/dpkg.log")" '--print-architecture')"

# A read after its step's own write that the registry answers with a name it does not know, or with
# a digest that does not match, stops at once there too, as
# `.github/scripts/gh-read.sh#gh_read_registry_answer` reads a read after a write. No captured
# answer holds NAME_UNKNOWN as the registry's JSON writes it, so written-name-unknown.stderr is
# written from that text (the fixtures' README says so). skopeo 1.13.3's inspect --raw checks no
# digest (the push step hashes the bytes it read), so the mismatch rows replay the captured words
# of the tools that do: crane's "does not match requested digest" and Docker's "verification
# failed for digest".
echo "case: each push's manifest read answered NAME_UNKNOWN after its copy makes one read"
for step in candidate docker_push merge_window_push; do
  d="$work/push-name-unknown-$step"
  setup_step_harness "$d"
  printf 'err %s\n' "$fixtures/written-name-unknown.stderr" > "$d/state/inspect.plan"
  run_push "$d" "$step"
  check "$step: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
done

echo "case: each push's manifest read answered a digest that does not match after its copy makes one read"
for answer in crane-manifest-mismatch docker-pull-manifest-mismatch; do
  for step in candidate docker_push merge_window_push; do
    d="$work/push-$answer-$step"
    setup_step_harness "$d"
    printf 'err %s\n' "$fixtures/$answer.stderr" > "$d/state/inspect.plan"
    run_push "$d" "$step"
    check "$step, $answer: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
  done
done

echo "case: each index step's inspect answered NAME_UNKNOWN or a digest that does not match after its create makes one read"
for answer in written-name-unknown crane-manifest-mismatch docker-pull-manifest-mismatch; do
  for step in image_index merge_window_index; do
    d="$work/index-$answer-$step"
    setup_step_harness "$d"
    printf 'err %s\n' "$fixtures/$answer.stderr" > "$d/state/inspect.plan"
    run_index "$d" "$step"
    check "$step, $answer: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
  done
done

# Production's protocols: with CI_TOOLS_REDIRECT_HTTP empty, as it is unset in every job, the
# fetch hands curl https alone for the request and for every redirect it follows. A stand-in curl
# first on PATH records its arguments and fails at once with curl's exit for a scheme --proto
# leaves out (1), without the retries a real curl makes over the window, so the http pool is asked
# nothing.
echo "case: a noble package fetch hands curl https alone for the request and its redirects, and an http pool installs nothing"
d="$work/noble-https-only"
mkdir -p "$d/bin"
{
  printf '#!/usr/bin/env bash\nlog=%q\n' "$d/curl.log"
  cat <<'SH'
printf '%s\n' "$*" >> "$log"
echo 'curl: (1) the stand-in curl refuses every request' >&2
exit 1
SH
} > "$d/bin/curl"
CI_TOOLS_REDIRECT_HTTP='' noble_run "$d" zsh amd64
check "fails on its first package, naming curl's exit 1" \
  "$(is "$rc|$(contains "$out" 'zsh-common_5\.9-6ubuntu2_all\.deb did not download from .* (exit 1), so nothing is installed$')" '1|true')"
check "hands curl --proto =https and --proto-redir =https for that package, in its one call" \
  "$(is "$(wc -l < "$d/curl.log" | tr -d ' ')|$(grep -c -- '--proto =https --proto-redir =https http://127\.0\.0\.1:[0-9]*/ubuntu/pool/main/z/zsh/zsh-common_5\.9-6ubuntu2_all\.deb$' "$d/curl.log" || true)" '1|1')"
check "asks the pool nothing" "$(is "$(noble_requests "$d")" '')"
check "runs dpkg only to read the architecture, so nothing is installed" \
  "$(is "$(cat "$d/state/dpkg.log")" '--print-architecture')"

# containers/image v5.26.2, which skopeo 1.13.3 vendors, prints a registry error whose message is
# its code's default message as that message alone, with no code, so skopeo's line for
# NAME_UNKNOWN, UNAUTHORIZED or DENIED from a registry that gives the default message holds none
# of the words the cases above replay. Each written-skopeo-* fixture is that line for one of them
# (the fixtures' README says how it was written). The index steps' inspect reads its stderr with
# the same list, so their rows replay skopeo's lines too.
echo "case: each push's manifest read answered a code's default message alone after its copy makes one read"
for answer in written-skopeo-name-unknown written-skopeo-unauthorized written-skopeo-denied; do
  for step in candidate docker_push merge_window_push; do
    d="$work/push-$answer-$step"
    setup_step_harness "$d"
    printf 'err %s\n' "$fixtures/$answer.stderr" > "$d/state/inspect.plan"
    run_push "$d" "$step"
    check "$step, $answer: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
  done
done

echo "case: each index step's inspect answered a code's default message alone after its create makes one read"
for answer in written-skopeo-name-unknown written-skopeo-unauthorized written-skopeo-denied; do
  for step in image_index merge_window_index; do
    d="$work/index-$answer-$step"
    setup_step_harness "$d"
    printf 'err %s\n' "$fixtures/$answer.stderr" > "$d/state/inspect.plan"
    run_index "$d" "$step"
    check "$step, $answer: fails after one read with no wait" "$(is "$rc|$(reads "$d")|$(waits "$d")" '1|1|')"
  done
done

summary "setup-fetch.test.sh"
