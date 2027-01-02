#!/usr/bin/env bash
# ship.sh REF BASE DIR MSG BRANCH: every file of DIR (and the paths in DIR.gone) as one commit on BASE, pushed to legion/INFRA-9351.wip-judge-prog-BRANCH
set -uo pipefail; cd /legion/scratch/tmp/impl
l=$(mktemp); (cd judge-prog/$3 && find . -type f | sed 's#^\./##') >"$l"; [ -e judge-prog/$3.gone ] && cat judge-prog/$3.gone >>"$l"
bash commit2.sh "$1" "$2" judge-prog/$3 judge-prog/msg/$4 "$l" | tail -${STAT:-5} || exit 1; rm "$l"
c=$(git -C w-lossj rev-parse "refs/keep/$1"); git -C w-lossj -c pack.threads=1 push -q -f origin "$c:refs/heads/legion/INFRA-9351.wip-judge-prog-$5" 2>&1 | grep -v '^remote'; echo "pushed ${PIPESTATUS[0]} $c"
