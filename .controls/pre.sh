export NODE_OPTIONS=--max-old-space-size=6144
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --unshallow --filter=blob:none --no-tags origin || exit 3; fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
bun install --frozen-lockfile --ignore-scripts >/dev/null || exit 3
packages/envoy/scripts/build-dispatch-build.sh --commit 2f8ca6adeaa04c83271506a7662a5eb4ae87aa5b --out /work/base-dispatch || exit 3
