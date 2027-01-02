#!/usr/bin/env bash
set -euo pipefail

repository=https://github.com/cybermonklabs/legion
workflow='dispatch-release-pairs.yaml'
pins=packages/envoy/scripts/dispatch-build-pins.txt
dispatch=//packages/envoy/cmd/dispatch
twobuild=$dispatch:dispatch_twobuild_previous_test
schema=$dispatch:dispatch_previous_schema_test
go_targets=("$twobuild" "$dispatch:dispatch_twobuild_previous_documents_test" "$schema" "$dispatch:dispatch_issue_rls_previous_test")
browser='^//packages/dispatch:(e2e_cross_build_previous|e2e_multiprocess_two_builds_)'
sources=(
  packages/envoy/cmd/dispatch/twobuild_step_test.go
  packages/envoy/cmd/dispatch/twobuild_forward_repair_test.go
  packages/envoy/cmd/dispatch/twobuild_migrations_test.go
)
key_pattern='^(full|transition|rollback-floor|earlier-page):[0-9a-f]{40}$'
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

usage() {
  cat >&2 << 'EOF'
usage: release-pairs.sh window <legion-envoy-vX.Y.Z> [<commit>...]
       release-pairs.sh select <window file> <set:commit>...
       release-pairs.sh cases
       release-pairs.sh test full|transition|rollback-floor|earlier-page <commit> [<bazel option>...]
       release-pairs.sh record <legion-envoy-vX.Y.Z> <commit> <round> <run> <attempt> <window file> <results directory>
       release-pairs.sh merge <legion-envoy-vX.Y.Z> <record>...
       release-pairs.sh missing <record>
       release-pairs.sh check <record>
       release-pairs.sh start <ref> <legion-envoy-vX.Y.Z> <extra> <retry> <round>
       release-pairs.sh reconcile <ref>

window    prints, as one line of JSON, the releases that the release is tested beside: each published
          legion-envoy release from D, the release that day-old-release.sh takes for the release's
          commit, up to the release before it (set full for D and for the release before it,
          transition for the others); the PREVIOUS_RELEASE_COMMIT of the commit's pins file where it
          is older than D (transition); its ROLLBACK_FLOOR_COMMIT (rollback-floor); its
          EARLIER_PAGE_COMMIT (earlier-page); each <commit> given after the tag (transition); and each
          commit of the file that RELEASE_PAIRS_OBSERVED names, one a line (full). Each entry has its
          class: window, pin, extra or observed.
select    prints the pairs that a run again names, each set:commit one pair, in the order given: the
          window's entry where the window holds it, else the pair as named, so no pair is dropped.
cases     prints the tests of the transition set that this checkout declares, one a line.
test      runs Dispatch's two-build tests of a set at this checkout beside the build at <commit>.
          full: the Go targets dispatch_twobuild_previous_test, its documents test,
          dispatch_previous_schema_test and dispatch_issue_rls_previous_test, whole, and the
          end-to-end tests of packages/dispatch whose data names the previous release, all with
          TWO_BUILDS_PREVIOUS=<commit>. earlier-page: the end-to-end tests whose data names the
          earlier page's release. transition: each test of the transition set alone and unsharded,
          with each rollback-floor subtest skipped, and dispatch_previous_schema_test, with
          TWO_BUILDS_PREVIOUS=<commit>. rollback-floor: the rollback-floor subtest of each test of
          twobuild_step_test.go alone, beside the checkout's own rollback floor. An end-to-end test
          whose data names both releases, or neither, fails the set. RELEASE_PAIRS_BAZEL holds the
          Bazel command and its startup options (default: bazel), and each <bazel option> goes to
          each bazel test after this script's own. When RELEASE_PAIRS_RESULT names a file, the
          command writes there, as JSON, the set, the commit, the tested commit, the conclusion,
          the failures, and each case with its status and the builds that its log says it loaded.
record    prints this run's record of the release: each pair of the window with its result from the
          results directory (the latest attempt), checked. A pair succeeds when its result is for
          the release's commit, each case of the set's roster passed, and each case that opens the
          pair's build loaded that build's commit alone. A pair with no result, or with a result
          that is neither success nor failure, is missing, and terminal-missing in round 2.
merge     prints dispatch-two-builds.json from the records of the release's runs: for each pair, its
          final result (success, failure or terminal-missing) from the first record that has one,
          which no later record replaces, else the row of the latest record.
missing   prints, as set:commit, each pair that the record says is missing, not terminal-missing.
check     exits 1, naming each pair, unless each pair of the record succeeded.
start     starts the workflow on workflow_dispatch at <ref> for the release, trying three times with a
          deadline on each try.
reconcile starts a run for each release published from two days to 15 minutes ago whose tree holds this
          script and that no run is testing: a release with no record, or whose
          dispatch-two-builds.json names a missing pair (those pairs alone). A release that six
          workflow_dispatch runs tested in those two days gets no more.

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

pin_of() {
  local value
  value=$(git show "$1:$pins" 2> /dev/null | sed -n "s/^$2=//p") || :
  [[ $value =~ ^[0-9a-f]{40}$ ]] || fail "$pins at $3 ($1) gives no $2"
  printf '%s\n' "$value"
}

window() {
  local tag=$1 n d previous floor earlier answer line name commit when ntime dtime newest=''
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
  previous=$(pin_of "$n" PREVIOUS_RELEASE_COMMIT "$tag")
  floor=$(pin_of "$n" ROLLBACK_FLOOR_COMMIT "$tag")
  earlier=$(pin_of "$n" EARLIER_PAGE_COMMIT "$tag")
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
          printf '%s\t%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" full window >> "$scratch/window"
        else
          printf '%s\t%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" transition window >> "$scratch/window"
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
    printf '%s\t%s\t%s\t%s\t%s\n' "$when" "$name" "$previous" transition pin >> "$scratch/window"
  fi
  name=$(awk -v c="$floor" '$2 == c { print $1; exit }' "$scratch/releases")
  printf '%s\t%s\t%s\t%s\t%s\n' 0 "$name" "$floor" rollback-floor pin >> "$scratch/window"
  name=$(awk -v c="$earlier" '$2 == c { print $1; exit }' "$scratch/releases")
  printf '%s\t%s\t%s\t%s\t%s\n' 0 "$name" "$earlier" earlier-page pin >> "$scratch/window"
  for commit in "${@:2}"; do
    full_commit "$commit"
    if awk -F '\t' -v c="$commit" '$3 == c && ($4 == "full" || $4 == "transition") { found = 1 } END { exit !found }' "$scratch/window"; then
      continue
    fi
    line=$(awk -v c="$commit" '$2 == c { print $1, $3; exit }' "$scratch/releases")
    name='' when=1
    if [[ -n $line ]]; then read -r name when <<< "$line"; fi
    printf '%s\t%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" transition extra >> "$scratch/window"
  done
  if [[ -n ${RELEASE_PAIRS_OBSERVED-} ]]; then
    [[ -f $RELEASE_PAIRS_OBSERVED ]] || fail "RELEASE_PAIRS_OBSERVED names $RELEASE_PAIRS_OBSERVED, which is no file"
    while read -r commit; do
      [[ -n $commit ]] || continue
      full_commit "$commit"
      if awk -F '\t' -v c="$commit" '$3 == c && $4 == "full" { found = 1 } END { exit !found }' "$scratch/window"; then
        continue
      fi
      line=$(awk -v c="$commit" '$2 == c { print $1, $3; exit }' "$scratch/releases")
      name='' when=1
      if [[ -n $line ]]; then read -r name when <<< "$line"; fi
      printf '%s\t%s\t%s\t%s\t%s\n' "$when" "$name" "$commit" full observed >> "$scratch/window"
    done < "$RELEASE_PAIRS_OBSERVED"
  fi
  sort -t $'\t' -k1,1nr -s "$scratch/window" |
    jq -cRn '[inputs | split("\t") | {tag: .[1], commit: .[2], set: .[3], class: .[4]}]'
}

select_pairs() {
  local window=$1 key
  shift
  jq -e 'type == "array"' "$window" > /dev/null 2>&1 || fail "$window holds no window"
  (($# > 0)) || fail "name at least one pair to run again"
  for key; do
    [[ $key =~ $key_pattern ]] || fail "a pair to run again is set:commit, with set full, transition, rollback-floor or earlier-page, not '$key'"
  done
  jq -c '($ARGS.positional | reduce .[] as $key ([]; if index([$key]) then . else . + [$key] end)) as $keys |
    . as $window | [$keys[] | split(":") as [$set, $commit] |
      (first($window[] | select(.set == $set and .commit == $commit)) //
        {tag: (first($window[] | select(.commit == $commit) | .tag) // ""), commit: $commit, set: $set,
          class: (first($window[] | select(.commit == $commit) | .class) // "extra")})]' \
    "$window" --args "$@"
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

label_logs() {
  local label=$1 events
  shift
  for events; do
    [[ ! -f $events ]] || jq -r --arg label "$label" '
      select((.id.testResult.label // "" | sub("^@@?"; "")) == $label) | .testResult.testActionOutput[]? |
      select(.name == "test.log") | .uri' "$events" 2> /dev/null | sed -n 's|^file://||p' || :
  done
}

label_status() {
  local label=$1 events status=''
  shift
  for events; do
    [[ ! -f $events ]] || status=$(jq -r --arg label "$label" '
      select((.id.testSummary.label // "" | sub("^@@?"; "")) == $label) | .testSummary.overallStatus' "$events" 2> /dev/null |
      tail -n 1) || status=''
    [[ -z $status ]] || break
  done
  case $status in
    PASSED) echo passed ;;
    '') echo absent ;;
    *) tr '[:upper:]' '[:lower:]' <<< "$status" ;;
  esac
}

loaded() {
  local log
  for log in "$@"; do
    [[ ! -f $log ]] || sed -n 's/.* \(DISPATCH_[A-Z_]*_BUILD\) holds the build of commit \([0-9a-f]\{40\}\)$/\1 \2/p' "$log"
  done | sort -u | jq -Rn '[inputs | split(" ") | {key: .[0], value: .[1]}] | group_by(.key) |
    map({key: .[0].key, value: map(.value)}) | from_entries'
}

run_bazel() {
  local events=$scratch/events-${#events_files[@]}.json status=0 log
  "${bazel[@]}" test "${options[@]}" "--build_event_json_file=$events" "$@" || status=$?
  events_files+=("$events")
  if [[ -f $events ]]; then
    while IFS= read -r log; do logs+=("$log"); done < <(test_logs "$events")
  fi
  return "$status"
}

case_row() {
  jq -cn --arg case "$1" --arg status "$2" --argjson loaded "$3" '{case: $case, status: $status, loaded: $loaded}' >> "$scratch/cases"
}

label_cases() {
  local label status
  local -a found
  for label; do
    status=$(label_status "$label" ${events_files[@]+"${events_files[@]}"})
    mapfile -t found < <(label_logs "$label" ${events_files[@]+"${events_files[@]}"})
    case_row "$label" "$status" "$(loaded ${found[@]+"${found[@]}"})"
    [[ $status == passed ]] || failed+=("$label ($status)")
  done
}

roster_query() {
  local found
  found=$("${bazel[@]}" query --config=ci "$1") || return 1
  printf '%s\n' "$found" | sed '/^$/d' | sort -u
}

browser_roster() {
  local universe="filter(\"$browser\", tests(//packages/dispatch:all))" build name
  roster_query "$universe" > "$scratch/roster-all" ||
    fail "bazel query could not name the end-to-end two-build tests"
  [[ -s $scratch/roster-all ]] || fail "bazel query names no e2e_cross_build_previous* or e2e_multiprocess_two_builds_* test"
  for build in previous earlier_page; do
    roster_query "let t = $universe in \$t intersect rdeps(\$t, //packages/envoy/scripts:dispatch_${build}_release, 1)" \
      > "$scratch/roster-$build" || fail "bazel query could not name the end-to-end tests whose data names dispatch_${build}_release"
  done
  while IFS= read -r name; do
    fail "$name names both the previous release and the earlier page's release in its data, so no one pair owns it"
  done < <(comm -12 "$scratch/roster-previous" "$scratch/roster-earlier_page")
  while IFS= read -r name; do
    fail "$name names neither the previous release nor the earlier page's release in its data, so no pair owns it"
  done < <(sort -u "$scratch/roster-previous" "$scratch/roster-earlier_page" | comm -23 "$scratch/roster-all" -)
}

test_set() {
  local set=$1 pair=$2 case log filter status found subtests=0 conclusion=success variable=DISPATCH_PREVIOUS_BUILD
  shift 2
  full_commit "$pair"
  local -a bazel options labels go failed=() logs=() events_files=() caller=("$@")
  read -r -a bazel <<< "${RELEASE_PAIRS_BAZEL:-bazel}"
  options=(--config=ci --remote_download_minimal --flaky_test_attempts=1 --package_path=%workspace%
    --nobuild_runfile_links --skip_incompatible_explicit_targets
    --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion '--test_timeout=60,300,900,4200'
    --build_tests_only --jobs=100)
  : > "$scratch/cases"
  case $set in
    rollback-floor)
      variable=DISPATCH_ROLLBACK_FLOOR_BUILD
      echo "release-pairs: the rollback-floor subtests at $(git rev-parse HEAD), whose rollback floor the window gives as $pair"
      ;;
    earlier-page) echo "release-pairs: the earlier page's end-to-end tests at $(git rev-parse HEAD), whose earlier page the window gives as $pair" ;;
    full | transition)
      options+=("--repo_env=TWO_BUILDS_PREVIOUS=$pair")
      echo "release-pairs: the $set set at $(git rev-parse HEAD) beside TWO_BUILDS_PREVIOUS=$pair"
      ;;
    *) usage ;;
  esac
  case $set in
    full | earlier-page)
      browser_roster
      if [[ $set == full ]]; then
        mapfile -t labels < "$scratch/roster-previous"
        go=("${go_targets[@]}")
      else
        mapfile -t labels < "$scratch/roster-earlier_page"
        go=()
      fi
      ((${#labels[@]} > 0)) || fail "no end-to-end test of packages/dispatch belongs to the $set set"
      printf 'release-pairs: %s\n' ${go[@]+"${go[@]}"} "${labels[@]}"
      if ((${#go[@]} > 0)); then
        run_bazel "${caller[@]}" -- "${go[@]}" || failed+=("the Dispatch targets (bazel exit $?)")
      fi
      run_bazel "${caller[@]}" -- "${labels[@]}" || failed+=("the end-to-end tests (bazel exit $?)")
      label_cases ${go[@]+"${go[@]}"} "${labels[@]}"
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
        local -a only=('--test_arg=-test.skip=/^rollback-floor$')
        if [[ $set == rollback-floor ]]; then
          filter+=/^rollback-floor\$
          only=()
        fi
        echo "release-pairs: $twobuild -test.run=$filter"
        status=0
        local before=${#logs[@]}
        run_bazel --test_sharding_strategy=disabled "--test_arg=-test.run=$filter" ${only[@]+"${only[@]}"} \
          "${caller[@]}" -- "$twobuild" || status=$?
        log=${logs[before]-}
        if ((status != 0)); then
          failed+=("$case (bazel exit $status)")
          case_row "$case" failed "$(loaded "$log")"
        elif [[ -z $log || ! -f $log ]]; then
          failed+=("$case (Bazel names no test log)")
          case_row "$case" absent '{}'
        elif ! grep -qE -- "^--- PASS: $case( |$)" "$log"; then
          failed+=("$case (the test log shows no pass of it, so the filter ran nothing)")
          case_row "$case" absent "$(loaded "$log")"
        elif [[ $set == rollback-floor ]]; then
          if grep -qE -- "^ +--- PASS: $case/rollback-floor( |$)" "$log"; then
            subtests=$((subtests + 1))
            case_row "$case/rollback-floor" passed "$(loaded "$log")"
          fi
        else
          case_row "$case" passed "$(loaded "$log")"
        fi
      done
      if [[ $set == transition ]]; then
        echo "release-pairs: $schema"
        run_bazel "${caller[@]}" -- "$schema" || failed+=("$schema (bazel exit $?)")
        label_cases "$schema"
      elif ((subtests == 0)) && ((${#failed[@]} == 0)); then
        failed+=("no test of ${sources[0]} ran a rollback-floor subtest")
      fi
      ;;
  esac
  ((${#failed[@]} == 0)) || conclusion=failure
  if [[ -n ${RELEASE_PAIRS_RESULT-} ]]; then
    jq -cs --arg set "$set" --arg commit "$pair" --arg tested "$(git rev-parse HEAD)" --arg conclusion "$conclusion" \
      --arg variable "$variable" '{set: $set, commit: $commit, tested: $tested, conclusion: $conclusion,
        loaded: {($variable): ([.[].loaded[$variable] // [] | .[]] | unique)}, cases: ., failures: $ARGS.positional}' \
      --args ${failed[@]+"${failed[@]}"} < "$scratch/cases" > "$RELEASE_PAIRS_RESULT"
  fi
  ((${#failed[@]} == 0)) || fail "the $set set failed beside $pair: $(printf '%s; ' "${failed[@]}")"
}

record() {
  local tag=$1 commit=$2 round=$3 run=$4 attempt=$5 window=$6 results=$7 go
  release_tag "$tag"
  full_commit "$commit"
  [[ $round =~ ^[0-2]$ && $run =~ ^[0-9]+$ && $attempt =~ ^[1-9][0-9]*$ ]] ||
    fail "give the round (0 to 2), the run and its attempt as numbers, not '$round' '$run' '$attempt'"
  jq -e 'type == "array" and length > 0' "$window" > /dev/null 2>&1 || fail "$window holds no window"
  [[ -d $results ]] || fail "$results is no directory of pair results"
  local -a files
  mapfile -t files < <(shopt -s nullglob && printf '%s\n' "$results"/*.json)
  : > "$scratch/results"
  if ((${#files[@]} > 0)) && [[ -n ${files[0]} ]]; then
    jq -c -s 'if all(.[]; type == "object" and (.set | type) == "string" and (.commit | type) == "string") then .[]
      else error("no pair result") end' "${files[@]}" > "$scratch/results" 2> /dev/null ||
      fail "a file in $results is no pair result"
  fi
  go=$(printf '%s\n' "${go_targets[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')
  jq -n --arg release "$tag" --arg commit "$commit" --argjson round "$round" --argjson run "$run" --argjson attempt "$attempt" \
    --arg schema "$schema" --arg browser "$browser" --argjson go "$go" \
    --slurpfile window "$window" --slurpfile results "$scratch/results" '
    def variable: if .set == "rollback-floor" then "DISPATCH_ROLLBACK_FLOOR_BUILD" else "DISPATCH_PREVIOUS_BUILD" end;
    def builds($v): .loaded[$v] // [];
    def roster($pair):
      (.cases // []) as $cases | [$cases[].case] as $names |
      if $pair.set == "full" then
        [($go[] | select(. as $label | $names | index([$label]) | not) | "the roster case \(.) has no result"),
          (if any($names[]; test("^//packages/dispatch:e2e_cross_build_previous")) then empty
            else "no e2e_cross_build_previous case of the previous release has a result" end),
          (if any($names[]; test("^//packages/dispatch:e2e_multiprocess_two_builds_")) then empty
            else "no e2e_multiprocess_two_builds case has a result" end),
          ($names[] | select(. as $name | ($go | index([$name])) or ($name | test($browser)) | not) |
            "\(.) is no case of the full set")]
      elif $pair.set == "earlier-page" then
        [(if $names == [] then "no end-to-end case of the earlier page has a result" else empty end),
          ($names[] | select(test("^//packages/dispatch:e2e_cross_build_previous") | not) | "\(.) is no case of the earlier page")]
      elif $pair.set == "transition" then
        [(if $names | index([$schema]) then empty else "the roster case \($schema) has no result" end),
          (if any($names[]; test("^Test[A-Za-z0-9_]+$")) then empty else "no test of the transition set has a result" end)]
      else
        [(if $names == [] then "no rollback-floor subtest has a result" else empty end),
          ($names[] | select(test("^Test[A-Za-z0-9_]+/rollback-floor$") | not) | "\(.) is no rollback-floor subtest")]
      end;
    def built($pair; $v):
      (.cases // []) as $cases |
      [$cases[] | . as $case | builds($v) as $b |
        if $b == [$pair.commit] then empty
        elif $b != [] then "\($case.case) loaded \($v) of \($b | join(" ")), not \($pair.commit)"
        elif $pair.set == "transition" and $case.case != $schema then empty
        else "\($case.case) shows no build of \($v)" end] +
      (if $pair.set == "transition" and ([$cases[] | builds($v)[]] | unique) != [$pair.commit]
        then ["the transition set loaded \($v) of \([$cases[] | builds($v)[]] | unique | join(" ")), not \($pair.commit) alone"]
        else [] end);
    [$window[0][] | . as $pair | variable as $v |
      ([$results[] | select(.set == $pair.set and .commit == $pair.commit)] | max_by(.attempt // 0)) as $result |
      {tag, commit, set, class: (.class // "")} + if $result == null or ($result.conclusion | IN("success", "failure") | not) then
          {conclusion: (if $round == 2 then "terminal-missing" else "missing" end), retries: $round,
            tested: ($result.tested // ""), loaded: [], cases: ($result.cases // []),
            attempt: ($result.attempt // null), run_url: ($result.run_url // ""),
            failures: (($result.failures // []) + ["no usable result: \($result.conclusion // "none")"])}
        else
          ([(if $result.tested != $commit then "the leg tested \($result.tested // "no commit"), not the release commit \($commit)" else empty end)] +
            ($result | roster($pair)) + ($result | built($pair; $v)) +
            [($result.cases // [])[] | select(.status != "passed") | "\(.case) did not pass: \(.status)"] +
            (if $result.conclusion == "success" then [] else ($result.failures // []) + ["the leg failed"] end)) as $problems |
          {conclusion: (if $problems == [] then "success" else "failure" end), tested: $result.tested,
            loaded: ($result | builds($v)), cases: ($result.cases // []), attempt: $result.attempt,
            run_url: ($result.run_url // ""), failures: $problems}
        end] as $pairs |
    {release: $release, commit: $commit, run: $run, attempt: $attempt, round: $round, pairs: $pairs}'
}

merge() {
  local tag=$1 file
  shift
  release_tag "$tag"
  (($# > 0)) || fail "give at least one record of $tag"
  for file; do
    jq -e --arg tag "$tag" '.release == $tag and (.commit | type) == "string" and (.run | type) == "number" and
      (.attempt | type) == "number" and (.pairs | type) == "array"' "$file" > /dev/null 2>&1 ||
      fail "$file is no record of $tag"
  done
  jq -s --arg release "$tag" '
    def key: "\(.set) \(.commit)";
    ([.[].commit] | unique) as $commits |
    if ($commits | length) != 1 then error("the records of \($release) name the commits \($commits | join(" "))") else . end |
    sort_by(.run, .attempt) as $records |
    [$records[] | . as $record | .pairs[] | . + {run: $record.run, run_attempt: $record.attempt}] as $rows |
    [$rows[] | key] as $order |
    {release: $release, commit: $commits[0],
      runs: [$records[] | {run, attempt, round}],
      pairs: [$order | reduce .[] as $key ([]; if index([$key]) then . else . + [$key] end) | .[] as $key |
        [$rows[] | select(key == $key)] as $found |
        ([$found[] | select(.conclusion | IN("success", "failure", "terminal-missing"))] | first) // ($found | last)]}' "$@" ||
    fail "the records of $tag do not merge"
}

missing() {
  jq -e '.pairs | type == "array"' "$1" > /dev/null 2>&1 || fail "$1 holds no pairs"
  jq -r '.pairs[] | select(.conclusion == "missing") | "\(.set):\(.commit)"' "$1"
}

check() {
  local bad
  jq -e '.pairs | type == "array" and length > 0' "$1" > /dev/null 2>&1 || fail "$1 holds no pairs"
  bad=$(jq -r '[.pairs[] | select(.conclusion != "success") |
    "\(.set) beside \(.tag) (\(.commit)): \(.conclusion)\(if (.failures // []) == [] then "" else " (\(.failures | join("; ")))" end)"] |
    join("; ")' "$1")
  [[ -z $bad ]] || fail "$bad"
}

start() {
  local ref=$1 tag=$2 extra=$3 retry=$4 round=$5 try commit key delay=${RELEASE_PAIRS_RETRY_DELAY:-10}
  release_tag "$tag"
  [[ -n $ref ]] || fail "give the ref to start the workflow at"
  [[ $round =~ ^[0-2]$ ]] || fail "give the round as 0, 1 or 2, not '$round'"
  for commit in $extra; do full_commit "$commit"; done
  for key in $retry; do [[ $key =~ $key_pattern ]] || fail "a pair to run again is set:commit, not '$key'"; done
  for try in 1 2 3; do
    if timeout 30 gh workflow run "$workflow" -R "${GITHUB_REPOSITORY:?}" --ref "$ref" -f "release=$tag" -f "extra=$extra" \
      -f "retry=$retry" -f "round=$round"; then
      echo "release-pairs: started $workflow for $tag (round $round) at $ref"
      return 0
    fi
    echo "release-pairs: try $try of 3 to start $workflow for $tag failed" >&2
    ((try == 3)) || sleep "$((delay * try))"
  done
  fail "$workflow did not start for $tag after three tries"
}

reconcile() {
  local ref=$1 now since settled tag unstarted=0 records merged keys title tries
  [[ -n $ref ]] || fail "give the ref to start the workflow at"
  now=$(date -u +%s)
  since=$((now - 2 * 86400)) settled=$((now - 15 * 60))
  gh api "repos/${GITHUB_REPOSITORY:?}/releases?per_page=100" > "$scratch/releases.json" ||
    fail "cannot read the releases of $GITHUB_REPOSITORY"
  gh api --paginate "repos/$GITHUB_REPOSITORY/actions/workflows/$workflow/runs?event=workflow_dispatch&created=%3E%3D$(date -u -d "@$since" +%Y-%m-%dT%H:%M:%SZ)&per_page=100" \
    --jq '.workflow_runs[] | "\(.status)\t\(.display_title)"' > "$scratch/runs" ||
    fail "cannot read the runs of $workflow"
  jq -r --argjson since "$since" --argjson settled "$settled" '[.[] | select((.tag_name | test("^legion-envoy-v[0-9]+\\.[0-9]+\\.[0-9]+$")) and
      (.draft | not) and (.published_at != null) and ((.published_at | fromdateiso8601) as $at | $at >= $since and $at <= $settled) and
      any(.assets[]; .name == "SHA256SUMS"))] |
    sort_by(.published_at) | reverse | .[] |
    "\(.tag_name) \([.assets[].name | select(test("^dispatch-two-builds-[0-9]+-[0-9]+\\.json$"))] | length) \(any(.assets[]; .name == "dispatch-two-builds.json"))"' \
    "$scratch/releases.json" > "$scratch/candidates"
  while read -r tag records merged; do
    title="Dispatch release pairs · $tag"
    if awk -F '\t' -v title="$title" '$2 == title && $1 != "completed" { found = 1 } END { exit !found }' "$scratch/runs"; then
      echo "release-pairs: a run of $workflow is testing $tag"
      continue
    fi
    tries=$(awk -F '\t' -v title="$title" '$2 == title { n++ } END { print n + 0 }' "$scratch/runs")
    if ((tries >= 6)); then
      echo "release-pairs: $tag has had $tries runs in two days, so it gets no more from here"
      continue
    fi
    if ! gh api "repos/$GITHUB_REPOSITORY/contents/.github/scripts/release-pairs.sh?ref=$tag" --silent 2> "$scratch/floor"; then
      grep -q 'HTTP 404' "$scratch/floor" || fail "cannot tell whether $tag holds release-pairs.sh: $(tr '\n' ' ' < "$scratch/floor")"
      echo "release-pairs: $tag and each older release hold no release-pairs.sh, so they get no run"
      break
    fi
    keys=''
    if [[ $merged == true ]]; then
      gh release download "$tag" -R "$GITHUB_REPOSITORY" -p dispatch-two-builds.json -O "$scratch/merged.json" --clobber ||
        fail "cannot read dispatch-two-builds.json of $tag"
      keys=$(missing "$scratch/merged.json" | paste -sd ' ' -)
      if [[ -z $keys ]]; then continue; fi
      echo "release-pairs: $tag has pairs with no result: $keys"
    elif ((records > 0)); then
      echo "release-pairs: $tag has $records records and no dispatch-two-builds.json"
    else
      echo "release-pairs: $tag has no record"
    fi
    (start "$ref" "$tag" "" "$keys" 0) || unstarted=$((unstarted + 1))
  done < "$scratch/candidates"
  ((unstarted == 0)) || fail "$unstarted runs did not start"
}

case ${1-} in
  window) (($# >= 2)) || usage; shift; window "$@" ;;
  select) (($# >= 2)) || usage; shift; select_pairs "$@" ;;
  cases) (($# == 1)) || usage; cases "${sources[@]}" ;;
  test) (($# >= 3)) || usage; shift; test_set "$@" ;;
  record) (($# == 8)) || usage; shift; record "$@" ;;
  merge) (($# >= 2)) || usage; shift; merge "$@" ;;
  missing) (($# == 2)) || usage; missing "$2" ;;
  check) (($# == 2)) || usage; check "$2" ;;
  start) (($# == 6)) || usage; shift; start "$@" ;;
  reconcile) (($# == 2)) || usage; reconcile "$2" ;;
  *) usage ;;
esac
