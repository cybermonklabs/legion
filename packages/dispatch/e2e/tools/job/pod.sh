# shellcheck shell=bash
# pod.sh <repository URL> <browser runtime script>: one browser-job.sh run inside the image
# ci.yaml's test-browser job runs in, as its uid 1001: `bazel test --config=ci` of BJ_TARGETS at
# BJ_COMMIT, with the tools, the preparation and the runtime identities a test-browser leg gives
# its targets (setup-bazel, ci-leg.sh prepare and dispatch-e2e-prepare.sh, ci-leg.sh service),
# then the targets' records. Argument 2 is the text of the launcher's
# dispatch-browser-runtime-inputs.sh, which the pod runs only for a tree that has none.
# render.sh puts this file into a Job's args; browser-job.sh --via local runs it in a container of
# the same image. Its inputs are the environment:
#   BJ_COMMIT       the 40-hex commit, fetched from the repository URL
#   BJ_PATCH        1: apply the patch (BJ_PATCH_OBJECT in the bucket, or /work/in/patch.diff) with
#                   `git apply --3way` and commit it, so HEAD is the tree under test
#   BJ_TARGETS      Bazel labels or patterns, separated by spaces
#   BJ_SELECT       1: run CI's own pull_request selection between BJ_COMMIT and HEAD
#                   (.github/scripts/ci-targets/impacted.sh, ci-executed and targets.py select, as
#                   ci.yaml's targets job runs them) and test only the targets it selects, in any
#                   leg, among tests(BJ_TARGETS)
#   BJ_BUILD        labels to build as well, their output files copied to build/
#   BJ_CACHE        the cache's name, empty for no disk cache; BJ_CACHE_SAVE 1 keeps what the run
#                   added to it (BJ_CACHE_OBJECT in the bucket, or /store/<name> for a local run)
#   BJ_BUCKET       the build bucket, empty for a local run; BJ_OUT_OBJECT the outputs' archive
#   BROWSER_IMAGE, BROWSER_CONTAINER_OPTIONS   what runtime-inputs keys as the browser container
# It writes, under /work/out: bep.json and bazel-exit of the test run; testlogs/<package>/<name>/
# with test.outputs/, test.xml and test.log of each target the BEP names; report.json, the merged
# Playwright JSON report of every blob report, and reports/<name>.json, each target's own; for a
# selection, selection/ (impacted.txt, ci-executed.json, targets.py's outputs, select.log),
# universe-base.txt and universe.txt (the tests among the targets at BJ_COMMIT and in the patched
# tree), select-exit (3 where a tree does not load), select-cause where it is not 0, and
# selected.txt; unrunnable.txt, the tests the run leaves out because they need the host's Docker
# (tagged leg-prepare:dispatch-host); build/ for BJ_BUILD. A Job packs it to BJ_OUT_OBJECT.
# prepare.log holds the checkout preparation, including the docs site's Chromium and PostgreSQL
# when a runnable target declares leg-prepare:docs-chromium.
# openapi-paths.txt names the generated checkout files present after the test, or "none".
# The log ends with BJ-DONE. Setup that fails prints BJ-SETUP-FAILED <cause> and exits 0, so the
# Job is not run again for a cause that would fail it again.
set -uo pipefail
# The labels CI's selection (targets.py's selection.json) places in any of its legs, among the
# universe file's: CI places some browser targets in a test-x86_64 or test-arm64 leg.
selected_labels() {
  LC_ALL=C comm -12 <(jq -r '.legs[][] | .labels[]' "$1" | LC_ALL=C sort -u) <(LC_ALL=C sort -u "$2")
}
# Runnable Dispatch Playwright tests read the prepared contracts. Host-only tests are moved
# to unrunnable.txt before preparation. Follow e2e_data rather than recognizing target names.
browser_contract_targets() {
  local wanted
  wanted=$(tr '\n' ' ' < "$1") || return 1
  bazel query --output=label "somepath(set($wanted), //packages/dispatch:e2e_data)"
}

