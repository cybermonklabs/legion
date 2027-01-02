#!/usr/bin/env bash
set -euo pipefail

repository=https://github.com/cybermonklabs/legion
pins=packages/envoy/scripts/dispatch-build-pins.txt
dispatch=//packages/envoy/cmd/dispatch
twobuild=$dispatch:dispatch_twobuild_previous_test
sources=(
  packages/envoy/cmd/dispatch/twobuild_step_test.go
  packages/envoy/cmd/dispatch/twobuild_forward_repair_test.go
  packages/envoy/cmd/dispatch/twobuild_migrations_test.go
)
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

usage() {
  cat >&2 << 'EOF'
usage: release-pairs.sh window <legion-envoy-vX.Y.Z> [<commit>...]
       release-pairs.sh cases
       release-pairs.sh test full|transition|rollback-floor <commit> [<bazel option>...]
       release-pairs.sh evidence <legion-envoy-vX.Y.Z> <commit> <window file> <results directory> [<earlier file>]
       release-pairs.sh missing <window file> <dispatch-two-builds.json>

window    prints, as one line of JSON, the releases that the release is tested beside: each published
          legion-envoy release from D, the release that day-old-release.sh takes for the release's
          commit, up to the release before it (set full for D and for the release before it,
          transition for the others); the PREVIOUS_RELEASE_COMMIT of the commit's pins file where it
          is older than D (transition); its ROLLBACK_FLOOR_COMMIT (rollback-floor); and each <commit>
          given after the tag (transition).
cases     prints the tests of the transition set that this checkout declares, one a line.
test      runs Dispatch's two-build tests of a set at this checkout beside the release at <commit>:
          for full and transition with TWO_BUILDS_PREVIOUS=<commit> and each rollback-floor subtest
          skipped, and for rollback-floor the rollback-floor subtests alone, beside the checkout's
          own rollback floor. RELEASE_PAIRS_BAZEL holds the Bazel command and its startup options
          (default: bazel), and each <bazel option> goes to each bazel command after this script's
          own. When RELEASE_PAIRS_RESULT names a file, the command writes there, as JSON, the set,
          the commit, the conclusion, the failures and, for each build variable, the commits that
          the tests' logs say they loaded.
evidence  prints dispatch-two-builds.json: each pair of the window with the latest attempt's result
          in the results directory, after the pairs of the earlier file that the window does not
          hold. A pair with no result is missing; a pair whose tests loaded no build is unknown,
          and one whose tests loaded a build of another commit is wrong build. It exits 1 unless
          each pair of the window succeeded.
missing   prints, as set:commit, each pair of the window that the file says is missing.

A read that fails, and a window or a set that holds nothing, ends the command with exit 1 and a line
that names what it could not read.
EOF
  exit 2
}

fail() {
  echo "release-pairs: $*" >&2
  exit 1
}

release_tag() {
  [[ ${1-} =~ ^legion-envoy-v[0-9]+\.[0-9]+\.[0-9]+$ ]] ||
    fail "give a release tag, legion-envoy-v<major>.<minor>.<patch>, not '${1-}'"
}

full_commit() {
  [[ ${1-} =~ ^[0-9a-f]{40}$ ]] || fail "give a full commit, 40 lower-case hex characters, not '${1-}'"
}

