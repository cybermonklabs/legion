#!/usr/bin/env bash
# ship-variant.sh N NAME BASEN: the tree NAME's changed files as one scratch commit on login-answer-BASEN, pushed
n=$1 name=$2 base=$3
cd /legion/scratch/tmp/impl || exit 2
python3 login-answer/variant.py "$name" || exit 1
files=()
while read -r f; do cmp -s "login-answer/$name/$f" "w-login/$f" || files+=("$f"); done <login-answer/files.txt
printf '%s\n' "scratch: $name" >"login-answer/msg-$name.txt"
bash commit1.sh "login-answer-$n" "refs/keep/login-answer-$base" "login-answer/$name" "/legion/scratch/tmp/impl/login-answer/msg-$name.txt" "${files[@]}" || exit 1
sha=$(git -C w-lossj rev-parse "refs/keep/login-answer-$n")
git -C w-lossj -c pack.threads=1 push -q origin "$sha:refs/heads/legion/INFRA-9351.wip-answer-$n" && echo "pushed $sha"
