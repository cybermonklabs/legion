#!/usr/bin/env bash
set -euo pipefail

if [[ ! ${1-} =~ ^[0-9a-f]{40}$ ]] ||
  ! { [[ $# == 1 ]] || [[ $# == 3 && $2 == --record ]] || [[ $# -ge 4 && $2 == --replay ]]; }; then
  printf 'Usage: %s BASE_SHA [--record DIR | --replay DIR LABEL...]\n' "$0" >&2
  exit 2
fi
base=$1
head=$(git rev-parse HEAD)
if ! git merge-base --is-ancestor "$base" "$head"; then
  printf 'UNKNOWN: %s is not a readable ancestor of %s\n' "$base" "$head" >&2
  exit 1
fi

mode=${2-}
work=${3:-}
if [[ -z $mode ]]; then
  work=$(mktemp -d "$RUNNER_TEMP/train-medium.XXXXXXXX")
fi
if [[ $mode != --replay ]]; then
  mkdir "$work/selector"
  if ! git archive "$base" .github/scripts/ci-required.py .github/changelog-packages |
    tar -x -C "$work/selector"; then
    printf 'UNKNOWN: cannot read the selector at %s\n' "$base" >&2
    exit 1
  fi
fi

source .github/scripts/ci-tools.sh
if [[ $(ci_tools_field bazel version) != "$(<.bazelversion)" ]]; then
  printf 'UNKNOWN: Bazel tool pin does not match .bazelversion\n' >&2
  exit 1
fi
bazel=$work/bazel
if ! ci_tools_fetch bazel "$bazel" || ! chmod 755 "$bazel"; then
  printf 'UNKNOWN: could not prepare the pinned Bazel executable\n' >&2
  exit 1
fi

bazel_startup=(--host_jvm_args=-Xmx16g)
selector_bazel=$work/selector-bazel
printf '#!/usr/bin/env bash\nexec %q%s "$@"\n' "$bazel" "$(printf ' %q' "${bazel_startup[@]}")" > "$selector_bazel"
chmod 755 "$selector_bazel"

/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
snapshots=$work/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$snapshots"
export LEGION_BASE_SHA=$base LEGION_BASE_KIND=merged-range LEGION_BASE_SNAPSHOTS=$snapshots

printf 'Train medium: base=%s head=%s\n' "$base" "$head"
extra_args=()
if [[ -n $mode ]]; then
  extra_args+=(--flaky_test_attempts=1 --runs_per_test=1 --build_event_json_file_path_conversion=false)
  extra_args+=("--invocation_id=$TRAIN_MEDIUM_INVOCATION")
fi
if [[ $mode == --replay ]]; then
  # A range can add or rename a test target, and Bazel refuses a whole test run that names a target main does not
  # have. So main replays only the selected labels that it has: the test rules that Bazel lists in their packages in
  # this checkout of the main base. A package with no BUILD file here is new, so main has none of its labels. Every
  # other package must load, or the query fails, this script stops, and train-medium-pr.py compares nothing with
  # main. That script judges a label that main does not have on the squash alone.
  patterns=$(python3 -I -c '
import json, os, sys
packages = dict.fromkeys(label[2:].partition(":")[0] for label in sys.argv[1:])
print(" ".join(json.dumps(f"//{package}:*") for package in packages
               if any(os.path.isfile(os.path.join(package, name)) for name in ("BUILD.bazel", "BUILD"))))
' "${@:4}")
  held=
  if [[ -n $patterns ]]; then
    held=$("$bazel" "${bazel_startup[@]}" query --lockfile_mode=error --output=label \
      "kind(\".*_test rule\$\", set($patterns))")
  fi
  python3 -I -c '
import sys
held = set(sys.argv[1].split())
for label in sys.argv[2:]:
    if label in held:
        print(label)
    else:
        print(f"Not at main, so not replayed: {label}", file=sys.stderr)
' "$held" "${@:4}" > "$work/labels"
else
  code=0
  LEGION_TESTED_BUILD_SERVICE=false BAZEL="$selector_bazel" python3 -I "$work/selector/.github/scripts/ci-required.py" \
    "$base" "$head" medium > "$work/labels" 2> "$work/selector.log" || code=$?
  cat "$work/selector.log" >&2
  sed -n 's/^Not run in train pod: //p' "$work/selector.log" > "$work/skipped"
  if ((code)); then
    exit "$code"
  fi
fi
selected=$(< "$work/labels")
if [[ -z $selected ]]; then
  printf 'No medium Bazel targets for this join.\n'
  exit 0
fi
mapfile -t labels <<< "$selected"
printf 'Train medium target: %s\n' "${labels[@]}"
if [[ $mode == --record ]]; then
  selected_query=$(python3 -I -c 'import json, sys; print("set(" + " ".join(map(json.dumps, sys.argv[1:])) + ")")' "${labels[@]}")
  "$bazel" "${bazel_startup[@]}" query --lockfile_mode=error --output=label \
    "attr(tags, \"go-case-cap\", $selected_query)" > "$work/go-labels"
fi
if [[ -n $mode ]]; then
  "$bazel" "${bazel_startup[@]}" info --config=ci bazel-testlogs > "$work/testlogs-path"
fi

source bazel/full-suite.sh
resources=$(full_suite_resource_args /sys/fs/cgroup)
previous=$(bash .github/actions/setup-bazel/day-old-release.sh "$head")
mapfile -t resource_args <<< "$resources"
exec "$bazel" "${bazel_startup[@]}" test --config=ci --nocache_test_results "${resource_args[@]}" "${extra_args[@]}" \
  "--repo_env=LEGION_BASE_SHA=$base" --repo_env=LEGION_BASE_KIND=merged-range \
  "--repo_env=LEGION_BASE_SNAPSHOTS=$snapshots" "--repo_env=TWO_BUILDS_PREVIOUS=$previous" "--build_metadata=COMMIT_SHA=$head" \
  "--build_event_json_file=$work/bep.json" "${labels[@]}"
