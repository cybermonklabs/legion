#!/usr/bin/env bash
# Runs the selection and result steps from daemon-boot.yaml in a disposable Git checkout.
# The fixture uses a stand-in for GitHub and uses no network, Docker or registry.
#
# The witness the release path owes (.github/ci-notes/daemon-boot.md):
#   * a recipe-only edit selects the newest release's still-eligible image and binds the result to
#     that release's own commit, never to the recipe commit the run is on;
#   * an edit that is neither a release nor a recipe change selects nothing once that image holds a
#     result under the recipe in force, and each part of that test can fail (its controls);
#   * a rejected boot, or evidence that does not bind the selected image, source and recipe, leaves
#     no result at all.
#
# The key and the recipe digest are computed here with Python from their written formula, not with
# the script's own code, so a case holds the script to the formula a reader in another repository
# computes for itself.
#
# Run from anywhere: .github/scripts/daemon-boot.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
boot_workflow="$repo_root/.github/workflows/daemon-boot.yaml"
recipe_list=.github/daemon-boot-recipe.json
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

case_name=released-image-serves-and-retires-task
repo=acme/widgets
image=ghcr.io/acme/widgets-worker
digest_a=sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
digest_b=sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
digest_c=sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc

# key_of <ref> <source> <recipe>: the result key, from its written formula.
key_of() {
  python3 -c 'import hashlib, sys
text = "legion-daemon-boot/v1\nimage %s\nsource %s\nrecipe %s\n" % tuple(sys.argv[1:4])
print(hashlib.sha256(text.encode()).hexdigest())' "$1" "$2" "$3"
}

# recipe_of <checkout>: the recipe digest, from its written formula: the SHA-256 of one
# "<SHA-256 of the file>  <path>" line per file the list names, in the list's order.
recipe_of() {
  python3 - "$1" "$recipe_list" <<'PY'
import hashlib, json, sys
from pathlib import Path
root = Path(sys.argv[1])
files = json.loads((root / sys.argv[2]).read_text())["files"]
lines = "".join(f"{hashlib.sha256((root / f).read_bytes()).hexdigest()}  {f}\n" for f in files)
print(hashlib.sha256(lines.encode()).hexdigest())
PY
}

# step_run <workflow> <job> <step name>: that step's run: body, as the workflow holds it.
step_run() {
  python3 - "$1" "$2" "$3" <<'PY'
import sys
import yaml
document = yaml.safe_load(open(sys.argv[1]))
steps = [s for s in document["jobs"][sys.argv[2]].get("steps", []) if s.get("name") == sys.argv[3]]
if len(steps) != 1 or "run" not in steps[0]:
    sys.exit(f"{sys.argv[1]}: job {sys.argv[2]} has {len(steps)} steps named {sys.argv[3]!r} with a run:")
sys.stdout.write(steps[0]["run"])
PY
}

select_step=$(step_run "$boot_workflow" select "Select the release image to boot")
result_step=$(step_run "$boot_workflow" boot "Write the boot result")

# The stand-ins. gh answers from $GH_TEST_DIR: releases/<tag>.json, artifacts/<name>.json,
# runs/<id>.json and runs/<id>-jobs.json, each filtered through its --jq as gh filters an answer; a
# missing file is gh's 404, and a file fail-<kind> (release, artifacts, runs) makes that route
# fail as a server error. gh-read.sh's read of the rate_limit route reports no budget spent. Every
# other call fails as unexpected. docker and go print one version each, for the result's record.
mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'GH'
#!/usr/bin/env bash
[ "$1 $2" != "api rate_limit" ] || { echo 0; exit 0; }
printf '%s\n' "$*" >> "$GH_TEST_DIR/calls"
[ "$1" = api ] || { echo "unexpected gh $*" >&2; exit 1; }
route=$2 filter='' previous=''
for word in "$@"; do
  [ "$previous" != --jq ] || filter=$word
  previous=$word
