#!/usr/bin/env bash
set -euo pipefail
expected=${1:?reviewed head commit}
body=${2:?reviewed PR body file}
disposition=${3:?reviewed finding dispositions file}
action=${4:?draft-body or ready}
repo=cybermonklabs/legion
pr=14037
gh=/work/infra9347/bin/ghx
path="repos/$repo/pulls/$pr"
identity=$($gh api "$path" --jq '[.head.sha,.head.ref,.state,(.draft|tostring)] | @tsv')
[[ "$identity" == "$expected"$'\t'fix/infra-9347-multiprocess-cases$'\t'open$'\t'true ]]
case $action in
    draft-body)
        $gh api --method PATCH "$path" -F "body=@$body" --jq '{head:.head.sha,url:.html_url,draft}'
        identity=$($gh api "$path" --jq '[.head.sha,(.draft|tostring)]|@tsv')
        [[ "$identity" == "$expected"$'\t'true ]]
        $gh api --method POST "repos/$repo/issues/$pr/comments" -F "body=@$disposition" --jq .html_url
        ;;
    ready)
        $gh pr ready "$pr" -R "$repo"
        ;;
    *)
        printf 'expected draft-body or ready\n' >&2
        exit 2
        ;;
esac
$gh api "$path" --jq '{head:.head.sha,url:.html_url,draft,state}'
