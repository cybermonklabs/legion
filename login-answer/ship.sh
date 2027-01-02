#!/usr/bin/env bash
# ship.sh N MSGFILE: one commit of each file in files.txt, pushed to its scratch branch
n=$1
cd /legion/scratch/tmp/impl || exit 2
mapfile -t files <login-answer/files.txt
bash commit1.sh "login-answer-$n" refs/keep/login2-base w-login "$2" "${files[@]}" || exit 1
sha=$(git -C w-lossj rev-parse "refs/keep/login-answer-$n")
git -C w-lossj -c pack.threads=1 push -q origin "$sha:refs/heads/legion/INFRA-9351.wip-answer-$n" && echo "pushed $sha"