# For Dispatch readers, keep the identity of the checkout inputs the browser tests use.
# Compatible older trees without the script use the launcher's copy.
browser_runtime_inputs() {
  local own=.github/scripts/dispatch-browser-runtime-inputs.sh images settings
  if [ -z "$3" ]; then
    # Match ci-leg.sh for browser jobs without Dispatch Playwright tests: only the
    # container image and options enter the service identity.
    images=$(jq -cn --arg image "$BROWSER_IMAGE" '{container: $image}') || return 1
    settings=$(jq -cn --arg options "$BROWSER_CONTAINER_OPTIONS" '{container: {options: $options}}') || return 1
    bazel run --config=ci //tools/bazelci/cmd/runtime-inputs -- services \
      --images-json "$images" --settings-json "$settings" --bazelrc "$2" && [ -s "$2" ]
    return
  fi
  if [ -f "$own" ]; then
    bash "$own" --bazelrc "$2"
  else
    bash -c "$1" dispatch-browser-runtime-inputs.sh --bazelrc "$2"
  fi
}
# The docs site's checkout test needs a job PostgreSQL server. Use port 55432 in the pod's
# network namespace, as dispatch-browser-postgres.sh does: the browser shards use Unix sockets.
start_docs_postgres() {
  local dir=$1 port=55432
  local options="-p $port -c listen_addresses=127.0.0.1 -c unix_socket_directories="
  options+=" -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off"
  options+=" -c fsync=off -c full_page_writes=off -c synchronous_commit=off"
  options+=" -c max_connections=1255 -c max_prepared_transactions=10"
  mkdir "$dir" &&
    TZ=UTC initdb -D "$dir/data" -U postgres --auth=trust --no-sync -E UTF8 || return 1
  docs_pgdata=$dir/data
  trap 'stop_docs_postgres' EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  if ! pg_ctl -D "$docs_pgdata" -l "$dir/postgres.log" -o "$options" -w start; then
    [ ! -f "$dir/postgres.log" ] || tail -n 20 "$dir/postgres.log" >&2
    echo "docs/site's PostgreSQL did not start" >&2
    return 1
  fi
  local url=postgres://postgres@127.0.0.1:$port
  psql "$url/template1?sslmode=disable" -X -v ON_ERROR_STOP=1 -c 'create extension vector' || return 1
  export LEGION_TEST_PG_DSN="$url/postgres?sslmode=disable"
}

stop_docs_postgres() {
  [ -n "${docs_pgdata:-}" ] || return 0
  local data=$docs_pgdata
  docs_pgdata=
  [ ! -f "$data/postmaster.pid" ] || pg_ctl -D "$data" -m fast -w stop
}

prepare_browser() {
  local wanted docs_chromium bazel_bin
  wanted=$(tr '\n' ' ' < "$1") || return 1
  docs_chromium=$(bazel query --output=label "attr(tags, '[\\[, ]leg-prepare:docs-chromium[,\\]]', set($wanted))") \
    || { echo "bazel query for leg-prepare:docs-chromium failed" >&2; return 1; }
  bazel run --config=ci //bazel/tools:publish_bun_checkout || return 1
  if [ -n "$3" ]; then
    bazel build --config=ci //packages/contracts:api_generated \
      && bazel_bin=$(bazel info --config=ci bazel-bin) \
      && cp -RL --no-preserve=mode "$bazel_bin/packages/contracts/api_generated/packages/contracts/." packages/contracts/ \
      && (cd packages/contracts && DISPATCH_OPENAPI_PREBUILT=1 bun run build:dispatch) \
      || return 1
  fi
  if [ -n "$docs_chromium" ]; then
    echo "Installing docs/site's Chromium: bunx playwright install chromium"
    (cd docs/site && bunx playwright install chromium) \
      || { echo "docs/site's Chromium install failed" >&2; return 1; }
    start_docs_postgres "$2" || { echo "docs/site's PostgreSQL preparation failed" >&2; return 1; }
  fi
}

openapi_paths() {
  local file found=false
  for file in \
    packages/contracts/generated/dispatch-api-v1/openapi.json \
    packages/contracts/generated/dispatch-api-v2/openapi.json \
    packages/contracts/src/dispatch-api.generated.ts \
    packages/contracts/src/dispatch-api-v2.generated.ts; do
    if [ -e "$file" ] || [ -L "$file" ]; then
      printf '%s\n' "$file" || return 1
      found=true
    fi
  done
  [ "$found" = true ] || printf 'none\n'
}

