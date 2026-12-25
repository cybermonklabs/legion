#!/usr/bin/env bash
set -euo pipefail
: "${GITHUB_ACTIONS:?Run only in the later authorized GitHub job}"
[[ $GITHUB_ACTIONS == true ]]
: "${REPAIRED_HEAD:?Set the approved full repaired commit}"
: "${REGISTRY_BASE_SHA:?Set the approved comparison base}"
: "${LEGION_BASE_SNAPSHOTS:?Stage the approved comparison snapshots before this route}"
: "${RESOURCE_OUT:?Set a new writable absolute artifact directory}"
[[ $RESOURCE_OUT == /* ]]
RESOURCE_OUT=$(readlink -m "$RESOURCE_OUT")
case $RESOURCE_OUT in
  /tmp|/tmp/*)
    printf 'RESOURCE_OUT must be outside /tmp; CI keeps sandbox /tmp private.\n' >&2
    exit 2
    ;;
esac
[[ $REPAIRED_HEAD =~ ^[0-9a-f]{40}$ ]]
[[ $REGISTRY_BASE_SHA =~ ^[0-9a-f]{40}$ ]]
[[ $REPAIRED_HEAD != 52a719633be58224c744abe2fff02f1390024d0b ]]
[[ $(git rev-parse HEAD) == "$REPAIRED_HEAD" ]]
[[ -z $(git status --porcelain) ]]
[[ $(git merge-base HEAD origin/main) == "$REGISTRY_BASE_SHA" ]]
[[ -d $LEGION_BASE_SNAPSHOTS ]]
[[ ! -e $RESOURCE_OUT ]]
mkdir -p "$RESOURCE_OUT"

script_dir=$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")
for file in github_route.sh external_sampler.py test_launcher.py analyze_external.py namespace_preflight.py validate_fixture.py; do
  cp "$script_dir/$file" "$RESOURCE_OUT/$file"
done
script_dir=$RESOURCE_OUT
python=$(command -v python3)
bazel=$(command -v bazel)
[[ -n $bazel && -x $bazel ]]
export PYTHONDONTWRITEBYTECODE=1

printf 'ROUTE_START utc=%s head=%s base=%s uid=%s kernel=%s\n' \
  "$(date -u +%FT%TZ)" "$REPAIRED_HEAD" "$REGISTRY_BASE_SHA" "$(id -u)" "$(uname -r)"
"$bazel" --version
ps -eo pid,ppid,etime,args > "$RESOURCE_OUT/processes-before.txt"

install_base=$("$bazel" info install_base)
[[ -x $install_base/linux-sandbox ]]
sha256sum "$script_dir/github_route.sh" "$script_dir/external_sampler.py" "$script_dir/test_launcher.py" \
  "$script_dir/analyze_external.py" "$script_dir/namespace_preflight.py" "$script_dir/validate_fixture.py" \
  "$bazel" "$install_base/linux-sandbox" | tee "$RESOURCE_OUT/tool-digests.txt"

printf 'ACCOUNTING_PREFLIGHT cwd=%q command=%q %q\n' "$PWD" "$python" "$script_dir/validate_fixture.py"
"$python" "$script_dir/validate_fixture.py" 2>&1 | tee "$RESOURCE_OUT/accounting-preflight.log"
printf 'NAMESPACE_PREFLIGHT cwd=%q command=%q %q --linux-sandbox %q\n' \
  "$PWD" "$python" "$script_dir/namespace_preflight.py" "$install_base/linux-sandbox"
"$python" "$script_dir/namespace_preflight.py" --linux-sandbox "$install_base/linux-sandbox" 2>&1 \
  | tee "$RESOURCE_OUT/namespace-preflight.log"

format=//tools/moves/registry:registry_format_test
fill=//tools/moves/registry:gazelle_cache
policy=//bazel/sh:test_path_ci
export LEGION_BASE_SHA=$REGISTRY_BASE_SHA LEGION_BASE_KIND=pull-request REGISTRY_MODE=head REGISTRY_HEAD_SHA=$REPAIRED_HEAD
export REGISTRY_BASE_SHA LEGION_BASE_SNAPSHOTS
repo_env=("--repo_env=LEGION_BASE_SHA=$REGISTRY_BASE_SHA"
          --repo_env=LEGION_BASE_KIND=pull-request
          --repo_env=REGISTRY_MODE=head
          "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA"
          "--repo_env=REGISTRY_HEAD_SHA=$REPAIRED_HEAD")
flags=(--config=ci --remote_download_minimal --skip_incompatible_explicit_targets
       "${repo_env[@]}"
       "--build_metadata=COMMIT_SHA=$REPAIRED_HEAD")

"$bazel" query "${repo_env[@]}" --output=build "$format" > "$RESOURCE_OUT/format-target-build.txt"
for label in "$format" "$fill" "$policy"; do
  name=${label##*:}
  "$bazel" query "${repo_env[@]}" "deps($label)" --output=label > "$RESOURCE_OUT/deps-before-$name.txt"
  "$python" - "$RESOURCE_OUT/deps-before-$name.txt" <<'PY'
import json, sys
labels = open(sys.argv[1]).read().splitlines()
forbidden = [value for value in labels if 'pulumi' in value or '/go/gcp/compute' in value]
print('CLOSURE_GATE', json.dumps(dict(file=sys.argv[1], labels=len(labels), forbidden=forbidden)))
if forbidden:
    raise SystemExit(73)
PY
done

"$bazel" build "${flags[@]}" \
  --build_event_json_file="$RESOURCE_OUT/prebuild-bep.json" \
  --profile="$RESOURCE_OUT/prebuild-profile.json.gz" \
  "$format" "$fill" "$policy"

bin=$("$bazel" info "${flags[@]}" bazel-bin)
ci_runfiles=$bin/bazel/sh/test_path_ci.runfiles
[[ -x $ci_runfiles/_main/bazel/sh/test_path_refuse ]]
export RESOURCE_CI_RUNFILES=$ci_runfiles
export RESOURCE_CI_POLICY=$PWD/bazel/sh/test-path.sh
export RESOURCE_LAUNCHER=$script_dir/test_launcher.py
export RESOURCE_PYTHON=$python
cat > "$RESOURCE_OUT/restore-srcdir.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
export TEST_SRCDIR=$RESOURCE_REAL_TEST_SRCDIR
unset RESOURCE_REAL_TEST_SRCDIR RESOURCE_CI_RUNFILES RESOURCE_CI_POLICY RESOURCE_LAUNCHER RESOURCE_PYTHON RESOURCE_RESTORE_SRCDIR
exec "$@"
SH
cat > "$RESOURCE_OUT/measure-under.sh" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
exec "$RESOURCE_PYTHON" "$RESOURCE_LAUNCHER" --socket "$RESOURCE_SUPERVISOR_SOCKET" -- \
  /bin/bash -c 'export RESOURCE_REAL_TEST_SRCDIR=$TEST_SRCDIR; export TEST_SRCDIR=$RESOURCE_CI_RUNFILES; exec /bin/bash "$RESOURCE_CI_POLICY" "$1" "${@:2}"' \
  resource-ci-policy "$RESOURCE_RESTORE_SRCDIR" "$@"
SH
chmod 755 "$RESOURCE_OUT/restore-srcdir.sh" "$RESOURCE_OUT/measure-under.sh"
export RESOURCE_RESTORE_SRCDIR=$RESOURCE_OUT/restore-srcdir.sh
ps -eo pid,ppid,etime,args > "$RESOURCE_OUT/processes-test-before.txt"

set +e
PYTHONDONTWRITEBYTECODE=1 "$python" "$script_dir/external_sampler.py" --out "$RESOURCE_OUT/test" --interval 0.25 -- \
  "$bazel" test "${flags[@]}" --nocache_test_results --test_output=all --test_size_filters=small \
  --build_tests_only --run_under="$RESOURCE_OUT/measure-under.sh" \
  --test_env=RESOURCE_SUPERVISOR_SOCKET --test_env=RESOURCE_CI_RUNFILES --test_env=RESOURCE_CI_POLICY \
  --test_env=RESOURCE_LAUNCHER --test_env=RESOURCE_PYTHON --test_env=RESOURCE_RESTORE_SRCDIR \
  --build_event_json_file="$RESOURCE_OUT/test-bep.json" --profile="$RESOURCE_OUT/test-profile.json.gz" "$format"
measure_rc=$?
if [[ -f "$RESOURCE_OUT/test.jsonl" ]]; then
  "$python" "$script_dir/analyze_external.py" "$RESOURCE_OUT/test.jsonl" --out "$RESOURCE_OUT/analysis.json" --require-complete
  analysis_rc=$?
else
  analysis_rc=2
fi
logs=$("$bazel" info "${flags[@]}" bazel-testlogs)
if [[ -f "$logs/tools/moves/registry/registry_format_test/test.log" ]]; then
  cp "$logs/tools/moves/registry/registry_format_test/test.log" "$RESOURCE_OUT/test.log"
else
  printf 'MISSING_TEST_LOG %s\n' "$logs/tools/moves/registry/registry_format_test/test.log"
fi
if [[ -f "$logs/tools/moves/registry/registry_format_test/test.xml" ]]; then
  cp "$logs/tools/moves/registry/registry_format_test/test.xml" "$RESOURCE_OUT/test.xml"
else
  printf 'MISSING_TEST_XML %s\n' "$logs/tools/moves/registry/registry_format_test/test.xml"
fi
ps -eo pid,ppid,etime,args > "$RESOURCE_OUT/processes-after.txt"
"$bazel" shutdown || true
set -e

"$python" - "$RESOURCE_OUT" "$measure_rc" "$analysis_rc" <<'PY'
import hashlib, json, os, pathlib, sys
out = pathlib.Path(sys.argv[1])
files = {}
for path in sorted(out.iterdir()):
    if path.is_file():
        files[path.name] = dict(bytes=path.stat().st_size,
                                sha256=hashlib.sha256(path.read_bytes()).hexdigest())
provenance = dict(
    repaired_head=os.environ["REPAIRED_HEAD"],
    registry_base_sha=os.environ["REGISTRY_BASE_SHA"],
    github_run_id=os.environ.get("GITHUB_RUN_ID"),
    github_run_attempt=os.environ.get("GITHUB_RUN_ATTEMPT"),
    github_job=os.environ.get("GITHUB_JOB"),
    github_sha=os.environ.get("GITHUB_SHA"),
    github_ref=os.environ.get("GITHUB_REF"),
    measure_exit=int(sys.argv[2]),
    analysis_exit=int(sys.argv[3]),
    files=files,
)
(out / "provenance.json").write_text(json.dumps(provenance, indent=2) + "\n")
print("ROUTE_PROVENANCE", json.dumps(dict(measure_exit=provenance["measure_exit"],
                                          analysis_exit=provenance["analysis_exit"],
                                          file_count=len(files))))
PY

printf 'MEASUREMENT_EXIT=%s ANALYSIS_EXIT=%s\n' "$measure_rc" "$analysis_rc"
printf 'Retain the entire artifact directory, including JSONL, BEP, XML and logs; report before another run.\n'
if [[ $measure_rc != 0 ]]; then exit "$measure_rc"; fi
exit "$analysis_rc"