done
case $route in
  repos/acme/widgets/releases/tags/*) kind=release file="$GH_TEST_DIR/releases/${route##*/}.json" ;;
  repos/acme/widgets/actions/artifacts'?name='*)
    name=${route#*name=}
    kind=artifacts file="$GH_TEST_DIR/artifacts/${name%%&*}.json"
    [ -e "$file" ] || file="$GH_TEST_DIR/no-artifacts.json"
    ;;
  repos/acme/widgets/actions/runs/*/jobs'?'*)
    id=${route#repos/acme/widgets/actions/runs/}
    kind=runs file="$GH_TEST_DIR/runs/${id%%/*}-jobs.json"
    ;;
  repos/acme/widgets/actions/runs/*) kind=runs file="$GH_TEST_DIR/runs/${route##*/}.json" ;;
  *) echo "unexpected gh route $route" >&2; exit 1 ;;
esac
if [ -e "$GH_TEST_DIR/fail-$kind" ]; then
  echo "gh: Server Error (HTTP 500)" >&2
  exit 1
fi
if [ ! -e "$file" ]; then
  echo "gh: Not Found (HTTP 404)" >&2
  exit 1
fi
if [ -n "$filter" ]; then jq -r "$filter" "$file"; else cat "$file"; fi
GH
cat > "$work/bin/docker" <<'DOCKER'
#!/usr/bin/env bash
[ "$1" = version ] || { echo "unexpected docker $*" >&2; exit 1; }
echo 28.0.4
DOCKER
cat > "$work/bin/go" <<'GO'
#!/usr/bin/env bash
[ "$1 $2" = "env GOVERSION" ] || { echo "unexpected go $*" >&2; exit 1; }
echo go1.26.0
GO
chmod +x "$work/bin/gh" "$work/bin/docker" "$work/bin/go"

# The disposable checkout: the recipe's files and the two helpers daemon-boot.sh sources or runs,
# copied from this checkout, committed as the release commit S and tagged legion-v1.2.3.
checkout="$work/checkout"
git init -q -b main "$checkout"
git -C "$checkout" config user.email test@example.com
git -C "$checkout" config user.name test
git -C "$checkout" config commit.gpgsign false
git -C "$checkout" config tag.gpgsign false
mapfile -t recipe_files < <(jq -r '.files[]' "$repo_root/$recipe_list")
for file in "${recipe_files[@]}" .github/scripts/gh-read.sh .github/scripts/repo-paths.sh; do
  mkdir -p "$checkout/$(dirname "$file")"
  cp "$repo_root/$file" "$checkout/$file"
done
echo "# widgets" > "$checkout/README.md"
mkdir -p "$checkout/packages/daemon/cmd"
echo "package main" > "$checkout/packages/daemon/cmd/main.go"
commit() { # commit <message>: commits every change of the checkout and prints the commit.
  git -C "$checkout" add -A
  git -C "$checkout" commit -q -m "$1"
  git -C "$checkout" rev-parse HEAD
}
release_commit=$(commit "release")
git -C "$checkout" tag legion-v1.2.3 "$release_commit"
recipe_release=$(recipe_of "$checkout")
echo "# a recipe-only edit" >> "$checkout/scripts/e2e/lib/image-boot-agent.py"
recipe_commit=$(commit "recipe only")
recipe_new=$(recipe_of "$checkout")
echo "more words" >> "$checkout/README.md"
unrelated_commit=$(commit "unrelated")
recipe_unrelated=$(recipe_of "$checkout")

state="$work/gh"
mkdir -p "$state/releases" "$state/artifacts" "$state/runs"
echo '{"total_count":0,"artifacts":[]}' > "$state/no-artifacts.json"

# release_file <tag> <draft> <prerelease> <ref>...: the release route's answer for <tag>, its body
# naming each <ref> under "## Worker image" (none: no such section).
release_file() {
  local tag=$1 draft=$2 prerelease=$3 body
  shift 3
  body=$'## Changelog\n\n- a change\n'
  if [ $# -gt 0 ]; then
    body+=$'\n## Worker image\n\n'
    for ref in "$@"; do body+="$ref"$'\n'; done
  fi
  jq -n --argjson draft "$draft" --argjson prerelease "$prerelease" --arg body "$body" \
    '{draft: $draft, prerelease: $prerelease, body: $body}' > "$state/releases/$tag.json"
}

# result_file <name> <run id> <created> [expired] [branch]: the artifacts route's answer for
# <name>: one artifact of that run, created at <created>.
result_file() {
  jq -n --arg name "$1" --argjson run "$2" --arg created "$3" --argjson expired "${4:-false}" --arg branch "${5:-main}" \
    '{total_count: 1, artifacts: [{id: 7, name: $name, expired: $expired, created_at: $created,
      workflow_run: {id: $run, head_branch: $branch}}]}' > "$state/artifacts/$1.json"
}