# Sourcing this file in pod-selection.test.ts defines the preparation functions without running
# the pod.
if [ -n "${BASH_SOURCE[0]:-}" ] && [ "${BASH_SOURCE[0]}" != "$0" ]; then return 0; fi
repo_url=$1
browser_inputs_from_launcher=${2:-}
W=/work
OUT=$W/out
tree=$W/repo
say() { printf 'browser-job %s: %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
fail_setup() {
  stop_docs_postgres || say "could not stop docs/site's PostgreSQL"
  say "setup failed: $*"
  echo "BJ-SETUP-FAILED $*"
  echo BJ-DONE
  exit 0
}
[ -n "$browser_inputs_from_launcher" ] || fail_setup "the launcher supplied no browser runtime script"
mkdir -p "$W/bin" "$W/home" "$W/tmp" "$W/rt" "$W/cache/disk" "$W/cache/repo" "$OUT" || fail_setup "cannot make the directories under $W"
space() { say "disk $1: $(df -h "$W" | awk 'NR == 2 {print $3 " used, " $4 " free"}')"; }

say "start, pod $(hostname), uid $(id -u), $(nproc) CPUs, commit $BJ_COMMIT, patch $BJ_PATCH, select $BJ_SELECT, cache '${BJ_CACHE}' save $BJ_CACHE_SAVE, targets $BJ_TARGETS"
[ "$(uname -m)" = x86_64 ] || fail_setup "the machine is $(uname -m), and the tools are fetched for x86_64"
for tool in git curl jq python3 zstd tar sha256sum; do
  command -v "$tool" > /dev/null || fail_setup "the image holds no $tool"
done

# The bucket, read and written with the pod's own Google identity from the metadata server. Each
# call gives curl the token on standard input (-H @-), not as an argument, which every process of
# the pod can read.
gcs_token() {
  curl -fsS --retry 5 -H 'Metadata-Flavor: Google' \
    'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token' | jq -er .access_token
}
gcs_name() { jq -rn --arg s "$1" '$s | @uri'; }
# gcs_get <object> <file>: 0 with the object in <file>, 1 where the bucket holds no such object, 2
# where the read failed.
gcs_get() {
  local token code
  token=$(gcs_token) || return 2
  code=$(printf 'Authorization: Bearer %s' "$token" | curl -sS --retry 5 -o "$2" -w '%{http_code}' -H @- \
    "https://storage.googleapis.com/storage/v1/b/$BJ_BUCKET/o/$(gcs_name "$1")?alt=media") || { rm -f "$2"; return 2; }
  case $code in
    200) return 0 ;;
    404) rm -f "$2"; return 1 ;;
    *) say "reading gs://$BJ_BUCKET/$1 answered $code: $(head -c 300 "$2")"; rm -f "$2"; return 2 ;;
  esac
}
gcs_put() {
  local token code
  token=$(gcs_token) || return 1
  code=$(printf 'Authorization: Bearer %s' "$token" | curl -sS --retry 5 -o "$W/put.out" -w '%{http_code}' -X POST -T "$1" -H @- \
    -H 'Content-Type: application/octet-stream' \
    "https://storage.googleapis.com/upload/storage/v1/b/$BJ_BUCKET/o?uploadType=media&name=$(gcs_name "$2")") || return 1
  [ "$code" = 200 ] || { say "writing gs://$BJ_BUCKET/$2 answered $code: $(head -c 300 "$W/put.out")"; return 1; }
}

