#!/usr/bin/env bash
# The cases of live-times.sh, run through the real script with a stand-in gh, which answers from a
# fixture of the Actions API, and a stand-in bazel, whose `test-times supplement` folds a run into
# the table as one row and one supplemental head.
#
# fetch: the newest unexpired test-times artifact of a run on main of this repository, not one of
# another branch, of a fork, nor an expired one; a failed list, no such artifact, a failed download,
# and an artifact with no table or a table with no targets object each write nothing, say why in a
# ::notice:: line and exit 0. fold: from the newest live table, else the checked-in one, the staging
# runs of the last day that the table has not folded, at most the latest 8 to end, in the order the
# runs ended, each with its run.json and its artifacts beside it; a run whose download or fold
# fails is named in a ::warning:: and left out, and the next is folded; a fold whose list or
# download of the newest table fails exits 1 and keeps no table.
#
# Run from anywhere: .github/scripts/ci-targets/live-times.test.sh
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$here/../test-lib.sh"
SCRIPT=$here/live-times.sh
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT

# The stand-ins, on PATH: gh answers from $FAKE_DIR and logs each call to $FAKE_DIR/calls.
mkdir -p "$scratch/bin"
cat > "$scratch/bin/gh" <<'PY'
#!/usr/bin/env python3
import json, os, pathlib, subprocess, sys
args, fake = sys.argv[1:], pathlib.Path(os.environ["FAKE_DIR"])
with open(fake / "calls", "a") as log:
    log.write(" ".join(args) + "\n")
def fail(name):
    if (fake / f"fail-{name}").exists():
        sys.stderr.write(f"HTTP 502: {name} failed\n")
        sys.exit(1)
if args[:4] == ["api", "-X", "GET", "repos/o/r/actions/artifacts"]:
    fail("list")
    sys.stdout.write((fake / "artifacts.json").read_text())
elif args[0] == "api" and args[1].startswith("repos/o/r/actions/artifacts/") and args[1].endswith("/zip"):
    number = args[1].split("/")[-2]
    fail(f"zip-{number}")
    sys.stdout.buffer.write((fake / f"zip-{number}").read_bytes())
elif args[:2] == ["api", "--paginate"] and "repos/o/r/actions/workflows/ci.yaml/runs" in args:
    flt = args[args.index("--jq") + 1]
    out = subprocess.run(["jq", "-r", flt], input=(fake / "runs.json").read_text(), capture_output=True, text=True, check=True)
    sys.stdout.write(out.stdout)
elif args[0] == "api" and args[1].startswith("repos/o/r/actions/runs/"):
    print(json.dumps({"id": int(args[1].split("/")[-1])}))
elif args[:2] == ["run", "download"]:
    fail(f"download-{args[2]}")
    target = pathlib.Path(args[args.index("-D") + 1])
    (target / "bazel-bep-test-arm64-1").mkdir(parents=True, exist_ok=True)
else:
    sys.stderr.write(f"stand-in gh: no answer for {args}\n")
    sys.exit(1)
PY
# bazel run //tools/bazelci/cmd/test-times -- supplement --runs <id> --artifacts <dir> --out <table>
cat > "$scratch/bin/bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
echo "bazel $*" >> "$FAKE_DIR/calls"
args=("$@")
id=${args[5]} artifacts=${args[7]} table=${args[9]}
[ ! -e "$FAKE_DIR/fail-supplement-$id" ] || { echo "test-times: run $id executed no test" >&2; exit 1; }
[ -s "$artifacts/$id/run.json" ] && [ -d "$artifacts/$id/bazel-bep-test-arm64-1" ] || { echo "no evidence of $id" >&2; exit 1; }
jq --arg id "$id" '.supplemental_heads[$id] = "h" | .targets["//t:test_" + $id] = {uncached_seconds: 1, uncached_runs: [$id]}' \
  "$table" > "$table.new"
mv "$table.new" "$table"
SH
chmod +x "$scratch/bin/gh" "$scratch/bin/bazel"