# run_file <id> <path> <conclusion> [event] [head repository]
run_file() {
  jq -n --arg path "$2" --arg event "${4:-push}" --arg head "${5:-$repo}" --arg repo "$repo" \
    '{path: $path, head_branch: "main", event: $event, repository: {full_name: $repo}, head_repository: {full_name: $head}}' \
    > "$state/runs/$1.json"
  jq -n --arg conclusion "$3" '{total_count: 2, jobs: [
      {name: "daemon_boot / select", conclusion: "success", started_at: "2026-11-30T11:58:00Z", completed_at: "2026-11-30T11:59:00Z"},
      {name: "daemon_boot / boot", conclusion: $conclusion, started_at: "2026-11-30T12:00:00Z", completed_at: "2026-11-30T12:10:00Z"}]}' \
    > "$state/runs/$1-jobs.json"
}

# select_at <commit>: runs daemon-boot.yaml's select step on <commit> of the checkout, as the
# runner does; leaves rc, out (combined), the step's outputs in outputs and gh's calls in calls.
select_at() {
  git -C "$checkout" checkout -q --detach "$1"
  : > "$work/github-output"
  : > "$state/calls"
  rc=0
  out=$(cd "$checkout" && env PATH="$work/bin:$PATH" GH_TEST_DIR="$state" GH_RETRY_SECONDS=0 GH_TOKEN=test \
    GITHUB_REPOSITORY="$repo" GITHUB_SHA="$1" GITHUB_OUTPUT="$work/github-output" \
    bash --noprofile --norc -eo pipefail -c "$select_step" 2>&1) || rc=$?
  outputs=$(cat "$work/github-output")
  calls=$(cat "$state/calls")
}
# value_of <key>: the value of the step output <key>, empty when there is none.
value_of() { sed -n "s/^$1=//p" <<<"$outputs"; }

ref_a="$image@$digest_a"
ref_b="$image@$digest_b"
name_release="legion-daemon-boot-v1-$(key_of "$ref_a" "$release_commit" "$recipe_release")"
name_new="legion-daemon-boot-v1-$(key_of "$ref_a" "$release_commit" "$recipe_new")"

echo "case: the recipe digest is its written formula over the files the list names"
check "the recipe edit changed the digest" "$(is "$([ "$recipe_release" != "$recipe_new" ] && echo yes)" yes)"
check "the unrelated edit did not" "$(is "$recipe_unrelated" "$recipe_new")"
rc=0
script_recipe=$(cd "$checkout" && .github/scripts/daemon-boot.sh recipe 2>&1) || rc=$?
check "daemon-boot.sh recipe prints that digest" "$(is "$rc|$script_recipe" "0|$recipe_unrelated")"
rc=0
script_name=$(cd "$checkout" && .github/scripts/daemon-boot.sh name "$ref_a" "$release_commit" "$recipe_new" 2>&1) || rc=$?
check "daemon-boot.sh name prints the name of that binding" "$(is "$rc|$script_name" "0|$name_new")"

echo
echo "case: a recipe-only edit selects the newest release's image at the release's own commit"
release_file legion-v1.2.3 false false "$ref_a"
result_file "$name_release" 100 2026-11-30T12:05:00Z
run_file 100 .github/workflows/release.yaml success
select_at "$recipe_commit"
check "exits 0" "$(is "$rc" 0)"
check "qualifies" "$(is "$(value_of qualify)" true)"
check "the image the release names" "$(is "$(value_of ref)" "$ref_a")"
check "its source is the release's commit" "$(is "$(value_of source)" "$release_commit")"
check "  not the recipe commit the run is on" "$(is "$([ "$(value_of source)" != "$recipe_commit" ] && echo yes)" yes)"
check "the release" "$(is "$(value_of release)" legion-v1.2.3)"
check "the recipe in force at the run's commit" "$(is "$(value_of recipe)" "$recipe_new")"
check "the name binds image, source and new recipe" "$(is "$(value_of name)" "$name_new")"
check "it looked the new name up" "$(contains "$calls" "actions/artifacts?name=$name_new&")"