# The disk and repository caches: a Job's from the bucket, a local run's from /store, each a copy
# of its own, so a run that keeps nothing changes nothing another run reads. Bazel 8.9.0 writes
# its disk cache whatever --remote_upload_local_results says, so the copy is what keeps a read-only
# run from adding to the cache.
if [ -n "$BJ_CACHE" ]; then
  if [ -n "$BJ_BUCKET" ]; then
    gcs_get "$BJ_CACHE_OBJECT" "$W/cache.tar.zst"
    got=$?
    case $got in
      0)
        zstd -dcq "$W/cache.tar.zst" | tar -x -C "$W/cache" || fail_setup "the cache archive gs://$BJ_BUCKET/$BJ_CACHE_OBJECT does not unpack"
        rm -f "$W/cache.tar.zst"
        say "cache $BJ_CACHE restored: $(du -sh "$W/cache/disk" | cut -f1) disk, $(du -sh "$W/cache/repo" | cut -f1) repository"
        ;;
      1) [ "$BJ_CACHE_SAVE" = 1 ] || fail_setup "the cache $BJ_CACHE does not exist (gs://$BJ_BUCKET/$BJ_CACHE_OBJECT), and a run that keeps nothing has nothing to read"
         say "cache $BJ_CACHE does not exist yet: this run starts it" ;;
      *) fail_setup "cannot read the cache gs://$BJ_BUCKET/$BJ_CACHE_OBJECT" ;;
    esac
  elif [ -d "/store/$BJ_CACHE" ]; then
    cp -al "/store/$BJ_CACHE/." "$W/cache/" || fail_setup "cannot copy the local cache /store/$BJ_CACHE"
    say "cache $BJ_CACHE copied from the local store"
  else
    [ "$BJ_CACHE_SAVE" = 1 ] || fail_setup "the local cache $BJ_CACHE does not exist, and a run that keeps nothing has nothing to read"
    say "cache $BJ_CACHE does not exist yet: this run starts it"
  fi
fi

git init -q "$tree" && git -C "$tree" fetch -q --depth 1 --no-tags "$repo_url" "$BJ_COMMIT" > "$W/fetch.log" 2>&1 \
  && git -C "$tree" checkout -q --detach FETCH_HEAD || { cat "$W/fetch.log"; fail_setup "git fetch of $BJ_COMMIT from $repo_url (push it first)"; }
cd "$tree" || fail_setup "cd $tree"

# The tools, as setup-bazel installs them: bazelisk as bazel, with the Bazel .bazelversion names in
# bazelisk's cache, bazel-diff for a selection, and Bun; each held to its row's digest.
# shellcheck source=/dev/null
. .github/scripts/ci-tools.sh || fail_setup "cannot source .github/scripts/ci-tools.sh"
version=$(ci_tools_field bazel version) || fail_setup "ci-tools.yaml holds no bazel row"
[ "$version" = "$(tr -d '[:space:]' < .bazelversion)" ] || fail_setup ".bazelversion and ci-tools.yaml's bazel row ($version) disagree"
ci_tools_fetch bazelisk "$W/bin/bazel" && chmod +x "$W/bin/bazel" || fail_setup "fetch bazelisk"
digest=$(ci_tools_digest bazel)
export BAZELISK_HOME=$W/bazelisk BAZELISK_VERIFY_SHA256=$digest
mkdir -p "$BAZELISK_HOME/downloads/sha256/$digest/bin" "$BAZELISK_HOME/downloads/metadata/bazelbuild"
ci_tools_fetch bazel "$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel" && chmod +x "$BAZELISK_HOME/downloads/sha256/$digest/bin/bazel" \
  || fail_setup "fetch bazel $version"
printf '%s' "$digest" > "$BAZELISK_HOME/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
if [ "$BJ_SELECT" = 1 ]; then
  ci_tools_fetch bazel-diff "$W/bin/bazel-diff" && chmod +x "$W/bin/bazel-diff" || fail_setup "fetch bazel-diff"
fi
ci_tools_fetch bun-linux-x64 "$W/bin/bun" && chmod +x "$W/bin/bun" && ln -sfn bun "$W/bin/bunx" || fail_setup "fetch bun"
say "tools: $(bazel --version 2> /dev/null), bun $(bun --version)"

# ~/.bazelrc as setup-bazel writes it (its downloader config), with the caches on the claim. No
# sandbox.bazelrc: a build pod gets no user namespace for linux-sandbox, and the strategy below
# says so rather than leave Bazel to find out.
if [ -f .github/actions/setup-bazel/home-rc.sh ]; then
  HOME=$W/home RUNNER_TEMP=$W/rt bash .github/actions/setup-bazel/home-rc.sh > /dev/null || fail_setup "home-rc.sh"
