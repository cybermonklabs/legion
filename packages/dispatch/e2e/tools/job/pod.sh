# shellcheck shell=bash
set -uo pipefail
selected_labels() {
  LC_ALL=C comm -12 <(jq -r '.legs[][] | .labels[]' "$1" | LC_ALL=C sort -u) <(LC_ALL=C sort -u "$2")
}
browser_runtime_inputs() {
  local own=.github/scripts/dispatch-browser-runtime-inputs.sh
  if [ -f "$own" ]; then
    bash "$own" --bazelrc "$2"
  else
    bash -c "$1" dispatch-browser-runtime-inputs.sh --bazelrc "$2"
  fi
}
say() { printf 'browser-job %s: %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
gcs_token() {
  curl -fsS --retry 5 -H 'Metadata-Flavor: Google' \
    'http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token' | jq -er .access_token
}
gcs_name() { jq -rn --arg s "$1" '$s | @uri'; }
gcs_get() {
  local token code
  token=$(gcs_token) || return 2
  code=$(printf 'Authorization: Bearer %s' "$token" | curl -sS --retry 5 -o "$3" -w '%{http_code}' -H @- \
    "https://storage.googleapis.com/storage/v1/b/$1/o/$(gcs_name "$2")?alt=media") || { rm -f "$3"; return 2; }
  case $code in
    200) return 0 ;;
    404) rm -f "$3"; return 1 ;;
    *) say "reading gs://$1/$2 answered $code: $(head -c 300 "$3")"; rm -f "$3"; return 2 ;;
  esac
}
gcs_put() {
  local token code
  token=$(gcs_token) || return 1
  code=$(printf 'Authorization: Bearer %s' "$token" | curl -sS --retry 5 -o "$W/put.out" -w '%{http_code}' -X POST -T "$1" -H @- \
    -H 'Content-Type: application/octet-stream' \
    "https://storage.googleapis.com/upload/storage/v1/b/$2/o?uploadType=media&name=$(gcs_name "$3")${4:+&ifGenerationMatch=$4}") || return 1
  [ "$code" = 200 ] || { say "writing gs://$2/$3 answered $code: $(head -c 300 "$W/put.out")"; return 1; }
}
cache_get() {
  local got
  cache_from=$cache_bucket
  gcs_get "$cache_bucket" "$1" "$2"
  got=$?
  if [ "$got" = 1 ] && [ "$cache_bucket" != "$BJ_BUCKET" ]; then
    say "cache $BJ_CACHE is not in gs://$cache_bucket/$1 yet: reading gs://$BJ_BUCKET/$1"
    cache_from=$BJ_BUCKET
    gcs_get "$BJ_BUCKET" "$1" "$2"
    got=$?
    if [ "$got" = 0 ] && [ "$BJ_CACHE_SAVE" != 1 ]; then
      gcs_put "$2" "$cache_bucket" "$1" 0 && say "cache $BJ_CACHE copied to gs://$cache_bucket/$1" \
        || say "cache $BJ_CACHE not copied to gs://$cache_bucket/$1"
    fi
  fi
  return "$got"
}
cache_bucket=${BUILD_IO_BUCKET:-${BJ_BUCKET:-}}
if [ -n "${BASH_SOURCE[0]:-}" ] && [ "${BASH_SOURCE[0]}" != "$0" ]; then return 0; fi
repo_url=$1
browser_inputs_from_launcher=${2:-}
W=/work
OUT=$W/out
tree=$W/repo
fail_setup() { say "setup failed: $*"; echo "BJ-SETUP-FAILED $*"; echo BJ-DONE; exit 0; }
[ -n "$browser_inputs_from_launcher" ] || fail_setup "the launcher supplied no browser runtime script"
mkdir -p "$W/bin" "$W/home" "$W/tmp" "$W/rt" "$W/cache/disk" "$W/cache/repo" "$OUT" || fail_setup "cannot make the directories under $W"
space() { say "disk $1: $(df -h "$W" | awk 'NR == 2 {print $3 " used, " $4 " free"}')"; }

say "start, pod $(hostname), uid $(id -u), $(nproc) CPUs, commit $BJ_COMMIT, patch $BJ_PATCH, select $BJ_SELECT, cache '${BJ_CACHE}' save $BJ_CACHE_SAVE, targets $BJ_TARGETS"
[ "$(uname -m)" = x86_64 ] || fail_setup "the machine is $(uname -m), and the tools are fetched for x86_64"
for tool in git curl jq python3 zstd tar sha256sum; do
  command -v "$tool" > /dev/null || fail_setup "the image holds no $tool"
done