echo
echo "case: once that result is in place, the same commit and an unrelated edit select nothing"
result_file "$name_new" 101 2026-11-30T12:05:00Z
run_file 101 .github/workflows/release.yaml success
select_at "$recipe_commit"
check "the recipe commit again: exits 0 and does not qualify" "$(is "$rc|$(value_of qualify)" "0|false")"
check "  saying the result is in place" "$(contains "$(value_of why)" "already holds")"
select_at "$unrelated_commit"
check "the unrelated edit: exits 0 and does not qualify" "$(is "$rc|$(value_of qualify)" "0|false")"
check "  and still names what it would boot" "$(is "$(value_of ref)|$(value_of source)" "$ref_a|$release_commit")"

echo
echo "case: controls, so the unrelated edit's 'nothing' can fail"
mv "$state/artifacts/$name_new.json" "$work/kept-result.json"
select_at "$unrelated_commit"
check "no result: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
result_file "$name_new" 101 2026-11-30T12:05:00Z true
select_at "$unrelated_commit"
check "an expired result: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
result_file "$name_new" 101 2026-11-30T12:05:00Z false feature
select_at "$unrelated_commit"
check "a result of a branch's run: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
result_file "$name_new" 101 2026-11-30T12:05:00Z
run_file 101 .github/workflows/other.yaml success
select_at "$unrelated_commit"
check "a result of another workflow's run: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
run_file 101 .github/workflows/release.yaml success pull_request
select_at "$unrelated_commit"
check "a pull-request result does not suppress qualification" "$(is "$rc|$(value_of qualify)" "0|true")"
run_file 101 .github/workflows/release.yaml success push example/other
select_at "$unrelated_commit"
check "a result from a different head repository does not suppress qualification" "$(is "$rc|$(value_of qualify)" "0|true")"
run_file 101 .github/workflows/release.yaml failure
select_at "$unrelated_commit"
check "a result whose boot job failed: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
run_file 101 .github/workflows/release.yaml success
result_file "$name_new" 101 2026-11-30T12:20:00Z
select_at "$unrelated_commit"
check "a result made outside the boot job that succeeded: qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
: > "$state/fail-artifacts"
select_at "$unrelated_commit"
rm "$state/fail-artifacts"
check "an unreadable result list: qualifies, as UNKNOWN" "$(is "$rc|$(value_of qualify)" "0|true")"
check "  and says so" "$(contains "$out" "UNKNOWN")"
cp "$work/kept-result.json" "$state/artifacts/$name_new.json"
select_at "$unrelated_commit"
check "the result back: does not qualify again" "$(is "$rc|$(value_of qualify)" "0|false")"

echo
echo "case: an ordinary release selects its own image at its own commit"
echo "package main // a daemon change" > "$checkout/packages/daemon/cmd/main.go"
next_commit=$(commit "daemon change")
git -C "$checkout" tag legion-v1.3.0 "$next_commit"
release_file legion-v1.3.0 false false "$ref_b"
select_at "$next_commit"
check "qualifies" "$(is "$rc|$(value_of qualify)" "0|true")"
check "the new image, at the release commit the run is on" \
  "$(is "$(value_of ref)|$(value_of source)|$(value_of release)" "$ref_b|$next_commit|legion-v1.3.0")"
check "  named for that binding" "$(is "$(value_of name)" "legion-daemon-boot-v1-$(key_of "$ref_b" "$next_commit" "$recipe_unrelated")")"