fi
{
  echo "startup --output_user_root=$W/bazel-root"
  echo "common --repository_cache=$W/cache/repo"
  echo "common --curses=no --color=no --show_progress_rate_limit=60"
  echo "build --spawn_strategy=worker,processwrapper-sandbox,local"
  [ -z "$BJ_CACHE" ] || echo "build --disk_cache=$W/cache/disk"
} >> "$W/home/.bazelrc"
space "after setup"

# For a selection, the tests among the targets in the commit's tree and in the patched one: a
# reader of a replayed change sees which targets the patch adds and which it takes away. A tree
# whose query fails does not load, which is the selection's failure, not the setup's.
labels=$W/labels.txt
tr ' ' '\n' <<< "$BJ_TARGETS" | sed '/^$/d' > "$labels"
universe() {
  bazel query --output=label "tests(set($BJ_TARGETS))" 2> "$W/universe.err" | sort -u > "$1" && return 0
  tail -n 20 "$W/universe.err" | sed 's/^/browser-job query: /'
  echo "bazel query tests(set($BJ_TARGETS)) failed in the $2 tree, which does not load" > "$OUT/select-cause"
  echo 3 > "$OUT/select-exit"
  return 1
}
loads=1
if [ "$BJ_SELECT" = 1 ]; then
  universe "$OUT/universe-base.txt" commit || loads=0
fi
if [ "$BJ_PATCH" = 1 ]; then
  patch=$W/in/patch.diff
  if [ -n "$BJ_BUCKET" ]; then
    mkdir -p "$W/in" && gcs_get "$BJ_PATCH_OBJECT" "$patch" || fail_setup "cannot read the patch gs://$BJ_BUCKET/$BJ_PATCH_OBJECT"
  fi
  [ -f "$patch" ] || fail_setup "no patch at $patch"
  git apply --3way "$patch" > "$W/apply.log" 2>&1 || { cat "$W/apply.log"; fail_setup "the patch does not apply at $BJ_COMMIT"; }
  git add -A && git -c user.name=browser-job -c user.email=browser-job@example.invalid commit -q --allow-empty -m "browser-job patch" \
    || fail_setup "cannot commit the patch"
  say "patch applied: $(git diff --stat "$BJ_COMMIT" HEAD | tail -n 1)"
fi

if [ "$BJ_SELECT" = 1 ]; then
  sel=$OUT/selection
  mkdir -p "$sel"
  [ "$loads" = 0 ] || universe "$OUT/universe.txt" patched || loads=0
  if [ "$loads" = 1 ]; then
    say "selection: $(wc -l < "$OUT/universe.txt") tests among the targets, $(wc -l < "$OUT/universe-base.txt") at $BJ_COMMIT"
    (
      set -e
      BAZEL=bazel BAZEL_DIFF=$W/bin/bazel-diff bash .github/scripts/ci-targets/impacted.sh "$BJ_COMMIT" "$sel/impacted.txt"
      bazel run //tools/bazelci/cmd/ci-executed -- --workspace "$tree" > "$sel/ci-executed.json"
      GITHUB_RUN_ID=0 GITHUB_RUN_ATTEMPT=1 GITHUB_SHA=$(git rev-parse HEAD) GITHUB_EVENT_NAME=pull_request \
        python3 .github/scripts/ci-targets/targets.py select --route pull_request --execution "$sel/ci-executed.json" \
        --impacted "$sel/impacted.txt" --base "$BJ_COMMIT" --out "$sel"
    ) > "$sel/select.log" 2>&1
    status=$?
    echo "$status" > "$OUT/select-exit"
  fi
  if [ "$(cat "$OUT/select-exit")" != 0 ]; then
    [ ! -f "$sel/select.log" ] || tail -n 30 "$sel/select.log" | sed 's/^/browser-job select: /'
    [ -f "$OUT/select-cause" ] || grep -E '::error::|UNKNOWN|Error|ERROR' "$sel/select.log" | tail -n 3 > "$OUT/select-cause"
    say "the selection exited $(cat "$OUT/select-exit")"
    : > "$labels"
  else
    selected_labels "$sel/selection.json" "$OUT/universe.txt" > "$OUT/selected.txt"
    cp "$OUT/selected.txt" "$labels"
    say "selection: $(jq -r '[.legs[][] | .labels[]] | unique | length' "$sel/selection.json") targets selected in all legs, $(wc -l < "$OUT/selected.txt") of them among the targets"
  fi
