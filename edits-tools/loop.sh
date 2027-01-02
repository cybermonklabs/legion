last=; idle=0
/work/bin/rt-npm-cache bun install --frozen-lockfile 2>&1 | tail -1
while [ $idle -lt 160 ]; do
  now=$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/infra-8402/suggestion-loop | cut -f1)
  if [ -n "$now" ] && [ "$now" != "$last" ]; then
    last=$now; idle=0
    echo "== begin $now $(date -u +%T)"
    git fetch -q --depth 50 https://github.com/cybermonklabs/legion $now && git checkout -q -f $now && git clean -fdq packages/envoy packages/proof-editor/src packages/proof-editor/tests || { echo "== no checkout"; continue; }
    git log -1 --format=%B | sed -n "s/^Run: //p" > /tmp/run.sh
    timeout 1500 bash /tmp/run.sh 2>&1
    echo "== end $now $(date -u +%T)"
  else
    idle=$((idle+1)); sleep 15
  fi
done