if [ -n "$BJ_CACHE" ]; then
  if [ -n "$BJ_BUCKET" ]; then
    cache_get "$BJ_CACHE_OBJECT" "$W/cache.tar.zst"
    got=$?
    case $got in
      0)
        zstd -dcq "$W/cache.tar.zst" | tar -x -C "$W/cache" || fail_setup "the cache archive gs://$cache_from/$BJ_CACHE_OBJECT does not unpack"
        rm -f "$W/cache.tar.zst"
        say "cache $BJ_CACHE restored from gs://$cache_from: $(du -sh "$W/cache/disk" | cut -f1) disk, $(du -sh "$W/cache/repo" | cut -f1) repository"
        ;;
      1) [ "$BJ_CACHE_SAVE" = 1 ] || fail_setup "the cache $BJ_CACHE does not exist (gs://$cache_bucket/$BJ_CACHE_OBJECT or gs://$BJ_BUCKET/$BJ_CACHE_OBJECT), and a run that keeps nothing has nothing to read"
         say "cache $BJ_CACHE does not exist yet: this run starts it" ;;
      *) fail_setup "cannot read the cache gs://$cache_from/$BJ_CACHE_OBJECT" ;;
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
    mkdir -p "$W/in" && gcs_get "$BJ_BUCKET" "$BJ_PATCH_OBJECT" "$patch" || fail_setup "cannot read the patch gs://$BJ_BUCKET/$BJ_PATCH_OBJECT"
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
  # shellcheck disable=SC2086
  bazel build --config=ci $BJ_BUILD && root=$(bazel info --config=ci execution_root 2> /dev/null) \
    && bazel cquery --config=ci --output=files $BJ_BUILD 2> /dev/null > "$W/build.txt" && [ -s "$W/build.txt" ] \
    && (while read -r file; do cp -L "$root/$file" "$OUT/build/" || exit 1; done < "$W/build.txt") \
    || echo "BJ-BUILD-FAILED $BJ_BUILD"
fi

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
  t=$(date +%s)
  bazel run --config=ci //bazel/tools:publish_bun_checkout > "$W/prepare.log" 2>&1 \
    && bun packages/contracts/scripts/gen-api.ts >> "$W/prepare.log" 2>&1 \
    && (cd packages/contracts && bun run build:dispatch) >> "$W/prepare.log" 2>&1 \
    || { tail -n 60 "$W/prepare.log"; fail_setup "the browser preparation failed"; }
  browser_runtime_inputs "$browser_inputs_from_launcher" "$W/runtime.bazelrc" > "$W/runtime.log" 2>&1 \
    || { tail -n 40 "$W/runtime.log"; fail_setup "the browser runtime inputs are unknown"; }
  say "prepared in $(( $(date +%s) - t )) s; $(wc -l < "$labels") targets to test"
  space "before the test run"

  t=$(date +%s)
  bazel --bazelrc="$W/runtime.bazelrc" test --config=ci --test_output=summary \
    --build_event_json_file="$OUT/bep.json" --nobuild_event_json_file_path_conversion \
    --nozip_undeclared_test_outputs --target_pattern_file="$labels"
  echo "$?" > "$OUT/bazel-exit"
  say "bazel test exited $(cat "$OUT/bazel-exit") after $(( $(date +%s) - t )) s"
  space "after the test run"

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
    # The checkout can predate the merge config, but Playwright still needs one root for all sandboxes.
    (
      jq -nr --arg path "$tree/packages/dispatch/e2e" '"module.exports = { testDir: \($path | @json) };"' > "$W/merge.config.cjs" &&
        cd packages/dispatch &&
        bunx playwright merge-reports --config "$W/merge.config.cjs" --reporter=json "$W/blobs/all"
    ) > "$OUT/report.json" 2> "$W/merge.err" \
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
    tar -C "$W/cache" -cf - disk repo | zstd -T0 -3 -q > "$W/cache.tar.zst" && gcs_put "$W/cache.tar.zst" "$cache_bucket" "$BJ_CACHE_OBJECT" \
      && say "cache $BJ_CACHE kept: $(du -h "$W/cache.tar.zst" | cut -f1) at gs://$cache_bucket/$BJ_CACHE_OBJECT" \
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
  tar -C "$OUT" -cf - . | zstd -T0 -3 -q > "$W/out.tar.zst" && gcs_put "$W/out.tar.zst" "$BJ_BUCKET" "$BJ_OUT_OBJECT" \
    || fail_setup "cannot write the outputs to gs://$BJ_BUCKET/$BJ_OUT_OBJECT"
  say "outputs at gs://$BJ_BUCKET/$BJ_OUT_OBJECT ($(du -h "$W/out.tar.zst" | cut -f1))"
fi
echo "BJ-RESULT bazel-exit=$(cat "$OUT/bazel-exit" 2> /dev/null || echo none) select-exit=$(cat "$OUT/select-exit" 2> /dev/null || echo none) tested=$(wc -l < "$labels")"
echo BJ-DONE
exit 0
