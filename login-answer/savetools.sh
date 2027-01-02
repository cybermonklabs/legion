#!/usr/bin/env bash
# savetools.sh: the scripts, notes and drafts of this folder, pushed as legion/INFRA-9351.wip-answer-tools
cd /legion/scratch/tmp/impl/login-answer; g() { git -C ../w-lossj "$@"; }; d=$(mktemp -d)
{ ls *.sh *.py *.txt NOTES.md; find p6 dg -type f; ls p14/*.sh p14/*.txt p14/*.py; find p9/t p9/u -type f; ls p9/*.py *.patch; } 2>/dev/null | grep -v '^files-\|^gz-' | while read -r f; do printf '100644 %s\tlogin-answer/%s\n' "$(g hash-object -w "$PWD/$f")" "$f"; done | GIT_INDEX_FILE=$d/ix g update-index --add --index-info
c=$(echo 'scratch: the tools and notes of part 5' | g commit-tree "$(GIT_INDEX_FILE=$d/ix g write-tree)"); g push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-answer-tools"; echo "tools $c push $?"; rm -f $d/ix; rmdir $d