# fixture <name>: a new $FAKE_DIR and checkout under $scratch/<name>, with the checked-in table.
fixture() {
  local dir=$scratch/$1
  mkdir -p "$dir/fake" "$dir/repo/.github/ci"
  echo '{"head": "c", "targets": {"//t:checked_in": {"uncached_seconds": 5, "uncached_runs": ["1"]}}}' \
    > "$dir/repo/.github/ci/test-times.json"
  echo '{"artifacts": []}' > "$dir/fake/artifacts.json"
  echo '{"workflow_runs": []}' > "$dir/fake/runs.json"
  echo "$dir"
}
# artifact <fake> <id> <run> <branch> <expired> <head repository>: one entry of the list.
artifact() {
  jq --argjson id "$2" --argjson run "$3" --arg branch "$4" --argjson expired "$5" --argjson head "$6" \
    '.artifacts += [{id: $id, expired: $expired, created_at: "2026-12-21T0\($id % 10):00:00Z",
      workflow_run: {id: $run, head_branch: $branch, repository_id: 7, head_repository_id: $head}}]' \
    "$1/artifacts.json" > "$1/a.json"
  mv "$1/a.json" "$1/artifacts.json"
}
# zipped <fake> <id> <member> <text>: the artifact's zip, holding one member.
zipped() {
  python3 - "$1/zip-$2" "$3" "$4" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1], "w") as archive:
    archive.writestr(sys.argv[2], sys.argv[3])
PY
}
# run_script <dir> <args>...: live-times.sh in <dir>/repo, its output in <dir>/out and status in <dir>/status.
run_script() {
  local dir=$1
  shift
  set +e
  (cd "$dir/repo" && PATH="$scratch/bin:$PATH" FAKE_DIR="$dir/fake" GITHUB_REPOSITORY=o/r GH_TOKEN=t \
    "$SCRIPT" "$@") > "$dir/out" 2>&1
  echo $? > "$dir/status"
  set -e
}

echo "fetch: the newest unexpired table of a run on main of this repository"
dir=$(fixture newest)
artifact "$dir/fake" 10 100 main false 7
artifact "$dir/fake" 20 200 main false 7
artifact "$dir/fake" 25 250 feature false 7
artifact "$dir/fake" 28 280 main false 9
artifact "$dir/fake" 30 300 main true 7
zipped "$dir/fake" 20 test-times.json '{"targets": {"//t:a": {"uncached_seconds": 2, "uncached_runs": ["200"]}}}'
run_script "$dir" fetch "$dir/table.json"
check "exits 0" "$(is "$(cat "$dir/status")" 0)"
check "writes artifact 20's table" "$(is "$(jq -c '.targets | keys' "$dir/table.json" 2>/dev/null)" '["//t:a"]')"
check "names run 200" "$(contains "$(cat "$dir/out")" "run 200's table")"
check "downloads no other artifact" "$(is "$(grep -c '/zip$' "$dir/fake/calls")" 1)"

for name in list none download member targets; do
  echo "fetch: $name gives no table and a notice"
  dir=$(fixture "no-$name")
  artifact "$dir/fake" 20 200 main false 7
  case $name in
    list) touch "$dir/fake/fail-list" ;;
    none) echo '{"artifacts": []}' > "$dir/fake/artifacts.json" ;;
    download) touch "$dir/fake/fail-zip-20" ;;
    member) zipped "$dir/fake" 20 other.json '{"targets": {}}' ;;
    targets) zipped "$dir/fake" 20 test-times.json '{"rows": {}}' ;;
  esac
  [ -e "$dir/fake/zip-20" ] || [ "$name" != download ] || zipped "$dir/fake" 20 test-times.json '{"targets": {}}'
  run_script "$dir" fetch "$dir/table.json"
  check "$name: exits 0" "$(is "$(cat "$dir/status")" 0)"
  check "$name: writes nothing" "$(is "$([ -e "$dir/table.json" ] && echo written || echo none)" none)"
  check "$name: says why" "$(contains "$(cat "$dir/out")" '^::notice::live test times: ')"
done

