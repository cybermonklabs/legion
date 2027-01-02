set -uo pipefail
export GOFLAGS=-buildvcs=false GOWORK=off
B=scratch/INFRA-10507-implementer-9; last=; idle=0
mkdir -p /work/tmp/gz; GOBIN=/work/tmp/gz go install github.com/bazelbuild/bazelisk@v1.27.0 2>&1 | grep -v downloading | tail -3
while [ $idle -lt 240 ]; do
  git fetch --quiet --depth 1 --no-tags https://github.com/cybermonklabs/legion.git $B || { sleep 15; idle=$((idle+1)); continue; }
  c=$(git rev-parse FETCH_HEAD)
  if [ "$c" = "$last" ]; then sleep 15; idle=$((idle+1)); continue; fi
  idle=0; last=$c
  git reset --hard --quiet $c && git clean -fdq -e node_modules
  echo "BEGIN $c $(date -u +%H:%M:%S)"
  [ -f .impl9/step.sh ] && bash .impl9/step.sh 2>&1 | grep -v 'go: downloading'
  echo "END $c $(date -u +%H:%M:%S)"
  [ -f .impl9/stop ] && break
done
echo "LOOP OVER"