window() {
  local tag=$1 n d previous floor answer line name commit when ntime dtime newest=''
  release_tag "$tag"
  git ls-remote --tags --refs --sort=-version:refname "$repository.git" 'refs/tags/legion-envoy-v*' > "$scratch/tags" ||
    fail "cannot read the legion-envoy-v* tags of $repository"
  [[ -s $scratch/tags ]] || fail "$repository lists no legion-envoy-v* tag"
  awk -v ref="refs/tags/$tag" '$2 == ref { found = 1 } END { exit !found }' "$scratch/tags" ||
    fail "$repository lists no tag $tag"
  git init -q --bare "$scratch/tags.git"
  sed -n 's/^.*\t\(.*\)$/+\1:\1/p' "$scratch/tags" |
    git -C "$scratch/tags.git" fetch -q --depth=1 --filter=tree:0 --no-tags --stdin "$repository.git" ||
    fail "cannot fetch the commits of the legion-envoy-v* tags from $repository"
  git -C "$scratch/tags.git" for-each-ref \
    --format='%(refname:strip=2) %(objectname) %(*objectname) %(committerdate:unix)%(*committerdate:unix)' refs/tags |
    awk '{ if (NF == 4) print $1, $3, $4; else print $1, $2, $3 }' > "$scratch/commits"
  sed -n 's/^.*\trefs\/tags\/\(.*\)$/\1/p' "$scratch/tags" |
    awk 'NR == FNR { commit[$1] = $2; time[$1] = $3; next } ($1 in commit) { print $1, commit[$1], time[$1] }' \
      "$scratch/commits" - > "$scratch/releases"
  n=$(awk -v tag="$tag" '$1 == tag { print $2 }' "$scratch/releases")
  [[ -n $n ]] || fail "cannot read the commit of $tag"
  if ! git cat-file -e "$n^{commit}" 2> /dev/null; then
    git fetch -q --depth=1 --no-tags "$repository.git" "+refs/tags/$tag:refs/tags/$tag" ||
      fail "cannot fetch $tag into this checkout"
  fi
  previous=$(git show "$n:$pins" 2> /dev/null | sed -n 's/^PREVIOUS_RELEASE_COMMIT=//p') || :
  floor=$(git show "$n:$pins" 2> /dev/null | sed -n 's/^ROLLBACK_FLOOR_COMMIT=//p') || :
  [[ $previous =~ ^[0-9a-f]{40}$ ]] || fail "$pins at $tag ($n) gives no PREVIOUS_RELEASE_COMMIT"
  [[ $floor =~ ^[0-9a-f]{40}$ ]] || fail "$pins at $tag ($n) gives no ROLLBACK_FLOOR_COMMIT"
  d=$(bash "$script_dir/../actions/setup-bazel/day-old-release.sh" "$n") ||
    fail "day-old-release.sh names no release for $tag ($n)"
  awk -v n="$n" -v d="$d" '
    $2 == n { nt = $3 } $2 == d && dt == "" { dt = $3 }
    END { if (nt == "" || dt == "") exit 1; print nt, dt }' "$scratch/releases" > "$scratch/bounds" ||
    fail "cannot read the commit time of $tag or of the release at $d"
  read -r ntime dtime < "$scratch/bounds"
  awk -v tag="$tag" -v n="$n" -v nt="$ntime" -v dt="$dtime" '
    below && $2 != n && $3 >= dt && $3 <= nt && !seen[$2]++ { print $1, $2, $3 }
    $1 == tag { below = 1 }' "$scratch/releases" > "$scratch/candidates"
  : > "$scratch/window"
  while read -r name commit when; do
    answer=$(curl -sSI -m 30 -o /dev/null -w '%{http_code}' "$repository/releases/download/$name/SHA256SUMS") || answer=none
    case $answer in
      302)
        if [[ -z $newest || $commit == "$d" ]]; then
          printf '%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" full >> "$scratch/window"
        else
          printf '%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" transition >> "$scratch/window"
        fi
        newest=${newest:-$commit}
        ;;
      404) ;;
      *) fail "cannot tell whether $name is published: GitHub answers $answer for its SHA256SUMS" ;;
    esac
  done < "$scratch/candidates"
  [[ -s $scratch/window ]] || fail "no published release lies from the release at $d up to $tag"
  awk -F '\t' -v d="$d" '$3 == d { found = 1 } END { exit !found }' "$scratch/window" ||
    fail "the window of $tag misses the release at $d that day-old-release.sh names"
  line=$(awk -v c="$previous" '$2 == c { print $1, $3; exit }' "$scratch/releases")
  [[ -n $line ]] || fail "$pins at $tag names PREVIOUS_RELEASE_COMMIT=$previous, which no legion-envoy-v* tag names"
  read -r name when <<< "$line"
  if ((when < dtime)); then
    printf '%s\t%s\t%s\t%s\n' "$when" "$name" "$previous" transition >> "$scratch/window"
  fi
  name=$(awk -v c="$floor" '$2 == c { print $1; exit }' "$scratch/releases")
  printf '%s\t%s\t%s\t%s\n' 0 "$name" "$floor" rollback-floor >> "$scratch/window"
  for commit in "${@:2}"; do
    full_commit "$commit"
    if awk -F '\t' -v c="$commit" '$3 == c && $4 != "rollback-floor" { found = 1 } END { exit !found }' "$scratch/window"; then
      continue
    fi
    line=$(awk -v c="$commit" '$2 == c { print $1, $3; exit }' "$scratch/releases")
    name='' when=1
    if [[ -n $line ]]; then read -r name when <<< "$line"; fi
    printf '%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" transition >> "$scratch/window"
  done
  sort -t $'\t' -k1,1nr -s "$scratch/window" |
    jq -cRn '[inputs | split("\t") | {tag: .[1], commit: .[2], set: .[3]}]'
}

cases() {
  local file found
  for file in "$@"; do
    [[ -f $file ]] || fail "this checkout has no $file"
    found=$(sed -n 's/^func \(Test[A-Za-z0-9_]*\)(t \*testing\.T) {$/\1/p' "$file")
    [[ -n $found ]] || fail "$file declares no test"
    printf '%s\n' "$found"
  done
}

test_logs() {
  jq -r '.testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$1" | sed -n 's|^file://||p'
}