echo
echo "case: what the newest release names decides, as the pin mover reads it"
release_file legion-v1.3.0 false false
select_at "$next_commit"
check "no worker image named yet: exits 0 and qualifies nothing" "$(is "$rc|$(value_of qualify)" "0|false")"
check "  saying why" "$(contains "$(value_of why)" "names no worker image")"
release_file legion-v1.3.0 false false "$ref_b" "$image@$digest_c"
select_at "$next_commit"
check "two worker images: exits 1" "$(is "$rc" 1)"
check "  naming them" "$(contains "$out" "more than one worker image")"
release_file legion-v1.3.0 false false "ghcr.io/someone/else-worker@$digest_b"
select_at "$next_commit"
check "another repository's image only: qualifies nothing" "$(is "$rc|$(value_of qualify)" "0|false")"
release_file legion-v1.3.0 true false "$ref_b"
select_at "$next_commit"
check "a draft: falls back to the release before it" "$(is "$rc|$(value_of release)|$(value_of ref)" "0|legion-v1.2.3|$ref_a")"
release_file legion-v1.3.0 false true "$ref_b"
select_at "$next_commit"
check "a prerelease: falls back too" "$(is "$rc|$(value_of release)" "0|legion-v1.2.3")"
rm "$state/releases/legion-v1.3.0.json"
select_at "$next_commit"
check "a tag with no release: falls back too" "$(is "$rc|$(value_of release)" "0|legion-v1.2.3")"
: > "$state/fail-release"
select_at "$next_commit"
rm "$state/fail-release"
check "an unreadable release: exits 1, selecting nothing" "$(is "$rc|$(value_of qualify)" "1|")"
check "  as UNKNOWN" "$(contains "$out" "UNKNOWN")"
release_file legion-v1.3.0 false false "$ref_b"
git -C "$checkout" checkout -q --detach "$unrelated_commit"
echo "off main" >> "$checkout/README.md"
side_commit=$(commit "a branch")
git -C "$checkout" tag legion-v1.4.0 "$side_commit"
release_file legion-v1.4.0 false false "$ref_b"
select_at "$next_commit"
check "a newest release whose commit is not on the run's main: exits 1" "$(is "$rc|$(value_of qualify)" "1|")"
check "  naming it" "$(contains "$out" "legion-v1.4.0")"
git -C "$checkout" tag -d legion-v1.4.0 > /dev/null

