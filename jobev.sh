#!/usr/bin/env bash
# jobev.sh <run id> <job name> <dir>: verdict lines and the evidence of one job of a tester-schedules run
cd /legion/scratch/tmp/tester; id=$(gh run view "$1" -R cybermonklabs/legion --json jobs --jq ".jobs[]|select(.name==\"$2\")|.databaseId")
gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/$id/logs 2>/dev/null | sed 's/^[0-9T:.Z-]* //' > "$3.log"
grep -aE '^(PASS|FAIL|REFUSED|TESTED) |host-records-(stack|relay):' "$3.log" | cut -c1-1200
A=$(gh api "repos/cybermonklabs/legion/actions/runs/$1/artifacts?per_page=100" --jq ".artifacts[]|select(.name==\"tester-$2\")|.id"); rm -rf "$3"; mkdir "$3"
[ -n "$A" ] && gh api repos/cybermonklabs/legion/actions/artifacts/$A/zip > "$3/a.zip" 2>/dev/null && unzip -qo "$3/a.zip" -d "$3" && rm "$3/a.zip"
