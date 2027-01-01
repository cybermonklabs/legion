#!/usr/bin/env bash
set -euo pipefail

step=$1
base=${LEGION_BASE_SHA:?Missing CI comparison base}
head=${TESTED_SHA:?Missing tested commit}
artifact=$RUNNER_TEMP/bun-inventory-artifact
scratch=$(mktemp -d "$RUNNER_TEMP/inventory-check.XXXXXXXX")

if [[ $GITHUB_EVENT_NAME == push ]]; then
  pinned_bazel=${BAZELISK_HOME:-}/downloads/sha256/${BAZELISK_VERIFY_SHA256:-}/bin/bazel
  export BAZEL=${BAZEL:-$pinned_bazel} LEGION_TARGET_BAZEL=${LEGION_TARGET_BAZEL:-$pinned_bazel}
  if [[ ${LEGION_MAIN_COMPARISON:-} == true ]]; then
    source "$RUNNER_TEMP/main-comparison.sh"
    ci_comparison_verify_bazel
  fi
fi

if [[ $step == capture ]]; then
  driver=bazel/casecap/capture_bun_registrations.py
  git show "$base:$driver" > "$scratch/capture.py"
  export BAZELISK_SKIP_WRAPPER=1
  python3 -I "$scratch/capture.py" --base "$base" --head "$head" --workflow-artifact --out "$artifact"
fi

if [[ ! -d $artifact || -L $artifact || ! -f $artifact/workflow.json || -L $artifact/workflow.json ]]; then
  echo '::error::The required workflow capture artifact is missing or invalid.'
  exit 1
fi
binding=$(sha256sum -- "$artifact/workflow.json")
binding=${binding%% *}
if [[ $step == capture ]]; then
  printf 'binding=%s\n' "$binding" >> "$GITHUB_OUTPUT"
  exit 0
fi
if [[ $binding != "${BUN_INVENTORY_BINDING:-}" ]]; then
  echo '::error::The workflow capture binding differs from the producer output.'
  exit 1
fi

checker_args=()
case $step in
  source) ;;
  action) checker_args+=(--bun-action-budgets) ;;
  *) printf '::error::Unknown inventory step %s.\n' "$step"; exit 2 ;;
esac
checker_args+=(--bun-artifact "$artifact")

trusted=$GITHUB_WORKSPACE
tree=$scratch/source
cleanup() {
  git worktree remove --force "$tree"
  if [[ $trusted == "$scratch/base" ]]; then
    git worktree remove --force "$trusted"
  fi
}
git worktree add --quiet --detach "$tree" "$head"
trap cleanup EXIT
if [[ $GITHUB_EVENT_NAME == push ]]; then
  git worktree add --quiet --detach "$scratch/base" "$base"
  trusted=$scratch/base
fi
if [[ $(git -C "$trusted" rev-parse HEAD) != "$base" ||
      ! -f $trusted/bazel/check-inventory.sh || -L $trusted/bazel/check-inventory.sh ]]; then
  echo '::error::The trusted inventory checkout does not have the comparison base checker.'
  exit 1
fi

checker_paths() {
  git ls-tree -rz --name-only "$1" -- bazel/ |
    awk -v RS='\0' -v ORS='\0' '/^bazel\/(.*\.(py|pyc|so)|(.+\/)?__init__\.[^/]+|(.+\/)?__pycache__\/[^/]+|(check|test)-inventory\.sh|change-base(-archive)?\.sh|casecap\/[^/]+\.cjs|casecap\/census\/[^/]+\.go)$/ && !/_test\.py$/'
}
checker_paths "$head" > "$scratch/head-checkers"
checker_paths "$base" > "$scratch/base-checkers"
LC_ALL=C sort -zu -- "$scratch/head-checkers" "$scratch/base-checkers" > "$scratch/checkers"
while IFS= read -r -d '' path; do
  parent="$tree/${path%/*}"
  if [[ $(realpath -m -- "$parent") != "$parent" ]]; then
    printf '::error::The inventory checker path %s has a symlink parent.\n' "$path"
    exit 1
  fi
  rm -f -- "$tree/$path"
done < "$scratch/checkers"
tar -C "$trusted" --null -T "$scratch/base-checkers" -cf - | tar -xf - -C "$tree"

cat > "$scratch/inventory-bazel" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
bazel=$LEGION_INVENTORY_BAZEL
case "$*" in
  'build //bazel/bun:typescript'|'info bazel-bin')
    cd "$LEGION_INVENTORY_TRUSTED_TREE"
    bazel=$LEGION_TARGET_BAZEL
    ;;
esac
# Beside Build and test, each Bazel server of the inventory has an output base of its own, named for
# its directory, in this file's temporary directory: a startup option on the command line outranks
# every rc file's, and no rc line of the candidate can know that directory's random name, so none
# gives the inventory Build and test's output base and lock. A caller that names an output base keeps it.
if [[ ${LEGION_INVENTORY_OWN_OUTPUT_BASES:-} == true && " $* " != *' --output_base='* ]]; then
  key=$(pwd -P | sha256sum)
  exec "$bazel" "--output_base=${BASH_SOURCE[0]%/*}/output-bases/${key:0:16}" "$@"
fi
exec "$bazel" "$@"
SH
chmod +x "$scratch/inventory-bazel"
(
  cd "$tree"
  export LEGION_INVENTORY_TRUSTED_TREE=$trusted LEGION_INVENTORY_BAZEL=$BAZEL
  export BAZEL=$scratch/inventory-bazel
  exec bash bazel/check-inventory.sh "${checker_args[@]}"
)