echo
echo "case: the boot result is written only from evidence that binds the selection"
# The selection the recipe-only case made, and the boot step's evidence for it.
temp="$work/runner-temp"
top=$(git -C "$checkout" rev-parse --show-toplevel)
git -C "$checkout" checkout -q --detach "$recipe_commit"
observations() { # observations [jq update]: the positive observations of the selection's boot.
  jq -n --arg ref "$ref_a" --arg digest "$digest_a" --arg source "$release_commit" --arg case "$case_name" '{
    case: $case, expect: "pass",
    image: {ref: $ref, digest: $digest, repoDigests: [$ref], imageId: $digest, containerImageId: $digest,
            revision: $source, seedRevision: $source, platform: "linux/amd64"},
    process: {starts: 1, restartCount: 0, running: true, exitCode: null, exitError: ""},
    seed: {heldRows: 6, issues: 6, project: "IB1"},
    obstruction: {installed: false, kind: "none", blockedQuery: "", blockedWaitEvent: "", evidence: 0},
    ready: {boots: 2, operatorAuthorized: 200, operatorStranger: 403, stateStatus: 200, project: "IB1", schemaVersion: 80, readyz: 200},
    restoration: {gateInstalled: false, placed: 5, released: 1, stillHeldUnplaced: 0, gateReads: 0},
    task: {agentAcknowledged: true, agentDeliveryId: "D1", claim: "legion-ib1-controller", claimState: "idle",
           confirmed: true, delivered: true, deliveryId: "D1", readMark: false, retired: true},
    fixture: {unexpectedRequests: [], driverExit: 0}
  }' | jq "${1:-.}"
}
# evidence [jq update]: the boot step's evidence under $temp/daemon-boot: the observations, the
# verdict the real verdict program gives them, the recipe hashes the boot script writes (absolute
# paths, as it writes them) and the seed revision.
evidence() {
  local dir="$temp/daemon-boot/$case_name/out"
  rm -rf "$temp"
  mkdir -p "$dir"
  observations "${1:-.}" > "$dir/observations.json"
  jq -c -f "$checkout/scripts/e2e/lib/image-boot-verdict.jq" "$dir/observations.json" > "$dir/verdict.json"
  (cd "$top" && sha256sum "$top/packages/daemon/internal/daemon/image_boot_fixture_live_test.go" \
    "$top/scripts/e2e/lib/image-boot-agent.py" "$top/scripts/e2e/test-daemon-image-boot.sh" \
    "$top/scripts/e2e/lib/image-boot-verdict.jq") > "$dir/recipe.sha256"
  echo "$release_commit" > "$dir/seed-revision"
}
# write_result [VAR=value]...: runs daemon-boot.yaml's result step in the checkout at the recipe
# commit, with the boot job's env for the selection and the runner's, each VAR=value replacing
# one; leaves rc, out (combined), the step's outputs in outputs and the result in result.
write_result() {
  : > "$work/github-output"
  : > "$work/step-summary"
  rc=0
  out=$(cd "$checkout" && env PATH="$work/bin:$PATH" RUNNER_TEMP="$temp" \
    REF="$ref_a" SOURCE="$release_commit" RELEASE=legion-v1.2.3 RECIPE="$recipe_new" NAME="$name_new" \
    GITHUB_REPOSITORY="$repo" GITHUB_SHA="$recipe_commit" GITHUB_REF=refs/heads/main \
    GITHUB_WORKFLOW_REF="$repo/.github/workflows/release.yaml@refs/heads/main" GITHUB_WORKFLOW_SHA="$recipe_commit" \
    GITHUB_RUN_ID=4242 GITHUB_RUN_ATTEMPT=2 GITHUB_EVENT_NAME=push GITHUB_JOB=boot \
    ImageOS=ubuntu24 ImageVersion=20261123.1 \
    GITHUB_OUTPUT="$work/github-output" GITHUB_STEP_SUMMARY="$work/step-summary" "$@" \
    bash --noprofile --norc -eo pipefail -c "$result_step" 2>&1) || rc=$?
  outputs=$(cat "$work/github-output")
  result=$(cat "$temp/daemon-boot-result/result.json" 2>/dev/null || true)
}
# field <jq path>: that value of the result, compact.
field() { jq -c "$1" <<<"$result"; }
# nothing_written: true when the step left no result directory at all.
nothing_written() { [ ! -e "$temp/daemon-boot-result" ] && echo true || echo false; }

evidence
check "control: the observations pass the real verdict" \
  "$(is "$(jq -c '[.verdict, .held]' "$temp/daemon-boot/$case_name/out/verdict.json")" '["pass",true]')"
write_result
check "a pass: exits 0" "$(is "$rc" 0)"
check "  printing the artifact's name for the upload" "$(is "$outputs" "name=$name_new")"
check "  the schema" "$(is "$(field .schema)" '"legion-daemon-boot-result/v1"')"
check "  its name and key" "$(is "$(field '[.name, .key]')" "[\"$name_new\",\"${name_new#legion-daemon-boot-v1-}\"]")"
check "  the subject" "$(is "$(field .subject)" "{\"image\":\"$image\",\"digest\":\"$digest_a\",\"ref\":\"$ref_a\",\"platform\":\"linux/amd64\"}")"
check "  the source: the release's commit, not the run's" \
  "$(is "$(field .source)" "{\"repository\":\"$repo\",\"commit\":\"$release_commit\",\"release\":\"legion-v1.2.3\"}")"
check "  the recipe: its digest, list and the commit it was read at" \
  "$(is "$(field '[.recipe.sha256, .recipe.list, .recipe.commit]')" "[\"$recipe_new\",\".github/daemon-boot-recipe.json\",\"$recipe_commit\"]")"
check "  one hash per recipe file" "$(is "$(field '[.recipe.files[].path]')" "$(jq -c .files "$checkout/$recipe_list")")"
check "  the producer: workflow, ref, event, commit, run and attempt" \
  "$(is "$(field '.producer | [.repository, .workflow, .ref, .event, .sha, .run_id, .run_attempt, .job]')" \
    "[\"$repo\",\".github/workflows/release.yaml\",\"refs/heads/main\",\"push\",\"$recipe_commit\",4242,2,\"daemon_boot / boot\"]")"
