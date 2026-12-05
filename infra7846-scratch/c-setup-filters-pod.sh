#!/usr/bin/env bash
# c-setup-filters in the pod (INFRA-7846): the changes job's install and filter generation, from a
# copy of <commit>'s tree under $TMPDIR, with a stand-in bun first on PATH whose first `install`
# stalls past every bound and whose later calls run the real bun.
#   c-setup-filters-pod.sh <commit> <install command...>
# At 6fe28d84: c-setup-filters-pod.sh 6fe28d84 timeout 180 bun install --frozen-lockfile
# At the head: c-setup-filters-pod.sh <head> .github/scripts/install-frozen-bun.sh 90
set -uo pipefail
commit=$1
shift
repo=${LEGION_WORKSPACE:?}
d=$(mktemp -d "$TMPDIR/c-setup-filters.XXXXXX")
echo "copy: $d"
git -C "$repo" archive "$commit" | tar -x -C "$d"
(cd "$d" && git init -q && git add -A && git -c user.email=x@x -c user.name=x commit -qm "$commit") || exit 1
real=$(command -v bun)
mkdir -p "$d/standin"
cat > "$d/standin/bun" <<EOF
#!/usr/bin/env bash
if [ "\$1" = install ] && [ ! -e "$d/standin/stalled" ]; then
  touch "$d/standin/stalled"
  echo "stand-in bun: \$* stalls at \$(date -u +%FT%T.%3NZ)"
  exec sleep 600
fi
exec "$real" "\$@"
EOF
chmod +x "$d/standin/bun"
cd "$d" || exit 1
export PATH="$d/standin:$PATH" BUN_INSTALL_CACHE_DIR="$d/bun-cache" RUNNER_TEMP="$d/runner-temp"
mkdir -p "$RUNNER_TEMP"
start=$(date +%s)
echo "install: $*"
"$@"
echo "install exit=$? after $(( $(date +%s) - start )) s"
if [ -x node_modules/.bin/tsgo ]; then echo "tsgo installed: $(node_modules/.bin/tsgo --version 2>&1 | head -1)"; else echo "tsgo not installed"; fi
start=$(date +%s)
CI_FILTERS_BASE='' .github/scripts/ci-filters-generate.sh "$RUNNER_TEMP/ci-filters.yaml" > "$d/generate.log" 2>&1
echo "generate exit=$? after $(( $(date +%s) - start )) s"
tail -3 "$d/generate.log"
f="$RUNNER_TEMP/ci-filters.yaml"
if [ -e "$f" ]; then
  echo "filters: $(wc -c < "$f") bytes; first line: $(head -1 "$f")"
  echo "fail-open lines: $(grep -c -i 'fail-open\|FAIL-OPEN' "$f" || true)"
else
  echo "filters: absent"
fi
echo "copy kept at $d"
