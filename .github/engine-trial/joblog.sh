id=$(legion gh api "repos/cybermonklabs/legion/actions/runs/$1/jobs" --jq ".jobs[]|select(.name|test(\"$2\"))|.id")
legion gh api --allow-escape-sequences "repos/cybermonklabs/legion/actions/jobs/$id/logs" | sed 's/\x1b\[[0-9;]*[A-Za-z]//g' | cut -c30- | grep -v '^\s*$'