check "  the case, with the hashes of the two files beside it" \
  "$(is "$(field '[.cases[] | [.case, .verdict, .observations_sha256, .verdict_sha256]]')" \
    "[[\"$case_name\",\"pass\",\"$(sha256sum < "$temp/daemon-boot-result/$case_name/observations.json" | cut -c1-64)\",\"$(sha256sum < "$temp/daemon-boot-result/$case_name/verdict.json" | cut -c1-64)\"]]")"
check "  the observations beside it are the boot's own" \
  "$(is "$(cmp -s "$temp/daemon-boot-result/$case_name/observations.json" "$temp/daemon-boot/$case_name/out/observations.json" && echo same)" same)"
check "  the runner it ran on" "$(is "$(field .environment)" '{"runner":"ubuntu24 20261123.1","go":"go1.26.0","docker":"28.0.4"}')"
check "  a job summary naming the image" "$(contains "$(cat "$work/step-summary")" "$ref_a")"

# refused <description> [VAR=value]...: the step exits 1 and writes no result.
refused() {
  local description=$1
  shift
  write_result "$@"
  check "$description: exits 1 and writes no result" "$(is "$rc|$(nothing_written)" "1|true")"
}

evidence '.task.retired = false'
refused "a rejected boot (the task never retired)"
check "  naming the image and the stage" "$(contains "$out" "$ref_a.*task")"
evidence '.process.starts = 2'
refused "a boot that needed a second start"
evidence
jq -c '.verdict = "pass" | .held = true' "$temp/daemon-boot/$case_name/out/verdict.json" > "$work/verdict.json"
evidence '.ready.readyz = 503'
cp "$work/verdict.json" "$temp/daemon-boot/$case_name/out/verdict.json"
refused "a verdict file that claims a pass its observations do not give"
evidence ".image.ref = \"$ref_b\" | .image.digest = \"$digest_b\" | .image.repoDigests = [\"$ref_b\"]"
refused "observations of another image"
evidence ".image.revision = \"$recipe_commit\" | .image.seedRevision = \"$recipe_commit\""
refused "observations rebound to the recipe commit"
evidence
refused "a source rebound to the recipe commit" SOURCE="$recipe_commit" \
  NAME="legion-daemon-boot-v1-$(key_of "$ref_a" "$recipe_commit" "$recipe_new")"
evidence
echo "$recipe_commit" > "$temp/daemon-boot/$case_name/out/seed-revision"
refused "a seed built from another revision"
evidence
sed -i '1s/^[0-9a-f]\{64\}/0000000000000000000000000000000000000000000000000000000000000000/' \
  "$temp/daemon-boot/$case_name/out/recipe.sha256"
refused "a boot script hash the checkout's file does not have"
evidence
sed -i '$d' "$temp/daemon-boot/$case_name/out/recipe.sha256"
refused "a boot that hashed one recipe file fewer"
evidence
rm "$temp/daemon-boot/$case_name/out/observations.json"
refused "no observations"
evidence
refused "a recipe that is not the checkout's" RECIPE="$recipe_release" \
  NAME="legion-daemon-boot-v1-$(key_of "$ref_a" "$release_commit" "$recipe_release")"
evidence
refused "a name that is not the binding's key" NAME="$name_release"
evidence
refused "a run off main" GITHUB_REF=refs/heads/feature
evidence
refused "a run of another workflow" GITHUB_WORKFLOW_REF="$repo/.github/workflows/other.yaml@refs/heads/main"
evidence
refused "an image of another repository" REF="ghcr.io/someone/else-worker@$digest_a" \
  NAME="legion-daemon-boot-v1-$(key_of "ghcr.io/someone/else-worker@$digest_a" "$release_commit" "$recipe_new")"
evidence
mkdir -p "$temp/daemon-boot-result"
write_result
check "a result directory already there: exits 1" "$(is "$rc" 1)"
evidence
write_result
check "control: the same evidence again writes the result" "$(is "$rc|$(nothing_written)" "0|false")"

summary "daemon boot selection and result through the workflow's commands"
