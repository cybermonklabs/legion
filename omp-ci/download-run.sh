#!/usr/bin/env bash
# Downloads one omp-bun.yml run of cybermonklabs/legion as GitHub serves it, archives unopened, for
# check-output-names.py and publish.sh to read.
#
#   download-run.sh <run id> <dir>
#
# <dir>, which must not exist, gets run.json (the run), jobs.json (the jobs of its last attempt), artifacts.json,
# target.json (omp-ci/target.json at the run's commit), logs/logs-attempt-<n>.zip for each attempt, and
# artifacts/<artifact name>.zip for each artifact of the run, each checked against the SHA-256 GitHub records for it.
# It reads with the caller's own gh configuration: GH_TOKEN and GITHUB_TOKEN are dropped, so a publishing token in the
# environment is never sent to cybermonklabs/legion.
set -euo pipefail
unset GH_TOKEN GITHUB_TOKEN

die() {
  echo "download-run.sh: $*" >&2
  exit 1
}

[ $# -eq 2 ] || die "usage: download-run.sh <run id> <dir>"
run_id=$1
dir=$2
repo=cybermonklabs/legion
[[ $run_id =~ ^[1-9][0-9]*$ ]] || die "not a run id: $run_id"
[ ! -e "$dir" ] || die "$dir exists"
mkdir -p "$dir/logs" "$dir/artifacts"

sha256() {
  sha256sum "$1" | cut -d' ' -f1
}

gh api "repos/$repo/actions/runs/$run_id" >"$dir/run.json"
[ "$(jq -r .id "$dir/run.json")" = "$run_id" ] || die "GitHub answered for another run"
attempts=$(jq -r .run_attempt "$dir/run.json")
head_sha=$(jq -r .head_sha "$dir/run.json")
[[ $attempts =~ ^[1-9][0-9]*$ ]] || die "the run has no attempt count"
[[ $head_sha =~ ^[0-9a-f]{40}$ ]] || die "the run has no commit"
gh api "repos/$repo/actions/runs/$run_id/attempts/$attempts/jobs?per_page=100" >"$dir/jobs.json"
gh api -H "Accept: application/vnd.github.raw+json" "repos/$repo/contents/omp-ci/target.json?ref=$head_sha" \
  >"$dir/target.json"
for attempt in $(seq "$attempts"); do
  gh api "repos/$repo/actions/runs/$run_id/attempts/$attempt/logs" >"$dir/logs/logs-attempt-$attempt.zip"
done
gh api "repos/$repo/actions/runs/$run_id/artifacts?per_page=100" >"$dir/artifacts.json"
count=$(jq -r .total_count "$dir/artifacts.json")
[ "$count" = "$(jq -r '.artifacts | length' "$dir/artifacts.json")" ] || die "the run has more artifacts than one page holds"
while IFS=$'\t' read -r id name digest expired; do
  [[ $name =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || die "artifact $id has a name no file can take"
  [ "$expired" = false ] || die "artifact $name has expired"
  [ ! -e "$dir/artifacts/$name.zip" ] || die "two artifacts are named $name"
  gh api "repos/$repo/actions/artifacts/$id/zip" >"$dir/artifacts/$name.zip"
  [ "$digest" = "sha256:$(sha256 "$dir/artifacts/$name.zip")" ] ||
    die "artifact $name downloaded with sha256 $(sha256 "$dir/artifacts/$name.zip"), and GitHub records $digest"
done < <(jq -r '.artifacts[] | [(.id | tostring), .name, (.digest // "none"), (.expired | tostring)] | @tsv' "$dir/artifacts.json")
echo "download-run.sh: run $run_id of $repo at $head_sha: $attempts attempt(s), $count artifact(s) in $dir"
