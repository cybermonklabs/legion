#!/usr/bin/env bash
cd /legion/scratch/tmp/fd; main=$1; export GIT_DIR=$PWD/prs.git; : > bighits.txt; : > bigdone.txt
while read -r n; do
  base=$(git merge-base "$main" "refs/prs/$n" 2>/dev/null) || { echo "$n no-base" >> bigdone.txt; continue; }
  git diff --no-renames --diff-filter=d --name-only "$base" "refs/prs/$n" -- packages/envoy packages/dispatch docs scripts > files.txt
  [ -s files.txt ] && xargs -a files.txt -d '\n' git grep -cE 'merge_bot_runner_|project_role_holder_marks|doc_conditional_edit_queue|repo_projects|ci_loss_interior_scan|repositoryOf\b|artifacts_row_security_propagate' "refs/prs/$n" -- | sed "s,refs/prs/,," >> bighits.txt
  echo "$n" >> bigdone.txt
done < big.txt
wc -l bigdone.txt bighits.txt; grep -E 'migrations/|row_security_classes' bighits.txt | cut -d: -f1 | sort | uniq -c