# runs <fake> <id> <updated_at> <branch>...: the ci.yaml runs the list answers.
runs() {
  local fake=$1
  shift
  while [ $# -gt 0 ]; do
    jq --argjson id "$1" --arg at "$2" --arg branch "$3" '.workflow_runs += [{id: $id, updated_at: $at, head_branch: $branch}]' \
      "$fake/runs.json" > "$fake/r.json"
    mv "$fake/r.json" "$fake/runs.json"
    shift 3
  done
}

echo "fold: from the newest live table, each unfolded staging run in the order the runs ended"
dir=$(fixture fold)
artifact "$dir/fake" 20 200 main false 7
zipped "$dir/fake" 20 test-times.json '{"targets": {"//t:a": {"uncached_seconds": 2, "uncached_runs": ["200"]}}, "supplemental_heads": {"401": "h"}}'
runs "$dir/fake" 402 2026-12-21T03:00:00Z automation/merge-bot/x/1 401 2026-12-21T01:00:00Z automation/merge-bot/y/1 \
  403 2026-12-21T02:00:00Z automation/merge-bot/z/1 404 2026-12-21T02:30:00Z feature
run_script "$dir" fold "$dir/live"
check "exits 0" "$(is "$(cat "$dir/status")" 0)"
check "folds 403 then 402, and neither 401 (folded) nor 404 (no staging run)" \
  "$(is "$(grep -o 'supplement --runs [0-9]*' "$dir/fake/calls" | tr '\n' ' ')" 'supplement --runs 403 supplement --runs 402 ')"
check "keeps the live table's rows and adds the folded runs'" \
  "$(is "$(jq -c '.targets | keys' "$dir/live/test-times.json")" '["//t:a","//t:test_402","//t:test_403"]')"
check "lists the runs of the last day" "$(contains "$(cat "$dir/fake/calls")" 'created=>=20')"

echo "fold: from the checked-in table where no live one exists"
dir=$(fixture fold-checked-in)
runs "$dir/fake" 402 2026-12-21T03:00:00Z automation/merge-bot/x/1
run_script "$dir" fold "$dir/live"
check "exits 0" "$(is "$(cat "$dir/status")" 0)"
check "starts from the checked-in table" \
  "$(is "$(jq -c '.targets | keys' "$dir/live/test-times.json")" '["//t:checked_in","//t:test_402"]')"
check "says so" "$(contains "$(cat "$dir/out")" 'starting from .github/ci/test-times.json')"

for name in list zip-20; do
  echo "fold: a live table that cannot be fetched ($name) stops the fold, which keeps no table"
  dir=$(fixture "fold-unfetched-$name")
  artifact "$dir/fake" 20 200 main false 7
  zipped "$dir/fake" 20 test-times.json '{"targets": {}, "supplemental_heads": {"401": "h"}}'
  touch "$dir/fake/fail-$name"
  runs "$dir/fake" 402 2026-12-21T03:00:00Z automation/merge-bot/x/1
  run_script "$dir" fold "$dir/live"
  check "$name: exits 1" "$(is "$(cat "$dir/status")" 1)"
  check "$name: keeps no table" "$(is "$([ -e "$dir/live/test-times.json" ] && echo kept || echo none)" none)"
  check "$name: folds no run" "$(is "$(grep -c 'supplement' "$dir/fake/calls")" 0)"
  check "$name: says why" "$(contains "$(cat "$dir/out")" '^::error::live test times: ')"
done

echo "fold: at most the latest 8 unfolded runs to end, the earliest of them first"
dir=$(fixture fold-cap)
for n in 1 2 3 4 5 6 7 8 9; do
  runs "$dir/fake" "50$n" "2026-12-21T0$n:00:00Z" automation/merge-bot/x/1
done
runs "$dir/fake" 510 2026-12-21T00:30:00Z automation/merge-bot/x/1
run_script "$dir" fold "$dir/live"
check "exits 0" "$(is "$(cat "$dir/status")" 0)"
check "folds 502 to 509 and neither 510 nor 501, which ended earlier" \
  "$(is "$(grep -o 'supplement --runs [0-9]*' "$dir/fake/calls" | cut -d' ' -f3 | tr '\n' ' ')" '502 503 504 505 506 507 508 509 ')"

for name in download supplement; do
  echo "fold: a run whose $name fails is left out, and the next is folded"
  dir=$(fixture "fold-$name")
  runs "$dir/fake" 402 2026-12-21T01:00:00Z automation/merge-bot/x/1 403 2026-12-21T02:00:00Z automation/merge-bot/y/1
  touch "$dir/fake/fail-$name-402"
  run_script "$dir" fold "$dir/live"
  check "$name: exits 0" "$(is "$(cat "$dir/status")" 0)"
  check "$name: names run 402" "$(contains "$(cat "$dir/out")" '^::warning::live test times: .*run 402')"
  check "$name: folds 403" "$(is "$(jq -c '.supplemental_heads | keys' "$dir/live/test-times.json")" '["403"]')"
done

summary "live-times.sh fetches the newest table of a run on main and folds each unfolded staging run"
