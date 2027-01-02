cd /legion/scratch/tmp/impl/judge-prog; G="git -C $PWD/../w-lossj"; export GIT_INDEX_FILE=$(mktemp -u); export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
find NOTES.md hand.py tools msg -type f | while read -r f; do printf '100644 %s\tjudge-prog/%s\n' "$($G hash-object -w --no-filters "$PWD/$f")" "$f"; done | $G update-index --add --index-info
c=$($G commit-tree "$($G write-tree)" -m 'notes and tools of the judge'); rm -f "$GIT_INDEX_FILE"; unset GIT_INDEX_FILE
$G push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-judge-prog-notes"; echo "notes $? $c"
