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
       release-pairs.sh evidence <legion-envoy-vX.Y.Z> <commit> <window file> <jobs file>

window    prints, as one line of JSON, the releases that the release is tested beside: each published
          legion-envoy release from D, the release that day-old-release.sh takes for the release's
          commit, up to the release before it (set full for D and for the release before it,
          transition for the others); the PREVIOUS_RELEASE_COMMIT of the commit's pins file where it
          is older than D (transition); and its ROLLBACK_FLOOR_COMMIT (rollback-floor).
cases     prints the tests of the transition set that this checkout declares, one a line.
test      runs Dispatch's two-build tests of a set at this checkout beside the release at <commit>.
          RELEASE_PAIRS_BAZEL holds the Bazel command and its startup options (default: bazel), and
          each <bazel option> goes to each bazel command after this script's own.
evidence  prints dispatch-two-builds.json from the window and the jobs of the run (one JSON object
          of GitHub's jobs API a line), and exits 1 unless each pair of the window has a job that
          succeeded.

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

test_log() {
  jq -r --arg label "$twobuild" '
    select(.id.testResult.label == $label) | .testResult.testActionOutput[]? |
    select(.name == "test.log") | .uri' "$1" | sed -n 's|^file://||p' | tail -n 1
}

test_set() {
  local set=$1 previous=$2 case log filter subtests=0 status found
  shift 2
  full_commit "$previous"
  local -a bazel options labels failed=()
  read -r -a bazel <<< "${RELEASE_PAIRS_BAZEL:-bazel}"
  options=(--config=ci --remote_download_minimal --flaky_test_attempts=1 --package_path=%workspace%
    --nobuild_runfile_links --skip_incompatible_explicit_targets "--repo_env=TWO_BUILDS_PREVIOUS=$previous"
    --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion '--test_timeout=60,300,900,4200'
    --build_tests_only --jobs=100)
  echo "release-pairs: the $set set at $(git rev-parse HEAD) beside TWO_BUILDS_PREVIOUS=$previous"
  case $set in
    full)
      found=$("${bazel[@]}" query --config=ci "--repo_env=TWO_BUILDS_PREVIOUS=$previous" \
        'filter("^//packages/dispatch:(e2e_cross_build_previous|e2e_multiprocess_two_builds_)", tests(//packages/dispatch:all))') ||
        fail "bazel query could not name the end-to-end two-build tests"
      mapfile -t labels < <(printf '%s' "$found" | sed '/^$/d')
      ((${#labels[@]} > 0)) || fail "bazel query names no e2e_cross_build_previous* or e2e_multiprocess_two_builds_* test"
      labels=("$twobuild" "$dispatch:dispatch_twobuild_previous_documents_test" "$dispatch:dispatch_previous_schema_test"
        "$dispatch:dispatch_issue_rls_previous_test" "${labels[@]}")
      printf 'release-pairs: %s\n' "${labels[@]}"
      "${bazel[@]}" test "${options[@]}" "$@" -- "${labels[@]}"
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
        [[ $set == transition ]] || filter+=/^rollback-floor\$
        echo "release-pairs: $twobuild -test.run=$filter"
        rm -f -- "$scratch/events.json"
        status=0
        "${bazel[@]}" test "${options[@]}" --test_sharding_strategy=disabled "--test_arg=-test.run=$filter" \
          "--build_event_json_file=$scratch/events.json" "$@" -- "$twobuild" || status=$?
        log=$(test_log "$scratch/events.json" 2> /dev/null) || log=''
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
        status=0
        "${bazel[@]}" test "${options[@]}" "$@" -- "$dispatch:dispatch_previous_schema_test" || status=$?
        ((status == 0)) || failed+=("$dispatch:dispatch_previous_schema_test (bazel exit $status)")
      elif ((subtests == 0)) && ((${#failed[@]} == 0)); then
        failed+=("no test of ${sources[0]} ran a rollback-floor subtest")
      fi
      ((${#failed[@]} == 0)) || fail "the $set set failed beside $previous: $(printf '%s; ' "${failed[@]}")"
      ;;
    *) usage ;;
  esac
}

evidence() {
  local tag=$1 commit=$2 window=$3 jobs=$4
  release_tag "$tag"
  full_commit "$commit"
  jq -e 'type == "array" and length > 0' "$window" > /dev/null 2>&1 || fail "$window holds no window"
  jq -s -e 'all(.[]; type == "object")' "$jobs" > /dev/null 2>&1 || fail "$jobs holds no jobs of the run"
  jq -n --arg release "$tag" --arg commit "$commit" --slurpfile window "$window" --slurpfile jobs "$jobs" '
    ($jobs | map({key: .name, value: .}) | from_entries) as $by |
    {release: $release, commit: $commit, pairs: [$window[0][] |
      ($by["pair \(.set) \(.commit)"] // {}) as $job |
      {tag, commit, set, conclusion: ($job.conclusion // "missing"), job_url: ($job.html_url // "")}]}'
}

case ${1-} in
  window) (($# >= 2)) || usage; shift; window "$@" ;;
  cases) (($# == 1)) || usage; cases "${sources[@]}" ;;
  test) (($# >= 3)) || usage; shift; test_set "$@" ;;
  evidence)
    (($# == 5)) || usage
    result=$(evidence "$2" "$3" "$4" "$5")
    printf '%s\n' "$result"
    jq -e '.pairs | all(.conclusion == "success")' <<< "$result" > /dev/null ||
      fail "$(jq -r '[.pairs[] | select(.conclusion != "success") | "\(.set) beside \(.tag) (\(.commit)): \(.conclusion)"] | join("; ")' <<< "$result")"
    ;;
  *) usage ;;
esac
