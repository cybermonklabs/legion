export NODE_OPTIONS=--max-old-space-size=6144
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch --unshallow --filter=blob:none --no-tags origin || exit 3; fi
git fetch --filter=blob:none --no-tags origin tag legion-envoy-v30.11.0 || exit 3
bun install --frozen-lockfile --ignore-scripts >/dev/null || exit 3
packages/envoy/scripts/build-dispatch-build.sh --commit 7bb5d08c6651628cb572a6a0ab3b8ebcfc254aea --out /work/base-dispatch || exit 3