fi

if [ -n "$BJ_BUILD" ]; then
  mkdir -p "$OUT/build"
  # cquery names each output from the execution root, which is not the checkout (the checkout has
  # no bazel-out link under --config=ci).
  # shellcheck disable=SC2086
  bazel build --config=ci $BJ_BUILD && root=$(bazel info --config=ci execution_root 2> /dev/null) \
    && bazel cquery --config=ci --output=files $BJ_BUILD 2> /dev/null > "$W/build.txt" && [ -s "$W/build.txt" ] \
    && (while read -r file; do cp -L "$root/$file" "$OUT/build/" || exit 1; done < "$W/build.txt") \
    || echo "BJ-BUILD-FAILED $BJ_BUILD"
fi

# The tests tagged leg-prepare:dispatch-host run Playwright on the host against the harness's
# Postgres in Docker (CI places them in a test-x86_64 leg, whose runner prepares the host), and
# this image's pod has no Docker daemon: they are not tested here. unrunnable.txt names each one
# the run would have tested, so a reader counts it UNKNOWN by name, never run or reused.
if [ -s "$labels" ]; then
  wanted=$(tr '\n' ' ' < "$labels")
  bazel query --output=label "attr(tags, 'leg-prepare:dispatch-host', tests(set($wanted)))" 2> "$W/host.err" \
    | sort -u > "$OUT/unrunnable.txt" \
    && bazel query --output=label "tests(set($wanted)) except set($(tr '\n' ' ' < "$OUT/unrunnable.txt"))" 2>> "$W/host.err" \
    | sort -u > "$W/runnable.txt" \
    || { tail -n 20 "$W/host.err"; fail_setup "bazel query of the tests that need the host failed"; }
  cp "$W/runnable.txt" "$labels"
  [ ! -s "$OUT/unrunnable.txt" ] || say "not tested, since each needs the host's Docker: $(tr '\n' ' ' < "$OUT/unrunnable.txt")"
