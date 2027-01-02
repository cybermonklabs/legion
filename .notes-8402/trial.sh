set -euo pipefail
W=/legion/workspaces/cybermonklabs/legion/infra-8402.engine
parent=$1 engine=$2 message=$3; shift 3
export GIT_INDEX_FILE=$(mktemp -u "$TMPDIR/engine-probe/index.XXXX")
cd "$W"
git read-tree "$parent"
put() { local mode=100644; [ ! -x "$1" ] || mode=100755; git update-index --add --cacheinfo "$mode,$(git hash-object -w "$1"),$2"; }
for path in MODULE.bazel packages/envoy/go.mod packages/envoy/go.sum patches/v8go.patch patches/v8go-deps-linux_amd64.patch patches/v8go-deps-linux_arm64.patch bazel/go/go_build_tags.py packages/envoy/docker/Dockerfile packages/envoy/cmd/dispatch/BUILD.bazel packages/envoy/cmd/dispatch/editor_code.go packages/envoy/cmd/dispatch/startup_preflight.go "$@"; do
  if [ "${path%%=*}" != "$path" ]; then put "${path#*=}" "${path%%=*}"; else put "$path" "$path"; fi
done
d=packages/envoy/internal/dispatch/editorengine
git ls-files "$d" | while read -r old; do git update-index --force-remove "$old"; done
for path in "$engine"/*; do put "$path" "$d/$(basename "$path")"; done
if [ -z "${NO_TRIAL:-}" ]; then
  put "$TMPDIR/engine-probe/wf/engine-trial.yaml" .github/workflows/engine-trial.yaml
  put "$TMPDIR/engine-probe/zig.sh" .github/engine-trial-zig.sh
fi
git commit-tree "$(git write-tree)" -p "$parent" -m "$message"
rm -f "$GIT_INDEX_FILE"
