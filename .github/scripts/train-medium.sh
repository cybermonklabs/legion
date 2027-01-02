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
  patterns=$(python3 -I -c '
import json, os, stat, sys
patterns = []
for package in dict.fromkeys(label[2:].partition(":")[0] for label in sys.argv[1:]):
    found = False
    for name in ("BUILD.bazel", "BUILD"):
        path = os.path.join(package, name)
        try:
            os.lstat(path)
        except (FileNotFoundError, NotADirectoryError):
            continue
        except OSError as error:
            sys.exit(f"UNKNOWN: cannot read {path}: {error}")
        try:
            mode = os.stat(path).st_mode
        except OSError as error:
            sys.exit(f"UNKNOWN: cannot read {path}: {error}")
        if not stat.S_ISREG(mode):
            sys.exit(f"UNKNOWN: {path} is not a regular file")
        found = True
    if found:
        patterns.append(json.dumps(f"//{package}:*"))
print(" ".join(patterns))
' "${@:4}")
  targets=
  if [[ -n $patterns ]]; then
    targets=$("$bazel" "${bazel_startup[@]}" query --lockfile_mode=error --output=label_kind "set($patterns)")
  fi
  python3 -I -c '
import re, sys
held = set()
for line in sys.argv[1].splitlines():
    kind, _, label = line.rpartition(" ")
    if label.endswith(":*"):
        sys.exit(f"UNKNOWN: {label} is a target named *, so its package pattern names only that target")
    if re.fullmatch(".*_test rule", kind):
        held.add(label)
for label in sys.argv[2:]:
    if label in held:
        print(label)
    else:
        print(f"Not at main, so not replayed: {label}", file=sys.stderr)
' "$targets" "${@:4}" > "$work/labels"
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