twobuild_log() {
  jq -r --arg label "$twobuild" '
    select(.id.testResult.label == $label) | .testResult.testActionOutput[]? |
    select(.name == "test.log") | .uri' "$1" | sed -n 's|^file://||p' | tail -n 1
}

loaded() {
  local log
  for log in "$@"; do
    [[ ! -f $log ]] || sed -n 's/.* \(DISPATCH_[A-Z_]*_BUILD\) holds the build of commit \([0-9a-f]\{40\}\)$/\1 \2/p' "$log"
  done | sort -u | jq -Rn '[inputs | split(" ") | {key: .[0], value: .[1]}] | group_by(.key) |
    map({key: .[0].key, value: map(.value)}) | from_entries'
}

run_bazel() {
  local events=$scratch/events-${#logs[@]}-$RANDOM.json status=0 log
  "${bazel[@]}" test "${options[@]}" "--build_event_json_file=$events" "$@" || status=$?
  if [[ -f $events ]]; then
    while IFS= read -r log; do logs+=("$log"); done < <(test_logs "$events")
  fi
  last_events=$events
  return "$status"
}

test_set() {
  local set=$1 pair=$2 case log filter subtests=0 status found last_events conclusion=success
  local skip='-test.skip=/^rollback-floor$'
  shift 2
  full_commit "$pair"
  local -a bazel options labels go failed=() logs=() caller=("$@")
  read -r -a bazel <<< "${RELEASE_PAIRS_BAZEL:-bazel}"
  options=(--config=ci --remote_download_minimal --flaky_test_attempts=1 --package_path=%workspace%
    --nobuild_runfile_links --skip_incompatible_explicit_targets
    --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion '--test_timeout=60,300,900,4200'
    --build_tests_only --jobs=100)
  if [[ $set == rollback-floor ]]; then
    echo "release-pairs: the rollback-floor subtests at $(git rev-parse HEAD), whose rollback floor the window gives as $pair"
  else
    options+=("--repo_env=TWO_BUILDS_PREVIOUS=$pair")
    echo "release-pairs: the $set set at $(git rev-parse HEAD) beside TWO_BUILDS_PREVIOUS=$pair"
  fi
  case $set in
    full)
      found=$("${bazel[@]}" query --config=ci "--repo_env=TWO_BUILDS_PREVIOUS=$pair" \
        'filter("^//packages/dispatch:(e2e_cross_build_previous|e2e_multiprocess_two_builds_)", tests(//packages/dispatch:all))') ||
        fail "bazel query could not name the end-to-end two-build tests"
      mapfile -t labels < <(printf '%s' "$found" | sed '/^$/d')
      ((${#labels[@]} > 0)) || fail "bazel query names no e2e_cross_build_previous* or e2e_multiprocess_two_builds_* test"
      go=("$twobuild" "$dispatch:dispatch_twobuild_previous_documents_test" "$dispatch:dispatch_previous_schema_test"
        "$dispatch:dispatch_issue_rls_previous_test")
      printf 'release-pairs: %s\n' "${go[@]}" "${labels[@]}"
      run_bazel "--test_arg=$skip" "${caller[@]}" -- "${go[@]}" || failed+=("the Dispatch targets (bazel exit $?)")
      run_bazel "${caller[@]}" -- "${labels[@]}" || failed+=("the end-to-end tests (bazel exit $?)")
      ;;
    transition | rollback-floor)
      if [[ $set == transition ]]; then
        found=$(cases "${sources[@]}") || exit 1
      else
        found=$(cases "${sources[0]}") || exit 1
      fi
      mapfile -t labels <<< "$found"
      for case in "${labels[@]}"; do
        filter="^($case)\$"
        local -a only=("--test_arg=$skip")
        if [[ $set == rollback-floor ]]; then
          filter+=/^rollback-floor\$
          only=()
        fi
        echo "release-pairs: $twobuild -test.run=$filter"
        status=0
        run_bazel --test_sharding_strategy=disabled "--test_arg=-test.run=$filter" ${only[@]+"${only[@]}"} \
          "${caller[@]}" -- "$twobuild" || status=$?
        log=$(twobuild_log "$last_events" 2> /dev/null) || log=''
        if ((status != 0)); then
          failed+=("$case (bazel exit $status)")
        elif [[ -z $log || ! -f $log ]]; then
          failed+=("$case (Bazel names no test log)")
        elif ! grep -qE -- "^--- PASS: $case( |$)" "$log"; then
          failed+=("$case (the test log shows no pass of it, so the filter ran nothing)")
        elif grep -qE -- "^ +--- PASS: $case/rollback-floor( |$)" "$log"; then
          subtests=$((subtests + 1))
        fi
      done
      if [[ $set == transition ]]; then
        echo "release-pairs: $dispatch:dispatch_previous_schema_test"
        run_bazel "${caller[@]}" -- "$dispatch:dispatch_previous_schema_test" ||
          failed+=("$dispatch:dispatch_previous_schema_test (bazel exit $?)")
      elif ((subtests == 0)) && ((${#failed[@]} == 0)); then
        failed+=("no test of ${sources[0]} ran a rollback-floor subtest")
      fi
      ;;
    *) usage ;;
  esac
  ((${#failed[@]} == 0)) || conclusion=failure
  if [[ -n ${RELEASE_PAIRS_RESULT-} ]]; then
    loaded ${logs[@]+"${logs[@]}"} | jq -c --arg set "$set" --arg commit "$pair" --arg tested "$(git rev-parse HEAD)" \
      --arg conclusion "$conclusion" '{set: $set, commit: $commit, tested: $tested, conclusion: $conclusion,
        loaded: ., failures: $ARGS.positional}' --args ${failed[@]+"${failed[@]}"} > "$RELEASE_PAIRS_RESULT"
  fi
  ((${#failed[@]} == 0)) || fail "the $set set failed beside $pair: $(printf '%s; ' "${failed[@]}")"
}

evidence() {
  local tag=$1 commit=$2 window=$3 results=$4 earlier=${5-}
  release_tag "$tag"
  full_commit "$commit"
  jq -e 'type == "array" and length > 0' "$window" > /dev/null 2>&1 || fail "$window holds no window"
  [[ -d $results ]] || fail "$results is no directory of pair results"
  if [[ -n $earlier ]]; then
    jq -e --arg tag "$tag" '.release == $tag and (.pairs | type == "array")' "$earlier" > /dev/null 2>&1 ||
      fail "$earlier is no dispatch-two-builds.json of $tag"
  fi
  local -a files
  mapfile -t files < <(shopt -s nullglob && printf '%s\n' "$results"/*.json)
  : > "$scratch/results"
  if ((${#files[@]} > 0)) && [[ -n ${files[0]} ]]; then
    jq -c -s 'if all(.[]; type == "object" and (.set | type) == "string" and (.commit | type) == "string") then .[]
      else error("no pair result") end' "${files[@]}" > "$scratch/results" 2> /dev/null ||
      fail "a file in $results is no pair result"
  fi
  jq -n --arg release "$tag" --arg commit "$commit" --slurpfile window "$window" --slurpfile results "$scratch/results" \
    --slurpfile earlier "${earlier:-/dev/null}" '
    def key: "\(.set) \(.commit)";
    [$window[0][] | key] as $keys |
    [$window[0][] | . as $pair |
      (if .set == "rollback-floor" then "DISPATCH_ROLLBACK_FLOOR_BUILD" else "DISPATCH_PREVIOUS_BUILD" end) as $variable |
      ([$results[] | select(.set == $pair.set and .commit == $pair.commit)] | max_by(.attempt // 0)) as $result |
      {tag, commit, set} + if $result == null then {conclusion: "missing", loaded: [], attempt: null, run_url: "", failures: []}
        else {conclusion: (($result.loaded[$variable] // []) as $loaded |
            if $result.conclusion != "success" then $result.conclusion
            elif $loaded == [] then "unknown"
            elif $loaded != [$pair.commit] then "wrong build"
            else "success" end),
          loaded: ($result.loaded[$variable] // []), attempt: $result.attempt, run_url: ($result.run_url // ""),
          failures: ($result.failures // [])} end] as $tested |
    {release: $release, commit: $commit,
      pairs: ([($earlier[0].pairs // [])[] | select(key as $key | any($keys[]; . == $key) | not)] + $tested)}'
}

window_rows() {
  jq -c --slurpfile window "$1" '[$window[0][] | "\(.set) \(.commit)"] as $keys |
    .pairs[] | select("\(.set) \(.commit)" as $key | any($keys[]; . == $key))' "$2"
}

case ${1-} in
  window) (($# >= 2)) || usage; shift; window "$@" ;;
  cases) (($# == 1)) || usage; cases "${sources[@]}" ;;
  test) (($# >= 3)) || usage; shift; test_set "$@" ;;
  evidence)
    (($# == 5 || $# == 6)) || usage
    evidence "$2" "$3" "$4" "$5" "${6-}" > "$scratch/evidence"
    cat "$scratch/evidence"
    bad=$(window_rows "$4" "$scratch/evidence" | jq -rs '[.[] | select(.conclusion != "success") |
      "\(.set) beside \(.tag) (\(.commit)): \(.conclusion)"] | join("; ")')
    [[ -z $bad ]] || fail "$bad"
    ;;
  missing)
    (($# == 3)) || usage
    window_rows "$2" "$3" | jq -r 'select(.conclusion == "missing") | "\(.set):\(.commit)"'
    ;;
  *) usage ;;
esac