fi
if [ -s "$labels" ]; then
  # The preparation a test-browser leg makes for its Playwright targets (ci-leg.sh prepare with
  # bun_checkout, dispatch-e2e-prepare.sh), then the identities its service step writes.
  t=$(date +%s)
  contracts=$(browser_contract_targets "$labels" 2> "$OUT/prepare.log") \
    || { tail -n 60 "$OUT/prepare.log"; fail_setup "the query for Dispatch browser inputs failed"; }
  prepare_browser "$labels" "$W/docs-postgres" "$contracts" >> "$OUT/prepare.log" 2>&1 \
    || { tail -n 60 "$OUT/prepare.log"; fail_setup "the browser preparation failed"; }
  browser_runtime_inputs "$browser_inputs_from_launcher" "$W/runtime.bazelrc" "$contracts" > "$W/runtime.log" 2>&1 \
    || { tail -n 40 "$W/runtime.log"; fail_setup "the browser runtime inputs are unknown"; }
  say "prepared in $(( $(date +%s) - t )) s; $(wc -l < "$labels") targets to test"
  space "before the test run"

  t=$(date +%s)
  bazel --bazelrc="$W/runtime.bazelrc" test --config=ci --test_output=summary \
    --build_event_json_file="$OUT/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$labels"
  echo "$?" > "$OUT/bazel-exit"
  say "bazel test exited $(cat "$OUT/bazel-exit") after $(( $(date +%s) - t )) s"
  openapi_paths > "$OUT/openapi-paths.txt" || fail_setup "could not record the generated checkout files"
  space "after the test run"
  stop_docs_postgres >> "$OUT/prepare.log" 2>&1 \
    || { tail -n 60 "$OUT/prepare.log"; fail_setup "could not stop docs/site's PostgreSQL"; }

  testlogs=$(bazel info --config=ci bazel-testlogs 2> /dev/null) || fail_setup "bazel info bazel-testlogs"
  mkdir -p "$W/blobs/all" "$OUT/reports"
  jq -r 'select(.id.testResult) | .id.testResult.label' "$OUT/bep.json" | sort -u | while read -r label; do
    path=${label#//}
    path=${path/://}
    from=$testlogs/$path
    to=$OUT/testlogs/$path
    mkdir -p "$to"
    for item in test.outputs test.xml test.log; do
      [ ! -e "$from/$item" ] || cp -rL "$from/$item" "$to/"
    done
    name=${label##*:}
    for blob in "$to"/test.outputs/blob-report/*.zip; do
      [ -f "$blob" ] || continue
      mkdir -p "$W/blobs/$name"
      cp "$blob" "$W/blobs/$name/"
      cp "$blob" "$W/blobs/all/$name--$(basename "$blob")"
    done
  done
  if compgen -G "$W/blobs/all/*.zip" > /dev/null; then
    (cd packages/dispatch && bunx playwright merge-reports --reporter=json "$W/blobs/all") > "$OUT/report.json" 2> "$W/merge.err" \
      || { rm -f "$OUT/report.json"; echo "BJ-REPORT-FAILED all: $(head -c 300 "$W/merge.err")"; }
    for dir in "$W"/blobs/*/; do
      name=$(basename "$dir")
      [ "$name" != all ] || continue
      (cd packages/dispatch && bunx playwright merge-reports --reporter=json "$dir") > "$OUT/reports/$name.json" 2> "$W/merge.err" \
        || { rm -f "$OUT/reports/$name.json"; echo "BJ-REPORT-FAILED $name: $(head -c 300 "$W/merge.err")"; }
    done
  fi
fi

if [ -n "$BJ_CACHE" ] && [ "$BJ_CACHE_SAVE" = 1 ]; then
  if [ -n "$BJ_BUCKET" ]; then
    tar -C "$W/cache" -cf - disk repo | zstd -T0 -3 -q > "$W/cache.tar.zst" && gcs_put "$W/cache.tar.zst" "$BJ_CACHE_OBJECT" \
      && say "cache $BJ_CACHE kept: $(du -h "$W/cache.tar.zst" | cut -f1) at gs://$BJ_BUCKET/$BJ_CACHE_OBJECT" \
      || echo "BJ-CACHE-NOT-KEPT $BJ_CACHE"
    rm -f "$W/cache.tar.zst"
  else
    rm -rf "/store/.$BJ_CACHE.new" && cp -al "$W/cache" "/store/.$BJ_CACHE.new" && rm -rf "/store/$BJ_CACHE.old" \
      && { [ ! -d "/store/$BJ_CACHE" ] || mv "/store/$BJ_CACHE" "/store/$BJ_CACHE.old"; } \
      && mv "/store/.$BJ_CACHE.new" "/store/$BJ_CACHE" && rm -rf "/store/$BJ_CACHE.old" \
      && say "cache $BJ_CACHE kept in the local store" || echo "BJ-CACHE-NOT-KEPT $BJ_CACHE"
  fi
fi

space "at the end"
if [ -n "$BJ_BUCKET" ]; then
  tar -C "$OUT" -cf - . | zstd -T0 -3 -q > "$W/out.tar.zst" && gcs_put "$W/out.tar.zst" "$BJ_OUT_OBJECT" \
    || fail_setup "cannot write the outputs to gs://$BJ_BUCKET/$BJ_OUT_OBJECT"
  say "outputs at gs://$BJ_BUCKET/$BJ_OUT_OBJECT ($(du -h "$W/out.tar.zst" | cut -f1))"
fi
echo "BJ-RESULT bazel-exit=$(cat "$OUT/bazel-exit" 2> /dev/null || echo none) select-exit=$(cat "$OUT/select-exit" 2> /dev/null || echo none) tested=$(wc -l < "$labels")"
echo BJ-DONE
exit 0
